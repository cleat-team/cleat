//go:build cgo && stubtier

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"syscall"
	"time"
)

// The journal is an append-only file of JSON lines. One line is one transaction:
// {"seq":N,"at":"...","recs":[{"kind":...,"data":...},...]}. A line is committed
// if and only if it ends in a newline and decodes as a whole, so a torn write
// loses every record in it and never half of a transaction.

var (
	errJournalWrite    = errors.New("journal_write_failed")
	errJournalPoisoned = errors.New("journal_poisoned")
	errCommitUnknown   = errors.New("journal_commit_unknown")
)

type record struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

type txnLine struct {
	Seq  int64    `json:"seq"`
	At   string   `json:"at"`
	Recs []record `json:"recs"`
}

// journalFile is the seam the fault-injection tests wrap.
type journalFile interface {
	WriteAt(p []byte, off int64) (int, error)
	ReadAt(p []byte, off int64) (int, error)
	Truncate(size int64) error
	Sync() error
	Size() (int64, error)
	Fd() uintptr
}

type osJournalFile struct{ *os.File }

func (f osJournalFile) Size() (int64, error) {
	st, err := f.File.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

type journal struct {
	f        journalFile
	readOff  int64
	lastSeq  int64
	poisoned bool
	apply    func(record) error
}

func openJournal(path string, apply func(record) error) (*journal, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	j := &journal{f: osJournalFile{f}, apply: apply}
	if err := j.lock(true); err != nil {
		return nil, err
	}
	defer j.unlock()
	if err := j.catchUp(true); err != nil {
		return nil, err
	}
	return j, nil
}

func (j *journal) lock(exclusive bool) error {
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	return syscall.Flock(int(j.f.Fd()), how)
}

func (j *journal) unlock() { _ = syscall.Flock(int(j.f.Fd()), syscall.LOCK_UN) }

// catchUp applies every committed line after readOff. Under an exclusive lock a
// torn tail is truncated; under a shared one it is left for the next writer.
func (j *journal) catchUp(exclusive bool) error {
	size, err := j.f.Size()
	if err != nil {
		return err
	}
	if size <= j.readOff {
		return nil
	}
	buf := make([]byte, size-j.readOff)
	if n, err := j.f.ReadAt(buf, j.readOff); err != nil && int64(n) != int64(len(buf)) {
		return err
	}
	off := j.readOff
	for len(buf) > 0 {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 { // no newline: a torn tail, necessarily the last bytes
			if exclusive {
				slog.Warn(fmt.Sprintf("journal: discarded torn transaction at offset %d (%d bytes)", off, len(buf)))
				if err := j.f.Truncate(off); err != nil {
					return err
				}
				return j.f.Sync()
			}
			return nil
		}
		var tl txnLine
		if err := json.Unmarshal(buf[:i], &tl); err != nil {
			return fmt.Errorf("journal corrupt at offset %d: %w", off, err)
		}
		if tl.Seq != j.lastSeq+1 {
			return fmt.Errorf("journal corrupt at offset %d: seq %d after %d", off, tl.Seq, j.lastSeq)
		}
		for _, r := range tl.Recs {
			if err := j.apply(r); err != nil {
				return fmt.Errorf("journal offset %d: %w", off, err)
			}
		}
		j.lastSeq = tl.Seq
		off += int64(i + 1)
		j.readOff = off
		buf = buf[i+1:]
	}
	return nil
}

// append writes recs as one line at readOff (which catchUp left at EOF) and
// syncs. The caller holds the exclusive lock and applies recs afterwards.
func (j *journal) append(recs []record) error {
	if j.poisoned {
		return errJournalPoisoned
	}
	line, err := json.Marshal(txnLine{Seq: j.lastSeq + 1, At: time.Now().UTC().Format(time.RFC3339Nano), Recs: recs})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	pre := j.readOff
	if n, err := j.f.WriteAt(line, pre); err != nil || n != len(line) {
		// Roll back. If the rollback itself fails the file's state is unknown.
		if terr := j.f.Truncate(pre); terr != nil {
			return j.poison("rollback truncate failed: " + terr.Error())
		}
		if serr := j.f.Sync(); serr != nil {
			return j.poison("rollback sync failed: " + serr.Error())
		}
		return errJournalWrite
	}
	if err := j.f.Sync(); err != nil {
		j.poison("sync failed: " + err.Error())
		return errCommitUnknown
	}
	j.readOff = pre + int64(len(line))
	j.lastSeq++
	return nil
}

func (j *journal) poison(why string) error {
	j.poisoned = true
	slog.Error("journal: poisoned (" + why + "); exiting for recovery")
	return errJournalPoisoned
}

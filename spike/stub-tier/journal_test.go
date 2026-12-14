//go:build cgo && stubtier

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func journalPath(dir string) string { return filepath.Join(dir, "journal.jsonl") }

// T8: a torn transaction is discarded whole, at every byte offset.
func TestTornTransactionIsDiscardedWhole(t *testing.T) {
	dir := t.TempDir()
	s := testStore(t, dir)
	deployFake(t, s, "d")
	res, _ := s.startRun(defaultTenantID, "d", "", []byte(`{}`), "")
	s.txn(func() ([]record, error) {
		return []record{mkrec("run_state", stateData{RunID: res.ID, Status: stRun})}, nil
	})
	pre := s.j.readOff
	err := s.txn(func() ([]record, error) { // a two-record attempt commit: one line
		return []record{
			mkrec("signal", signalData{RunID: res.ID, TenantID: defaultTenantID, Name: "go", Seq: 1}),
			mkrec("run_event", eventData{res.ID, event{N: 0, Type: "signal_delivered", Name: "go", SignalSeq: 1}}),
			mkrec("run_state", stateData{RunID: res.ID, Status: stReady}),
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	full, _ := os.ReadFile(journalPath(dir))
	end := int64(len(full))
	for k := pre; k < end; k++ { // every prefix that lacks the final newline
		d := t.TempDir()
		if err := os.WriteFile(journalPath(d), full[:k], 0o600); err != nil {
			t.Fatal(err)
		}
		r := mustOpen(t, d)
		run := r.runs[res.ID]
		if len(run.Events) != 0 || run.Status != stRun {
			t.Fatalf("offset %d: events=%d status=%s, want a discarded txn (0 events, running)", k, len(run.Events), run.Status)
		}
		if st, _ := os.Stat(journalPath(d)); st.Size() != pre {
			t.Fatalf("offset %d: file is %d bytes, want truncated to %d", k, st.Size(), pre)
		}
	}
	r := mustOpen(t, dir)
	if run := r.runs[res.ID]; len(run.Events) != 1 || run.Status != stReady {
		t.Fatalf("complete line: events=%d status=%s, want 1 and ready", len(run.Events), run.Status)
	}
}

// faultFile wraps a journalFile and injects failures.
type faultFile struct {
	journalFile
	shortWrite, failTruncate, failSync bool
	writes                             int
	failFrom                           int // when > 0, writes number failFrom and later are short
}

func (f *faultFile) WriteAt(p []byte, off int64) (int, error) {
	f.writes++
	if f.shortWrite || (f.failFrom > 0 && f.writes >= f.failFrom) {
		n, _ := f.journalFile.WriteAt(p[:len(p)/2], off)
		return n, errors.New("injected short write")
	}
	return f.journalFile.WriteAt(p, off)
}
func (f *faultFile) Truncate(n int64) error {
	if f.failTruncate {
		return errors.New("injected truncate failure")
	}
	return f.journalFile.Truncate(n)
}
func (f *faultFile) Sync() error {
	if f.failSync {
		return errors.New("injected sync failure")
	}
	return f.journalFile.Sync()
}

// T9: write and sync failures roll back, or poison.
func TestWriteAndSyncFailures(t *testing.T) {
	dir := t.TempDir()
	s := testStore(t, dir)
	ff := &faultFile{journalFile: s.j.f}
	s.j.f = ff
	org := func() error {
		return s.txn(func() ([]record, error) { return []record{mkrec("org", orgData{"o", "o"})}, nil })
	}
	before, _ := os.Stat(journalPath(dir))

	ff.shortWrite = true // (a) rolled back; the store keeps working
	if err := org(); !errors.Is(err, errJournalWrite) {
		t.Fatalf("short write: %v, want %v", err, errJournalWrite)
	}
	if st, _ := os.Stat(journalPath(dir)); st.Size() != before.Size() {
		t.Fatalf("file is %d bytes after rollback, want %d", st.Size(), before.Size())
	}
	if _, ok := s.orgs["o"]; ok {
		t.Fatal("projection changed by a rolled-back txn")
	}
	ff.shortWrite = false
	if err := org(); err != nil {
		t.Fatalf("txn after rollback: %v", err)
	}
	if r := mustOpen(t, dir); len(r.orgs) != 1 {
		t.Fatalf("reopen sees %d orgs, want exactly the committed one", len(r.orgs))
	}

	ff.shortWrite, ff.failTruncate = true, true // (b) rollback fails: poisoned
	org()
	writes := ff.writes
	if err := org(); !errors.Is(err, errJournalPoisoned) || ff.writes != writes {
		t.Fatalf("after a failed rollback: %v, writes %d -> %d, want poisoned with no write", err, writes, ff.writes)
	}

	s2 := testStore(t, t.TempDir()) // (c) sync failure: commit unknown, poisoned
	ff2 := &faultFile{journalFile: s2.j.f, failSync: true}
	s2.j.f = ff2
	if err := s2.txn(func() ([]record, error) { return []record{mkrec("org", orgData{"p", "p"})}, nil }); !errors.Is(err, errCommitUnknown) {
		t.Fatalf("sync failure: %v, want %v", err, errCommitUnknown)
	}
	if !s2.j.poisoned {
		t.Fatal("not poisoned after a sync failure")
	}
}

package schedulecoverage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Ledger event types.
const (
	EventEnrolled      = "enrolled"
	EventMarkCommitted = "mark_committed"
)

// Lifecycle event types (task 4). Each carries a fresh event_id of its own and is
// fsynced before the action it authorizes, so a torn last line has no action behind it.
const (
	EventGenerationIssued    = "generation_issued"
	EventGenerationActivated = "generation_activated"
	EventGenerationRevoking  = "generation_revoking"
	EventGenerationRevoked   = "generation_revoked"
	EventRecoveryPrepared    = "recovery_prepared"
	EventFenceEstablished    = "fence_established"
	EventLineageReconciled   = "lineage_reconciled"
)

// LedgerFileName is the journal's name inside the ledger directory.
const LedgerFileName = "coverage-ledger.jsonl"

// ErrLedgerPoisoned is returned by every Append after a failed append could not be
// undone. The file may hold a torn line, so nothing more is written until a restart,
// which re-validates the whole file.
var ErrLedgerPoisoned = errors.New("the coverage ledger is poisoned by an append that could not be undone; restart the controller")

// Target is one engine database of an enrollment, in mark order, with every alias the
// request used for it.
type Target struct {
	Aliases []string `json:"aliases"`
	Lineage string   `json:"lineage"`
}

// Event is one ledger line.
type Event struct {
	Type    string `json:"type"`
	At      string `json:"at"`
	Key     string `json:"key"`
	EventID string `json:"event_id"`
	// enrolled
	Request  *EnrollRequest `json:"request,omitempty"`
	Targets  []Target       `json:"targets,omitempty"`
	Evidence *Evidence      `json:"evidence,omitempty"`
	// mark_committed, and every lifecycle event
	Lineage string `json:"lineage,omitempty"`
	// lifecycle events
	Deployment  string `json:"deployment,omitempty"`
	Incarnation string `json:"incarnation,omitempty"`
	Generation  string `json:"generation,omitempty"`
	Kind        string `json:"kind,omitempty"`
}

// Record is an enrollment as the ledger knows it.
type Record struct {
	Enrolled  Event
	Committed map[string]bool // lineage -> a mark_committed event exists
}

// Ledger is the durable journal. Append must not return nil until the event is on stable
// storage. Lookup is by request identity (EnrollRequest.Key).
type Ledger interface {
	Append(Event) error
	Lookup(key string) (Record, bool)
}

// appendFile is the part of *os.File the journal uses; tests substitute faults.
type appendFile interface {
	Write([]byte) (int, error)
	Sync() error
	Truncate(int64) error
	Close() error
}

// FileLedger is the reference Ledger.
type FileLedger struct {
	mu       sync.Mutex
	f        appendFile
	size     int64
	poisoned bool
	byKey    map[string]*Record
	byEvent  map[string]string
	lc       lifecycleIndex
}

// OpenFileLedger opens (creating, 0700 dir / 0600 file) and replays the journal. It
// refuses a journal it cannot fully account for: a torn tail, an unparsable line, two
// enrolled events for one request identity, or a mark_committed for an unknown event.
func OpenFileLedger(dir string) (*FileLedger, error) {
	return openFileLedger(dir, func(f *os.File) appendFile { return f })
}

func openFileLedger(dir string, wrap func(*os.File) appendFile) (*FileLedger, error) {
	if dir == "" {
		return nil, errors.New("ledger directory is empty")
	}
	_, statErr := os.Stat(dir)
	created := os.IsNotExist(statErr)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("ledger directory: %w", err)
	}
	if created {
		if err := syncDir(filepath.Dir(filepath.Clean(dir))); err != nil {
			return nil, fmt.Errorf("ledger directory: %w", err)
		}
	}
	path := filepath.Join(dir, LedgerFileName)
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read ledger: %w", err)
	}
	l := &FileLedger{byKey: map[string]*Record{}, byEvent: map[string]string{}, size: int64(len(data)), lc: newLifecycleIndex()}
	if err := l.replay(data); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open ledger: %w", err)
	}
	if data == nil {
		// A new file: make its directory entry durable before any event depends on it.
		if err := syncDir(dir); err != nil {
			f.Close()
			return nil, fmt.Errorf("ledger directory: %w", err)
		}
	}
	l.f = wrap(f)
	return l, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (l *FileLedger) replay(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if data[len(data)-1] != '\n' {
		n := bytes.Count(data, []byte("\n")) + 1
		return fmt.Errorf("ledger line %d is incomplete (no trailing newline): the controller stopped during an append; "+
			"delete that final line to repair it (see the package documentation)", n)
	}
	firstLine := map[string]int{}
	for i, line := range bytes.Split(data[:len(data)-1], []byte("\n")) {
		n := i + 1
		var e Event
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("ledger line %d is not a valid event", n)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return fmt.Errorf("ledger line %d carries data after its event", n)
		}
		if _, err := uuid.Parse(e.EventID); err != nil {
			return fmt.Errorf("ledger line %d has no valid event_id", n)
		}
		switch e.Type {
		case EventEnrolled:
			if e.Key == "" || e.Request == nil || e.Evidence == nil {
				return fmt.Errorf("ledger line %d: an enrolled event is missing its key, request or evidence", n)
			}
			for _, t := range e.Targets {
				if _, err := uuid.Parse(t.Lineage); err != nil {
					return fmt.Errorf("ledger line %d: an enrolled event names a lineage that is not a UUID", n)
				}
			}
			if first, dup := firstLine[e.Key]; dup {
				return fmt.Errorf("ledger lines %d and %d both enroll one request identity (enrollment_id and kind); "+
					"the controller never writes that, so the file was edited or two controllers share it", first, n)
			}
			if _, dup := l.byEvent[e.EventID]; dup {
				return fmt.Errorf("ledger line %d: an enrolled event reuses the event_id of an earlier one under a different request identity; "+
					"the controller never writes that, so the file was edited", n)
			}
			firstLine[e.Key] = n
			l.index(e)
		case EventMarkCommitted:
			key, ok := l.byEvent[e.EventID]
			if !ok {
				return fmt.Errorf("ledger line %d: mark_committed for an event that no earlier line enrolled", n)
			}
			l.byKey[key].Committed[e.Lineage] = true
			l.indexMark(e)
		default:
			if !isLifecycleType(e.Type) {
				return fmt.Errorf("ledger line %d: unknown event type", n)
			}
			if err := l.lc.check(e); err != nil {
				return fmt.Errorf("ledger line %d: %w", n, err)
			}
			l.lc.apply(e)
		}
	}
	return nil
}

func (l *FileLedger) index(e Event) {
	l.byKey[e.Key] = &Record{Enrolled: e, Committed: map[string]bool{}}
	l.byEvent[e.EventID] = e.Key
	id, err := uuid.Parse(e.EventID)
	if err != nil || e.Evidence == nil {
		return
	}
	for _, t := range e.Targets {
		if lineage, err := uuid.Parse(t.Lineage); err == nil {
			l.lc.addMark(lineage, id, *e.Evidence)
		}
	}
}

// indexMark records that a mark_committed event put the enrolled event's evidence under
// the event's lineage. A lineage that is not a UUID is ignored: nothing can ask for it.
func (l *FileLedger) indexMark(e Event) {
	lineage, err := uuid.Parse(e.Lineage)
	id, err2 := uuid.Parse(e.EventID)
	ev := l.byKey[l.byEvent[e.EventID]].Enrolled.Evidence
	if err != nil || err2 != nil || ev == nil {
		return
	}
	l.lc.addMark(lineage, id, *ev)
}

// Lookup implements Ledger.
func (l *FileLedger) Lookup(key string) (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.byKey[key]
	if !ok {
		return Record{}, false
	}
	c := Record{Enrolled: r.Enrolled, Committed: map[string]bool{}}
	for k, v := range r.Committed {
		c.Committed[k] = v
	}
	return c, true
}

// Append implements Ledger. The in-memory index changes only after the line is written
// and fsynced. A failed append is truncated away; if even that fails the ledger is
// poisoned, so a retry either finds a clean file or is refused.
func (l *FileLedger) Append(e Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.poisoned {
		return ErrLedgerPoisoned
	}
	switch e.Type {
	case EventEnrolled:
		if _, dup := l.byKey[e.Key]; dup {
			return errors.New("ledger: this request identity is already enrolled")
		}
	case EventMarkCommitted:
		if _, ok := l.byEvent[e.EventID]; !ok {
			return errors.New("ledger: mark_committed for an unknown event")
		}
	default:
		if !isLifecycleType(e.Type) {
			return errors.New("ledger: unknown event type")
		}
		if _, err := uuid.Parse(e.EventID); err != nil {
			return errors.New("ledger: a lifecycle event needs an event_id")
		}
		if err := l.lc.check(e); err != nil {
			return fmt.Errorf("ledger: %w", err)
		}
	}
	if e.At == "" {
		e.At = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("ledger: %w", err)
	}
	line = append(line, '\n')
	n, err := l.f.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = l.f.Sync()
	}
	if err != nil {
		if terr := l.f.Truncate(l.size); terr != nil {
			l.poisoned = true
		} else if serr := l.f.Sync(); serr != nil {
			l.poisoned = true
		}
		return fmt.Errorf("ledger append failed: %w", err)
	}
	l.size += int64(len(line))
	switch e.Type {
	case EventEnrolled:
		l.index(e)
	case EventMarkCommitted:
		l.byKey[l.byEvent[e.EventID]].Committed[e.Lineage] = true
		l.indexMark(e)
	default:
		l.lc.apply(e)
	}
	return nil
}

// History implements Journal.
func (l *FileLedger) History(lineage uuid.UUID) LineageHistory {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lc.history(lineage)
}

// Issued implements Journal: whether the id was ever issued as an incarnation or a generation.
func (l *FileLedger) Issued(id uuid.UUID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lc.issued[id]
}

// Close closes the journal file.
func (l *FileLedger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

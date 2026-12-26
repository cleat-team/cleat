package schedulecoverage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestTheLedgerEventIsOnDiskBeforeTheFirstMark(t *testing.T) {
	f := newFixture(t)
	var seen bool
	f.writer.onFirst = func() {
		// Re-open the journal from disk while the first mark is being attempted.
		l, err := OpenFileLedger(f.dir)
		if err != nil {
			t.Errorf("reopen during first mark: %v", err)
			return
		}
		defer l.Close()
		_, seen = l.Lookup(shardsReq(uuid.NewString(), "x").Key()) // wrong key: must be absent
		if seen {
			t.Error("unrelated key found")
		}
		raw, _ := os.ReadFile(filepath.Join(f.dir, LedgerFileName))
		seen = strings.Contains(string(raw), `"type":"enrolled"`)
	}
	resp, err := f.ctl.Enroll(context.Background(), shardsReq(uuid.NewString(), "shard-0", "shard-1"))
	if err != nil || resp.Status != StatusCommitted {
		t.Fatalf("enroll: %+v %v", resp, err)
	}
	if !seen {
		t.Fatal("the enrolled event was not on disk when the first mark was attempted")
	}
}

func TestALedgerWithATornTailRefusesToOpen(t *testing.T) {
	f := newFixture(t)
	if _, err := f.ctl.Enroll(context.Background(), shardsReq(uuid.NewString(), "shard-0")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dir, LedgerFileName)
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, raw[:len(raw)-9], 0o600); err != nil { // cut the last line mid-JSON
		t.Fatal(err)
	}
	_, err := OpenFileLedger(f.dir)
	if err == nil || !strings.Contains(err.Error(), "ledger line 2 is incomplete") {
		t.Fatalf("want a refusal naming line 2, got %v", err)
	}
	// The documented repair: delete that final line.
	lines := strings.SplitAfter(string(raw), "\n")
	if err := os.WriteFile(path, []byte(lines[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := OpenFileLedger(f.dir); err != nil {
		t.Fatalf("after the repair: %v", err)
	} else {
		l.Close()
	}
}

// faultFile wraps the real file and fails chosen operations.
type faultFile struct {
	appendFile
	shortWrite, failTruncate bool
	failSync                 int // fsyncs to fail before they succeed again
}

func (f *faultFile) Write(b []byte) (int, error) {
	if f.shortWrite {
		n, _ := f.appendFile.Write(b[:len(b)/2])
		return n, errors.New("disk full")
	}
	return f.appendFile.Write(b)
}
func (f *faultFile) Sync() error {
	if f.failSync > 0 {
		f.failSync--
		return errors.New("sync failed")
	}
	return f.appendFile.Sync()
}
func (f *faultFile) Truncate(n int64) error {
	if f.failTruncate {
		return errors.New("truncate failed")
	}
	return f.appendFile.Truncate(n)
}

func faultLedger(t *testing.T, dir string, ff *faultFile) *FileLedger {
	t.Helper()
	l, err := openFileLedger(dir, func(f *os.File) appendFile { ff.appendFile = f; return ff })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func enrolledEvent(t *testing.T, id string) Event {
	t.Helper()
	req := shardsReq(id, "shard-0")
	ev := NewEvidence(true, false, []uuid.UUID{uuid.New()}, []uuid.UUID{uuid.New()}, nil)
	return Event{Type: EventEnrolled, Key: req.Key(), EventID: uuid.NewString(), Request: &req, Evidence: &ev}
}

func countEnrolled(t *testing.T, dir string) int {
	t.Helper()
	raw, _ := os.ReadFile(filepath.Join(dir, LedgerFileName))
	return strings.Count(string(raw), `"type":"enrolled"`)
}

func TestAFailedLedgerAppendLeavesNoOrphanForTheRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		ff   *faultFile
	}{
		{"a short write", &faultFile{shortWrite: true}},
		{"a failed fsync", &faultFile{failSync: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			l := faultLedger(t, dir, tc.ff)
			ev := enrolledEvent(t, uuid.NewString())
			if err := l.Append(ev); err == nil {
				t.Fatal("append should have failed")
			}
			if _, ok := l.Lookup(ev.Key); ok {
				t.Fatal("a failed append reached the in-memory index")
			}
			if fi, _ := os.Stat(filepath.Join(dir, LedgerFileName)); fi.Size() != 0 {
				t.Fatalf("the failed append left %d bytes behind", fi.Size())
			}
			// The retry: same identity, faults cleared.
			tc.ff.shortWrite = false
			if err := l.Append(ev); err != nil {
				t.Fatalf("retry: %v", err)
			}
			l2, err := OpenFileLedger(dir)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			l2.Close()
			if n := countEnrolled(t, dir); n != 1 {
				t.Fatalf("want exactly one enrolled event, got %d", n)
			}
		})
	}

	t.Run("an append whose undo also fails poisons the ledger", func(t *testing.T) {
		dir := t.TempDir()
		ff := &faultFile{shortWrite: true, failTruncate: true}
		l := faultLedger(t, dir, ff)
		ev := enrolledEvent(t, uuid.NewString())
		if err := l.Append(ev); err == nil {
			t.Fatal("append should have failed")
		}
		ff.shortWrite, ff.failTruncate = false, false
		if err := l.Append(ev); !errors.Is(err, ErrLedgerPoisoned) {
			t.Fatalf("want ErrLedgerPoisoned, got %v", err)
		}
		if _, err := OpenFileLedger(dir); err == nil {
			t.Fatal("the torn file must refuse to open")
		}
	})
}

func TestALedgerWithADuplicateEnrollmentRefusesToOpen(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenFileLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	ev := enrolledEvent(t, id)
	if err := l.Append(ev); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ev); err == nil {
		t.Fatal("the ledger itself must refuse a second enrolled event for one identity")
	}
	l.Close()
	raw, _ := os.ReadFile(filepath.Join(dir, LedgerFileName))
	dup := strings.Replace(string(raw), ev.EventID, uuid.NewString(), 1)
	if err := os.WriteFile(filepath.Join(dir, LedgerFileName), []byte(string(raw)+dup), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = OpenFileLedger(dir)
	if err == nil || !strings.Contains(err.Error(), "lines 1 and 2 both enroll") {
		t.Fatalf("want a refusal naming both lines, got %v", err)
	}
}

func TestALedgerRefusesAMarkCommittedForAnUnknownEvent(t *testing.T) {
	dir := t.TempDir()
	line := `{"type":"mark_committed","at":"x","key":"k","event_id":"` + uuid.NewString() + `","lineage":"` + uuid.NewString() + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, LedgerFileName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileLedger(dir); err == nil || !strings.Contains(err.Error(), "ledger line 1") {
		t.Fatalf("got %v", err)
	}
}

func TestALedgerRefusesAnEnrolledEventWhoseLineageIsNotAUUID(t *testing.T) {
	dir := t.TempDir()
	line := `{"type":"enrolled","at":"x","key":"k/shards","event_id":"` + uuid.NewString() +
		`","request":{"enrollment_id":"e","kind":"shards","worker_id":"","hostname":"","engine_aliases":["a"],"sharded":true},` +
		`"targets":[{"aliases":["a"],"lineage":"not-a-uuid"}],"evidence":{"is_sharded":true,"is_split":false,"affected_engine_lineage_ids":"[]","destination_ids":"[]"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, LedgerFileName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileLedger(dir); err == nil || !strings.Contains(err.Error(), "ledger line 1") || !strings.Contains(err.Error(), "UUID") {
		t.Fatalf("got %v", err)
	}
}

func TestALedgerRefusesTwoEnrolledEventsSharingAnEventIDAndData(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenFileLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if err := l.Append(enrolledEvent(t, id)); err != nil {
		t.Fatal(err)
	}
	l.Close()
	path := filepath.Join(dir, LedgerFileName)
	raw, _ := os.ReadFile(path)
	// A second line with the same event_id under a different request identity: replaying
	// it would attach later mark_committed lines to the wrong record.
	sameEvent := strings.ReplaceAll(string(raw), id, uuid.NewString())
	if err := os.WriteFile(path, []byte(string(raw)+sameEvent), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileLedger(dir); err == nil || !strings.Contains(err.Error(), "reuses the event_id") {
		t.Fatalf("want a refusal naming the reused event_id, got %v", err)
	}
	// Data after the one JSON object on a line.
	trailing := strings.TrimSuffix(string(raw), "\n") + ` {"x":1}` + "\n"
	if err := os.WriteFile(path, []byte(trailing), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileLedger(dir); err == nil || !strings.Contains(err.Error(), "data after its event") {
		t.Fatalf("want a refusal for data after the event, got %v", err)
	}
}

package schedulecoverage

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// stubWriter records each call, and fails the lineages in fail.
type stubWriter struct {
	mu      sync.Mutex
	calls   []stubCall
	fail    map[uuid.UUID]bool
	onFirst func()
	first   sync.Once
	// delay is how long each mark takes before it succeeds or fails.
	delay time.Duration
}

type stubCall struct {
	lineage, eventID uuid.UUID
	ev               Evidence
}

func (w *stubWriter) RecordMark(_ context.Context, lineage, eventID uuid.UUID, ev Evidence) error {
	if w.onFirst != nil {
		w.first.Do(w.onFirst)
	}
	time.Sleep(w.delay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls = append(w.calls, stubCall{lineage, eventID, ev})
	if w.fail[lineage] {
		return errors.New("stub failure")
	}
	return nil
}

func (w *stubWriter) count() int { w.mu.Lock(); defer w.mu.Unlock(); return len(w.calls) }

type fixture struct {
	reg      *Registry
	lineages []uuid.UUID
	dests    []uuid.UUID
	plugin   uuid.UUID
	sched    uuid.UUID
	writer   *stubWriter
	dir      string
	ledger   *FileLedger
	ctl      *Controller
}

// newFixture: two engine targets (aliases shard-0, shard-1; db-a is a second alias for
// shard-1's lineage), one plugin target.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{writer: &stubWriter{fail: map[uuid.UUID]bool{}}, dir: t.TempDir(), plugin: uuid.New(), sched: uuid.New()}
	for i := 0; i < 2; i++ {
		f.lineages = append(f.lineages, uuid.New())
		f.dests = append(f.dests, uuid.New())
	}
	reg, err := parseRegistry([]byte(`{
	  "engine_targets": [
	    {"aliases": ["shard-0"], "lineage_id": "` + f.lineages[0].String() + `", "destination_id": "` + f.dests[0].String() + `", "dialect": "postgres", "mark_writer_dsn_env": "X0"},
	    {"aliases": ["shard-1", "db-a"], "lineage_id": "` + f.lineages[1].String() + `", "destination_id": "` + f.dests[1].String() + `", "dialect": "sqlserver", "mark_writer_dsn_env": "X1"}
	  ],
	  "plugin_targets": [{"alias": "plug", "destination_id": "` + f.plugin.String() + `", "scheduler_destination_id": "` + f.sched.String() + `"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	f.reg = reg
	f.open(t)
	return f
}

func (f *fixture) open(t *testing.T) {
	t.Helper()
	l, err := OpenFileLedger(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f.ledger = l
	f.ctl = NewController(f.reg, l, map[uuid.UUID]MarkWriter{f.lineages[0]: f.writer, f.lineages[1]: f.writer})
}

func shardsReq(id string, aliases ...string) EnrollRequest {
	return EnrollRequest{EnrollmentID: id, Kind: KindShards, WorkerID: "w", Hostname: "h", EngineAliases: aliases, Sharded: true}
}

package schedulecoverage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// fakeDB is one engine database: the state table, the marks table, and the three logins
// over them. Every call honours its context, and each login's failure is injectable.
type fakeDB struct {
	mu      sync.Mutex
	permits []PermitRow
	marks   map[MarkRow]Evidence

	publishErr, withdrawErr, readErr, writeErr error
	writeDelay                                 time.Duration
	// hideMarks makes the reader report no marks: a mark the runtime login cannot see.
	hideMarks bool
}

func newFakeDB() *fakeDB { return &fakeDB{marks: map[MarkRow]Evidence{}} }

func (d *fakeDB) Publish(ctx context.Context, p Permit) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.publishErr != nil {
		return d.publishErr
	}
	for _, r := range d.permits {
		if r.Deployment == p.Deployment && r.Lineage == p.Lineage {
			return errors.New("duplicate key")
		}
	}
	d.permits = append(d.permits, p)
	return nil
}

func (d *fakeDB) Withdraw(ctx context.Context, dep, l uuid.UUID) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.withdrawErr != nil {
		return d.withdrawErr
	}
	kept := d.permits[:0:0]
	for _, r := range d.permits {
		if !(r.Deployment == dep && r.Lineage == l) {
			kept = append(kept, r)
		}
	}
	d.permits = kept
	return nil
}

func (d *fakeDB) Permits(ctx context.Context) ([]PermitRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.readErr != nil {
		return nil, d.readErr
	}
	return append([]PermitRow(nil), d.permits...), nil
}

func (d *fakeDB) Marks(ctx context.Context) ([]MarkRow, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.readErr != nil {
		return nil, d.readErr
	}
	var out []MarkRow
	if d.hideMarks {
		return out, nil
	}
	for m := range d.marks {
		out = append(out, m)
	}
	return out, nil
}

func (d *fakeDB) RecordMark(ctx context.Context, l, e uuid.UUID, ev Evidence) error {
	if d.writeDelay > 0 {
		select {
		case <-time.After(d.writeDelay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writeErr != nil {
		return d.writeErr
	}
	d.marks[MarkRow{l, e}] = ev
	return nil
}

func (d *fakeDB) has(l, e uuid.UUID) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.marks[MarkRow{l, e}]
	return ok
}

func (d *fakeDB) rows() []PermitRow {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]PermitRow(nil), d.permits...)
}

type dbSnapshot struct {
	permits []PermitRow
	marks   map[MarkRow]Evidence
}

func (d *fakeDB) snapshot() dbSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := dbSnapshot{permits: append([]PermitRow(nil), d.permits...), marks: map[MarkRow]Evidence{}}
	for k, v := range d.marks {
		s.marks[k] = v
	}
	return s
}

func (d *fakeDB) restore(s dbSnapshot) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.permits = append([]PermitRow(nil), s.permits...)
	d.marks = map[MarkRow]Evidence{}
	for k, v := range s.marks {
		d.marks[k] = v
	}
}

// fakeFencer records every call in order and can fail or block.
type fakeFencer struct {
	mu    sync.Mutex
	calls []fenceCall
	err   error
	// block, when non-nil, holds each call until it is closed or the context ends.
	block chan struct{}
}

type fenceCall struct {
	b    Binding
	kind string
}

func (f *fakeFencer) Fence(ctx context.Context, b Binding, kind string) error {
	f.mu.Lock()
	f.calls = append(f.calls, fenceCall{b, kind})
	err, block := f.err, f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeFencer) setErr(err error) { f.mu.Lock(); f.err = err; f.mu.Unlock() }

func (f *fakeFencer) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func (f *fakeFencer) named(inc uuid.UUID) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.b.Incarnation == inc {
			n++
		}
	}
	return n
}

// lcFixture is three engine lineages: A, B, and C, a clone of A (ancestors [A]).
type lcFixture struct {
	t          *testing.T
	reg        *Registry
	deployment uuid.UUID
	A, B, C    uuid.UUID
	db         map[uuid.UUID]*fakeDB
	fencer     *fakeFencer
	dir        string
	ledger     *FileLedger
	ctl        *Controller
	observed   chan int
	wrap       func(Journal) Journal
}

func newLC(t *testing.T) *lcFixture {
	t.Helper()
	return newLCIDs(t, uuid.New(), uuid.New(), uuid.New(), uuid.New())
}

// newLCIDs builds a fixture over fixed ids, so a second one can stand in for the first
// after a crash: the same lineages and deployment, a fresh ledger directory.
func newLCIDs(t *testing.T, deployment, a, b, c uuid.UUID) *lcFixture {
	t.Helper()
	f := &lcFixture{t: t, deployment: deployment, A: a, B: b, C: c,
		db: map[uuid.UUID]*fakeDB{}, fencer: &fakeFencer{}, dir: t.TempDir(), observed: make(chan int, 8)}
	reg, err := parseRegistry([]byte(`{
	  "deployment_id": "` + f.deployment.String() + `",
	  "engine_targets": [
	    {"aliases": ["a"], "lineage_id": "` + f.A.String() + `", "destination_id": "` + uuid.NewString() + `", "dialect": "postgres", "mark_writer_dsn_env": "X"},
	    {"aliases": ["b"], "lineage_id": "` + f.B.String() + `", "destination_id": "` + uuid.NewString() + `", "dialect": "postgres", "mark_writer_dsn_env": "X"},
	    {"aliases": ["c"], "lineage_id": "` + f.C.String() + `", "destination_id": "` + uuid.NewString() + `", "dialect": "postgres", "mark_writer_dsn_env": "X",
	     "ancestor_lineage_ids": ["` + f.A.String() + `"]}
	  ],
	  "plugin_targets": [{"alias": "plug", "destination_id": "` + uuid.NewString() + `", "scheduler_destination_id": "` + uuid.NewString() + `"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	f.reg = reg
	for _, l := range []uuid.UUID{f.A, f.B, f.C} {
		f.db[l] = newFakeDB()
	}
	f.open()
	return f
}

// open (re)opens the ledger directory and builds a fresh controller over the same databases:
// a restart, which looks to the controller exactly like a rollback.
func (f *lcFixture) open() {
	f.t.Helper()
	if f.ledger != nil {
		f.ledger.Close()
	}
	l, err := OpenFileLedger(f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { l.Close() })
	f.ledger = l
	f.build(l)
}

func (f *lcFixture) build(l Ledger) {
	f.t.Helper()
	writers := map[uuid.UUID]MarkWriter{}
	pubs := map[uuid.UUID]PermitPublisher{}
	rds := map[uuid.UUID]EvidenceReader{}
	for id, d := range f.db {
		writers[id], pubs[id], rds[id] = d, d, d
	}
	f.ctl = NewController(f.reg, l, writers)
	f.ctl.MarkTimeout = 2 * time.Second
	if err := f.ctl.EnableLifecycle(LifecycleConfig{Deployment: f.deployment, Publishers: pubs, Readers: rds, Fencer: f.fencer,
		DrainObserver: func(_ uuid.UUID, n int) { f.observed <- n }}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lcFixture) ctx() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	f.t.Cleanup(cancel)
	return c
}

// recoverController reconciles a lineage after a start.
func (f *lcFixture) recoverController(l uuid.UUID) {
	f.t.Helper()
	if err := f.ctl.Recover(f.ctx(), l, RecoveryController); err != nil {
		f.t.Fatalf("Recover(controller): %v", err)
	}
}

func (f *lcFixture) activate(l uuid.UUID) Permit {
	f.t.Helper()
	p, err := f.ctl.Activate(f.ctx(), l)
	if err != nil {
		f.t.Fatalf("Activate: %v", err)
	}
	return p
}

func (f *lcFixture) state(l uuid.UUID) string {
	f.t.Helper()
	s, err := f.ctl.Status(l)
	if err != nil {
		f.t.Fatal(err)
	}
	return s.State
}

func (f *lcFixture) enrollShards(aliases ...string) EnrollResponse {
	f.t.Helper()
	resp, err := f.ctl.Enroll(f.ctx(), shardsReq(uuid.NewString(), aliases...))
	if err != nil {
		f.t.Fatalf("Enroll: %v", err)
	}
	return resp
}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func journalLines(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, LedgerFileName))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

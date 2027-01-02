package main

// cleat#3760: the preflight's decisions, with fakes for the runners and the
// registry. Nothing here opens a database; the per-dialect binary test is
// a_stop_first_migration_is_refused_while_workers_are_live_test.go.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/migration"
)

type fakeVerifier struct {
	st  migration.SchemaState
	err error
}

func (f fakeVerifier) Verify(context.Context) (migration.SchemaState, error) { return f.st, f.err }

type fakeLister struct {
	live  []engine.WorkerRegistration
	err   error
	calls int
	age   time.Duration
}

func (f *fakeLister) ListLive(_ context.Context, maxAge time.Duration) ([]engine.WorkerRegistration, error) {
	f.calls++
	f.age = maxAge
	return f.live, f.err
}

func applied() migration.SchemaState { return migration.SchemaState{Shipped: 3, LatestApplied: 3} }

func marked(names ...string) migration.SchemaState {
	st := migration.SchemaState{Shipped: 5, LatestApplied: 3}
	for _, n := range names {
		st.Pending = append(st.Pending, n)
		st.PendingStopFirst = append(st.PendingStopFirst, migration.StopFirstMigration{Name: n, Reason: "reason of " + n})
	}
	return st
}

func worker(id string) engine.WorkerRegistration {
	return engine.WorkerRegistration{WorkerID: id, Hostname: "host-" + id, PID: 42,
		LastHeartbeatAt: time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)}
}

type logs struct{ info, warn []string }

func (l *logs) Info(msg string, _ ...any) { l.info = append(l.info, msg) }
func (l *logs) Warn(msg string, _ ...any) { l.warn = append(l.warn, msg) }

func runPreflight(rs []namedVerifier, reg *fakeLister, window time.Duration, allow bool) (*logs, error) {
	l := &logs{}
	return l, stopFirstPreflight(context.Background(), rs, reg, window, allow, l.Info, l.Warn)
}

func TestPreflightReadsNoRegistryWithoutAPendingMarker(t *testing.T) {
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
	for name, st := range map[string]migration.SchemaState{
		"everything applied": applied(),
		"additive pending":   {Shipped: 5, LatestApplied: 3, Pending: []string{"004_a.sql", "005_b.sql"}},
	} {
		if _, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: st}}}, reg, time.Minute, false); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if reg.calls != 0 {
		t.Fatalf("the registry was read %d time(s) with no stop-first migration pending", reg.calls)
	}
}

func TestPreflightRefusesWhileAWorkerIsLive(t *testing.T) {
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w-live-1")}}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: marked("037_drop.sql")}}}, reg, 5*time.Minute, false)
	if err == nil {
		t.Fatal("a live worker and a pending stop-first migration must refuse")
	}
	for _, want := range []string{"w-live-1", "host-w-live-1", "037_drop.sql", "reason of 037_drop.sql",
		"--allow-live-workers", "--live-worker-window=5m0s", "Nothing was changed", stopFirstDocsAnchor} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q:\n%s", want, err)
		}
	}
	if reg.age != 5*time.Minute {
		t.Errorf("the registry was asked about %s, want the window 5m", reg.age)
	}
}

func TestPreflightAllowsWithTheOverride(t *testing.T) {
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
	l, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: marked("037_drop.sql")}}}, reg, time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	if reg.calls != 0 {
		t.Errorf("the override must not read the registry (%d calls)", reg.calls)
	}
	if len(l.warn) != 1 || !strings.Contains(l.warn[0], "--allow-live-workers") {
		t.Errorf("want one warning naming the override, got %q", l.warn)
	}
}

func TestPreflightSkipsANeverMigratedDatabase(t *testing.T) {
	for name, st := range map[string]migration.SchemaState{
		"tracking table missing": func() migration.SchemaState {
			s := marked("001_a.sql")
			s.TrackingTableMissing = true
			s.LatestApplied = 0
			return s
		}(),
		"nothing applied": func() migration.SchemaState { s := marked("001_a.sql"); s.LatestApplied = 0; return s }(),
	} {
		reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
		l, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: st}}}, reg, time.Minute, false)
		if err != nil || reg.calls != 0 {
			t.Errorf("%s: err=%v registry calls=%d", name, err, reg.calls)
		}
		if len(l.info) != 1 || !strings.Contains(l.info[0], "never been migrated") {
			t.Errorf("%s: want the never-migrated line, got %q", name, l.info)
		}
	}
}

func TestPreflightFailsClosedOnARegistryError(t *testing.T) {
	reg := &fakeLister{err: errors.New("relation admin.workers does not exist")}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: marked("037_drop.sql")}}}, reg, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), "--allow-live-workers") {
		t.Fatalf("want a refusal carrying the error and the override, got %v", err)
	}
}

func TestPreflightFailsClosedOnAVerifyError(t *testing.T) {
	reg := &fakeLister{}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: applied()}}, {name: "shard s2", v: fakeVerifier{err: errors.New("boom")}}},
		reg, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "shard s2") {
		t.Fatalf("a runner that cannot be read must refuse, naming it: %v", err)
	}
}

func TestPreflightProceedsWhenNoWorkerIsLive(t *testing.T) {
	reg := &fakeLister{}
	l, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: marked("037_drop.sql")}}}, reg, time.Hour, false)
	if err != nil || reg.calls != 1 {
		t.Fatalf("err=%v calls=%d", err, reg.calls)
	}
	if len(l.info) != 1 || !strings.Contains(l.info[0], "no worker has heartbeated within --live-worker-window=1h0m0s") {
		t.Fatalf("want the preflight's own line, got %q", l.info)
	}
}

func TestPreflightCountsAShardsPendingMarker(t *testing.T) {
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: applied()}}, {name: "shard s2", v: fakeVerifier{st: marked("037_drop.sql")}}},
		reg, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "shard s2") {
		t.Fatalf("want a refusal naming shard s2, got %v", err)
	}
}

func TestPreflightCountsTheTenantDatabasesPendingMarker(t *testing.T) {
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: applied()}}, {name: "tenant database", v: fakeVerifier{st: marked("037_drop.sql")}}},
		reg, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "tenant database") {
		t.Fatalf("want a refusal naming the tenant database, got %v", err)
	}
}

func TestPreflightRefusesAnOutOfRangeWindow(t *testing.T) {
	reg := &fakeLister{}
	ok := []namedVerifier{{v: fakeVerifier{st: applied()}}}
	for _, w := range []time.Duration{0, -time.Second, 25 * time.Hour} {
		if _, err := runPreflight(ok, reg, w, false); err == nil || !strings.Contains(err.Error(), "--live-worker-window") {
			t.Errorf("window %s: want an error naming the flag, got %v", w, err)
		}
	}
	if _, err := runPreflight(ok, reg, 24*time.Hour, false); err != nil {
		t.Errorf("24h must be accepted: %v", err)
	}
}

func TestPreflightCapsTheListedWorkers(t *testing.T) {
	var live []engine.WorkerRegistration
	for i := 0; i < 12; i++ {
		live = append(live, worker(fmt.Sprintf("w%02d", i)))
	}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: marked("037_drop.sql")}}}, &fakeLister{live: live}, time.Minute, false)
	if err == nil {
		t.Fatal("want a refusal")
	}
	msg := err.Error()
	if !strings.Contains(msg, "w09") || strings.Contains(msg, "w10 ") || !strings.Contains(msg, "and 2 more") {
		t.Errorf("want 10 listed and \"and 2 more\":\n%s", msg)
	}
}

// cleat#3760: a shard or tenant database that has never been migrated holds nothing a
// previous release's worker could read, so the marked files in its whole history are not
// counted -- only the admin database's "never migrated" short-circuits the run, and a
// later database's only drops its own contribution.
func TestPreflightDoesNotCountANeverMigratedNonAdminDatabase(t *testing.T) {
	never := func(trackingMissing bool) migration.SchemaState {
		s := marked("001_a.sql", "037_drop.sql")
		s.LatestApplied = 0
		s.TrackingTableMissing = trackingMissing
		return s
	}
	for _, name := range []string{"shard s2", "tenant database"} {
		for _, missing := range []bool{true, false} {
			reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
			l, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: applied()}}, {name: name, v: fakeVerifier{st: never(missing)}}},
				reg, time.Minute, false)
			if err != nil || reg.calls != 0 {
				t.Errorf("%s (tracking missing=%v): err=%v registry calls=%d, want a run that neither refuses nor reads the registry", name, missing, err, reg.calls)
			}
			if len(l.info) != 1 || !strings.Contains(l.info[0], "never been migrated") || !strings.Contains(l.info[0], name) {
				t.Errorf("%s: want one never-migrated line naming it, got %q", name, l.info)
			}
		}
	}
}

// The control for the test above, and the case it must not swallow: a never-migrated shard
// beside a migrated shard whose marker IS pending still refuses, and only the migrated
// one is named.
func TestPreflightStillCountsAMigratedShardBesideANeverMigratedOne(t *testing.T) {
	newShard := marked("037_drop.sql")
	newShard.LatestApplied = 0
	newShard.TrackingTableMissing = true
	reg := &fakeLister{live: []engine.WorkerRegistration{worker("w1")}}
	_, err := runPreflight([]namedVerifier{{v: fakeVerifier{st: applied()}},
		{name: "shard new", v: fakeVerifier{st: newShard}},
		{name: "shard old", v: fakeVerifier{st: marked("037_drop.sql")}}}, reg, time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "shard old") || strings.Contains(err.Error(), "shard new") {
		t.Fatalf("want a refusal naming shard old only, got %v", err)
	}
}

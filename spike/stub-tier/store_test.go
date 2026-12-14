//go:build cgo && stubtier

package main

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testStore(t *testing.T, dir string) *store {
	t.Helper()
	s, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.seedDefaultTenant(); err != nil {
		t.Fatal(err)
	}
	return s
}

func deployFake(t *testing.T, s *store, name string) {
	t.Helper()
	if _, err := s.deploy(defaultTenantID, name, 0, "nosuchblob", []string{"entry"}); err != nil {
		t.Fatal(err)
	}
}

// T1: concurrent same-key starts create exactly one run.
func TestConcurrentSameKeyStartsCreateOneRun(t *testing.T) {
	dir := t.TempDir()
	a, b := testStore(t, dir), mustOpen(t, dir)
	deployFake(t, a, "d")
	var fresh, replays atomic.Int32
	ids := sync.Map{}
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := a
			if i%2 == 1 {
				s = b // a second store on one file: a second process
			}
			res, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"v":1}`), "k")
			if err != nil {
				t.Error(err)
				return
			}
			ids.Store(res.ID, true)
			if res.Replay {
				replays.Add(1)
			} else {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	n := 0
	ids.Range(func(_, _ any) bool { n++; return true })
	if fresh.Load() != 1 || replays.Load() != 63 || n != 1 {
		t.Fatalf("fresh=%d replays=%d distinct ids=%d, want 1/63/1", fresh.Load(), replays.Load(), n)
	}
}

func mustOpen(t *testing.T, dir string) *store {
	t.Helper()
	s, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// T2: the key is scoped (tenant, key) and the definition is compared.
func TestKeyReusedForAnotherDefinitionIsRefused(t *testing.T) {
	s := testStore(t, t.TempDir())
	deployFake(t, s, "d1")
	deployFake(t, s, "d2")
	if _, err := s.startRun(defaultTenantID, "d1", "", json.RawMessage(`{"v":1}`), "k"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startRun(defaultTenantID, "d2", "", json.RawMessage(`{"v":1}`), "k"); !errors.Is(err, errIdemDef) {
		t.Fatalf("other definition: err=%v, want %v", err, errIdemDef)
	}
	if _, err := s.startRun(defaultTenantID, "d1", "", json.RawMessage(`{"v":2}`), "k"); !errors.Is(err, errIdemInput) {
		t.Fatalf("changed input: err=%v, want %v", err, errIdemInput)
	}
	// Key order and whitespace do not count as a change.
	res, err := s.startRun(defaultTenantID, "d1", "", json.RawMessage(` { "v" : 1 } `), "k")
	if err != nil || !res.Replay {
		t.Fatalf("reformatted input: %+v %v, want a replay", res, err)
	}
}

func suspendedOnSignal(t *testing.T) (*store, *loop, string) {
	t.Helper()
	s := testStore(t, t.TempDir())
	deployFake(t, s, "d")
	res, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{}`), "")
	if err != nil {
		t.Fatal(err)
	}
	return s, &loop{s: s}, res.ID
}

func waitOn(names ...string) attemptOutcome {
	return attemptOutcome{kind: outSuspended, waiting: &waitState{Names: names, DeadlineMs: time.Now().Add(time.Hour).UnixMilli()},
		newEvents: []event{{Type: "await", Names: names}}}
}

func drain(s *store) []string {
	var out []string
	for id, ok := s.pop(); ok; id, ok = s.pop() {
		out = append(out, id)
	}
	return out
}

// T3: a signal that arrives during an attempt is not lost when the attempt commits a wait.
func TestSignalAppendedDuringAttemptIsDeliveredAfterCommit(t *testing.T) {
	s, l, id := suspendedOnSignal(t)
	drain(s)
	if _, _, ok := l.claim(id); !ok {
		t.Fatal("claim failed")
	}
	if _, err := s.signal(defaultTenantID, id, "go", "p", ""); err != nil { // after the inbox snapshot
		t.Fatal(err)
	}
	if got := drain(s); len(got) != 0 {
		t.Fatalf("a running run was enqueued by a signal: %v", got)
	}
	l.commit(id, waitOn("go"))
	if got := drain(s); len(got) != 1 || got[0] != id {
		t.Fatalf("queue after commit = %v, want [%s]: the signal was lost", got, id)
	}
}

// T4: the other ordering: commit first, then the signal.
func TestSignalAfterCommitEnqueues(t *testing.T) {
	s, l, id := suspendedOnSignal(t)
	drain(s)
	l.claim(id)
	l.commit(id, waitOn("go"))
	if got := drain(s); len(got) != 0 {
		t.Fatalf("enqueued with no signal: %v", got)
	}
	if _, err := s.signal(defaultTenantID, id, "go", "p", ""); err != nil {
		t.Fatal(err)
	}
	if got := drain(s); len(got) != 1 {
		t.Fatalf("queue after signal = %v, want one entry", got)
	}
}

// T5: a due timer fires once.
func TestTimerScanFiresOnce(t *testing.T) {
	s, l, id := suspendedOnSignal(t)
	drain(s)
	l.claim(id)
	l.commit(id, attemptOutcome{kind: outSuspended, waiting: &waitState{TimerAtMs: time.Now().Add(-time.Second).UnixMilli()},
		newEvents: []event{{Type: "sleep", DurationMs: 1}}})
	l.scanTimers()
	l.scanTimers()
	fired := 0
	for _, e := range s.runs[id].Events {
		if e.Type == "timer_fired" {
			fired++
		}
	}
	if got := drain(s); fired != 1 || len(got) != 1 {
		t.Fatalf("timer_fired events=%d, enqueued=%d, want 1 and 1", fired, len(got))
	}
}

// T7: a signal retried under one key is delivered once.
func TestSignalRetryUnderKeyIsDeliveredOnce(t *testing.T) {
	s, _, id := suspendedOnSignal(t)
	r1, err1 := s.signal(defaultTenantID, id, "go", "p", "K")
	r2, err2 := s.signal(defaultTenantID, id, "go", "p", "K")
	if err1 != nil || err2 != nil || r1 || !r2 {
		t.Fatalf("replay flags %v %v, errors %v %v, want false then true", r1, r2, err1, err2)
	}
	if n := len(s.runs[id].Inbox); n != 1 {
		t.Fatalf("inbox has %d entries, want one", n)
	}
	if _, err := s.signal(defaultTenantID, id, "go", "changed", "K"); !errors.Is(err, errIdemInput) {
		t.Fatalf("changed payload: %v, want %v", err, errIdemInput)
	}
	// No key means no token: two sends deliver twice.
	s.signal(defaultTenantID, id, "go", "p", "")
	s.signal(defaultTenantID, id, "go", "p", "")
	if n := len(s.runs[id].Inbox); n != 3 {
		t.Fatalf("inbox has %d entries after two keyless sends, want 3", n)
	}
}

// T11: every status the store produces is one of the documented eight.
func TestEveryStatusIsDocumented(t *testing.T) {
	// docs/reference/workflow-lifecycle.md "The statuses"; no `pending`.
	documented := map[string]bool{"ready": true, "running": true, "done": true, "failed": true,
		"dead_lettered": true, "terminated": true, "cancelled": true, "paused": true}
	s, l, id := suspendedOnSignal(t)
	check := func(step string) {
		if st := s.runs[id].Status; !documented[st] {
			t.Fatalf("after %s the status is %q, not documented", step, st)
		}
	}
	check("start")
	l.claim(id)
	check("claim")
	l.commit(id, waitOn("go"))
	check("suspend")
	l.claim(id)
	l.commit(id, attemptOutcome{kind: outDone, result: `"x"`})
	check("done")
	if s.runs[id].Status != "done" {
		t.Fatal("not done")
	}
}

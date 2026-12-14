//go:build cgo && stubtier

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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
	if _, _, ok, _ := l.claim(id); !ok {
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
	// docs/reference/workflow-lifecycle.md "The statuses": the table's eight rows
	// (re-derive: awk -F'|' '/^\| `/{print $2}' over that section); no `pending`.
	documented := map[string]bool{"ready": true, "running": true, "done": true, "failed": true,
		"terminated": true, "cancelled": true, "dead_lettered": true, "terminating": true}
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

// T12: JSON integers beyond 2^53 are distinct inputs, not one rounded float.
func TestLargeIntegerInputsAreDistinct(t *testing.T) {
	s := testStore(t, t.TempDir())
	deployFake(t, s, "d")
	a := json.RawMessage(`{"n":9007199254740992}`)
	b := json.RawMessage(`{"n":9007199254740993}`)
	if _, err := s.startRun(defaultTenantID, "d", "", a, "K"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startRun(defaultTenantID, "d", "", b, "K"); !errors.Is(err, errIdemInput) {
		t.Fatalf("start with a changed large integer: %v, want %v", err, errIdemInput)
	}
	if res, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{ "n" : 9007199254740992 }`), "K"); err != nil || !res.Replay {
		t.Fatalf("reformatted identical input: %+v %v, want a replay", res, err)
	}
	// The documented start comparison: 1 and 1.0 are one input.
	if _, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"n":1}`), "K2"); err != nil {
		t.Fatal(err)
	}
	if res, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"n":1.0}`), "K2"); err != nil || !res.Replay {
		t.Fatalf("1 then 1.0: %+v %v, want a replay", res, err)
	}
	// A stray closing bracket is not one JSON value, so it is not the same input.
	if _, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"n":1}}`), "K2"); !errors.Is(err, errIdemInput) {
		t.Fatalf("trailing bracket: %v, want %v", err, errIdemInput)
	}
	// Fractions: 0.5 and 0.25 are different inputs; 0.5 and 5e-1 are one.
	if _, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"price":0.5,"order":"A"}`), "F"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"price":0.25,"order":"B"}`), "F"); !errors.Is(err, errIdemInput) {
		t.Fatalf("0.5 then 0.25: %v, want %v", err, errIdemInput)
	}
	if res, err := s.startRun(defaultTenantID, "d", "", json.RawMessage(`{"price":5e-1,"order":"A"}`), "F"); err != nil || !res.Replay {
		t.Fatalf("0.5 then 5e-1: %+v %v, want a replay", res, err)
	}
	s2, _, id := suspendedOnSignal(t)
	if _, err := s2.signal(defaultTenantID, id, "go", `{"n":0.5}`, "FS"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `{"n":0.25}`, "FS"); !errors.Is(err, errIdemInput) {
		t.Fatalf("signal 0.5 then 0.25: %v, want %v", err, errIdemInput)
	}
	if rep, err := s2.signal(defaultTenantID, id, "go", `{"n":5e-1}`, "FS"); err != nil || !rep {
		t.Fatalf("signal 0.5 then 5e-1: %v %v, want a replay", rep, err)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `p`, "RJ"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `{"Raw":"p"}`, "RJ"); !errors.Is(err, errIdemInput) {
		t.Fatalf("raw p then {\"Raw\":\"p\"}: %v, want %v", err, errIdemInput)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `p`, "R"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `"p"`, "R"); !errors.Is(err, errIdemInput) {
		t.Fatalf("raw p then JSON \"p\": %v, want %v", err, errIdemInput)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `{"n":9007199254740992}`, "S"); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.signal(defaultTenantID, id, "go", `{"n":9007199254740993}`, "S"); !errors.Is(err, errIdemInput) {
		t.Fatalf("signal with a changed large integer: %v, want %v", err, errIdemInput)
	}
}

// T13: a recoverable journal failure in claim or commit keeps the run owed an
// attempt, so the next tick runs it; it is not dropped until a restart.
func TestRecoverableJournalFailureKeepsTheRunQueued(t *testing.T) {
	s, l, id := suspendedOnSignal(t)
	ff := &faultFile{journalFile: s.j.f}
	s.j.f = ff
	drain(s)

	ff.shortWrite = true // the claim cannot be journaled
	l.execute(id)
	ff.shortWrite = false
	if len(l.retry) != 1 || s.runs[id].Status != stReady {
		t.Fatalf("after a failed claim: retry=%v status=%q, want one retry and ready", l.retry, s.runs[id].Status)
	}
	l.requeueRetries()
	if got := drain(s); len(got) != 1 || got[0] != id || len(l.retry) != 0 {
		t.Fatalf("after requeue: queue=%v retry=%v, want just the run", got, l.retry)
	}

	ff.failFrom = ff.writes + 2 // the claim lands; the commit does not
	l.execute(id)
	if len(l.retry) != 1 || s.runs[id].Status != stRun {
		t.Fatalf("after a failed commit: retry=%v status=%q, want one retry and running", l.retry, s.runs[id].Status)
	}
	ff.failFrom = 0
	l.requeueRetries()
	l.execute(drain(s)[0])
	if st := s.runs[id].Status; st != stFailed { // no wasm blob in this fixture: the retried attempt ends failed
		t.Fatalf("after the retry the status is %q, want the attempt to have run to its end (failed)", st)
	}
}

// T14: the signal route passes Idempotency-Key on to the store, so a retried
// request is a replay (the store-level test cannot see a handler that drops it).
func TestSignalRouteHonoursIdempotencyKey(t *testing.T) {
	s, _, id := suspendedOnSignal(t)
	key, err := s.mintKey(defaultTenantID)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&api{s: s}).handler())
	defer srv.Close()
	send := func() string {
		req, _ := http.NewRequest("POST", srv.URL+"/api/workflows/"+id+"/signal", strings.NewReader(`{"signal_name":"go","payload":"p"}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Idempotency-Key", "K")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b strings.Builder
		_, _ = io.Copy(&b, resp.Body)
		return b.String()
	}
	first, second := send(), send()
	if !strings.Contains(first, `"idempotent_replay":false`) || !strings.Contains(second, `"idempotent_replay":true`) || len(s.runs[id].Inbox) != 1 {
		t.Fatalf("first=%s second=%s inbox=%d, want false, true, 1", first, second, len(s.runs[id].Inbox))
	}
}

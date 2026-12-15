package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cleat#5050. A WaitForEvent whose timeout spans an event-cap continue-as-new keeps its ORIGINAL deadline: the predecessor owes it on its
// continue_as_new record, the store writes it as the successor's seed row, and the wait reached along the same recorded path takes it.

const waitTestSignals = `["__evt:payment"]`

func waitTestEntry(deadline int64) carriedWait {
	return carriedWait{
		Plugin: "webhook-ingest", Function: "await_webhook", Signals: waitTestSignals,
		InputSHA256: inputDigest("{}"), PathSHA256: waitPathDigest(nil), PathLen: 0, DeadlineMs: deadline,
	}
}

func waitTestSeed(t *testing.T, entries ...carriedWait) EventRecord {
	t.Helper()
	b, err := json.Marshal(waitDeadlineCarry{V: 1, Waits: entries})
	if err != nil {
		t.Fatal(err)
	}
	seed := continueAsNewSeed(context.Background(), nil, "P", []EventRecord{{EventType: EventTypeContinueAsNew, WaitDeadlinesOwed: string(b)}})
	if len(seed) != 1 {
		t.Fatalf("continueAsNewSeed returned %d rows for a valid carry, want 1", len(seed))
	}
	return seed[0]
}

// seededWaitSession is a successor's session at its frontier: its own history is the seed and nothing else, as both executors leave it after
// they consume the seed. clock is the real clock the engine reads.
func seededWaitSession(t *testing.T, counter *eventClaimCounter, clock *atomic.Int64, hist []EventRecord) *execSession {
	t.Helper()
	s := waitForEventSession(t, counter, hist, len(hist) > 0)
	s.engine.nowFn = clock.Load
	s.nowMs = clock.Load()
	s.bindCarriedWaits(hist)
	if !s.skipOperatorAuditRows(context.Background()) {
		t.Fatal("the seed row was not consumed")
	}
	return s
}

func waitOnce(s *execSession, timeoutMs int64) (msg string, failed bool) {
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	packed := s.WaitForEvent(ctx, nil, "webhook-ingest", "await_webhook", "{}", waitTestSignals, timeoutMs, 0, 400)
	if byte(packed) != 0 || byte(packed>>8) != 0 {
		return string(buf[:uint32(uint64(packed)>>40)]), true
	}
	return "", false
}

// T2: the successor times out at D, not at its own fresh window.
func TestACarriedDeadlineEndsTheWaitAtTheOriginalDeadline(t *testing.T) {
	const D = int64(1_900_000_000_000)
	for _, tc := range []struct {
		name      string
		claimAt   int64
		wantTimed bool
	}{
		{"one ms before D: still waiting", D - 1, false},
		{"exactly D: times out", D, true},
		{"past D: times out", D + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var clock atomic.Int64
			clock.Store(tc.claimAt)
			counter := &eventClaimCounter{}
			s := seededWaitSession(t, counter, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
			msg, failed := waitOnce(s, 900_000)
			if counter.calls != 1 {
				t.Fatalf("the claim ran %d times, want 1 (a fresh claim)", counter.calls)
			}
			if failed != tc.wantTimed {
				t.Fatalf("timed out = %v (%q), want %v; suspendErr=%v", failed, msg, tc.wantTimed, s.suspendErr)
			}
			if tc.wantTimed {
				if !strings.Contains(msg, "no event for") || !strings.Contains(msg, "deadline carried") {
					t.Fatalf("timeout message %q does not say the deadline was carried", msg)
				}
			} else if s.suspendErr == nil {
				t.Fatalf("the wait neither timed out nor suspended")
			}
			// The claim records the decision: the carried deadline.
			var claim *EventRecord
			for i := range s.history {
				if s.history[i].EventType == EventTypePluginCall {
					claim = &s.history[i]
					break
				}
			}
			if claim == nil || claim.WaitDeadlineMs != D {
				t.Fatalf("the recorded claim = %+v, want WaitDeadlineMs %d", claim, D)
			}
		})
	}
}

// T2 controls: no carry behaves as today, and a carried deadline never EXTENDS a wait that is shorter.
func TestAWaitWithNoCarriedDeadlineKeepsItsOwnWindow(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D + 1)
	counter := &eventClaimCounter{}
	s := seededWaitSession(t, counter, &clock, nil) // no seed at all
	if _, failed := waitOnce(s, 900_000); failed {
		t.Fatal("a wait with no carried deadline timed out at its first claim")
	}
	if s.suspendErr == nil {
		t.Fatal("a wait with no carried deadline did not suspend on its own window")
	}
	for _, r := range s.history {
		if r.EventType == EventTypePluginCall && r.WaitDeadlineMs != 0 {
			t.Fatalf("an uncarried claim recorded WaitDeadlineMs %d", r.WaitDeadlineMs)
		}
	}
}

func TestACarriedDeadlineNeverExtendsAShorterWait(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 100_000)
	counter := &eventClaimCounter{}
	s := seededWaitSession(t, counter, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
	// The wait's own window is 50 ms and ends well before D: it takes the entry but keeps the earlier deadline.
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 50, 0)
	if w.DeadlineMs != clock.Load()+50 || !w.bounded || w.stampMs != D {
		t.Fatalf("deadline=%d bounded=%v stamp=%d, want own %d, bounded, stamp %d", w.DeadlineMs, w.bounded, w.stampMs, clock.Load()+50, D)
	}
}

// Identity: a different input, or a different path, takes nothing.
func TestACarriedDeadlineGoesOnlyToTheWaitReachedByTheSamePath(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D + 1)

	t.Run("a different claim input takes nothing", func(t *testing.T) {
		e := waitTestEntry(D)
		e.InputSHA256 = inputDigest(`{"other":1}`)
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, e)})
		if _, failed := waitOnce(s, 900_000); failed {
			t.Fatal("a wait with a different input took the carried deadline")
		}
	})
	t.Run("a different recorded path takes nothing", func(t *testing.T) {
		e := waitTestEntry(D)
		e.PathSHA256 = waitPathDigest([]EventRecord{{EventType: EventTypeCall, Service: "svc", Op: "op"}})
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, e)})
		if _, failed := waitOnce(s, 900_000); failed {
			t.Fatal("a wait reached along a different path took the carried deadline")
		}
		if len(s.rolloverWaits) != 1 {
			t.Fatalf("the untaken entry was dropped: %d left", len(s.rolloverWaits))
		}
	})
	t.Run("a different path length takes nothing", func(t *testing.T) {
		e := waitTestEntry(D)
		e.PathLen = 3
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, e)})
		if _, failed := waitOnce(s, 900_000); failed {
			t.Fatal("a wait reached after a different number of records took the carried deadline")
		}
	})
	t.Run("take once", func(t *testing.T) {
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
		s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
		if len(s.rolloverWaits) != 0 {
			t.Fatalf("the entry survived its take: %d left", len(s.rolloverWaits))
		}
	})
}

// A replayed claim's recorded stamp decides, and only it: 0 means the wait took nothing, whatever build wrote it (an old build ignored the seed).
func TestARecordedClaimStampDecidesTheTakeOnReplay(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D + 5)
	seed := waitTestSeed(t, waitTestEntry(D))

	stamped := pluginClaimRecord(1, `{"found":false}`)
	stamped.WaitDeadlineMs = D
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{seed, stamped})
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	if !w.bounded || w.stampMs != D {
		t.Fatalf("a recorded stamp of %d did not bind (bounded=%v stamp=%d)", D, w.bounded, w.stampMs)
	}

	unstamped := pluginClaimRecord(1, `{"found":false}`)
	s = seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{seed, unstamped})
	w = s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	if w.bounded || w.stampMs != 0 {
		t.Fatalf("a recorded claim with no stamp took the seed's deadline (bounded=%v stamp=%d)", w.bounded, w.stampMs)
	}
	if len(s.rolloverWaits) != 1 {
		t.Fatalf("an unstamped recorded claim consumed the entry")
	}
}

// T1: the event cap owes the in-flight wait's deadline, leaves the input alone, and a wait that timed out before the cap owes nothing.
func TestTheEventCapOwesTheInFlightWaitsDeadlineAndLeavesTheInputAlone(t *testing.T) {
	var attempts atomic.Int64
	db := newMockDBForPostgres(t, []mockRowsResult{{match: "event_count", data: [][]driverValue{{int64(100)}}}},
		[]mockExecResult{{match: "INSERT INTO event_history", affected: 1, sideEffect: func(_ *[]mockRowsResult, _ *[]mockExecResult) { attempts.Add(1) }}})
	defer db.Close()
	counter := &eventClaimCounter{}
	pr := NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		t.Fatal(err)
	}
	n0 := time.Now().UnixMilli()
	s := &execSession{
		engine: NewEngine(nil, &mockCaller{}, WithDB(db), WithWorkflowID("wf-5050"), WithMaxQuotaEvents(50), WithWorkflowStore(&stubWorkflowStore{}),
			WithFlushRetryWindow(time.Second), WithPluginRegistry(pr)),
		workflowID: "wf-5050", nowMs: n0, originalInput: `{"order":"o-1"}`,
		deferrals: map[string]string{}, queryState: map[string]string{},
	}
	waitOnce(s, 900_000)
	if !s.autoContinueAsNewTriggered || s.suspendErr == nil {
		t.Fatalf("triggered=%v suspendErr=%v: the quota refusal did not continue the run as new", s.autoContinueAsNewTriggered, s.suspendErr)
	}
	var cont *EventRecord
	for i := range s.history {
		if s.history[i].EventType == EventTypeContinueAsNew {
			cont = &s.history[i]
		}
	}
	if cont == nil {
		t.Fatalf("no continue_as_new was recorded: %+v", s.history)
	}
	if cont.NewInput != `{"order":"o-1"}` {
		t.Fatalf("NewInput = %q: the guest-visible input must be untouched", cont.NewInput)
	}
	owed, ok := parseWaitDeadlineCarry(cont.WaitDeadlinesOwed)
	if !ok || len(owed) != 1 {
		t.Fatalf("WaitDeadlinesOwed = %q, want exactly one entry", cont.WaitDeadlinesOwed)
	}
	e := owed[0]
	if e.Plugin != "webhook-ingest" || e.Function != "await_webhook" || e.Signals != waitTestSignals || e.InputSHA256 != inputDigest("{}") ||
		e.PathLen != 0 || e.PathSHA256 != waitPathDigest(nil) || e.DeadlineMs != n0+900_000 {
		t.Fatalf("owed entry = %+v, want the wait's identity, an empty path and deadline %d", e, n0+900_000)
	}

	// The record round-trips through the store payload (checksum-covered) and the seed the store would write is parsed by the successor.
	seed := continueAsNewSeed(context.Background(), nil, "wf-5050", s.history)
	if len(seed) != 1 || carriedWaitsFrom(seed) == nil {
		t.Fatalf("the seed built from the predecessor's history = %+v", seed)
	}

	// Control A: a wait that is not in flight owes nothing.
	s2 := waitForEventSession(t, &eventClaimCounter{}, nil, false)
	if got := s2.waitDeadlinesToOwe(); got != "" {
		t.Fatalf("a session with no wait in flight owes %q", got)
	}
}

// The two payload-only fields change no existing event's bytes (the goldens in TestEveryEventTypeThatExistedBeforeKeepsItsChecksum leave them unset), and
// each, once set, is covered by the checksum so an edited one breaks the chain.
func TestTheCarryFieldsAreInTheChecksumOnlyWhenSet(t *testing.T) {
	base := EventRecord{Step: 3, EventType: EventTypePluginCall, PluginName: "p", PluginFunc: "f", PluginInput: "{}", PluginOutput: `{"found":false}`}
	stamped := base
	stamped.WaitDeadlineMs = 1_900_000_000_000
	if computeEventChecksum(base, "") == computeEventChecksum(stamped, "") {
		t.Fatal("a claim's carried deadline is not in its checksum: an edited stamp would verify")
	}
	cont := EventRecord{Step: 4, EventType: EventTypeContinueAsNew, NewInput: "{}"}
	owing := cont
	owing.WaitDeadlinesOwed = `{"v":1}`
	if computeEventChecksum(cont, "") == computeEventChecksum(owing, "") {
		t.Fatal("a continuation's owed list is not in its checksum")
	}
}

// E1(a): the whole chain in one process. P reaches its event cap inside a WaitForEvent and continues as new; S is seeded from what P ACTUALLY wrote (not a
// hand-built entry) and replays the same guest. Before this change S's window restarted, so it was still waiting at P's original deadline and past it.
func TestAWaitSpanningTheEventCapTimesOutAtItsOriginalDeadline(t *testing.T) {
	var attempts atomic.Int64
	db := newMockDBForPostgres(t, []mockRowsResult{{match: "event_count", data: [][]driverValue{{int64(100)}}}},
		[]mockExecResult{{match: "INSERT INTO event_history", affected: 1, sideEffect: func(_ *[]mockRowsResult, _ *[]mockExecResult) { attempts.Add(1) }}})
	defer db.Close()
	pr := NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", (&eventClaimCounter{}).call); err != nil {
		t.Fatal(err)
	}
	const timeout = int64(900_000)
	n0 := time.Now().UnixMilli()
	p := &execSession{
		engine: NewEngine(nil, &mockCaller{}, WithDB(db), WithWorkflowID("wf-e1"), WithMaxQuotaEvents(50), WithWorkflowStore(&stubWorkflowStore{}),
			WithFlushRetryWindow(time.Second), WithPluginRegistry(pr)),
		workflowID: "wf-e1", nowMs: n0, originalInput: `{}`,
		deferrals: map[string]string{}, queryState: map[string]string{},
	}
	waitOnce(p, timeout)
	if p.suspendErr == nil {
		t.Fatal("P did not continue as new")
	}
	D := n0 + timeout
	seed := continueAsNewSeed(context.Background(), nil, "wf-e1", p.history)
	if len(seed) != 1 {
		t.Fatalf("P wrote no seed for its successor: %+v", p.history)
	}

	// S starts a little later than P began (its own window would end at start + 900 s, after D) and reaches the same wait.
	for _, tc := range []struct {
		name      string
		at        int64
		wantTimed bool
	}{{"before D", D - 1, false}, {"at D", D, true}, {"after D", D + 1_000, true}} {
		var clock atomic.Int64
		clock.Store(tc.at)
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, seed)
		msg, failed := waitOnce(s, timeout)
		if failed != tc.wantTimed {
			t.Errorf("%s: timed out = %v (%q), want %v", tc.name, failed, msg, tc.wantTimed)
		}
	}
}

package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cleat#5050. A carried wait never schedules a wake past its deadline D, on the live path or on replay, and the rollover-only rule leaves an update-only
// carry (cleat#4511) exactly as it was.

func awaitRows(s *execSession) []EventRecord {
	var out []EventRecord
	for _, r := range s.history {
		if r.EventType == EventTypeAwaitSignals {
			out = append(out, r)
		}
	}
	return out
}

// T3: the await a carried wait records ends at D, whatever the clock did between the claim and the await.
func TestACarriedWaitNeverSchedulesAWakePastItsDeadline(t *testing.T) {
	const D = int64(1_900_000_000_000)
	slice := eventRecheckDelayMs(0)

	t.Run("a slice that would cross D is cut to D", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(D - slice + 20) // the claim leaves slice-20 ms to D, less than a full slice
		s := seededWaitSession(t, &eventClaimCounter{onCall: func(int) { clock.Add(3) }}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
		waitOnce(s, 900_000)
		aw := awaitRows(s)
		if len(aw) != 1 || aw[0].TimestampMs+aw[0].TimeoutMs != D {
			t.Fatalf("await rows = %+v, want one whose stamp + timeout is exactly D=%d", aw, D)
		}
		if s.suspendErr == nil {
			t.Fatal("the wait neither suspended nor timed out")
		}
	})

	t.Run("already past D between the claim and the await: expired, no park, timeout in this execution", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(D - 10)
		s := seededWaitSession(t, &eventClaimCounter{onCall: func(n int) {
			if n == 1 {
				clock.Store(D + 5)
			}
		}}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
		msg, failed := waitOnce(s, 900_000)
		if !failed || !strings.Contains(msg, "deadline carried") {
			t.Fatalf("msg=%q failed=%v: want the carried timeout", msg, failed)
		}
		if s.suspendErr != nil {
			t.Fatalf("the expired await parked or suspended: %v", s.suspendErr)
		}
		aw := awaitRows(s)
		if len(aw) != 1 || aw[0].TimeoutMs != 1 || aw[0].TimestampMs != D+5 {
			t.Fatalf("await rows = %+v, want one stamped D+5 with timeout 1", aw)
		}
	})

	t.Run("the same crossing with NO carry parks, as today", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(D - 10)
		s := seededWaitSession(t, &eventClaimCounter{onCall: func(n int) {
			if n == 1 {
				clock.Store(D + 5)
			}
		}}, &clock, nil)
		waitOnce(s, 900_000)
		if s.suspendErr == nil {
			t.Fatal("an uncarried wait did not suspend on its own window")
		}
	})

	t.Run("clock skew: the await is measured from the stamp that will persist, not the lagging real clock", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(D - slice - 400) // this worker's clock is behind the durable clock
		s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
		s.nowMs = D - slice + 100
		buf := make([]byte, 64)
		ctx := contextWithRawMemBuf(context.Background(), buf)
		// A full-slice await handed the bound directly (the loop would already have cut it): the floor is what ends it at D.
		s.durableAwaitSignals(ctx, nil, waitTestSignals, slice, 0, 32, 32, 32, true, D)
		aw := awaitRows(s)
		if len(aw) != 1 || aw[0].TimestampMs != D-slice+100 || aw[0].TimeoutMs != slice-100 || aw[0].TimestampMs+aw[0].TimeoutMs != D {
			t.Fatalf("await rows = %+v, want stamp %d (floored to the durable clock), timeout %d, ending at D", aw, D-slice+100, slice-100)
		}
	})
}

// T3-control: an update-only carry (cleat#4511), with no rollover bound, does exactly what it did before this change.
func TestAnUpdateOnlyCarryKeepsTodaysAwait(t *testing.T) {
	const T0 = int64(1_800_000_000_000)
	var clock atomic.Int64
	clock.Store(T0 + 5)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
	s.waitCarry = &waitCarry{kind: EventTypeAwaitSignals, key: waitTestSignals, deadlineMs: T0}
	buf := make([]byte, 64)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	s.DurableAwaitSignals(ctx, nil, waitTestSignals, 10_000, 0, 32, 32, 32)
	aw := awaitRows(s)
	if len(aw) != 1 || aw[0].TimeoutMs != 1 || aw[0].TimestampMs != T0+5 {
		t.Fatalf("await rows = %+v, want today's: timeout 1, stamped %d", aw, T0+5)
	}
	if s.suspendErr == nil {
		t.Fatal("an update-only carry already past its deadline returned expired; today it parks (the rollover-only rule)")
	}
}

func TestRolloverBoundAppliesOnlyToABoundCarryForTheSameNames(t *testing.T) {
	for _, tc := range []struct {
		name  string
		carry *waitCarry
		names string
		want  bool
	}{
		{"bound, same names", &waitCarry{kind: EventTypeAwaitSignals, key: `["A"]`, rolloverBound: true}, `["A"]`, true},
		{"bound, other names", &waitCarry{kind: EventTypeAwaitSignals, key: `["A"]`, rolloverBound: true}, `["B"]`, false},
		{"update-only", &waitCarry{kind: EventTypeAwaitSignals, key: `["A"]`}, `["A"]`, false},
		{"none", nil, `["A"]`, false},
	} {
		if got := rolloverBoundApplies(tc.carry, tc.names); got != tc.want {
			t.Errorf("%s: rolloverBoundApplies = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// T5: a carried wait keeps its rollover provenance across a yield to an update handler and the resume.
func TestACarriedWaitKeepsItsBoundAcrossAnUpdate(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 100_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	if !w.bounded || w.stampMs != D {
		t.Fatalf("first call: bounded=%v stamp=%d", w.bounded, w.stampMs)
	}
	startStep, pathLen := w.startStep, w.PathLen
	s.endWaitForEvent(w, packDurableCallResult(0, callErrorUpdatePending, 0)) // yields to the update handler
	if len(s.waitsInFlight) != 1 || !s.waitsInFlight[0].yielded {
		t.Fatalf("a yielded wait left the in-flight list: %+v", s.waitsInFlight)
	}
	// The handler runs a later wait at a later frontier; the resumed call must keep the path it registered with.
	s.stepCount += 2
	r := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, w.DeadlineMs)
	if r != w || !r.bounded || r.stampMs != D || r.startStep != startStep || r.PathLen != pathLen {
		t.Fatalf("resumed call = %+v, want the same entry with bound %d, startStep %d, path_len %d", r, D, startStep, pathLen)
	}
	// A later slice after an update carry was consumed (the plain bound carry) still ends at D.
	c := boundWaitCarry(nil, waitTestSignals, D)
	if !c.rolloverBound || c.deadlineMs != D {
		t.Fatalf("boundWaitCarry(nil) = %+v", c)
	}
	// An update carry that ends within the bound is kept, and still bound.
	c = boundWaitCarry(&waitCarry{kind: EventTypeAwaitSignals, key: waitTestSignals, deadlineMs: D - 5}, waitTestSignals, D)
	if !c.rolloverBound || c.deadlineMs != D-5 {
		t.Fatalf("an update carry inside the bound = %+v", c)
	}
	_ = time.Now
}

// T4 row n: an upgrade replay. An older build ignored the seed, so its claim carries no stamp and its await after D carries a full slice. Replayed by this
// build, the recorded claim decides ("took nothing"): the claim and the await are consumed with no divergence, the run parks on the recorded await, and the
// guest's next call is never reached. A build that took the seed at a recorded claim would time the wait out right after the claim and leave the recorded
// await for the guest's next call to meet.
func TestAnOlderBuildsRecordedClaimAfterTheDeadlineStillReplays(t *testing.T) {
	const D = int64(1_900_000_000_000)
	slice := eventRecheckDelayMs(0)
	var clock atomic.Int64
	clock.Store(D + 2)
	seed := waitTestSeed(t, waitTestEntry(D))
	claim := pluginClaimRecord(1, `{"found":false}`)
	claim.TimestampMs = D + 1
	await := EventRecord{Step: 2, EventType: EventTypeAwaitSignals, SignalNames: waitTestSignals, TimeoutMs: slice, TimestampMs: D + 1}
	counter := &eventClaimCounter{}
	s := seededWaitSession(t, counter, &clock, []EventRecord{seed, claim, await})
	s.nowMs = D + 1
	waitOnce(s, 900_000)
	if counter.calls != 0 {
		t.Fatalf("the replay ran the claim function %d times", counter.calls)
	}
	if s.suspendErr == nil {
		t.Fatal("the replay did not park on the recorded await: it timed the wait out at the recorded claim")
	}
	if len(s.rolloverWaits) != 1 {
		t.Fatalf("the entry was consumed by a claim that recorded none: %d left", len(s.rolloverWaits))
	}
}

// T6: an entry this execution did not take is forwarded to the next continuation, and a wait in flight is owed alongside it.
func TestAnUntakenEntryIsForwardedToTheNextContinuation(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 100_000)
	untaken := waitTestEntry(D)
	untaken.InputSHA256 = inputDigest(`{"other":true}`) // a wait this guest never makes
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, untaken)})
	b := s.waitDeadlinesToOwe()
	got, ok := parseWaitDeadlineCarry(b)
	if !ok || len(got) != 1 || got[0].InputSHA256 != untaken.InputSHA256 || got[0].DeadlineMs != D {
		t.Fatalf("owed = %q, want the untaken entry forwarded unchanged", b)
	}
	// With a wait in flight as well, both are owed, the in-flight one with its own path.
	s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	got, ok = parseWaitDeadlineCarry(s.waitDeadlinesToOwe())
	if !ok || len(got) != 2 {
		t.Fatalf("owed = %+v, want the untaken entry and the wait in flight", got)
	}
}

// T13: the seed row costs the guest no event budget, in memory and at the flush quota.
func TestTheSeedRowCostsTheGuestNoEventBudget(t *testing.T) {
	e := NewEngine(nil, &mockCaller{}, WithMaxQuotaEvents(1))
	unseeded := &execSession{engine: e, eventCount: 1}
	if !unseeded.atEventCap() {
		t.Fatal("an unseeded run at count 1 with cap 1 is not at the cap")
	}
	seeded := &execSession{engine: e, eventCount: 1, seedRows: 1}
	if seeded.atEventCap() {
		t.Fatal("a seeded run whose only row is the seed is at the cap: it would continue as new forever, even past the deadline")
	}
	seeded.eventCount = 2
	if !seeded.atEventCap() {
		t.Fatal("a seeded run with one guest event and cap 1 is not at the cap")
	}
}

// T13 (b): the flush quota, the check a WaitForEvent's claim reaches, does not count the seed row either.
func TestTheFlushQuotaDoesNotCountTheSeedRow(t *testing.T) {
	run := func(exempt int64) (inserts int64, err error) {
		var n atomic.Int64
		db := newMockDBForPostgres(t, []mockRowsResult{{match: "event_count", data: [][]driverValue{{int64(1)}}}},
			[]mockExecResult{{match: "INSERT INTO event_history", affected: 1, sideEffect: func(_ *[]mockRowsResult, _ *[]mockExecResult) { n.Add(1) }}})
		defer db.Close()
		e := NewEngine(nil, &mockCaller{}, WithDB(db), WithWorkflowID("wf-13"), WithMaxQuotaEvents(1), WithWorkflowStore(&stubWorkflowStore{}))
		e.quotaExemptRows.Store(exempt)
		err = e.flushEvent(context.Background(), "wf-13", EventRecord{Step: 1, EventType: EventTypePluginCall, PluginName: "p", PluginFunc: "f"}, "")
		return n.Load(), err
	}
	if _, err := run(0); err == nil || !strings.Contains(err.Error(), "event quota") {
		t.Fatalf("an unseeded run at the quota was not refused: %v", err)
	}
	if n, err := run(1); err != nil || n != 1 {
		t.Fatalf("a seeded run's first guest write was refused (inserts=%d err=%v): its continuation would meet the same refusal at the deadline", n, err)
	}
}

// T5 (d): a wait that yields to an update handler keeps the path it registered with. The handler advances the frontier past the wait's start; at the cap the
// wait owes the count captured at its first registration, paired with the digest of the SAME prefix, never the count at the cap.
func TestAYieldedWaitOwesThePathItRegisteredWith(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 100_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
	first := EventRecord{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "a", Request: `{}`, Response: `{}`}
	s.history = append(s.history, first)
	s.stepCount = 1
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	if w.startStep != 1 || w.PathLen != 1 {
		t.Fatalf("registered at startStep %d with path_len %d, want 1 and 1", w.startStep, w.PathLen)
	}
	s.endWaitForEvent(w, packDurableCallResult(0, callErrorUpdatePending, 0))
	// The handler runs: it records two calls, so the frontier is now 3 and a count taken here would be 3.
	s.history = append(s.history, EventRecord{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "h1"}, EventRecord{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "h2"})
	s.stepCount = 3
	got, ok := parseWaitDeadlineCarry(s.waitDeadlinesToOwe())
	if !ok || len(got) != 1 {
		t.Fatalf("owed = %+v", got)
	}
	if got[0].PathLen != 1 || got[0].PathSHA256 != waitPathDigest(s.history[:1]) {
		t.Fatalf("owed path_len %d digest %s, want 1 and the digest of the first record alone (%s); a count of %d would be the frontier at the cap",
			got[0].PathLen, got[0].PathSHA256[:8], waitPathDigest(s.history[:1])[:8], s.visibleAtFrontier())
	}
}

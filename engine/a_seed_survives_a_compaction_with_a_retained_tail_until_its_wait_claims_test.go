package engine

import (
	"context"
	"fmt"
	"regexp"
	"sync/atomic"
	"testing"
)

// cleat#5050, E3. The approved bounded deferral, end to end in one process and with no DSN, over the real compaction functions and the real replay
// entry (replayHistoryFor, validateReplayStepDensity, the session's replay): a seeded successor whose prefix is long enough that today's compaction would
// front-truncate it before the wait's first claim.
//
//  1. the successor's rows are [seed, N distinct calls]; an earlier pass compacted the first part (no truncation) and kept a tail
//  2. the pass that WOULD truncate is deferred, and writes nothing
//  3. the successor replays the expanded history (dense, with the seed at step 0): its calls meet their own records, no call is sent twice, and the wait
//     takes the carried deadline at its first claim
//  4. once the claim is recorded the pass truncates, as it does for any run
//  5. (residual) a wait still parked after that cut cannot replay the truncated state: the failure is today's step-density failure, the same text an
//     unseeded run's truncated state gives. That is pre-existing, and not this fix's gate.
func TestASeedSurvivesACompactionWithARetainedTailUntilItsWaitClaims(t *testing.T) {
	const D = int64(1_900_000_000_000)
	n := DefaultMaxCompactedEvents + 40 // distinct calls before the wait
	entry := waitTestEntry(D)
	entry.PathLen = n

	call := func(step int) EventRecord {
		op := "a"
		if step%2 == 0 {
			op = "b"
		}
		return EventRecord{Step: step, EventType: EventTypeCall, Service: "svc", Op: op, Request: fmt.Sprintf(`{"i":%d}`, step-1), Response: `{"ok":true}`, TimestampMs: D - 500_000 + int64(step)}
	}
	var calls []EventRecord
	for i := 1; i <= n; i++ {
		calls = append(calls, call(i))
	}
	entry.PathSHA256 = waitPathDigest(calls)
	seed := waitTestSeed(t, entry)
	rows := append([]EventRecord{seed}, calls...)

	// Step 1: an earlier pass compacted the first 9,000 rows (no truncation) and kept the rest as the tail.
	const first = 9_000
	prev, err := extractCompactionStateFrom(nil, rows[:first])
	if err != nil || truncatedCompactedEvents(prev) != 0 {
		t.Fatalf("the earlier pass: err=%v truncated=%d", err, truncatedCompactedEvents(prev))
	}
	tail := rows[first:]

	// Step 2: the pass over the tail would truncate (the state would exceed the cap) and the wait has not claimed: deferred.
	keep := len(tail) - 5
	ext, err := extractCompactionStateFrom(prev, tail[:keep])
	if err != nil {
		t.Fatal(err)
	}
	if truncatedCompactedEvents(ext) <= truncatedCompactedEvents(prev) {
		t.Fatalf("PRECONDITION: the pass would not truncate (state %d events), so the deferral is not exercised", len(ext.Events))
	}
	if _, v, undecided := undecidedCarry(prev, tail); !undecided {
		t.Fatalf("the pass over an undecided seed is not deferred (visible %d, path_len %d)", v, n)
	}

	// Step 3: replay the deferred state's history through the real entry points.
	caller := &mockCaller{}
	counter := &eventClaimCounter{}
	pr := NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(D - 1)
	e := NewEngine(nil, caller, WithCompactionState(prev), WithWorkflowID("wf-e3"), WithPluginRegistry(pr), WithClock(clock.Load))
	replayHistory, _ := e.replayHistoryFor(tail)
	if err := validateReplayStepDensity(replayHistory); err != nil {
		t.Fatalf("the deferred state does not replay: %v", err)
	}
	if replayHistory[0].EventType != EventTypeAdminAction || carriedWaitsFrom(replayHistory) == nil {
		t.Fatalf("the seed is not at step 0 of the expanded history: %+v", replayHistory[0])
	}
	s := &execSession{
		engine: e, workflowID: "wf-e3", nowMs: e.seedNowMs(replayHistory), deferrals: map[string]string{}, queryState: map[string]string{},
		isReplay: true, history: replayHistory,
	}
	s.bindCarriedWaits(replayHistory)
	if !s.skipOperatorAuditRows(context.Background()) {
		t.Fatal("the seed was not consumed")
	}
	ctx := hostCtx()
	for i := 1; i <= n; i++ {
		op := "a"
		if i%2 == 0 {
			op = "b"
		}
		s.DurableCall(ctx, nil, "svc", op, fmt.Sprintf(`{"i":%d}`, i-1), 0, 256)
	}
	if got := len(caller.calls); got != 0 {
		t.Fatalf("the replay sent %d call(s) to the service: every call was already recorded", got)
	}
	if s.stepCount != n+1 {
		t.Fatalf("the replay consumed %d records, want %d (a shifted replay would misalign)", s.stepCount, n+1)
	}
	// The first take happens here, over the deferred untruncated state, at the wait's first claim.
	clock.Store(D - 1)
	if msg, failed := waitOnce(s, 900_000); failed {
		t.Fatalf("the wait failed at D-1: %q (calls to the claim function: %d, stepCount %d of %d)", msg, counter.calls, s.stepCount, len(s.history))
	}
	var claim *EventRecord
	for i := len(s.history) - 1; i >= 0; i-- {
		if s.history[i].EventType == EventTypePluginCall {
			claim = &s.history[i]
			break
		}
	}
	if claim == nil || claim.WaitDeadlineMs != D {
		t.Fatalf("the wait's first claim = %+v, want the carried deadline %d stamped", claim, D)
	}

	// Step 4: with the claim recorded the entry is decided, and the pass truncates as it does for any run.
	decided := append(append([]EventRecord{}, tail...), *claim)
	if _, v, undecided := undecidedCarry(prev, decided); undecided {
		t.Fatalf("after the claim (visible %d) the entry is still undecided", v)
	}
	truncated, err := extractCompactionStateFrom(prev, decided[:len(decided)-5])
	if err != nil || truncatedCompactedEvents(truncated) == 0 {
		t.Fatalf("the pass after the decision did not truncate: err=%v truncated=%d", err, truncatedCompactedEvents(truncated))
	}

	// Step 5: the residual. A truncated state with its retained tail fails today's density check, identically for an unseeded twin.
	masked := func(err error) string {
		if err == nil {
			return "<replayed with no error>"
		}
		return regexp.MustCompile(`[0-9]+`).ReplaceAllString(err.Error(), "N")
	}
	seededErr := validateReplayStepDensity(buildFullHistoryFromCompaction(decided[len(decided)-5:], truncated))
	twinRows := rows[1:] // the same run with no seed
	for i := range twinRows {
		twinRows[i].Step = i
	}
	twinPrev, err := extractCompactionStateFrom(nil, twinRows[:len(twinRows)-5])
	if err != nil {
		t.Fatal(err)
	}
	twinErr := validateReplayStepDensity(buildFullHistoryFromCompaction(twinRows[len(twinRows)-5:], twinPrev))
	if seededErr == nil || twinErr == nil {
		t.Logf("seeded truncated replay error: %v; unseeded twin: %v (a truncated state replayed: the residual described in the PR does not hold)", seededErr, twinErr)
		return
	}
	if masked(seededErr) != masked(twinErr) {
		t.Fatalf("the seeded truncated state fails differently from the unseeded twin:\n  seeded %s\n  twin   %s", masked(seededErr), masked(twinErr))
	}
	t.Logf("residual (pre-existing, not this fix's gate): %s", masked(seededErr))
}

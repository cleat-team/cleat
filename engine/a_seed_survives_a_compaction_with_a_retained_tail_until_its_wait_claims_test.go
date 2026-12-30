package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
)

// cleat#5050, E3, and cleat#5059. The seed survives a compaction with a retained tail, end to end in one process and with no DSN, over the real compaction
// functions and the real replay entry (replayHistoryFor, validateReplayHistory, the session's replay): a seeded successor whose prefix is long enough that
// an unbounded compaction would front-truncate it before the wait's first claim.
//
//  1. the successor's rows are [seed, N distinct calls]; an earlier pass compacted the first part (no truncation) and kept a tail
//  2. the pass over that tail fills the state to the cap and stops there (cleat#5059): the seed is still its first event, nothing is truncated, and the rest
//     of the tail stays in the store
//  3. the successor replays that state (dense, with the seed at step 0): its calls meet their own records, no call is sent twice, and the wait takes the
//     carried deadline at its first claim
//  4. the next pass is refused with ErrCompactionAtCap and writes nothing
//  5. a state an earlier build truncated cannot replay, seeded or not: it is refused by name, before any guest code
//
// Until cleat#5059 the pass in step 2 was deferred (cleat#5050) until the wait had claimed and then truncated, and step 5's refusal was a step-density
// failure at index 0.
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

	// Step 2: the pass over the tail has 1,036 rows to remove and room for 1,000. It stops at the cap.
	m := &mockCompactStore{events: tail, loadCompactionStateResult: prev}
	if err := CompactWorkflowHistory(context.Background(), m, "wf-e3", 10, nil); err != nil {
		t.Fatalf("the pass over the tail: %v", err)
	}
	var state CompactionState
	if err := json.Unmarshal(m.compactState, &state); err != nil {
		t.Fatal(err)
	}
	if truncatedCompactedEvents(&state) != 0 || len(state.Events) != DefaultMaxCompactedEvents {
		t.Fatalf("the state holds %d events with %d truncated, want %d and none", len(state.Events), truncatedCompactedEvents(&state), DefaultMaxCompactedEvents)
	}
	if state.firstRetainedStep() != m.keepStep || m.keepStep != m.compactStep || m.keepStep != tail[DefaultMaxCompactedEvents-first].Step {
		t.Fatalf("state first retained step %d, keepStep %d, column %d, want all %d", state.firstRetainedStep(), m.keepStep, m.compactStep, tail[DefaultMaxCompactedEvents-first].Step)
	}
	if state.Events[0].Type != eventTypeToCode[EventTypeAdminAction] || !isCarrySeed(EventTypeAdminAction, state.Events[0].Request) {
		t.Fatalf("the seed is not the state's first event: %+v", state.Events[0])
	}
	retained := tail[DefaultMaxCompactedEvents-first:]

	// Step 3: replay that state's history through the real entry points.
	caller := &mockCaller{}
	counter := &eventClaimCounter{}
	pr := NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	clock.Store(D - 1)
	e := NewEngine(nil, caller, WithCompactionState(&state), WithWorkflowID("wf-e3"), WithPluginRegistry(pr), WithClock(clock.Load))
	replayHistory, _ := e.replayHistoryFor(retained)
	if err := validateReplayHistory(replayHistory, &state); err != nil {
		t.Fatalf("the capped state does not replay: %v", err)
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
	// The first take happens here, at the wait's first claim.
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

	// Step 4: a state at the cap is not extended, with the claim recorded or not.
	atCap := &mockCompactStore{events: append(append([]EventRecord{}, retained...), *claim), loadCompactionStateResult: &state}
	err = CompactWorkflowHistory(context.Background(), atCap, "wf-e3", 10, nil)
	if !errors.Is(err, ErrCompactionAtCap) || !errors.Is(err, ErrCompactionRefused) {
		t.Fatalf("a pass over a state at the cap returned %v, want ErrCompactionAtCap and ErrCompactionRefused", err)
	}
	if atCap.compactCount != 0 || atCap.loadCount != 0 {
		t.Fatalf("a refused pass compacted %d time(s) and loaded rows %d time(s), want neither", atCap.compactCount, atCap.loadCount)
	}

	// Step 5: a state an earlier build truncated, with a retained tail, seeded and unseeded.
	decided := append(append([]EventRecord{}, tail...), *claim)
	truncated, err := extractCompactionStateFrom(prev, decided[:len(decided)-5])
	if err != nil || truncatedCompactedEvents(truncated) == 0 {
		t.Fatalf("the legacy state: err=%v truncated=%d", err, truncatedCompactedEvents(truncated))
	}
	seededErr := validateReplayHistory(buildFullHistoryFromCompaction(decided[len(decided)-5:], truncated), truncated)
	twinRows := append([]EventRecord{}, rows[1:]...) // the same run with no seed
	for i := range twinRows {
		twinRows[i].Step = i
	}
	twinPrev, err := extractCompactionStateFrom(nil, twinRows[:len(twinRows)-5])
	if err != nil {
		t.Fatal(err)
	}
	twinErr := validateReplayHistory(buildFullHistoryFromCompaction(twinRows[len(twinRows)-5:], twinPrev), twinPrev)
	for name, got := range map[string]error{"seeded": seededErr, "unseeded": twinErr} {
		if !errors.Is(got, errReplayHistoryTruncated) {
			t.Errorf("%s: a truncated state with a retained tail returned %v, want errReplayHistoryTruncated", name, got)
		}
	}
}

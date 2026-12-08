//go:build cgo

package engine

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"
)

// cleat#4662. complete_update used to settle the caller's promise whatever the write of its update_completed event did, so a caller could be told "resolved" for a completion the
// history did not hold. It settles only after the event is durable now, and a replayed completion settles a request that is still pending from the RECORD.
//
// Every session here STARTS AS A REPLAY of [update_received(key)] over a mock database. That avoids a mock that must accept one insert and refuse the next: the poll replays the
// delivery, DurableCompleteUpdate then reaches the frontier and runs fresh, and update_completed is the only insert.

const durableTestWorkflow = "wf-4662-durable"

var durableTestInfo = UpdateRequestInfo{UpdateName: "bump", Payload: `{}`, RequestID: "row-1", PromiseID: "prom-1"}

func durableStore() *failingUpdateStore {
	return &failingUpdateStore{pending: []UpdateRequestInfo{durableTestInfo}, maxPolls: 100, resolved: map[string]string{}, rejected: map[string]string{}}
}

func receivedRecord(info UpdateRequestInfo) EventRecord {
	return EventRecord{Step: 0, EventType: EventTypeUpdateReceived, UpdateHandlerName: info.UpdateName, UpdatePayload: info.Payload, UpdateRequestID: updateRequestKey(info)}
}

func completedRecord(key, result, errMsg string) EventRecord {
	name, _, _ := splitUpdateRequestKey(key)
	return EventRecord{Step: 1, EventType: EventTypeUpdateCompleted, UpdateHandlerName: name, UpdateRequestID: key, UpdateResponse: result, UpdateError: errMsg}
}

func durablePoll(t *testing.T, s *execSession) (updateDelivery, bool) {
	t.Helper()
	buf := make([]byte, 1024)
	pctx := ctxWithMem(context.Background(), buf)
	return decodeDelivery(t, pctx, buf, s.DurablePollUpdate(pctx, nil, 0, uint32(len(buf))))
}

// durableSession builds a session over a mock database whose event inserts fail with `failure` (nil: they succeed) and replays `history`.
func durableSession(t *testing.T, st UpdateStore, failure error, history []EventRecord, extra ...EngineOption) *execSession {
	t.Helper()
	var execs []mockExecResult
	if failure != nil {
		execs = []mockExecResult{{match: "INSERT INTO event_history", err: failure}}
	} else {
		execs = []mockExecResult{{match: "INSERT INTO event_history", affected: 1}}
	}
	db := newMockDBForPostgres(t, nil, execs)
	t.Cleanup(func() { db.Close() })
	opts := append([]EngineOption{WithDB(db), WithWorkflowID(durableTestWorkflow), WithFlushRetryWindow(time.Millisecond), WithUpdateStore(st)}, extra...)
	return &execSession{
		engine:     NewEngine(nil, &mockCaller{}, opts...),
		workflowID: durableTestWorkflow, nowMs: time.Now().UnixMilli(),
		deferrals: map[string]string{}, queryState: map[string]string{},
		history: history, isReplay: len(history) > 0,
	}
}

func lastEventType(s *execSession) EventType {
	if len(s.history) == 0 {
		return ""
	}
	return s.history[len(s.history)-1].EventType
}

func assertNothingSettled(t *testing.T, st *failingUpdateStore) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.completes) != 0 || len(st.resolved) != 0 || len(st.rejected) != 0 {
		t.Errorf("the update was settled although its completion was not durable: completes=%v resolved=%v rejected=%v", st.completes, st.resolved, st.rejected)
	}
}

// Test 1. Red before the change: st.resolved held the value.
func TestAnUpdateIsNotSettledWhileItsCompletionIsNotDurable(t *testing.T) {
	st := durableStore()
	s := durableSession(t, st, errors.New("update_completed refused (injected)"), []EventRecord{receivedRecord(durableTestInfo)})
	dl, found := durablePoll(t, s)
	if !found {
		t.Fatal("PRECONDITION FAILED: the replayed delivery was not found")
	}
	if got := s.DurableCompleteUpdate(context.Background(), nil, dl.RequestID, `{"n":1}`, ""); got != callSuspendSentinel {
		t.Errorf("the completion answered %d; want the suspension (%d): this execution stops until the completion is durable", got, callSuspendSentinel)
	}
	if lastEventType(s) != EventTypeUpdateCompleted {
		t.Fatalf("PRECONDITION FAILED: the last event is %q, want update_completed (the write must have been attempted)", lastEventType(s))
	}
	if s.suspendErr == nil {
		t.Error("the session is not suspended")
	}
	assertNothingSettled(t, st)
}

// Test 7. Red before the change: st.resolved held the value. The INSERT's driver error is ErrFenceLost directly, which is a shortcut: on PostgreSQL a lost fence shows as zero
// rows affected followed by a Heartbeat that answers false (afterFencedInsert, engine/flush.go). It reaches the same branch through the %w wrapping.
func TestAFenceLostCompletionWriteSettlesNothing(t *testing.T) {
	st := durableStore()
	s := durableSession(t, st, ErrFenceLost, []EventRecord{receivedRecord(durableTestInfo)})
	dl, _ := durablePoll(t, s)
	if got := s.DurableCompleteUpdate(context.Background(), nil, dl.RequestID, `{"n":1}`, ""); got != callSuspendSentinel {
		t.Errorf("the completion answered %d; want the suspension (%d)", got, callSuspendSentinel)
	}
	if s.suspendErr == nil {
		t.Error("the session is not suspended")
	}
	assertNothingSettled(t, st)
}

// replayCompletion replays [update_received, update_completed(recorded)] with a fresh store holding the request pending, then calls complete_update with a DIFFERENT result (the
// replayed handler returned something else).
func replayCompletion(t *testing.T, st *failingUpdateStore, key, recorded, recordedErr string) (*execSession, int64) {
	t.Helper()
	s := durableSession(t, st, nil, []EventRecord{receivedRecord(durableTestInfo), completedRecord(key, recorded, recordedErr)})
	if _, found := durablePoll(t, s); !found {
		t.Fatal("PRECONDITION FAILED: the replayed delivery was not found")
	}
	return s, s.DurableCompleteUpdate(context.Background(), nil, key, `{"n":99}`, "")
}

// freshPollDelivers puts info back into the store and polls at the frontier of s.
func freshPollDelivers(t *testing.T, s *execSession, st *failingUpdateStore, info UpdateRequestInfo) bool {
	t.Helper()
	st.mu.Lock()
	st.pending = []UpdateRequestInfo{info}
	st.mu.Unlock()
	_, found := durablePoll(t, s)
	return found
}

// Test 2. Red before the change: Decode settled nothing, and the fresh poll delivered the request again.
func TestAReplayedCompletionSettlesTheRequestFromItsRecord(t *testing.T) {
	st := durableStore()
	key := updateRequestKey(durableTestInfo)
	polls := 0
	s, got := replayCompletion(t, st, key, `{"n":1}`, "")
	if got != 0 {
		t.Errorf("the replayed completion answered %d, want 0", got)
	}
	if len(s.history) != 2 {
		t.Errorf("history has %d events, want the 2 replayed: nothing is recorded", len(s.history))
	}
	st.mu.Lock()
	polls = st.polls
	if st.resolved["prom-1"] != `{"n":1}` {
		t.Errorf("the promise holds %q, want the RECORDED value {\"n\":1}, not the replayed handler's", st.resolved["prom-1"])
	}
	if len(st.completes) != 1 || st.completes[0].Result != `{"n":1}` {
		t.Errorf("completes = %v, want exactly one with the recorded value", st.completes)
	}
	st.mu.Unlock()
	if polls < 1 {
		t.Error("the pending requests were not read")
	}
	if freshPollDelivers(t, s, st, durableTestInfo) {
		t.Error("a request settled from its record was delivered again at the frontier")
	}
}

// Test 9. The REJECTION half of the recorded outcome: red before the change for the same reason as test 2.
func TestAReplayedRejectionSettlesTheRequestFromItsRecord(t *testing.T) {
	st := durableStore()
	key := updateRequestKey(durableTestInfo)
	_, got := replayCompletion(t, st, key, "", "handler said no")
	if got != 0 {
		t.Errorf("the replayed completion answered %d, want 0", got)
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.rejected["prom-1"] != "handler said no" {
		t.Errorf("the promise was rejected with %q, want the recorded message", st.rejected["prom-1"])
	}
	if len(st.resolved) != 0 {
		t.Errorf("resolved = %v, want none: the record is a rejection", st.resolved)
	}
	if len(st.completes) != 1 || st.completes[0].ErrMsg != "handler said no" {
		t.Errorf("completes = %v, want one carrying the recorded ErrMsg", st.completes)
	}
}

// Test 3. A record written before cleat#1416 carries no request id; the row id is the update name (the backfill).
func TestAReplayedCompletionWithALegacyKeySettlesItsRow(t *testing.T) {
	info := UpdateRequestInfo{UpdateName: "bump", Payload: `{}`, RequestID: "bump", PromiseID: "prom-1"}
	legacyKey := strconv.Itoa(len("bump")) + ":bump" + "prom-1"
	st := &failingUpdateStore{pending: []UpdateRequestInfo{info}, maxPolls: 100, resolved: map[string]string{}, rejected: map[string]string{}}
	recv := receivedRecord(info)
	recv.UpdateRequestID = legacyKey
	s := durableSession(t, st, nil, []EventRecord{recv, completedRecord(legacyKey, `{"n":1}`, "")})
	if _, found := durablePoll(t, s); !found {
		t.Fatal("PRECONDITION FAILED: the replayed delivery was not found")
	}
	if got := s.DurableCompleteUpdate(context.Background(), nil, legacyKey, `{"n":99}`, ""); got != 0 {
		t.Errorf("answered %d, want 0", got)
	}
	st.mu.Lock()
	if st.resolved["prom-1"] != `{"n":1}` || len(st.completes) != 1 || st.completes[0].RequestID != "bump" {
		t.Errorf("resolved=%v completes=%v; want the row \"bump\" settled once with the recorded value", st.resolved, st.completes)
	}
	st.mu.Unlock()
	if freshPollDelivers(t, s, st, info) {
		t.Error("a legacy request settled from its record was delivered again: its u3 key was not noted")
	}
}

// Test 4, a CONTROL (green on the base, because Decode settled nothing): a request already settled by the original run is not written again.
func TestAReplayedCompletionOfASettledRequestWritesNothing(t *testing.T) {
	st := durableStore()
	st.pending = nil
	_, got := replayCompletion(t, st, updateRequestKey(durableTestInfo), `{"n":1}`, "")
	if got != 0 {
		t.Errorf("answered %d, want 0", got)
	}
	assertNothingSettled(t, st)
}

// quotaRefusedSession is a session whose event quota (50) is already exhausted (event_count 100), so the first write is refused and the event cap's
// continue-as-new takes over.
func quotaRefusedSession(t *testing.T, st *failingUpdateStore) (*execSession, *sql.DB) {
	t.Helper()
	db := newMockDBForPostgres(t, []mockRowsResult{{match: "event_count", data: [][]driverValue{{int64(100)}}}},
		[]mockExecResult{{match: "INSERT INTO event_history", affected: 1}})
	return &execSession{
		engine: NewEngine(nil, &mockCaller{}, WithDB(db), WithWorkflowID(durableTestWorkflow), WithMaxQuotaEvents(50), WithWorkflowStore(&stubWorkflowStore{}),
			WithFlushRetryWindow(time.Second), WithUpdateStore(st)),
		workflowID: durableTestWorkflow, nowMs: time.Now().UnixMilli(), originalInput: `{}`,
		deferrals: map[string]string{}, queryState: map[string]string{},
		history: []EventRecord{receivedRecord(durableTestInfo)}, isReplay: true,
	}, db
}

// cleat#4694: the quota-refused completion records no step-count violation. Before the fix the outer complete_update step counted the continuation's
// continue_as_new a second time and logged `step spec "complete_update": recorded 1 event(s) through the handle but the step count moved by 2`.
func TestAQuotaRefusedCompletionRecordsNoStepCountViolation(t *testing.T) {
	st := durableStore()
	s, db := quotaRefusedSession(t, st)
	defer db.Close()
	dl, _ := durablePoll(t, s)
	if len(s.stepViolations) != 0 {
		t.Fatalf("PRECONDITION FAILED: the poll reported %q before the completion ran", s.stepViolations)
	}
	s.DurableCompleteUpdate(context.Background(), nil, dl.RequestID, `{"n":1}`, "")
	if s.suspendErr == nil || s.suspendErr.Reason != "continue_as_new" {
		t.Fatalf("PRECONDITION FAILED: suspendErr = %v, the quota refusal did not start the continuation, so this measures nothing", s.suspendErr)
	}
	if len(s.history) != 3 || s.history[2].EventType != EventTypeContinueAsNew {
		t.Fatalf("PRECONDITION FAILED: history = %v, want update_received, update_completed, continue_as_new", s.history)
	}
	if len(s.stepViolations) != 0 {
		t.Errorf("step-count violations on the quota-refused completion: %q", s.stepViolations)
	}
}

// Test 5, a CONTROL (green on the base): a quota refusal continues as new, and the continuation writes the event with the end of the run, so the outcome is settled at once.
// s.stepViolations is not asserted here: complete_update's nested continue_as_new recorded a step-count violation on this path (cleat#4694), and
// TestAQuotaRefusedCompletionRecordsNoStepCountViolation is the test that reads it.
func TestAQuotaRefusedCompletionSettlesBecauseTheContinuationWritesIt(t *testing.T) {
	st := durableStore()
	s, db := quotaRefusedSession(t, st)
	defer db.Close()
	dl, _ := durablePoll(t, s)
	if got := s.DurableCompleteUpdate(context.Background(), nil, dl.RequestID, `{"n":1}`, ""); got != 0 {
		t.Errorf("answered %d, want 0: the settle goes ahead", got)
	}
	if s.suspendErr == nil || s.suspendErr.Reason != "continue_as_new" {
		t.Fatalf("suspendErr = %v, want the continue-as-new", s.suspendErr)
	}
	if st.resolved["prom-1"] != `{"n":1}` {
		t.Errorf("the promise holds %q, want the handler's value", st.resolved["prom-1"])
	}
	var types []EventType
	for _, ev := range s.history {
		types = append(types, ev.EventType)
	}
	if len(types) < 3 || types[1] != EventTypeUpdateCompleted || types[2] != EventTypeContinueAsNew {
		t.Errorf("history types = %v, want update_received, update_completed, continue_as_new", types)
	}
}

// Test 6, a CONTROL (green on the base): with per-step flush off nothing is attempted, and the update settles at once.
func TestWithPerStepFlushOffAnUpdateSettlesAtOnce(t *testing.T) {
	st := durableStore()
	s := durableSession(t, st, nil, []EventRecord{receivedRecord(durableTestInfo)}, WithNoPerStepFlush(true))
	dl, _ := durablePoll(t, s)
	if got := s.DurableCompleteUpdate(context.Background(), nil, dl.RequestID, `{"n":1}`, ""); got != 0 {
		t.Errorf("answered %d, want 0", got)
	}
	if st.resolved["prom-1"] != `{"n":1}` || len(st.completes) != 1 {
		t.Errorf("resolved=%v completes=%v; want one settle", st.resolved, st.completes)
	}
}

// Test 8, pins choice (a): a replayed completion whose settle is refused for good leaves the request pending. It is neither rejected (that would contradict a history that
// records the completion) nor delivered again. The cost, recorded in the PR: the caller is not answered until the run ends, when the terminal sweep rejects the request.
func TestAReplayedCompletionWhoseSettleFailsLeavesTheRequestPending(t *testing.T) {
	st := durableStore()
	st.completeErr = func(_, errMsg string) error {
		if errMsg == "" {
			return errors.New("settle refused (injected)")
		}
		return nil
	}
	s, got := replayCompletion(t, st, updateRequestKey(durableTestInfo), `{"n":1}`, "")
	if got != 0 {
		t.Errorf("answered %d, want 0", got)
	}
	st.mu.Lock()
	if len(st.rejected) != 0 || len(st.resolved) != 0 {
		t.Errorf("rejected=%v resolved=%v; want neither: the request stays pending", st.rejected, st.resolved)
	}
	for _, c := range st.completes {
		if c.ErrMsg != "" {
			t.Errorf("a failure was written (%q): the completion is in history, so the update must not be failed", c.ErrMsg)
		}
	}
	if len(st.pending) != 1 {
		t.Errorf("pending = %v, want the request still pending", st.pending)
	}
	st.mu.Unlock()
	if freshPollDelivers(t, s, st, durableTestInfo) {
		t.Error("the request was delivered again at the frontier")
	}
}

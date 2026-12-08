package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestCompactionPreservesErrNonRetryable is the regression test for S4a: a
// call event's non-retryable classification must survive a compaction
// round-trip, or a compacted-region call that was originally classified
// non-retryable replays as retryable (durablecalls.go replayCall reads
// rec.ErrNonRetryable to pick the replay classification -- see
// recordedFailureCode).
func TestCompactionPreservesErrNonRetryable(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op",
			Request: `{}`, Err: "bad request", ErrNonRetryable: true},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "op2",
			Request: `{}`, Err: "connection reset", ErrNonRetryable: false},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	reconstructed := buildFullHistoryFromCompaction(nil, cs)
	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d reconstructed events, got %d", len(events), len(reconstructed))
	}

	if !reconstructed[0].ErrNonRetryable {
		t.Errorf("event 0: ErrNonRetryable lost in compaction round-trip: got false, want true "+
			"(original event: %+v)", events[0])
	}
	if reconstructed[1].ErrNonRetryable {
		t.Errorf("event 1: ErrNonRetryable round-trip: got true, want false")
	}
}

// TestPluginCallCompactionRoundTrip verifies that plugin_call and
// plugin_call_stream_chunk events survive a compaction round-trip.
func TestPluginCallCompactionRoundTrip(t *testing.T) {
	events := []EventRecord{
		{
			Step:         0,
			EventType:    EventTypePluginCall,
			PluginName:   "test-plugin",
			PluginFunc:   "DoSomething",
			PluginInput:  `{"key":"value"}`,
			PluginOutput: `{"result":"ok"}`,
			PluginError:  "",
		},
		{
			Step:         1,
			EventType:    EventTypePluginCallStreamChunk,
			PluginName:   "test-plugin",
			PluginFunc:   "DoSomething",
			PluginInput:  `{"key":"value"}`,
			PluginOutput: `{"chunk":1}`,
			PluginError:  "",
		},
		{
			Step:         2,
			EventType:    EventTypePluginCallStreamChunk,
			PluginName:   "test-plugin",
			PluginFunc:   "DoSomething",
			PluginInput:  `{"key":"value"}`,
			PluginOutput: `{"chunk":2,"finish":true}`,
			PluginError:  "",
		},
		{
			Step:         3,
			EventType:    EventTypePluginCall,
			PluginName:   "test-plugin",
			PluginFunc:   "GetObject",
			PluginInput:  `{"bucket":"x","key":"y"}`,
			PluginOutput: "",
			PluginError:  "not found",
		},
	}

	// Compact at every possible split point and verify round-trip.
	for split := 1; split <= len(events); split++ {
		compacted := events[:split]
		tail := events[split:]

		cs, extractErr := extractCompactionState(compacted)
		if extractErr != nil {
			t.Fatalf("extractCompactionState: %v", extractErr)
		}
		reconstructed := buildFullHistoryFromCompaction(tail, cs)

		if len(reconstructed) != len(events) {
			t.Errorf("split=%d: length mismatch: got %d events, want %d",
				split, len(reconstructed), len(events))
			continue
		}

		for i := range events {
			if !eventFieldsMatch(events[i], reconstructed[i]) {
				t.Errorf("split=%d: event %d (%s) mismatch", split, i, events[i].EventType)
				dumpEventDiff(t, events[i], reconstructed[i])
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Compaction unit tests (pure functions, no DB needed)
// ---------------------------------------------------------------------------

// TestCompactionBelowThreshold verifies that extractCompactionState handles a
// small number of events correctly and buildFullHistoryFromCompaction
// reconstructs them faithfully. The threshold logic is in
// CompactWorkflowHistory (store-level), so here we test the pure functions.
func TestCompactionBelowThreshold(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op1", Request: `{}`, Response: `{"ok":true}`},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "op2", Request: `{}`, Response: `{"ok":true}`},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "op3", Request: `{}`, Response: `{"ok":true}`},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if cs == nil {
		t.Fatal("expected non-nil CompactionState")
	}
	if cs.CompactedStep != 3 {
		t.Errorf("expected CompactedStep=3, got %d", cs.CompactedStep)
	}
	if len(cs.Events) != 3 {
		t.Fatalf("expected 3 compacted events, got %d", len(cs.Events))
	}

	reconstructed := buildFullHistoryFromCompaction(nil, cs)
	if len(reconstructed) != 3 {
		t.Fatalf("expected 3 reconstructed events, got %d", len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d mismatch", i)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// TestCompactionAboveThreshold verifies that a large set of events is
// correctly compacted and reconstructed with the same semantics used by
// CompactWorkflowHistory (keep the most recent threshold/2 as tail).
func TestCompactionAboveThreshold(t *testing.T) {
	threshold := 10
	nEvents := 25
	events := make([]EventRecord, nEvents)
	for i := 0; i < nEvents; i++ {
		events[i] = EventRecord{
			Step:      i,
			EventType: EventTypeCall,
			Service:   "svc",
			Op:        fmt.Sprintf("op%d", i),
			Request:   `{}`,
			Response:  fmt.Sprintf(`{"step":%d}`, i),
		}
	}

	// Simulate logic from CompactWorkflowHistory:
	// If len > threshold, keepStep = len - threshold/2
	keepStep := nEvents - threshold/2
	if keepStep < 0 {
		keepStep = 0
	}
	compacted := events[:keepStep]
	tail := events[keepStep:]

	cs, extractErr := extractCompactionState(compacted)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.Events) != keepStep {
		t.Fatalf("expected %d compacted events, got %d", keepStep, len(cs.Events))
	}

	reconstructed := buildFullHistoryFromCompaction(tail, cs)
	if len(reconstructed) != nEvents {
		t.Fatalf("expected %d events, got %d", nEvents, len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d mismatch", i)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// TestCompactionPreservesRecentEvents verifies that the tail (most recent
// events) survives compaction untouched — they are passed through directly
// without being transformed into CompactedEvent and back.
func TestCompactionPreservesRecentEvents(t *testing.T) {
	nEvents := 15
	tailSize := 5

	events := make([]EventRecord, nEvents)
	for i := 0; i < nEvents; i++ {
		events[i] = EventRecord{
			Step:      i,
			EventType: EventTypeCall,
			Service:   "svc",
			Op:        fmt.Sprintf("op%d", i),
			Request:   fmt.Sprintf(`{"req":%d}`, i),
			Response:  fmt.Sprintf(`{"step":%d}`, i),
		}
	}

	compacted := events[:nEvents-tailSize]
	tail := events[nEvents-tailSize:]

	cs, extractErr := extractCompactionState(compacted)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	reconstructed := buildFullHistoryFromCompaction(tail, cs)

	// The tail events should be identical objects (not reconstructed from JSON).
	for i, te := range tail {
		if reconstructed[len(compacted)+i].Response != te.Response {
			t.Errorf("tail event %d response: expected %q, got %q",
				i, te.Response, reconstructed[len(compacted)+i].Response)
		}
	}
}

// TestCompactionOfCompletedWorkflow verifies that all events of a completed
// workflow can be compacted (no tail) and the reconstructed history is
// faithful.
func TestCompactionOfCompletedWorkflow(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "start", Request: `{}`, Response: `{"id":"1"}`},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "process", Request: `{}`, Response: `{"done":true}`},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "finish", Request: `{}`, Response: `{"ok":true}`},
		{Step: 3, EventType: EventTypeCall},
		{Step: 4, EventType: EventTypeSignalReceived, SignalName: "payment", SignalPayload: `{"paid":true}`},
		{Step: 5, EventType: EventTypeDefer, DeferID: "defer-0", DeferDescription: "cleanup"},
	}

	// Full compaction: all events are compacted, tail is nil.
	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if cs.CompactedStep != len(events) {
		t.Errorf("expected CompactedStep=%d, got %d", len(events), cs.CompactedStep)
	}

	reconstructed := buildFullHistoryFromCompaction(nil, cs)
	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d (%s) mismatch", i, events[i].EventType)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// TestCompactionOfRunningWorkflow verifies that only old events are compacted
// while recent events (the tail) remain as full EventRecords. This simulates
// a running workflow where the DB still has recent events as rows while old
// ones have been collapsed into CompactionState.
func TestCompactionOfRunningWorkflow(t *testing.T) {
	// Simulate a running workflow with steps: call*5, sleep, await_signals
	oldEvents := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "start", Request: `{}`, Response: `{"id":"1"}`},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "prepare", Request: `{}`, Response: `{"done":true}`},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "process", Request: `{}`, Response: `{"ok":true}`},
		{Step: 3, EventType: EventTypeCall},
	}
	recentEvents := []EventRecord{
		{Step: 4, EventType: EventTypeAwaitSignals, SignalNames: "payment,approval", TimeoutMs: 60000},
		{Step: 5, EventType: EventTypeSignalReceived, SignalName: "payment", SignalPayload: `{"paid":true}`},
	}

	cs, extractErr := extractCompactionState(oldEvents)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	reconstructed := buildFullHistoryFromCompaction(recentEvents, cs)

	expectedLen := len(oldEvents) + len(recentEvents)
	if len(reconstructed) != expectedLen {
		t.Fatalf("expected %d events, got %d", expectedLen, len(reconstructed))
	}

	// Verify old events match.
	for i := range oldEvents {
		if !eventFieldsMatch(oldEvents[i], reconstructed[i]) {
			t.Errorf("old event %d mismatch", i)
			dumpEventDiff(t, oldEvents[i], reconstructed[i])
		}
	}

	// Verify recent events are preserved (passed through directly).
	for i := range recentEvents {
		idx := len(oldEvents) + i
		if reconstructed[idx].SignalName != recentEvents[i].SignalName {
			t.Errorf("recent event %d signal name: expected %q, got %q",
				i, recentEvents[i].SignalName, reconstructed[idx].SignalName)
		}
	}
}

// TestCompactionRoundTripThenReplay verifies the full round-trip: extract
// compaction state from events, then reconstruct the full history, then
// verify that the reconstruction matches the original exactly for all
// supported event types.
func TestCompactionRoundTripThenReplay(t *testing.T) {
	// Include all supported event types to exercise every branch of
	// extractCompactionState and buildFullHistoryFromCompaction. Every field
	// that has a legitimate non-zero value for its event type is given one
	// here (rather than left at the Go zero value) precisely because the
	// comparator (eventFieldsMatch) is now reflection-based and checks every
	// field: a field left at zero can round-trip "successfully" through a
	// broken mapping for the trivial reason that zero equals zero. TimestampMs
	// (S4c), ErrNonRetryable (S4a), NewVersion, StreamChunkIndex/StreamFinish,
	// StateKeys, and ParentWorkflowID/ParentClosePolicy were all added to
	// CompactedEvent in the same change that made this comparator
	// reflection-based; see compaction.go's CompactedEvent field docs for why
	// each one matters to replay.
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, TimestampMs: 1000, Service: "svc", Op: "do", Request: `{}`, Response: `{"ok":true}`},
		{Step: 1, EventType: EventTypeCall, TimestampMs: 2000, Service: "svc", Op: "fail", Request: `{}`, Response: ``, Err: "connection reset", ErrNonRetryable: false},
		{Step: 2, EventType: EventTypeCall, TimestampMs: 2500, Service: "svc", Op: "fail-hard", Request: `{}`, Err: "bad request", ErrNonRetryable: true},
		{Step: 3, EventType: EventTypeCall},
		{Step: 4, EventType: EventTypeAwaitSignals, SignalNames: "sig1,sig2", TimeoutMs: 10000},
		{Step: 5, EventType: EventTypeSignalReceived, SignalName: "sig1", SignalPayload: `{"data":"hello"}`},
		{Step: 6, EventType: EventTypeDefer, DeferID: "defer-0", DeferDescription: "cleanup DB"},
		{Step: 7, EventType: EventTypeChildWorkflow, ChildName: "child-wf", ChildInput: `{"x":1}`, RunID: "run-001",
			ParentWorkflowID: "parent-wf-1", ParentClosePolicy: "TERMINATE"},
		{Step: 8, EventType: EventTypeAwaitChild, RunID: "run-001", Response: `{"result":"done"}`},
		{Step: 9, EventType: EventTypeAwaitChild, RunID: "run-002", Err: "child failed"},
		{Step: 10, EventType: EventTypeContinueAsNew, NewInput: `{"restart":true}`, NewVersion: 3},
		{Step: 11, EventType: EventTypeHeartbeat, Service: "svc", Op: "long-op"},
		{Step: 12, EventType: EventTypeAwaitAllChildren, Response: `[{"run_id":"c1","result":"ok"}]`},
		{Step: 13, EventType: EventTypePluginCall, PluginName: "p", PluginFunc: "f",
			PluginInput: `{"x":1}`, PluginOutput: `{"result":"ok"}`, PluginError: ""},
		{Step: 14, EventType: EventTypePluginCall, PluginName: "p", PluginFunc: "g",
			PluginInput: `{}`, PluginOutput: ``, PluginError: "not found"},
		{Step: 15, EventType: EventTypeCreatePromise, PromiseName: "prom-1", PromiseID: "pid-001"},
		{Step: 16, EventType: EventTypeAwaitPromise, PromiseID: "pid-001"},
		{Step: 17, EventType: EventTypePromiseResolved, PromiseID: "pid-001", PromiseResult: `{"status":"ok"}`},
		{Step: 18, EventType: EventTypePromiseRejected, PromiseID: "pid-002", PromiseError: "card declined"},
		{Step: 19, EventType: EventTypeUpdateHandler, UpdateHandlerName: "update-shipping"},
		{Step: 20, EventType: EventTypeStateMutation, StateKey: "count", StateValue: "3", StateDelta: 1, StateOp: "increment"},
		{Step: 21, EventType: EventTypeStateMutation, StateKey: "order:", StateOp: "list", StateKeys: `["order:1","order:2"]`},
		{Step: 22, EventType: EventTypeRunDetached},
		{Step: 23, EventType: EventTypeAcquireLock, LockKey: "my-lock", LockTTLMs: 30000, LockAcquired: 1},
		{Step: 24, EventType: EventTypeReleaseLock, LockKey: "my-lock"},
		{Step: 25, EventType: EventTypeScopeAcquired, ScopeKey: "vo:order:123:"},
		{Step: 26, EventType: EventTypePluginCallStreamChunk,
			PluginName: "p", PluginFunc: "f", PluginOutput: `{"chunk":1}`, StreamChunkIndex: 3, StreamFinish: true},
		{Step: 27, EventType: EventTypeFetch, FetchMethod: "POST", FetchURL: "https://example.com/x",
			FetchHeaders: `{"Authorization":"..."}`, FetchBody: `{"q":1}`, FetchResponse: `{"status":200}`},
		{Step: 28, EventType: EventTypeDurableLog, Message: "hello", LogLevel: "info", LogKV: "key=val"},
		{Step: 29, EventType: EventTypeDurableSend, Service: "svc", Op: "notify", Request: `{"x":1}`},
		{Step: 30, EventType: EventTypeDurableScheduleInvoke, Service: "svc", Op: "notify-later", Request: `{"x":1}`, DurationMs: 5000},
		{Step: 31, EventType: EventTypeScheduleCron, CronWorkflowName: "cleanup", CronExpr: "0 0 * * *",
			CronTimezone: "UTC", CronInput: `{}`, CronScheduleID: "sched-1", CronResult: `{"ok":true}`},
		{Step: 32, EventType: EventTypeDeleteCron, CronScheduleID: "sched-1"},
		{Step: 33, EventType: EventTypeListCrons, CronResult: `["sched-1"]`},
		// cleat#4691: the reason the guest was told, and which poll at its step position it was (ordinal 0 is the other, absent, form).
		{Step: 34, EventType: EventTypeCancellationObserved, Response: "stop", CancelPollOrdinal: 2},
		{Step: 35, EventType: EventTypeCancellationObserved, Response: ""},
	}

	// Compact all events (simulating a fully compacted workflow) and reconstruct.
	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.Events) != len(events) {
		t.Fatalf("expected %d compacted events, got %d", len(events), len(cs.Events))
	}

	reconstructed := buildFullHistoryFromCompaction(nil, cs)
	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d reconstructed events, got %d", len(events), len(reconstructed))
	}

	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d (%s) round-trip mismatch", i, events[i].EventType)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// ---------------------------------------------------------------------------
// CompactWorkflowHistory tests (store-level)
// ---------------------------------------------------------------------------

// mockCompactStore implements WorkflowStore for testing CompactWorkflowHistory.
type mockCompactStore struct {
	events            []EventRecord
	loadErr           error
	compactErr        error
	compactWorkflowID string
	compactState      []byte
	compactStep       int
	keepStep          int
	loadCount         int
	compactCount      int
	// For LoadCompactionState tests.
	loadCompactionStateResult *CompactionState
	loadCompactionStateErr    error
}

func (m *mockCompactStore) LoadEventHistory(ctx context.Context, workflowID string) ([]EventRecord, error) {
	m.loadCount++
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	return m.events, nil
}

func (m *mockCompactStore) IsHistorySwept(ctx context.Context, workflowID string) (bool, error) {
	return false, nil
}

func (m *mockCompactStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	m.compactCount++
	m.compactWorkflowID = workflowID
	m.compactState = compactionState
	m.compactStep = compactionStep
	m.keepStep = keepStep
	return m.compactErr
}

// satisfy the rest of the WorkflowStore interface with no-ops.
func (m *mockCompactStore) ClaimWorkflow(ctx context.Context, workerID string) (*WorkflowInstance, error) {
	return nil, nil
}
func (m *mockCompactStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	return nil, nil
}

// CountRunnableWorkflows: a double, so the honest answer is "I do not know".
// Zero is what a store with nothing runnable returns, and the caller treats the
// number as a floor, so a double reporting 0 never claims work exists that does
// not. See IMPROVEMENT-PLAN 3.250.
func (m *mockCompactStore) CountRunnableWorkflows(_ context.Context) (int, error) { return 0, nil }
func (m *mockCompactStore) ClaimStickyWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	return nil, nil
}
func (m *mockCompactStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {
	return nil
}
func (m *mockCompactStore) AppendEventHistoryBatch(ctx context.Context, workflowID string, recs []EventRecord) error {
	return nil
}
func (m *mockCompactStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	return nil, nil
}
func (m *mockCompactStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	return nil, nil
}
func (m *mockCompactStore) Heartbeat(ctx context.Context, workflowID, workerID string, _ int64) (bool, error) {
	return false, nil
}
func (m *mockCompactStore) CompleteWorkflow(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	return nil
}
func (m *mockCompactStore) FailWorkflow(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	return nil
}
func (m *mockCompactStore) ReleaseWorkflow(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	return nil
}
func (m *mockCompactStore) RequestCancellation(ctx context.Context, workflowID, reason string) error {
	return nil
}
func (m *mockCompactStore) CheckCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	return false, "", nil
}
func (m *mockCompactStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	return nil
}
func (m *mockCompactStore) ConsumeSignal(ctx context.Context, workflowID string, id int64) error {
	return nil
}
func (m *mockCompactStore) StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
	return "", false, nil
}
func (m *mockCompactStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	return "", nil
}
func (m *mockCompactStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
	return m.StartChildWorkflow(ctx, parentID, defName, inputJSON, defVersion, parentClosePolicy, priority)
}
func (m *mockCompactStore) GetChildResult(ctx context.Context, runID string) (ChildOutcome, error) {
	return ChildOutcome{}, nil
}
func (m *mockCompactStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	return "", nil
}

func (m *mockCompactStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	return map[string]string{}, nil
}
func (m *mockCompactStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	return nil, nil
}

// GetWorkflowByID returns a row rather than nil, because CompactWorkflowHistory
// reads it to resolve the definition's max_history_length (cleat#889) and
// treats nil as "deleted between candidate selection and now" -- a legitimate
// production race, and a wrong answer for a mock whose whole premise is that
// the workflow is there. LoadWorkflowConfig below returns 0, so every existing
// test in this file keeps comparing against the global threshold exactly as
// before.
func (m *mockCompactStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	return &WorkflowInstance{ID: id, DefName: "mock-wf", DefVersion: 1, Status: "running"}, nil
}
func (m *mockCompactStore) GetTerminalRun(ctx context.Context, id string) (*WorkflowInstance, error) {
	return nil, nil
}
func (m *mockCompactStore) CreateSchedule(ctx context.Context, s Schedule) error  { return nil }
func (m *mockCompactStore) ListSchedules(ctx context.Context) ([]Schedule, error) { return nil, nil }
func (m *mockCompactStore) DeleteSchedule(ctx context.Context, name string) error { return nil }
func (m *mockCompactStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	return nil
}
func (m *mockCompactStore) GetDueSchedules(ctx context.Context) ([]Schedule, error) { return nil, nil }
func (m *mockCompactStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	return true, nil
}
func (m *mockCompactStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	return nil, nil
}
func (m *mockCompactStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	return nil
}
func (m *mockCompactStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	return nil, nil
}
func (m *mockCompactStore) LoadCompactionState(ctx context.Context, workflowID string) (*CompactionState, error) {
	if m.loadCompactionStateErr != nil {
		return nil, m.loadCompactionStateErr
	}
	if m.loadCompactionStateResult != nil {
		return m.loadCompactionStateResult, nil
	}
	return nil, nil
}
func (m *mockCompactStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	return nil
}
func (m *mockCompactStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	return nil
}
func (m *mockCompactStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	return nil
}
func (m *mockCompactStore) GetPromise(ctx context.Context, workflowID, promiseID string) (string, string, string, error) {
	return "", "", "", nil
}
func (m *mockCompactStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	return nil, nil
}
func (m *mockCompactStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	return nil
}
func (m *mockCompactStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	return nil, nil
}
func (m *mockCompactStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	return nil
}
func (m *mockCompactStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	return false, nil
}
func (m *mockCompactStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	return true, nil
}
func (m *mockCompactStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	return nil
}
func (m *mockCompactStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	return nil
}
func (m *mockCompactStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	return nil
}
func (m *mockCompactStore) DeployWorkflowDef(ctx context.Context, def *WorkflowDef) error { return nil }
func (m *mockCompactStore) ListWorkflowDefs(ctx context.Context, name string) ([]WorkflowDef, error) {
	return nil, nil
}
func (m *mockCompactStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	return nil, nil
}
func (m *mockCompactStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	return uuid.Nil, nil
}
func (m *mockCompactStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	return nil
}
func (m *mockCompactStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	return nil
}
func (m *mockCompactStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	return nil, nil
}
func (m *mockCompactStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	return nil
}
func (m *mockCompactStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	return nil, nil
}
func (m *mockCompactStore) LoadMemoryStats(ctx context.Context) ([]WorkflowMemoryStats, error) {
	return nil, nil
}
func (m *mockCompactStore) QueueDepth(ctx context.Context) (int64, error) { return 0, nil }
func (m *mockCompactStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockCompactStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) ContinueAsNew(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	return "", nil
}
func (m *mockCompactStore) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	return nil
}

// PublishQueryState: the test double writes nothing and reports no fence loss (cleat#4162); a test that needs otherwise overrides it on its own type.
func (m *mockCompactStore) PublishQueryState(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	return nil
}
func (m *mockCompactStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return nil
}

func (m *mockCompactStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return nil
}
func (m *mockCompactStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) CountExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockCompactStore) CountExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockCompactStore) CountDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockCompactStore) CountCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockCompactStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}
func (m *mockCompactStore) StreamEventHistory(ctx context.Context, workflowID string, pageSize int) (<-chan EventRecord, <-chan error) {
	eventCh := make(chan EventRecord)
	errCh := make(chan error, 1)
	close(eventCh)
	close(errCh)
	return eventCh, errCh
}

func TestCompactWorkflowHistory_EmptyHistory(t *testing.T) {
	// Empty event history should not trigger compaction.
	store := &mockCompactStore{events: []EventRecord{}}
	err := CompactWorkflowHistory(context.Background(), store, "wf-001", DefaultCompactionThreshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.loadCount != 1 {
		t.Errorf("expected 1 LoadEventHistory call, got %d", store.loadCount)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 CompactHistory calls for empty history, got %d", store.compactCount)
	}
}

func TestCompactWorkflowHistory_SingleEvent(t *testing.T) {
	// Single event below threshold — should not compact.
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op", Request: `{}`, Response: `{"ok":true}`},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-002", DefaultCompactionThreshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 CompactHistory calls for single event, got %d", store.compactCount)
	}
}

func TestCompactWorkflowHistory_BelowThreshold(t *testing.T) {
	// DefaultCompactionThreshold=1000 events — below threshold should not compact.
	events := make([]EventRecord, 500)
	for i := 0; i < 500; i++ {
		events[i] = EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i)}
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-003", DefaultCompactionThreshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 CompactHistory calls for 500 events (below %d), got %d", DefaultCompactionThreshold, store.compactCount)
	}
}

func TestCompactWorkflowHistory_AboveThreshold(t *testing.T) {
	// 1500 events with threshold=1000 → should compact (1500 > 1000).
	// keepStep = len - threshold/2 = 1500 - 500 = 1000.
	// compactedStep = keepStep = 1000.
	threshold := 1000
	nEvents := 1500
	events := make([]EventRecord, nEvents)
	for i := 0; i < nEvents; i++ {
		events[i] = EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i)}
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-004", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if store.loadCount != 1 {
		t.Errorf("expected 1 LoadEventHistory call, got %d", store.loadCount)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 CompactHistory call, got %d", store.compactCount)
	}

	// Verify compaction parameters.
	expectedKeepStep := nEvents - threshold/2 // 1500 - 500 = 1000
	if store.keepStep != expectedKeepStep {
		t.Errorf("expected keepStep=%d, got %d", expectedKeepStep, store.keepStep)
	}
	if store.compactStep != expectedKeepStep {
		t.Errorf("expected compactStep=%d, got %d", expectedKeepStep, store.compactStep)
	}
	if store.compactWorkflowID != "wf-004" {
		t.Errorf("expected workflowID wf-004, got %q", store.compactWorkflowID)
	}
	if store.compactState == nil {
		t.Fatal("expected non-nil compaction state")
	}
}

// TestCompactionWithOpenChildrenAndTail verifies that child workflows still
// running survive compaction correctly through the full CompactWorkflowHistory
// path, and that tail events are excluded from the compaction state.
func TestCompactionWithOpenChildrenAndTail(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
		{Step: 2, EventType: EventTypeAwaitChild, RunID: "run-a", Response: `{"ok":true}`},
		{Step: 3, EventType: EventTypeCall, Service: "svc", Op: "continue"},
		{Step: 4, EventType: EventTypeCall, Service: "svc", Op: "finalize"},
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-open-children", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	// keepStep = 5 - 1 = 4, so steps 0,1,2,3 are compacted, step 4 is tail.
	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal compaction state: %v", err)
	}

	// Steps 0-3 are compacted → 4 compacted events.
	if len(cs.Events) != 4 {
		t.Errorf("expected 4 compacted events, got %d", len(cs.Events))
	}

	// Only child-b should be open (child-a was completed by step 2).
	if len(cs.OpenChildren) != 1 {
		t.Fatalf("expected 1 open child, got %d", len(cs.OpenChildren))
	}
	if cs.OpenChildren[0].RunID != "run-b" {
		t.Errorf("expected open child run-b, got %s", cs.OpenChildren[0].RunID)
	}
	if cs.OpenChildren[0].Name != "child-b" {
		t.Errorf("expected open child name child-b, got %s", cs.OpenChildren[0].Name)
	}

	// Verify reconstruction produces the full history.
	tail := events[store.keepStep:]
	reconstructed := buildFullHistoryFromCompaction(tail, &cs)
	if len(reconstructed) != len(events) {
		t.Errorf("expected %d reconstructed events, got %d", len(events), len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d mismatch", i)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// TestCompactWorkflowHistory_ThresholdExactlyAtBoundary verifies that exactly
// threshold events do NOT trigger compaction, confirming the boundary condition
// in CompactWorkflowHistory with a clean small threshold value.
func TestCompactWorkflowHistory_ThresholdExactlyAtBoundary(t *testing.T) {
	threshold := 5
	events := make([]EventRecord, threshold)
	for i := 0; i < threshold; i++ {
		events[i] = EventRecord{
			Step: i, EventType: EventTypeCall,
			Service: "svc", Op: fmt.Sprintf("op%d", i),
		}
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-threshold-exact", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 compactions at exact threshold (%d events, threshold=%d), got %d",
			len(events), threshold, store.compactCount)
	}
}

// TestLoadCompactionStateNonExistentWorkflow verifies that calling
// LoadCompactionState for a workflow that has never been compacted returns
// nil without error.
func TestLoadCompactionStateNonExistentWorkflow(t *testing.T) {
	store := &mockCompactStore{}
	cs, err := store.LoadCompactionState(context.Background(), "non-existent-workflow")
	if err != nil {
		t.Fatalf("LoadCompactionState: expected no error, got %v", err)
	}
	if cs != nil {
		t.Fatal("expected nil CompactionState for non-existent workflow")
	}

	// Also verify that a workflow with a valid compaction state returns it.
	validState := &CompactionState{
		Version:       1,
		CompactedStep: 10,
		Events: []CompactedEvent{
			{Type: EventCodeCall, Service: "svc", Op: "op1"},
		},
	}
	store2 := &mockCompactStore{loadCompactionStateResult: validState}
	cs2, err2 := store2.LoadCompactionState(context.Background(), "existent-workflow")
	if err2 != nil {
		t.Fatalf("LoadCompactionState: expected no error, got %v", err2)
	}
	if cs2 == nil {
		t.Fatal("expected non-nil CompactionState for existent workflow")
	}
	if cs2.Version != 1 {
		t.Errorf("expected version 1, got %d", cs2.Version)
	}
	if cs2.CompactedStep != 10 {
		t.Errorf("expected compacted step 10, got %d", cs2.CompactedStep)
	}
	if len(cs2.Events) != 1 {
		t.Errorf("expected 1 compacted event, got %d", len(cs2.Events))
	}

	// Verify LoadCompactionState error propagation.
	store3 := &mockCompactStore{loadCompactionStateErr: fmt.Errorf("db error")}
	cs3, err3 := store3.LoadCompactionState(context.Background(), "error-workflow")
	if err3 == nil {
		t.Fatal("expected error from LoadCompactionState, got nil")
	}
	if cs3 != nil {
		t.Fatal("expected nil CompactionState on error")
	}
}

func TestCompactWorkflowHistory_LoadError(t *testing.T) {
	// LoadEventHistory returns error → should propagate.
	store := &mockCompactStore{loadErr: fmt.Errorf("db error")}
	err := CompactWorkflowHistory(context.Background(), store, "wf-005", DefaultCompactionThreshold, nil)
	if err == nil {
		t.Fatal("expected error from LoadEventHistory, got nil")
	}
}

func TestCompactWorkflowHistory_CompactError(t *testing.T) {
	// CompactHistory returns error → should propagate.
	nEvents := 1500
	events := make([]EventRecord, nEvents)
	for i := 0; i < nEvents; i++ {
		events[i] = EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i)}
	}
	store := &mockCompactStore{events: events, compactErr: fmt.Errorf("store error")}
	err := CompactWorkflowHistory(context.Background(), store, "wf-006", 1000, nil)
	if err == nil {
		t.Fatal("expected error from CompactHistory, got nil")
	}
}

func TestCompactWorkflowHistory_ExactThreshold(t *testing.T) {
	// Exactly threshold events should NOT compact (len <= threshold).
	n := DefaultCompactionThreshold
	events := make([]EventRecord, n)
	for i := 0; i < n; i++ {
		events[i] = EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i)}
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-007", DefaultCompactionThreshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 compactions at threshold boundary, got %d", store.compactCount)
	}
}

func TestCompactWorkflowHistory_CompactAll(t *testing.T) {
	// Very small threshold so every event triggers compaction.
	// CompactWorkflowHistory keeps the most recent threshold/2 events.
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op1"},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "op2"},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "op3"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-008", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}
	// keepStep = len - threshold/2 = 3 - 1 = 2
	expectedKeepStep := len(events) - threshold/2
	if store.keepStep != expectedKeepStep {
		t.Errorf("expected keepStep=%d, got %d", expectedKeepStep, store.keepStep)
	}
}

func TestCompactWorkflowHistory_MultipleEventTypes(t *testing.T) {
	// Mixed event types to exercise extractCompactionState in the compaction path.
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "start", Request: `{}`, Response: `{"ok":true}`},
		{Step: 1, EventType: EventTypeCall},
		{Step: 2, EventType: EventTypeSignalReceived, SignalName: "payment", SignalPayload: `{"paid":true}`},
		{Step: 3, EventType: EventTypeAwaitSignals, SignalNames: "payment", TimeoutMs: 30000},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-009", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}
	// Verify that the compaction state is valid JSON.
	if len(store.compactState) == 0 {
		t.Fatal("expected non-empty compaction state")
	}
	// Parse and verify basic structure.
	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("compaction state is not valid JSON: %v", err)
	}
	if cs.Version != 1 {
		t.Errorf("expected compaction state version 1, got %d", cs.Version)
	}
}

func TestCompactWorkflowHistory_ExactThresholdPlusOne(t *testing.T) {
	// threshold + 1 events → should compact (len > threshold).
	threshold := 10
	events := make([]EventRecord, threshold+1)
	for i := 0; i < threshold+1; i++ {
		events[i] = EventRecord{Step: i, EventType: EventTypeCall, Service: "svc", Op: fmt.Sprintf("op%d", i)}
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-010", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if store.compactCount != 1 {
		t.Errorf("expected 1 compaction for threshold+1 events, got %d", store.compactCount)
	}
	// keepStep = len - threshold/2 = 11 - 5 = 6
	expectedKeepStep := (threshold + 1) - threshold/2
	if store.keepStep != expectedKeepStep {
		t.Errorf("expected keepStep=%d, got %d", expectedKeepStep, store.keepStep)
	}
}

func TestCompactWorkflowHistory_VerifyCompactionStateContent(t *testing.T) {
	// Verify the compaction state JSON contains the expected fields.
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op1", Request: `{}`, Response: `{"ok":true}`},
		{Step: 1, EventType: EventTypeAwaitSignals, TimeoutMs: 1000},
		{Step: 2, EventType: EventTypeDefer, DeferID: "d1", DeferDescription: "cleanup"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-011", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Steps 0..1 are compacted (keepStep = 3 - 1 = 2), step 2 is tail.
	expectedCompactedStep := len(events) - threshold/2 // 3 - 1 = 2
	if cs.CompactedStep != expectedCompactedStep {
		t.Errorf("expected CompactedStep=%d, got %d", expectedCompactedStep, cs.CompactedStep)
	}
	if len(cs.Events) != expectedCompactedStep {
		t.Errorf("expected %d compacted events, got %d", expectedCompactedStep, len(cs.Events))
	}

	// Check first event fields survived compaction.
	if cs.Events[0].Type != EventCodeCall {
		t.Errorf("expected EventCodeCall (%d), got %d", EventCodeCall, cs.Events[0].Type)
	}

	// Check second event.
	if cs.Events[1].Type != EventCodeAwaitSignals {
		t.Errorf("expected EventCodeAwaitSignals (%d), got %d", EventCodeAwaitSignals, cs.Events[1].Type)
	}
	if cs.Events[1].TimeoutMs != 1000 {
		t.Errorf("expected TimeoutMs=1000, got %d", cs.Events[1].TimeoutMs)
	}
}

func TestCompactWorkflowHistory_VerifyTailPreserved(t *testing.T) {
	// Verify that tail events are NOT included in compaction state.
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "old1"},
		{Step: 1, EventType: EventTypeCall, Service: "svc", Op: "old2"},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "recent1"},
		{Step: 3, EventType: EventTypeCall, Service: "svc", Op: "recent2"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-012", threshold, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// keepStep = 4 - 1 = 3, so steps 0,1,2 are compacted and step 3 is tail.
	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if len(cs.Events) != 3 {
		t.Errorf("expected 3 compacted events (steps 0,1,2), got %d", len(cs.Events))
	}
}

// ---------------------------------------------------------------------------
// Compaction state extraction edge cases
// ---------------------------------------------------------------------------

// TestExtractCompactionState_WithOpenChildren verifies that child workflows
// started but not completed are tracked as open children in compaction state.
func TestExtractCompactionState_WithOpenChildren(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.OpenChildren) != 2 {
		t.Fatalf("expected 2 open children, got %d", len(cs.OpenChildren))
	}

	foundA := false
	foundB := false
	for _, c := range cs.OpenChildren {
		if c.RunID == "run-a" && c.Name == "child-a" && c.Input == `{"x":1}` {
			foundA = true
		}
		if c.RunID == "run-b" && c.Name == "child-b" && c.Input == `{"y":2}` {
			foundB = true
		}
	}
	if !foundA {
		t.Error("child-a not found in open children")
	}
	if !foundB {
		t.Error("child-b not found in open children")
	}
}

// TestExtractCompactionState_OpenChildrenClosed verifies that children with
// matching await_child completion events are NOT included in open children.
func TestExtractCompactionState_OpenChildrenClosed(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
		{Step: 2, EventType: EventTypeAwaitChild, RunID: "run-a", Response: `{"ok":true}`},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.OpenChildren) != 1 {
		t.Fatalf("expected 1 open child (child-b), got %d", len(cs.OpenChildren))
	}
	if cs.OpenChildren[0].RunID != "run-b" {
		t.Errorf("expected open child run-b, got %s", cs.OpenChildren[0].RunID)
	}
}

// TestExtractCompactionState_AwaitAllChildrenResets verifies that an
// await_all_children event resets all open children.
func TestExtractCompactionState_AwaitAllChildrenResets(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{}`, RunID: "run-b"},
		{Step: 2, EventType: EventTypeAwaitAllChildren, Response: `[{"ok":true}]`},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.OpenChildren) != 0 {
		t.Errorf("expected 0 open children after await_all, got %d", len(cs.OpenChildren))
	}
}

// TestExtractCompactionState_WithPendingDefers verifies that defer events
// are tracked as pending defers in compaction state.
func TestExtractCompactionState_WithPendingDefers(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeDefer, DeferID: "d1", DeferDescription: "cleanup resources"},
		{Step: 1, EventType: EventTypeDefer, DeferID: "d2", DeferDescription: "close connection"},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.PendingDefers) != 2 {
		t.Fatalf("expected 2 pending defers, got %d", len(cs.PendingDefers))
	}

	found := make(map[string]bool)
	for _, d := range cs.PendingDefers {
		if d.ID == "d1" && d.Description == "cleanup resources" {
			found["d1"] = true
		}
		if d.ID == "d2" && d.Description == "close connection" {
			found["d2"] = true
		}
	}
	if !found["d1"] {
		t.Error("defer d1 not found in pending defers")
	}
	if !found["d2"] {
		t.Error("defer d2 not found in pending defers")
	}
}

// TestExtractCompactionState_SideEffectRoundTrip verifies that side_effect
// and scope_acquired events round-trip through compaction correctly.
// SideEffect is not covered by TestCompactionRoundTripThenReplay.
func TestExtractCompactionState_SideEffectRoundTrip(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeSideEffect, SideEffectResult: `{"random":42}`},
		{Step: 1, EventType: EventTypeScopeAcquired, ScopeKey: "vo:order:123"},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	reconstructed := buildFullHistoryFromCompaction(nil, cs)

	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(reconstructed))
	}

	// SideEffect fields are not stored in compacted form; verify behavior.
	if reconstructed[0].EventType != EventTypeSideEffect {
		t.Errorf("expected SideEffect event type, got %s", reconstructed[0].EventType)
	}

	// ScopeAcquired: ScopeKey should survive round-trip.
	if reconstructed[1].EventType != EventTypeScopeAcquired {
		t.Errorf("expected ScopeAcquired event type, got %s", reconstructed[1].EventType)
	}
	if reconstructed[1].ScopeKey != "vo:order:123" {
		t.Errorf("expected ScopeKey='vo:order:123', got %q", reconstructed[1].ScopeKey)
	}
}

// ---------------------------------------------------------------------------
// CompactWorkflowHistory store-level edge cases
// ---------------------------------------------------------------------------

// TestCompactWorkflowHistory_OpenChildrenInState verifies that the compaction
// state saved by CompactWorkflowHistory contains correct open children info.
func TestCompactWorkflowHistory_OpenChildrenInState(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
		{Step: 2, EventType: EventTypeAwaitChild, RunID: "run-a", Response: `{"ok":true}`},
		{Step: 3, EventType: EventTypeCall, Service: "svc", Op: "final"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-children", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// keepStep = 4 - 1 = 3, so steps 0,1,2 are compacted
	// Step 2 is await_child for run-a, so child-b should be the only open child
	if len(cs.OpenChildren) != 1 {
		t.Errorf("expected 1 open child (child-b), got %d", len(cs.OpenChildren))
	}
	if len(cs.Events) != 3 {
		t.Errorf("expected 3 events in state, got %d", len(cs.Events))
	}
}

// TestCompactWorkflowHistory_DefersInState verifies that defers are captured
// in the compaction state by CompactWorkflowHistory.
// TestCompactWorkflowHistoryWithSideEffects verifies that side_effect events
// survive compaction through CompactWorkflowHistory and are correctly
// reconstructed by buildFullHistoryFromCompaction.
func TestCompactWorkflowHistoryWithSideEffects(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "start", Request: `{}`, Response: `{"ok":true}`},
		{Step: 1, EventType: EventTypeSideEffect, SideEffectResult: `{"random":42,"nonce":"abc"}`},
		{Step: 2, EventType: EventTypeDefer, DeferID: "d1", DeferDescription: "cleanup"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-side", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal compaction state: %v", err)
	}

	// Verify the side_effect event is present in compacted events.
	foundSideEffect := false
	for _, e := range cs.Events {
		if e.Type == EventCodeSideEffect {
			foundSideEffect = true
			break
		}
	}
	if !foundSideEffect {
		t.Error("expected SideEffect event in compacted state")
	}

	// Verify full round-trip: reconstruct and compare with original.
	tail := events[store.keepStep:]
	reconstructed := buildFullHistoryFromCompaction(tail, &cs)
	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d (%s) mismatch after round-trip", i, events[i].EventType)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

// TestCompactWorkflowHistoryWithDefers verifies that defer events survive
// compaction through CompactWorkflowHistory and that the full round-trip
// (extract → compact → reconstruct) preserves all defer fields.
func TestCompactWorkflowHistoryWithDefers(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeDefer, DeferID: "d1", DeferDescription: "cleanup resources"},
		{Step: 1, EventType: EventTypeDefer, DeferID: "d2", DeferDescription: "close db connection"},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "work", Request: `{}`, Response: `{"ok":true}`},
		{Step: 3, EventType: EventTypeDefer, DeferID: "d3", DeferDescription: "notify completion"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-defers-roundtrip", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal compaction state: %v", err)
	}

	// keepStep = 4 - 1 = 3, so steps 0,1,2 are compacted, step 3 is tail.
	if store.keepStep != 3 {
		t.Fatalf("expected keepStep=3, got %d", store.keepStep)
	}
	if len(cs.Events) != 3 {
		t.Errorf("expected 3 compacted events, got %d", len(cs.Events))
	}

	// Verify that both defers (d1, d2) are in the PendingDefers list.
	deferIDs := make(map[string]bool)
	for _, d := range cs.PendingDefers {
		deferIDs[d.ID] = true
	}
	if !deferIDs["d1"] {
		t.Error("defer d1 not found in PendingDefers")
	}
	if !deferIDs["d2"] {
		t.Error("defer d2 not found in PendingDefers")
	}
	if len(cs.PendingDefers) != 2 {
		t.Errorf("expected 2 pending defers, got %d", len(cs.PendingDefers))
	}

	// Verify the defer events are present as CompactedEvents.
	deferEventCount := 0
	for _, e := range cs.Events {
		if e.Type == EventCodeDefer {
			deferEventCount++
		}
	}
	if deferEventCount != 2 {
		t.Errorf("expected 2 defer CompactedEvents, got %d", deferEventCount)
	}

	// Verify full round-trip produces all original events.
	tail := events[store.keepStep:]
	reconstructed := buildFullHistoryFromCompaction(tail, &cs)
	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d events, got %d", len(events), len(reconstructed))
	}
	for i := range events {
		if !eventFieldsMatch(events[i], reconstructed[i]) {
			t.Errorf("event %d (%s) mismatch after round-trip", i, events[i].EventType)
			dumpEventDiff(t, events[i], reconstructed[i])
		}
	}
}

func TestCompactWorkflowHistory_DefersInState(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeDefer, DeferID: "d1", DeferDescription: "cleanup"},
		{Step: 1, EventType: EventTypeDefer, DeferID: "d2", DeferDescription: "close db"},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "work"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-defers", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// keepStep = 3 - 1 = 2, steps 0,1 are compacted
	if len(cs.PendingDefers) != 2 {
		t.Errorf("expected 2 pending defers in state, got %d", len(cs.PendingDefers))
	}
}

// ---------------------------------------------------------------------------
// Compaction edge cases
// ---------------------------------------------------------------------------

// TestCompactionWithOpenChildrenRoundTrip verifies that a workflow with child
// workflows still running survives a compaction round-trip correctly. The
// compaction state should track open children and reconstruct them faithfully.
func TestCompactionWithOpenChildrenRoundTrip(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
		{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
		{Step: 2, EventType: EventTypeAwaitChild, RunID: "run-a", Response: `{"ok":true}`},
		// child-b is still open (no await or await_all for run-b)
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	if len(cs.OpenChildren) != 1 {
		t.Fatalf("expected 1 open child (child-b), got %d", len(cs.OpenChildren))
	}
	if cs.OpenChildren[0].RunID != "run-b" {
		t.Errorf("expected open child run-b, got %s", cs.OpenChildren[0].RunID)
	}
	if cs.OpenChildren[0].Name != "child-b" {
		t.Errorf("expected open child name child-b, got %s", cs.OpenChildren[0].Name)
	}

	// Round-trip through buildFullHistoryFromCompaction.
	tail := []EventRecord{
		{Step: 3, EventType: EventTypeCall, Service: "svc", Op: "continue"},
	}
	reconstructed := buildFullHistoryFromCompaction(tail, cs)
	if len(reconstructed) != len(events)+len(tail) {
		t.Fatalf("expected %d events, got %d", len(events)+len(tail), len(reconstructed))
	}

	// Verify the child workflow events survived.
	for i, ev := range events {
		if !eventFieldsMatch(ev, reconstructed[i]) {
			t.Errorf("event %d (%s) round-trip mismatch", i, ev.EventType)
			dumpEventDiff(t, ev, reconstructed[i])
		}
	}
}

// TestCompactionWithPendingSignals verifies that signal_received events in
// the compacted portion of history are correctly preserved through compaction.
// Signals delivered before the compaction point should be available on replay.
func TestCompactionWithPendingSignals(t *testing.T) {
	events := []EventRecord{
		{Step: 0, EventType: EventTypeAwaitSignals, SignalNames: "payment,approval", TimeoutMs: 30000},
		{Step: 1, EventType: EventTypeSignalReceived, SignalName: "payment", SignalPayload: `{"paid":true,"amount":5000}`},
		{Step: 2, EventType: EventTypeAwaitSignals, SignalNames: "approval", TimeoutMs: 60000},
	}

	cs, extractErr := extractCompactionState(events)
	if extractErr != nil {
		t.Fatalf("extractCompactionState: %v", extractErr)
	}
	reconstructed := buildFullHistoryFromCompaction(nil, cs)

	if len(reconstructed) != len(events) {
		t.Fatalf("expected %d reconstructed events, got %d", len(events), len(reconstructed))
	}

	// Verify signal events survived round-trip.
	if reconstructed[0].EventType != EventTypeAwaitSignals {
		t.Errorf("expected await_signals at [0], got %s", reconstructed[0].EventType)
	}
	if reconstructed[0].SignalNames != "payment,approval" {
		t.Errorf("expected SignalNames='payment,approval', got %q", reconstructed[0].SignalNames)
	}
	if reconstructed[1].EventType != EventTypeSignalReceived {
		t.Errorf("expected signal_received at [1], got %s", reconstructed[1].EventType)
	}
	if reconstructed[1].SignalName != "payment" {
		t.Errorf("expected SignalName='payment', got %q", reconstructed[1].SignalName)
	}
	if reconstructed[1].SignalPayload != `{"paid":true,"amount":5000}` {
		t.Errorf("expected SignalPayload with payment data, got %q", reconstructed[1].SignalPayload)
	}
	if reconstructed[2].EventType != EventTypeAwaitSignals {
		t.Errorf("expected await_signals at [2], got %s", reconstructed[2].EventType)
	}
}

// TestCompactionThresholdBoundaryExact verifies that exactly threshold events
// are NOT compacted, confirming the boundary condition in CompactWorkflowHistory.
func TestCompactionThresholdBoundaryExact(t *testing.T) {
	// Exactly 10 events with threshold=10 should NOT compact.
	threshold := 10
	events := make([]EventRecord, threshold)
	for i := 0; i < threshold; i++ {
		events[i] = EventRecord{
			Step: i, EventType: EventTypeCall,
			Service: "svc", Op: fmt.Sprintf("op%d", i),
			Request: `{}`, Response: fmt.Sprintf(`{"step":%d}`, i),
		}
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-boundary", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 0 {
		t.Errorf("expected 0 compactions at exact threshold (%d events, threshold=%d), got %d",
			len(events), threshold, store.compactCount)
	}
}

// TestCompactionThresholdBoundaryPlusOne verifies that threshold+1 events
// triggers compaction (boundary + 1).
func TestCompactionThresholdBoundaryPlusOne(t *testing.T) {
	threshold := 10
	events := make([]EventRecord, threshold+1)
	for i := 0; i < threshold+1; i++ {
		events[i] = EventRecord{
			Step: i, EventType: EventTypeCall,
			Service: "svc", Op: fmt.Sprintf("op%d", i),
		}
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-boundary-plus", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Errorf("expected 1 compaction for threshold+1 events (%d events, threshold=%d), got %d",
			len(events), threshold, store.compactCount)
	}
	// keepStep = (threshold+1) - threshold/2 = 11 - 5 = 6
	expectedKeepStep := (threshold + 1) - threshold/2
	if store.keepStep != expectedKeepStep {
		t.Errorf("expected keepStep=%d, got %d", expectedKeepStep, store.keepStep)
	}
}

// TestCompactionThresholdBoundaryLargeThreshold verifies compaction behavior
// with a large threshold to ensure the threshold/2 computation is correct.
func TestCompactionThresholdBoundaryLargeThreshold(t *testing.T) {
	threshold := 1000
	events := make([]EventRecord, threshold+100) // 1100 > 1000 → should compact
	for i := 0; i < threshold+100; i++ {
		events[i] = EventRecord{
			Step: i, EventType: EventTypeCall,
			Service: "svc", Op: fmt.Sprintf("op%d", i),
		}
	}

	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-large", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}
	// keepStep = 1100 - 500 = 600
	expectedKeepStep := len(events) - threshold/2
	if store.keepStep != expectedKeepStep {
		t.Errorf("expected keepStep=%d, got %d", expectedKeepStep, store.keepStep)
	}
	if len(store.compactState) == 0 {
		t.Fatal("expected non-empty compaction state")
	}
}

// ---------------------------------------------------------------------------
// CompactWorkflowHistory with ContinueAsNew events
// ---------------------------------------------------------------------------

// TestCompactWorkflowHistoryWithContinueAsNew verifies that ContinueAsNew events
// survive compaction through CompactWorkflowHistory. The compaction state should
// correctly capture the NewInput field.
func TestCompactWorkflowHistoryWithContinueAsNew(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "first", Request: `{}`, Response: `{"phase":1}`},
		{Step: 1, EventType: EventTypeContinueAsNew, NewInput: `{"phase":2,"restart":true}`},
		{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "extra"},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-continue-asnew", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal compaction state: %v", err)
	}

	// Find the ContinueAsNew event in the compacted events.
	found := false
	for _, e := range cs.Events {
		if e.Type == EventCodeContinueAsNew {
			found = true
			if e.NewInput != `{"phase":2,"restart":true}` {
				t.Errorf("expected NewInput=%q, got %q", `{"phase":2,"restart":true}`, e.NewInput)
			}
		}
	}
	if !found {
		t.Error("expected ContinueAsNew event in compacted state")
	}
}

// ---------------------------------------------------------------------------
// CompactWorkflowHistory with plugin_call_stream_chunk events
// ---------------------------------------------------------------------------

// TestCompactWorkflowHistoryWithPluginCallStreamChunk verifies that
// plugin_call_stream_chunk events survive compaction through
// CompactWorkflowHistory. The compaction state should correctly capture the
// stream chunk fields.
func TestCompactWorkflowHistoryWithPluginCallStreamChunk(t *testing.T) {
	threshold := 2
	events := []EventRecord{
		{Step: 0, EventType: EventTypePluginCall, PluginName: "p", PluginFunc: "f", PluginInput: `{}`, PluginOutput: `{"ok":true}`},
		{Step: 1, EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: `{"chunk":1}`, StreamChunkIndex: 0, StreamFinish: false},
		{Step: 2, EventType: EventTypePluginCallStreamChunk, PluginName: "p", PluginFunc: "f", PluginOutput: `{"chunk":2,"finish":true}`, StreamChunkIndex: 1, StreamFinish: true},
	}
	store := &mockCompactStore{events: events}
	err := CompactWorkflowHistory(context.Background(), store, "wf-plugin-chunks", threshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.compactCount != 1 {
		t.Fatalf("expected 1 compaction, got %d", store.compactCount)
	}

	var cs CompactionState
	if err := json.Unmarshal(store.compactState, &cs); err != nil {
		t.Fatalf("unmarshal compaction state: %v", err)
	}

	// Find the plugin_call_stream_chunk events in the compacted state.
	chunkCount := 0
	for _, e := range cs.Events {
		if e.Type == EventCodePluginCallStreamChunk {
			chunkCount++
		}
	}
	if chunkCount < 1 {
		t.Error("expected at least one PluginCallStreamChunk event in compacted state")
	}

	// Verify the first chunk is present in the compacted portion (step 1).
	if len(cs.Events) >= 2 && cs.Events[1].Type == EventCodePluginCallStreamChunk {
		if cs.Events[1].PluginOutput != `{"chunk":1}` {
			t.Errorf("expected chunk output %q, got %q", `{"chunk":1}`, cs.Events[1].PluginOutput)
		}
	}
}

// ---------------------------------------------------------------------------
// LoadCompactionState for workflow with open children
// ---------------------------------------------------------------------------

// TestLoadCompactionStateWithOpenChildren verifies that LoadCompactionState
// correctly returns a CompactionState that includes open children for a
// workflow that has child workflows still running.
func TestLoadCompactionStateWithOpenChildren(t *testing.T) {
	state := &CompactionState{
		Version:       1,
		CompactedStep: 5,
		Events: []CompactedEvent{
			{Type: EventCodeCall, Service: "svc", Op: "op1"},
			{Type: EventCodeChildWorkflow, ChildName: "child-a", ChildInput: `{"x":1}`, RunID: "run-a"},
			{Type: EventCodeChildWorkflow, ChildName: "child-b", ChildInput: `{"y":2}`, RunID: "run-b"},
		},
		PendingDefers: []CompactedDefer{
			{ID: "defer-0", Description: "cleanup"},
		},
		OpenChildren: []CompactedChild{
			{RunID: "run-b", Name: "child-b", Input: `{"y":2}`},
		},
	}

	store := &mockCompactStore{loadCompactionStateResult: state}
	cs, err := store.LoadCompactionState(context.Background(), "wf-with-children")
	if err != nil {
		t.Fatalf("LoadCompactionState: %v", err)
	}
	if cs == nil {
		t.Fatal("expected non-nil CompactionState")
	}

	// Verify version and compacted step.
	if cs.Version != 1 {
		t.Errorf("expected Version=1, got %d", cs.Version)
	}
	if cs.CompactedStep != 5 {
		t.Errorf("expected CompactedStep=5, got %d", cs.CompactedStep)
	}

	// Verify open children.
	if len(cs.OpenChildren) != 1 {
		t.Fatalf("expected 1 open child, got %d", len(cs.OpenChildren))
	}
	if cs.OpenChildren[0].RunID != "run-b" {
		t.Errorf("expected RunID 'run-b', got %q", cs.OpenChildren[0].RunID)
	}
	if cs.OpenChildren[0].Name != "child-b" {
		t.Errorf("expected Name 'child-b', got %q", cs.OpenChildren[0].Name)
	}
	if cs.OpenChildren[0].Input != `{"y":2}` {
		t.Errorf("expected Input %q, got %q", `{"y":2}`, cs.OpenChildren[0].Input)
	}

	// Verify pending defers.
	if len(cs.PendingDefers) != 1 {
		t.Fatalf("expected 1 pending defer, got %d", len(cs.PendingDefers))
	}
	if cs.PendingDefers[0].ID != "defer-0" {
		t.Errorf("expected defer ID 'defer-0', got %q", cs.PendingDefers[0].ID)
	}

	// Verify compacted events count.
	if len(cs.Events) != 3 {
		t.Errorf("expected 3 compacted events, got %d", len(cs.Events))
	}
}
func (m *mockCompactStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
	return nil, nil
}

func (m *mockCompactStore) LoadEventHistoryPaginated(ctx context.Context, workflowID string, offset, limit int) ([]EventRecord, error) {
	return nil, nil
}
func (m *mockCompactStore) VerifyWorkflowEvents(ctx context.Context, workflowID string) error {
	return nil
}
func (m *mockCompactStore) MoveToDeadLetterQueue(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	return nil
}
func (m *mockCompactStore) RetryWorkflow(ctx context.Context, workflowID string) error { return nil }
func (m *mockCompactStore) PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error) {
	return SignalDelivery{}, false, nil
}
func (m *mockCompactStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	return false, "", nil
}
func (m *mockCompactStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) CountEventHistory(ctx context.Context, workflowID string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	return true, nil
}
func (m *mockCompactStore) IncrementEventCount(ctx context.Context, tx *sql.Tx, workflowID string, delta int, maxQuota int) (bool, error) {
	return true, nil
}
func (m *mockCompactStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	return 0, nil
}

// OriginalChildRunIDs returns nothing: no test using this double is about
// cleat#1661's orphan check, and a double that invented children would make
// the check fire on unrelated tests. Recorded as a choice rather than left as
// another empty return.
func (m *mockCompactStore) OriginalChildRunIDs(context.Context, string) ([]string, error) {
	return nil, nil
}
func (m *mockCompactStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	return nil, nil
}
func (m *mockCompactStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	return nil
}
func (m *mockCompactStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	return nil
}
func (m *mockCompactStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	return nil, nil
}
func (m *mockCompactStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	return nil
}
func (m *mockCompactStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	return nil
}
func (m *mockCompactStore) GetRoutingRules(ctx context.Context, workflowName string) ([]RoutingRule, error) {
	return nil, nil
}
func (m *mockCompactStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	return 0, nil
}
func (m *mockCompactStore) AdminForceComplete(ctx context.Context, workflowID string, generation int64, result string, operator string) error {
	return nil
}
func (m *mockCompactStore) AdminForceFail(ctx context.Context, workflowID string, generation int64, errorMsg, errorCode string, operator string) error {
	return nil
}
func (m *mockCompactStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	return nil
}

// retryMockStore wraps mockCompactStore and fails CompactHistory a specified
// number of times before succeeding. The error returned is a deadlock error
// to trigger the retry logic.
type retryMockStore struct {
	mockCompactStore
	failCount int
	callCount int
}

func (m *retryMockStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	m.callCount++
	if m.callCount <= m.failCount {
		return fmt.Errorf("ERROR: deadlock detected (SQLSTATE 40P01)")
	}
	return m.mockCompactStore.CompactHistory(ctx, workflowID, compactionState, compactionStep, keepStep)
}

// nonRetryMockStore always fails CompactHistory with a non-deadlock error.
type nonRetryMockStore struct {
	mockCompactStore
	callCount int
}

func (m *nonRetryMockStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	m.callCount++
	return fmt.Errorf("connection refused")
}

func makeCompactionEvents(n int) []EventRecord {
	events := make([]EventRecord, n)
	for i := range events {
		events[i] = EventRecord{
			Step:      i,
			EventType: EventTypeCall,
			Service:   "test",
			Op:        "noop",
		}
	}
	return events
}

func TestCompactWorkflowHistory_RetryOnDeadlock(t *testing.T) {
	events := makeCompactionEvents(DefaultCompactionThreshold + 10)
	store := &retryMockStore{
		mockCompactStore: mockCompactStore{events: events},
		failCount:        2, // Fail twice, succeed on third attempt.
	}

	err := CompactWorkflowHistory(context.Background(), store, "wf-001", DefaultCompactionThreshold, nil)
	if err != nil {
		t.Fatalf("CompactWorkflowHistory: %v", err)
	}
	if store.callCount != 3 {
		t.Errorf("expected 3 compact calls (2 retries + 1 success), got %d", store.callCount)
	}
}

func TestCompactWorkflowHistory_NoRetryOnNonDeadlock(t *testing.T) {
	events := makeCompactionEvents(DefaultCompactionThreshold + 10)
	store := &nonRetryMockStore{
		mockCompactStore: mockCompactStore{events: events},
	}

	err := CompactWorkflowHistory(context.Background(), store, "wf-001", DefaultCompactionThreshold, nil)
	if err == nil {
		t.Fatal("expected error for non-deadlock failure")
	}
	// Should only try once (no retries for non-deadlock errors).
	if store.callCount != 1 {
		t.Errorf("expected 1 compact call (no retries for non-deadlock), got %d", store.callCount)
	}
}

func (_ *mockCompactStore) SetAllowedSignalCallers(_ context.Context, _ string, _ []string) error {
	return nil
}

// GetChildCompletedAtMs satisfies the store interface. Added with #847, which
// made PollChild derive its answer from the child's completion instant rather
// than querying live. Returning ok=false means "never completed", which keeps
// every existing test's PollChild answer at "running".
func (m *mockCompactStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	return 0, false, nil
}

// CountWorkflows delegates to this mock's own ListWorkflows so the count and
// the page cannot disagree. A mock that reports a total its list does not
// support is a trap: it makes a paging bug look like a data bug.
func (m *mockCompactStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	wfs, err := m.ListWorkflows(ctx, filter)
	if err != nil {
		return 0, err
	}
	return len(wfs), nil
}

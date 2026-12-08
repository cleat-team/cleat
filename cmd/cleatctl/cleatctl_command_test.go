package main

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// mockStore — simulates engine.WorkflowStore for cleatctl tests.
// ---------------------------------------------------------------------------

type mockStore struct {
	listWorkflowDefsFn                 func(ctx context.Context, name string) ([]engine.WorkflowDef, error)
	getActiveInstanceCountsByVersionFn func(ctx context.Context) (map[string]int, error)
	countActiveInstancesFn             func(ctx context.Context, name string, version int) (int, error)
	markVersionDeprecatedFn            func(ctx context.Context, name string, version int, deprecated bool) error
	purgeWorkflowDefFn                 func(ctx context.Context, name string, version int) error
	deployWorkflowDefFn                func(ctx context.Context, def *engine.WorkflowDef) error
	claimWorkflowFn                    func(ctx context.Context, workerID string) (*engine.WorkflowInstance, error)
	claimWorkflowsFn                   func(ctx context.Context, workerID string, limit int) ([]*engine.WorkflowInstance, error)
	claimStickyWorkflowsFn             func(ctx context.Context, workerID string, limit int) ([]*engine.WorkflowInstance, error)
	loadEventHistoryFn                 func(ctx context.Context, workflowID string) ([]engine.EventRecord, error)
	appendEventHistoryFn               func(ctx context.Context, workflowID string, rec engine.EventRecord) error
	appendEventHistoryBatchFn          func(ctx context.Context, workflowID string, recs []engine.EventRecord) error
	loadWASMFn                         func(ctx context.Context, defName string, defVersion int) ([]byte, error)
	getWASMLengthFn                    func(ctx context.Context, defName string, defVersion int) (int64, error)
	listVersionsFn                     func(ctx context.Context, defName string) ([]int, error)
	heartbeatFn                        func(ctx context.Context, workflowID, workerID string, generation int64) (bool, error)
	heartbeatBatchFencedFn             func(ctx context.Context, workerID string, runs []engine.GenerationKey) ([]string, error)
	completeWorkflowFn                 func(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error
	failWorkflowFn                     func(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error
	releaseWorkflowFn                  func(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error
	requestCancellationFn              func(ctx context.Context, workflowID, reason string) error
	checkCancellationFn                func(ctx context.Context, workflowID string) (bool, string, error)
	deliverSignalFn                    func(ctx context.Context, workflowID, signalName, payload string) error
	pollAndClaimSignalFn               func(ctx context.Context, workflowID, signalName string) (string, bool, error)
	startNewRunFn                      func(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int) (string, bool, error)
	startChildWorkflowFn               func(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error)
	getChildResultFn                   func(ctx context.Context, runID string) (engine.ChildOutcome, error)
	reapStaleInstancesFn               func(ctx context.Context, timeout time.Duration) (int, error)
	getQueryStateFn                    func(ctx context.Context, workflowID, key string) (string, error)
	listWorkflowsFn                    func(ctx context.Context, filter engine.WorkflowFilter) ([]engine.WorkflowInstance, error)
	getWorkflowByIDFn                  func(ctx context.Context, id string) (*engine.WorkflowInstance, error)
	createScheduleFn                   func(ctx context.Context, s engine.Schedule) error
	listSchedulesFn                    func(ctx context.Context) ([]engine.Schedule, error)
	deleteScheduleFn                   func(ctx context.Context, name string) error
	setScheduleEnabledFn               func(ctx context.Context, name string, enabled bool) error
	getDueSchedulesFn                  func(ctx context.Context) ([]engine.Schedule, error)
	updateScheduleNextRunFn            func(ctx context.Context, name string, nextRun time.Time) error
	loadWorkflowConfigFn               func(ctx context.Context, defName string, defVersion int) (int, error)
	loadDAGSpecFn                      func(ctx context.Context, defName string, defVersion int) (json.RawMessage, error)
	traceWorkflowFn                    func(ctx context.Context, workflowID, traceID string) error
	getCompactionCandidatesFn          func(ctx context.Context, threshold int, limit int) ([]string, error)
	loadCompactionStateFn              func(ctx context.Context, workflowID string) (*engine.CompactionState, error)
	compactHistoryFn                   func(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error
	createPromiseFn                    func(ctx context.Context, workflowID, promiseName, promiseID string) error
	resolvePromiseFn                   func(ctx context.Context, promiseID, result string) error
	rejectPromiseFn                    func(ctx context.Context, promiseID, errMsg string) error
	getPromiseFn                       func(ctx context.Context, workflowID, promiseID string) (string, string, string, error)
	listPromisesFn                     func(ctx context.Context, workflowID string) ([]engine.PromiseInfo, error)
	createUpdateRequestFn              func(ctx context.Context, workflowID, updateName, payload, promiseID string) error
	getPendingUpdateRequestsFn         func(ctx context.Context, workflowID string) ([]engine.UpdateRequestInfo, error)
	completeUpdateRequestFn            func(ctx context.Context, workflowID, updateName, result, errMsg string) error
	acquireConcurrencyKeyFn            func(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error)
	releaseConcurrencyKeyFn            func(ctx context.Context, key string) error
	releaseWorkflowConcurrencyKeysFn   func(ctx context.Context, workflowID string) error
	reapExpiredConcurrencyKeysFn       func(ctx context.Context) (int64, error)
	updateStickyWorkerFn               func(ctx context.Context, workflowID, workerID string) error
	clearStickyWorkerFn                func(ctx context.Context, workflowID string) error
	getWorkflowDefFn                   func(ctx context.Context, name string, version int) (*engine.WorkflowDef, error)
	deleteExpiredEventsFn              func(ctx context.Context, olderThan time.Time) (int64, error)
	continueAsNewFn                    func(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, result string, queryState map[string]string, priority int) (string, error)
	finalizeWorkflowSegmentFn          func(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error
	getAllowedSignalCallersFn          func(ctx context.Context, workflowID string) ([]string, error)
	countEventHistoryFn                func(ctx context.Context, workflowID string) (int, error)
	loadEventHistoryPaginatedFn        func(ctx context.Context, workflowID string, offset, limit int) ([]engine.EventRecord, error)
}

// ---- mockStore interface methods ----

func (m *mockStore) ClaimWorkflow(ctx context.Context, workerID string) (*engine.WorkflowInstance, error) {
	if m.claimWorkflowFn != nil {
		return m.claimWorkflowFn(ctx, workerID)
	}
	return nil, nil
}

func (m *mockStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*engine.WorkflowInstance, error) {
	if m.claimWorkflowsFn != nil {
		return m.claimWorkflowsFn(ctx, workerID, limit)
	}
	return nil, nil
}

// CountRunnableWorkflows: a double, so the honest answer is "I do not know".
// Zero is what a store with nothing runnable returns, and the caller treats the
// number as a floor, so a double reporting 0 never claims work exists that does
// not. See IMPROVEMENT-PLAN 3.250.
func (m *mockStore) CountRunnableWorkflows(_ context.Context) (int, error) { return 0, nil }

func (m *mockStore) ClaimStickyWorkflows(ctx context.Context, workerID string, limit int) ([]*engine.WorkflowInstance, error) {
	if m.claimStickyWorkflowsFn != nil {
		return m.claimStickyWorkflowsFn(ctx, workerID, limit)
	}
	return nil, nil
}

func (m *mockStore) LoadEventHistory(ctx context.Context, workflowID string) ([]engine.EventRecord, error) {
	if m.loadEventHistoryFn != nil {
		return m.loadEventHistoryFn(ctx, workflowID)
	}
	return nil, nil
}

func (m *mockStore) IsHistorySwept(ctx context.Context, workflowID string) (bool, error) {
	return false, nil
}

func (m *mockStore) AppendEventHistory(ctx context.Context, workflowID string, rec engine.EventRecord) error {
	if m.appendEventHistoryFn != nil {
		return m.appendEventHistoryFn(ctx, workflowID, rec)
	}
	return nil
}

func (m *mockStore) AppendEventHistoryBatch(ctx context.Context, workflowID string, recs []engine.EventRecord) error {
	if m.appendEventHistoryBatchFn != nil {
		return m.appendEventHistoryBatchFn(ctx, workflowID, recs)
	}
	return nil
}

func (m *mockStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	if m.loadWASMFn != nil {
		return m.loadWASMFn(ctx, defName, defVersion)
	}
	return nil, nil
}

func (m *mockStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	if m.getWASMLengthFn != nil {
		return m.getWASMLengthFn(ctx, defName, defVersion)
	}
	return 0, nil
}

func (m *mockStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	if m.listVersionsFn != nil {
		return m.listVersionsFn(ctx, defName)
	}
	return []int{1}, nil
}

func (m *mockStore) Heartbeat(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
	if m.heartbeatFn != nil {
		return m.heartbeatFn(ctx, workflowID, workerID, generation)
	}
	return true, nil
}

func (m *mockStore) CompleteWorkflow(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	if m.completeWorkflowFn != nil {
		return m.completeWorkflowFn(ctx, workflowID, workerID, generation, result, queryState)
	}
	return nil
}

func (m *mockStore) FailWorkflow(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error {
	if m.failWorkflowFn != nil {
		return m.failWorkflowFn(ctx, workflowID, workerID, generation, errorMsg, errorCode, errorOp, queryState)
	}
	return nil
}

func (m *mockStore) ReleaseWorkflow(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	if m.releaseWorkflowFn != nil {
		return m.releaseWorkflowFn(ctx, workflowID, workerID, generation, nextWakeAt)
	}
	return nil
}

func (m *mockStore) RequestCancellation(ctx context.Context, workflowID, reason string) error {
	if m.requestCancellationFn != nil {
		return m.requestCancellationFn(ctx, workflowID, reason)
	}
	return nil
}

func (m *mockStore) CheckCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	if m.checkCancellationFn != nil {
		return m.checkCancellationFn(ctx, workflowID)
	}
	return false, "", nil
}

func (m *mockStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	if m.deliverSignalFn != nil {
		return m.deliverSignalFn(ctx, workflowID, signalName, payload)
	}
	return nil
}

func (m *mockStore) ConsumeSignal(context.Context, string, int64) error { return nil }

func (m *mockStore) PollSignal(ctx context.Context, workflowID, signalName string) (engine.SignalDelivery, bool, error) {
	if m.pollAndClaimSignalFn != nil {
		payload, found, err := m.pollAndClaimSignalFn(ctx, workflowID, signalName)
		return engine.SignalDelivery{ID: 1, Payload: payload}, found, err
	}
	return engine.SignalDelivery{}, false, nil
}

func (m *mockStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	return m.CheckCancellation(ctx, workflowID)
}

func (m *mockStore) StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int) (string, bool, error) {
	if m.startNewRunFn != nil {
		return m.startNewRunFn(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority)
	}
	return "test-run-id", false, nil
}

func (m *mockStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	if m.startChildWorkflowFn != nil {
		return m.startChildWorkflowFn(ctx, parentID, defName, inputJSON, defVersion, parentClosePolicy, priority)
	}
	return "child-run-id", nil
}

func (m *mockStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event engine.EventRecord, priority int) (string, error) {
	return m.StartChildWorkflow(ctx, parentID, defName, inputJSON, defVersion, parentClosePolicy, priority)
}

func (m *mockStore) GetChildResult(ctx context.Context, runID string) (engine.ChildOutcome, error) {
	if m.getChildResultFn != nil {
		return m.getChildResultFn(ctx, runID)
	}
	return engine.ChildOutcome{}, nil
}

func (m *mockStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	if m.reapStaleInstancesFn != nil {
		return m.reapStaleInstancesFn(ctx, timeout)
	}
	return 0, nil
}

func (m *mockStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	if m.getQueryStateFn != nil {
		return m.getQueryStateFn(ctx, workflowID, key)
	}
	return "", nil
}

func (m *mockStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (m *mockStore) ListWorkflows(ctx context.Context, filter engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
	if m.listWorkflowsFn != nil {
		return m.listWorkflowsFn(ctx, filter)
	}
	return nil, nil
}

func (m *mockStore) GetWorkflowByID(ctx context.Context, id string) (*engine.WorkflowInstance, error) {
	if m.getWorkflowByIDFn != nil {
		return m.getWorkflowByIDFn(ctx, id)
	}
	return nil, nil
}

func (m *mockStore) GetTerminalRun(ctx context.Context, id string) (*engine.WorkflowInstance, error) {
	return nil, nil
}

func (m *mockStore) CreateSchedule(ctx context.Context, s engine.Schedule) error {
	if m.createScheduleFn != nil {
		return m.createScheduleFn(ctx, s)
	}
	return nil
}

func (m *mockStore) ListSchedules(ctx context.Context) ([]engine.Schedule, error) {
	if m.listSchedulesFn != nil {
		return m.listSchedulesFn(ctx)
	}
	return nil, nil
}

func (m *mockStore) DeleteSchedule(ctx context.Context, name string) error {
	if m.deleteScheduleFn != nil {
		return m.deleteScheduleFn(ctx, name)
	}
	return nil
}

func (m *mockStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	if m.setScheduleEnabledFn != nil {
		return m.setScheduleEnabledFn(ctx, name, enabled)
	}
	return nil
}

func (m *mockStore) GetDueSchedules(ctx context.Context) ([]engine.Schedule, error) {
	if m.getDueSchedulesFn != nil {
		return m.getDueSchedulesFn(ctx)
	}
	return nil, nil
}

func (m *mockStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	return true, nil
}

func (m *mockStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	if m.loadWorkflowConfigFn != nil {
		return m.loadWorkflowConfigFn(ctx, defName, defVersion)
	}
	return 0, nil
}

func (m *mockStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	if m.loadDAGSpecFn != nil {
		return m.loadDAGSpecFn(ctx, defName, defVersion)
	}
	return nil, nil
}

func (m *mockStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	if m.traceWorkflowFn != nil {
		return m.traceWorkflowFn(ctx, workflowID, traceID)
	}
	return nil
}

func (m *mockStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	if m.getCompactionCandidatesFn != nil {
		return m.getCompactionCandidatesFn(ctx, threshold, limit)
	}
	return nil, nil
}

func (m *mockStore) LoadCompactionState(ctx context.Context, workflowID string) (*engine.CompactionState, error) {
	if m.loadCompactionStateFn != nil {
		return m.loadCompactionStateFn(ctx, workflowID)
	}
	return nil, nil
}

func (m *mockStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	if m.compactHistoryFn != nil {
		return m.compactHistoryFn(ctx, workflowID, compactionState, compactionStep, keepStep)
	}
	return nil
}

func (m *mockStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	if m.createPromiseFn != nil {
		return m.createPromiseFn(ctx, workflowID, promiseName, promiseID)
	}
	return nil
}

func (m *mockStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	if m.resolvePromiseFn != nil {
		return m.resolvePromiseFn(ctx, promiseID, result)
	}
	return nil
}

func (m *mockStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	if m.rejectPromiseFn != nil {
		return m.rejectPromiseFn(ctx, promiseID, errMsg)
	}
	return nil
}

func (m *mockStore) GetPromise(ctx context.Context, workflowID, promiseID string) (string, string, string, error) {
	if m.getPromiseFn != nil {
		return m.getPromiseFn(ctx, workflowID, promiseID)
	}
	return "pending", "", "", nil
}

func (m *mockStore) ListPromises(ctx context.Context, workflowID string) ([]engine.PromiseInfo, error) {
	if m.listPromisesFn != nil {
		return m.listPromisesFn(ctx, workflowID)
	}
	return nil, nil
}

func (m *mockStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	if m.createUpdateRequestFn != nil {
		return m.createUpdateRequestFn(ctx, workflowID, updateName, payload, promiseID)
	}
	return nil
}

func (m *mockStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]engine.UpdateRequestInfo, error) {
	if m.getPendingUpdateRequestsFn != nil {
		return m.getPendingUpdateRequestsFn(ctx, workflowID)
	}
	return nil, nil
}

func (m *mockStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	if m.completeUpdateRequestFn != nil {
		return m.completeUpdateRequestFn(ctx, workflowID, requestID, result, errMsg)
	}
	return nil
}

func (m *mockStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	if m.acquireConcurrencyKeyFn != nil {
		return m.acquireConcurrencyKeyFn(ctx, key, workflowID, ttl)
	}
	return true, nil
}

func (m *mockStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	if m.releaseConcurrencyKeyFn != nil {
		return false, m.releaseConcurrencyKeyFn(ctx, key)
	}
	return true, nil
}

func (m *mockStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	if m.releaseWorkflowConcurrencyKeysFn != nil {
		return m.releaseWorkflowConcurrencyKeysFn(ctx, workflowID)
	}
	return nil
}

func (m *mockStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	if m.reapExpiredConcurrencyKeysFn != nil {
		return m.reapExpiredConcurrencyKeysFn(ctx)
	}
	return 0, nil
}

func (m *mockStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	if m.updateStickyWorkerFn != nil {
		return m.updateStickyWorkerFn(ctx, workflowID, workerID)
	}
	return nil
}

func (m *mockStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	if m.clearStickyWorkerFn != nil {
		return m.clearStickyWorkerFn(ctx, workflowID)
	}
	return nil
}

func (m *mockStore) ListWorkflowDefs(ctx context.Context, name string) ([]engine.WorkflowDef, error) {
	if m.listWorkflowDefsFn != nil {
		return m.listWorkflowDefsFn(ctx, name)
	}
	return nil, nil
}

func (m *mockStore) GetWorkflowDef(ctx context.Context, name string, version int) (*engine.WorkflowDef, error) {
	if m.getWorkflowDefFn != nil {
		return m.getWorkflowDefFn(ctx, name, version)
	}
	return nil, nil
}

func (m *mockStore) DeployWorkflowDef(ctx context.Context, def *engine.WorkflowDef) error {
	if m.deployWorkflowDefFn != nil {
		return m.deployWorkflowDefFn(ctx, def)
	}
	return nil
}

func (m *mockStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	if m.markVersionDeprecatedFn != nil {
		return m.markVersionDeprecatedFn(ctx, name, version, deprecated)
	}
	return nil
}

func (m *mockStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	if m.purgeWorkflowDefFn != nil {
		return m.purgeWorkflowDefFn(ctx, name, version)
	}
	return nil
}

func (m *mockStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	if m.countActiveInstancesFn != nil {
		return m.countActiveInstancesFn(ctx, name, version)
	}
	return 0, nil
}

func (m *mockStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	if m.getActiveInstanceCountsByVersionFn != nil {
		return m.getActiveInstanceCountsByVersionFn(ctx)
	}
	return nil, nil
}

func (m *mockStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	return 0, nil
}

func (m *mockStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	return nil
}

func (m *mockStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	return nil, nil
}

func (m *mockStore) LoadMemoryStats(ctx context.Context) ([]engine.WorkflowMemoryStats, error) {
	return nil, nil
}

func (m *mockStore) QueueDepth(ctx context.Context) (int64, error) {
	return 0, nil
}

func (m *mockStore) ContinueAsNew(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []engine.EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	if m.continueAsNewFn != nil {
		return m.continueAsNewFn(ctx, currentRunID, workerID, generation, defName, defVersion, newInput, result, queryState, priority)
	}
	return "", nil
}
func (m *mockStore) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	if m.finalizeWorkflowSegmentFn != nil {
		return m.finalizeWorkflowSegmentFn(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
	}
	return nil
}

// PublishQueryState: the test double writes nothing and reports no fence loss (cleat#4162); a test that needs otherwise overrides it on its own type.
func (m *mockStore) PublishQueryState(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	return nil
}
func (m *mockStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	if m.deleteExpiredEventsFn != nil {
		return m.deleteExpiredEventsFn(ctx, olderThan)
	}
	return 0, nil
}

func (m *mockStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

// ---------------------------------------------------------------------------
// mock driver for deploy plugin tests
// ---------------------------------------------------------------------------

// mockPluginConnector implements driver.Connector for testing deployPlugin.
//
// cleat#2135: DeployPlugin's INSERT is now ON CONFLICT DO NOTHING, so a
// redeploy of an existing (name, version) reports 0 rows affected (existing
// models that) rather than always succeeding as an upsert, and DeployPlugin
// then issues a SELECT to compare checksums -- existingBytes is what that
// SELECT returns. This mock's Exec/Query therefore have to actually route on
// EXISTING, not just always report success, or these tests would stop
// exercising the immutability check the moment it was added.
type mockPluginConnector struct {
	existing      bool
	existingBytes []byte // wasm_bytes the mock SELECT returns when existing is true
	fail          bool
}

type mockPluginDriver struct{}

func (d *mockPluginDriver) Open(name string) (driver.Conn, error) {
	return nil, errors.New("unused")
}

func (c *mockPluginConnector) Connect(_ context.Context) (driver.Conn, error) {
	return &mockPluginConn{existing: c.existing, existingBytes: c.existingBytes, fail: c.fail}, nil
}

func (c *mockPluginConnector) Driver() driver.Driver {
	return &mockPluginDriver{}
}

type mockPluginConn struct {
	existing      bool
	existingBytes []byte
	fail          bool
}

func (c *mockPluginConn) Prepare(query string) (driver.Stmt, error) {
	if c.fail {
		return nil, errors.New("mock db error")
	}
	return &mockPluginStmt{existing: c.existing, existingBytes: c.existingBytes, fail: c.fail}, nil
}

func (c *mockPluginConn) Close() error { return nil }

func (c *mockPluginConn) Begin() (driver.Tx, error) {
	return nil, errors.New("no tx")
}

type mockPluginStmt struct {
	existing      bool
	existingBytes []byte
	fail          bool
}

func (s *mockPluginStmt) Close() error  { return nil }
func (s *mockPluginStmt) NumInput() int { return -1 }

// Exec is only ever the INSERT ... ON CONFLICT DO NOTHING. 0 rows affected
// when a row already exists at (name, version) is what a real
// ON CONFLICT DO NOTHING reports on conflict; 1 when it is a genuinely new
// version.
func (s *mockPluginStmt) Exec(_ []driver.Value) (driver.Result, error) {
	if s.fail {
		return nil, errors.New("mock exec error")
	}
	if s.existing {
		return &mockResult{rowsAffected: 0}, nil
	}
	return &mockResult{rowsAffected: 1}, nil
}

// Query is only ever the SELECT wasm_bytes DeployPlugin issues after a
// conflict, so it is only reached when existing is true.
func (s *mockPluginStmt) Query(_ []driver.Value) (driver.Rows, error) {
	if s.fail {
		return nil, errors.New("mock query error")
	}
	return &mockWasmBytesRow{bytes: s.existingBytes}, nil
}

type mockResult struct {
	rowsAffected int64
}

func (r *mockResult) LastInsertId() (int64, error) { return 0, nil }
func (r *mockResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

// mockWasmBytesRow models the single-column `SELECT wasm_bytes FROM
// plugin_defs WHERE name = $1 AND version = $2` DeployPlugin issues on
// conflict.
type mockWasmBytesRow struct {
	bytes  []byte
	called bool
}

func (r *mockWasmBytesRow) Columns() []string { return []string{"wasm_bytes"} }
func (r *mockWasmBytesRow) Close() error      { return nil }
func (r *mockWasmBytesRow) Next(dest []driver.Value) error {
	if !r.called {
		r.called = true
		dest[0] = r.bytes
		return nil
	}
	return io.EOF
}

// ---------------------------------------------------------------------------
// test helpers
// ---------------------------------------------------------------------------

// captureStdout runs fn and returns everything written to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	old := os.Stdout
	os.Stdout = w
	out := make(chan string)
	go func() {
		var buf bytes.Buffer
		if _, cerr := io.Copy(&buf, r); cerr != nil {
			t.Logf("copy error: %v", cerr)
		}
		out <- buf.String()
	}()
	fn()
	w.Close()
	os.Stdout = old
	return <-out
}

// captureOutputs captures both stdout and stderr while running fn.
// This is safe for functions that DO NOT call os.Exit.
func captureOutputs(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stderr: %v", err)
	}
	oldOut := os.Stdout
	oldErr := os.Stderr
	os.Stdout = wOut
	os.Stderr = wErr

	outCh := make(chan string)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, rOut)
		outCh <- buf.String()
	}()
	errCh := make(chan string)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, rErr)
		errCh <- buf.String()
	}()

	fn()

	wOut.Close()
	wErr.Close()
	os.Stdout = oldOut
	os.Stderr = oldErr
	return <-outCh, <-errCh
}

// withExitPanic replaces osExit to panic (so we can recover from os.Exit(1)
// calls). It returns the captured stderr from the function.
func withExitPanic(t *testing.T, fn func()) (stderr string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	oldErr := os.Stderr
	os.Stderr = w

	origExit := osExit
	osExit = func(code int) { panic(fmt.Sprintf("EXIT:%d", code)) }

	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		io.Copy(&buf, r)
		close(done)
	}()

	func() {
		defer func() { recover() }()
		fn()
	}()

	osExit = origExit
	os.Stderr = oldErr
	w.Close()
	<-done
	return buf.String()
}

// withExitPanicOutput captures both stdout and stderr with osExit panicking.
func withExitPanicOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	rOut, wOut, _ := os.Pipe()
	rErr, wErr, _ := os.Pipe()
	oldOut := os.Stdout
	oldErr := os.Stderr
	os.Stdout = wOut
	os.Stderr = wErr

	origExit := osExit
	osExit = func(code int) { panic(fmt.Sprintf("EXIT:%d", code)) }

	outCh := make(chan string)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, rOut)
		outCh <- buf.String()
	}()
	errCh := make(chan string)
	go func() {
		var buf bytes.Buffer
		io.Copy(&buf, rErr)
		errCh <- buf.String()
	}()

	func() {
		defer func() { recover() }()
		fn()
	}()

	osExit = origExit
	os.Stdout = oldOut
	os.Stderr = oldErr
	wOut.Close()
	wErr.Close()
	return <-outCh, <-errCh
}

// withStdin pipes the given input to os.Stdin for the duration of fn.
func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	oldStdin := os.Stdin
	os.Stdin = r
	if _, err := w.Write([]byte(input)); err != nil {
		t.Fatalf("stdin write: %v", err)
	}
	w.Close()
	defer func() { os.Stdin = oldStdin }()
	fn()
}

// writeWASM creates a temporary WASM file for testing.
func writeWASM(t *testing.T, dir string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, "test.wasm")
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("write wasm: %v", err)
	}
	return path
}

// ---------------------------------------------------------------------------
// Versions: runVersions / listVersions
// ---------------------------------------------------------------------------

func TestRunVersions_NoSubcommand(t *testing.T) {
	_, stderr := withExitPanicOutput(t, func() {
		runVersions(context.Background(), &mockStore{}, nil)
	})
	if !strings.Contains(stderr, "Usage:") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestRunVersions_UnknownSubcommand(t *testing.T) {
	_, stderr := withExitPanicOutput(t, func() {
		runVersions(context.Background(), &mockStore{}, []string{"nosuch"})
	})
	if !strings.Contains(stderr, "unknown versions subcommand") {
		t.Errorf("expected unknown subcommand error, got: %s", stderr)
	}
}

func TestListVersions_All(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			if name != "" {
				return nil, nil
			}
			return []engine.WorkflowDef{
				{Name: "wf-a", Version: 2, ABIVersion: 1, MinVersion: 1, GCEligible: false, CreatedAt: time.Now().Add(-24 * time.Hour)},
				{Name: "wf-a", Version: 1, ABIVersion: 1, MinVersion: 0, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: time.Now().Add(-48 * time.Hour)},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{"wf-a:2": 3, "wf-a:1": 1}, nil
		},
		countActiveInstancesFn: func(_ context.Context, name string, version int) (int, error) {
			return 0, nil
		},
	}
	stdout := captureStdout(t, func() {
		listVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stdout, "Total versions: 2") {
		t.Errorf("expected 'Total versions: 2', got: %s", stdout)
	}
	if !strings.Contains(stdout, "Active: 1") {
		t.Errorf("expected 'Active: 1', got: %s", stdout)
	}
	if !strings.Contains(stdout, "Deprecated: 1") {
		t.Errorf("expected 'Deprecated: 1', got: %s", stdout)
	}
	if !strings.Contains(stdout, "wf-a") {
		t.Errorf("expected 'wf-a' in output, got: %s", stdout)
	}
}

func TestListVersions_WithName(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: name, Version: 2, ABIVersion: 1, MinVersion: 1, GCEligible: false, CreatedAt: time.Now().Add(-24 * time.Hour)},
				{Name: name, Version: 1, ABIVersion: 1, MinVersion: 0, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: time.Now().Add(-48 * time.Hour)},
			}, nil
		},
		countActiveInstancesFn: func(_ context.Context, name string, version int) (int, error) {
			return 5, nil
		},
	}
	stdout := captureStdout(t, func() {
		listVersions(context.Background(), store, []string{"myworkflow"})
	})
	if !strings.Contains(stdout, "Version") || !strings.Contains(stdout, "ABI") {
		t.Errorf("expected version table header, got: %s", stdout)
	}
	if !strings.Contains(stdout, "2") || !strings.Contains(stdout, "1") {
		t.Errorf("expected versions 2 and 1 in output, got: %s", stdout)
	}
}

func TestListVersions_NoResults(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, nil
		},
	}
	stdout := captureStdout(t, func() {
		listVersions(context.Background(), store, []string{"nonexistent"})
	})
	if !strings.Contains(stdout, "No versions found") {
		t.Errorf("expected 'No versions found', got: %s", stdout)
	}
}

func TestListVersions_StoreError(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, errors.New("connection refused")
		},
	}
	stderr := withExitPanic(t, func() {
		listVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stderr, "connection refused") {
		t.Errorf("expected 'connection refused' error in stderr, got: %s", stderr)
	}
}

func TestListVersions_CollectMetricsError(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: "wf", Version: 1, CreatedAt: time.Now()},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return nil, errors.New("metrics error")
		},
	}
	stderr := withExitPanic(t, func() {
		listVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stderr, "metrics error") {
		t.Errorf("expected 'metrics error' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Versions: deprecate / restore
// ---------------------------------------------------------------------------

func TestDeprecateVersion_MissingArgs(t *testing.T) {
	stderr := withExitPanic(t, func() {
		deprecateVersion(context.Background(), &mockStore{}, []string{}, true)
	})
	if !strings.Contains(stderr, "usage") || !strings.Contains(stderr, "deprecate") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestDeprecateVersion_InvalidVersion(t *testing.T) {
	stderr := withExitPanic(t, func() {
		deprecateVersion(context.Background(), &mockStore{}, []string{"wf", "abc"}, true)
	})
	if !strings.Contains(stderr, "invalid version") {
		t.Errorf("expected invalid version error, got: %s", stderr)
	}
}

func TestDeprecateVersion_Success(t *testing.T) {
	var capturedName string
	var capturedVersion int
	var capturedDeprecated bool

	store := &mockStore{
		markVersionDeprecatedFn: func(_ context.Context, name string, version int, deprecated bool) error {
			capturedName = name
			capturedVersion = version
			capturedDeprecated = deprecated
			return nil
		},
	}
	stdout := captureStdout(t, func() {
		deprecateVersion(context.Background(), store, []string{"mywf", "3"}, true)
	})
	if capturedName != "mywf" || capturedVersion != 3 || capturedDeprecated != true {
		t.Errorf("deprecate called with (%q, %d, %t), want (%q, %d, %t)",
			capturedName, capturedVersion, capturedDeprecated, "mywf", 3, true)
	}
	if !strings.Contains(stdout, "mywf v3 deprecated") {
		t.Errorf("expected 'mywf v3 deprecated', got: %s", stdout)
	}
}

func TestRestoreVersion_Success(t *testing.T) {
	var capturedName string
	var capturedVersion int
	var capturedDeprecated bool

	store := &mockStore{
		markVersionDeprecatedFn: func(_ context.Context, name string, version int, deprecated bool) error {
			capturedName = name
			capturedVersion = version
			capturedDeprecated = deprecated
			return nil
		},
	}
	stdout := captureStdout(t, func() {
		deprecateVersion(context.Background(), store, []string{"mywf", "2"}, false)
	})
	if capturedName != "mywf" || capturedVersion != 2 || capturedDeprecated != false {
		t.Errorf("restore called with (%q, %d, %t), want (%q, %d, %t)",
			capturedName, capturedVersion, capturedDeprecated, "mywf", 2, false)
	}
	if !strings.Contains(stdout, "mywf v2 restored") {
		t.Errorf("expected 'mywf v2 restored', got: %s", stdout)
	}
}

func TestDeprecateVersion_StoreError(t *testing.T) {
	store := &mockStore{
		markVersionDeprecatedFn: func(_ context.Context, name string, version int, deprecated bool) error {
			return errors.New("db unavailable")
		},
	}
	stderr := withExitPanic(t, func() {
		deprecateVersion(context.Background(), store, []string{"wf", "1"}, true)
	})
	if !strings.Contains(stderr, "db unavailable") {
		t.Errorf("expected 'db unavailable' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Versions: purge
// ---------------------------------------------------------------------------

func TestPurgeVersion_MissingArgs(t *testing.T) {
	stderr := withExitPanic(t, func() {
		purgeVersion(context.Background(), &mockStore{}, []string{})
	})
	if !strings.Contains(stderr, "usage") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestPurgeVersion_Success(t *testing.T) {
	var capturedName string
	var capturedVersion int

	store := &mockStore{
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			capturedName = name
			capturedVersion = version
			return nil
		},
	}
	stdout, stderr := captureOutputs(t, func() {
		withStdin(t, "y\n", func() {
			purgeVersion(context.Background(), store, []string{"purge-wf", "5"})
		})
	})
	if capturedName != "purge-wf" || capturedVersion != 5 {
		t.Errorf("purge called with (%q, %d), want (%q, %d)",
			capturedName, capturedVersion, "purge-wf", 5)
	}
	if !strings.Contains(stdout, "purge-wf v5 purged") {
		t.Errorf("expected 'purge-wf v5 purged', got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

func TestPurgeVersion_Cancelled(t *testing.T) {
	store := &mockStore{
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			t.Error("PurgeWorkflowDef should not be called on cancel")
			return nil
		},
	}
	stdout, stderr := captureOutputs(t, func() {
		withStdin(t, "n\n", func() {
			purgeVersion(context.Background(), store, []string{"purge-wf", "5"})
		})
	})
	if !strings.Contains(stdout, "cancelled") {
		t.Errorf("expected 'cancelled', got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

func TestPurgeVersion_StoreError(t *testing.T) {
	store := &mockStore{
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			return errors.New("permission denied")
		},
	}
	stderr := withExitPanic(t, func() {
		withStdin(t, "y\n", func() {
			purgeVersion(context.Background(), store, []string{"purge-wf", "5"})
		})
	})
	if !strings.Contains(stderr, "permission denied") {
		t.Errorf("expected 'permission denied' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Versions: active instances
// ---------------------------------------------------------------------------

func TestActiveInstances_All(t *testing.T) {
	store := &mockStore{
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{"wf:1": 3, "wf:2": 7}, nil
		},
	}
	stdout := captureStdout(t, func() {
		activeInstances(context.Background(), store, []string{})
	})
	if !strings.Contains(stdout, "Grand total active instances: 10") {
		t.Errorf("expected 'Grand total active instances: 10', got: %s", stdout)
	}
	if !strings.Contains(stdout, "Workflow") || !strings.Contains(stdout, "Version") {
		t.Errorf("expected table header, got: %s", stdout)
	}
}

func TestActiveInstances_WithName(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: name, Version: 2, GCEligible: false, CreatedAt: time.Now()},
				{Name: name, Version: 1, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: time.Now()},
			}, nil
		},
		countActiveInstancesFn: func(_ context.Context, name string, version int) (int, error) {
			if version == 2 {
				return 5, nil
			}
			return 2, nil
		},
	}
	stdout := captureStdout(t, func() {
		activeInstances(context.Background(), store, []string{"myapp"})
	})
	if !strings.Contains(stdout, "Total active instances for myapp: 7") {
		t.Errorf("expected 'Total active instances for myapp: 7', got: %s", stdout)
	}
}

func TestActiveInstances_NoInstances(t *testing.T) {
	store := &mockStore{
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{}, nil
		},
	}
	stdout := captureStdout(t, func() {
		activeInstances(context.Background(), store, []string{})
	})
	if !strings.Contains(stdout, "No active instances") {
		t.Errorf("expected 'No active instances', got: %s", stdout)
	}
}

func TestActiveInstances_StoreError(t *testing.T) {
	store := &mockStore{
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return nil, errors.New("query timeout")
		},
	}
	stderr := withExitPanic(t, func() {
		activeInstances(context.Background(), store, []string{})
	})
	if !strings.Contains(stderr, "query timeout") {
		t.Errorf("expected 'query timeout' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Versions: gc
// ---------------------------------------------------------------------------

func TestGCVersions_Success(t *testing.T) {
	oldCreated := time.Now().Add(-60 * 24 * time.Hour)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: "wf", Version: 4, GCEligible: false, CreatedAt: time.Now()},
				{Name: "wf", Version: 3, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 2, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 1, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{}, nil
		},
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			return nil
		},
	}

	stdout := captureStdout(t, func() {
		gcVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stdout, "GC complete") {
		t.Errorf("expected 'GC complete' in stdout, got: %s", stdout)
	}
	if !strings.Contains(stdout, "Versions removed:") {
		t.Errorf("expected 'Versions removed:' in stdout, got: %s", stdout)
	}
}

func TestGCVersions_DryRun(t *testing.T) {
	oldCreated := time.Now().Add(-60 * 24 * time.Hour)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: "wf", Version: 4, GCEligible: false, CreatedAt: time.Now()},
				{Name: "wf", Version: 3, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 2, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 1, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{}, nil
		},
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			t.Error("PurgeWorkflowDef should not be called during dry run")
			return nil
		},
	}

	stdout := captureStdout(t, func() {
		gcVersions(context.Background(), store, []string{"--dry-run"})
	})
	if !strings.Contains(stdout, "dry run") {
		t.Errorf("expected 'dry run' in stdout, got: %s", stdout)
	}
	if !strings.Contains(stdout, "Versions removed:") {
		t.Errorf("expected 'Versions removed:' in stdout, got: %s", stdout)
	}
}

func TestGCVersions_StoreError(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, errors.New("no db connection")
		},
	}
	stderr := withExitPanic(t, func() {
		gcVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stderr, "no db connection") {
		t.Errorf("expected 'no db connection' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Deploy: runDeploy
// ---------------------------------------------------------------------------

func TestRunDeploy_NoSubcommand(t *testing.T) {
	_, stderr := withExitPanicOutput(t, func() {
		runDeploy(context.Background(), &mockStore{}, nil, nil)
	})
	if !strings.Contains(stderr, "Usage:") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestRunDeploy_UnknownSubcommand(t *testing.T) {
	_, stderr := withExitPanicOutput(t, func() {
		runDeploy(context.Background(), &mockStore{}, nil, []string{"nosuch"})
	})
	if !strings.Contains(stderr, "unknown deploy subcommand") {
		t.Errorf("expected unknown subcommand error, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Deploy: workflow
// ---------------------------------------------------------------------------

func TestDeployWorkflow_MissingArgs(t *testing.T) {
	stderr := withExitPanic(t, func() {
		deployWorkflow(context.Background(), &mockStore{}, nil, []string{})
	})
	if !strings.Contains(stderr, "usage") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestDeployWorkflow_EmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := writeWASM(t, dir, []byte{})

	stderr := withExitPanic(t, func() {
		deployWorkflow(context.Background(), &mockStore{}, nil, []string{"test-wf", path})
	})
	if !strings.Contains(stderr, "empty WASM") {
		t.Errorf("expected 'empty WASM' error, got: %s", stderr)
	}
}

func TestDeployWorkflow_Success(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	var capturedDef *engine.WorkflowDef
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, nil
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			capturedDef = def
			return nil
		},
	}

	stdout, stderr := captureOutputs(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"new-wf", path})
	})

	if capturedDef == nil {
		t.Fatal("expected DeployWorkflowDef to be called")
	}
	if capturedDef.Name != "new-wf" || capturedDef.Version != 1 {
		t.Errorf("expected name=new-wf version=1, got name=%s version=%d", capturedDef.Name, capturedDef.Version)
	}
	if !strings.Contains(stdout, "Deployed new-wf v1") {
		t.Errorf("expected 'Deployed new-wf v1' in stdout, got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

func TestDeployWorkflow_SameHash(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			// WASMBytes is deliberately LEFT UNSET. The guard used to compare
			// against it, and no dialect's ListWorkflowDefs selects wasm_bytes,
			// so it never fired against a real store (cleat#2947). It reads
			// through LoadWASM now -- so a test that supplied the bytes here
			// would be passing on a field the deployed code no longer looks at.
			return []engine.WorkflowDef{
				{Name: name, Version: 1, CreatedAt: time.Now().Add(-24 * time.Hour)},
			}, nil
		},
		loadWASMFn: func(_ context.Context, _ string, version int) ([]byte, error) {
			if version != 1 {
				t.Errorf("LoadWASM asked for v%d, want the latest (v1)", version)
			}
			return wasmBytes, nil
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			t.Error("DeployWorkflowDef should not be called for unchanged WASM")
			return nil
		},
	}

	stdout, stderr := captureOutputs(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"existing-wf", path})
	})

	if !strings.Contains(stdout, "WASM unchanged") {
		t.Errorf("expected 'WASM unchanged' in stdout, got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

// The converse of the test above, and the semantic this change deliberately
// pins: the guard compares against the LATEST version, not every listed one.
//
// v1 holds the binary being deployed and v2 does not, and the deploy PROCEEDS.
// That is the point rather than a limitation. The chain is linear
// (MinVersion = latest.Version), so re-deploying an artifact that matches an
// OLDER version is a deliberate move forward -- a rollback expressed as a new
// version -- and a guard that skipped here would refuse it silently, leaving
// v2 current while reporting success.
//
// It replaces a test that asserted the opposite ("a match on any listed version
// skips"), which passed only because the fake returned WASMBytes; no real store
// supplies that field, so the behaviour it described had never once run.
// cleat#2947.
func TestDeployWorkflow_SameHashOnANonLatestVersionStillDeploys(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	var deployed *engine.WorkflowDef
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: name, Version: 2, CreatedAt: time.Now()},
				{Name: name, Version: 1, CreatedAt: time.Now().Add(-24 * time.Hour)},
			}, nil
		},
		loadWASMFn: func(_ context.Context, _ string, version int) ([]byte, error) {
			if version == 1 {
				return wasmBytes, nil // the binary being deployed -- but not the latest
			}
			return []byte{0, 1, 2}, nil
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			deployed = def
			return nil
		},
	}

	stdout := captureStdout(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"existing-wf", path})
	})
	if deployed == nil {
		t.Fatal("expected DeployWorkflowDef to be called: v1 holds this binary, but v1 is not the latest")
	}
	if deployed.Version != 3 {
		t.Errorf("expected version=3, got %d", deployed.Version)
	}
	if !strings.Contains(stdout, "Deployed existing-wf v3") {
		t.Errorf("expected the deploy to proceed and say so, got: %s", stdout)
	}
}

func TestDeployWorkflow_WithExistingVersions(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	var capturedDef *engine.WorkflowDef
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{
					Name:       name,
					Version:    2,
					ABIVersion: 1,
					WASMBytes:  []byte{0x00, 0x61, 0x73, 0x6d},
					PluginDeps: map[string]string{"p1": "v1"},
					CreatedAt:  time.Now(),
				},
			}, nil
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			capturedDef = def
			return nil
		},
	}

	// Since cleat#4856 the previous version's p1 is NOT carried over, so this registry is
	// inert on the fixed path. It stays so a carry-forward regression reaches the PluginDeps
	// assertion below as a named failure, instead of a refusal that exits the test binary.
	prevSource := deployPluginSource
	deployPluginSource = func(*sql.DB) engine.PluginRegistryAccess { return knownPlugins{"p1": true} }
	t.Cleanup(func() { deployPluginSource = prevSource })

	stdout := captureStdout(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"existing-wf", path})
	})

	if capturedDef == nil {
		t.Fatal("expected DeployWorkflowDef to be called")
	}
	if capturedDef.Version != 3 {
		t.Errorf("expected version=3, got %d", capturedDef.Version)
	}
	if capturedDef.MinVersion != 2 {
		t.Errorf("expected minVersion=2, got %d", capturedDef.MinVersion)
	}
	if capturedDef.ABIVersion != 1 {
		t.Errorf("expected abiVersion=1, got %d", capturedDef.ABIVersion)
	}
	// The binary declares nothing; v2's p1 must not be inherited (cleat#4856).
	if capturedDef.PluginDeps == nil || len(capturedDef.PluginDeps) != 0 {
		t.Errorf("expected the row to record the binary's (empty) plugin deps, got %v", capturedDef.PluginDeps)
	}
	if !strings.Contains(stdout, "Deployed existing-wf v3") {
		t.Errorf("expected 'Deployed existing-wf v3' in stdout, got: %s", stdout)
	}
}

func TestDeployWorkflow_StoreError(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, nil
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			return errors.New("deploy rejected")
		},
	}
	stderr := withExitPanic(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"fail-wf", path})
	})
	if !strings.Contains(stderr, "deploy rejected") {
		t.Errorf("expected 'deploy rejected' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Deploy: plugin
// ---------------------------------------------------------------------------

func TestDeployPlugin_MissingArgs(t *testing.T) {
	stderr := withExitPanic(t, func() {
		deployPlugin(context.Background(), nil, []string{})
	})
	if !strings.Contains(stderr, "usage") {
		t.Errorf("expected usage in stderr, got: %s", stderr)
	}
}

func TestDeployPlugin_DBError(t *testing.T) {
	dir := t.TempDir()
	path := writeWASM(t, dir, []byte{0x00, 0x61, 0x73, 0x6d})

	connector := &mockPluginConnector{fail: true}
	db := sql.OpenDB(connector)
	defer db.Close()

	stderr := withExitPanic(t, func() {
		deployPlugin(context.Background(), db, []string{"test-plugin", "1.0.0", path})
	})
	if !strings.Contains(stderr, "error") {
		t.Errorf("expected error in stderr, got: %s", stderr)
	}
}

func TestDeployPlugin_InsertPath(t *testing.T) {
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	connector := &mockPluginConnector{existing: false, fail: false}
	db := sql.OpenDB(connector)
	defer db.Close()

	stdout, stderr := captureOutputs(t, func() {
		deployPlugin(context.Background(), db, []string{"new-plugin", "1.0.0", path})
	})
	if !strings.Contains(stdout, "Deployed plugin new-plugin") {
		t.Errorf("expected 'Deployed plugin new-plugin' in stdout, got: %s", stdout)
	}
	if !strings.Contains(stdout, "SHA256") {
		t.Errorf("expected SHA256 in stdout, got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

func TestDeployPlugin_RedeployingAVersionSaysDeployed(t *testing.T) {
	// There is no separate "Updated plugin" message any more, and that is the
	// change rather than a wording choice. The command used to SELECT by name,
	// branch, and UPDATE or INSERT -- a one-row-per-name model, on a table that
	// does not exist. plugin_defs is keyed (name, version) and DeployPlugin
	// upserts on that key, so redeploying a version and deploying a new one are
	// the same operation and report the same way (cleat#1226).
	//
	// cleat#2135: "redeploying" is now only accepted at all when the bytes are
	// byte-identical to what's stored -- it is a no-op, not a real write, but
	// this command reports it the same way either way (it has no way to tell
	// the two apart, and the plugin ends up deployed at that version's bytes
	// regardless). existingBytes is set equal to wasmBytes for exactly that
	// reason; see TestDeployPlugin_RedeployingDifferentBytesIsRefused for the
	// other half.
	dir := t.TempDir()
	wasmBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, wasmBytes)

	connector := &mockPluginConnector{existing: true, existingBytes: wasmBytes, fail: false}
	db := sql.OpenDB(connector)
	defer db.Close()

	stdout, stderr := captureOutputs(t, func() {
		deployPlugin(context.Background(), db, []string{"existing-plugin", "2.1.0", path})
	})
	if !strings.Contains(stdout, "Deployed plugin existing-plugin v2.1.0") {
		t.Errorf("expected 'Deployed plugin existing-plugin v2.1.0' in stdout, got: %s", stdout)
	}
	if !strings.Contains(stdout, "SHA256") {
		t.Errorf("expected SHA256 in stdout, got: %s", stdout)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %s", stderr)
	}
}

// TestDeployPlugin_RedeployingDifferentBytesIsRefused is the known-positive
// for cleat#2135 at the cleatctl layer: before that change, this exact
// scenario -- different bytes at an already-deployed (name, version) --
// silently overwrote the stored WASM and printed "Deployed plugin ...".
func TestDeployPlugin_RedeployingDifferentBytesIsRefused(t *testing.T) {
	dir := t.TempDir()
	newBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x02, 0x00, 0x00, 0x00}
	path := writeWASM(t, dir, newBytes)

	oldBytes := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	connector := &mockPluginConnector{existing: true, existingBytes: oldBytes, fail: false}
	db := sql.OpenDB(connector)
	defer db.Close()

	stderr := withExitPanic(t, func() {
		deployPlugin(context.Background(), db, []string{"existing-plugin", "2.1.0", path})
	})
	if !strings.Contains(stderr, "refused") || !strings.Contains(stderr, "immutable") {
		t.Errorf("expected a refusal naming plugin versions as immutable, got: %s", stderr)
	}
}

// TestDeployPlugin_RefusesANonSemverVersion pins the refusal rather than the
// acceptance, because accepting is the quiet failure. ResolvePlugin compares
// versions as semver and SKIPS a row it cannot parse, so a plugin deployed
// with a version like a content hash would sit in plugin_defs, appear in
// `cleat plugin list`, and be resolvable by nothing (cleat#1226).
func TestDeployPlugin_RefusesANonSemverVersion(t *testing.T) {
	dir := t.TempDir()
	path := writeWASM(t, dir, []byte{0x00, 0x61, 0x73, 0x6d})
	db := sql.OpenDB(&mockPluginConnector{})
	defer db.Close()

	for _, bad := range []string{"a3f9c2b1", "sha256:a3f9", "latest", ""} {
		t.Run(bad, func(t *testing.T) {
			stderr := withExitPanic(t, func() {
				deployPlugin(context.Background(), db, []string{"bad-version-plugin", bad, path})
			})
			if !strings.Contains(stderr, "invalid plugin version") {
				t.Errorf("deploying with version %q was not refused; stderr: %s", bad, stderr)
			}
		})
	}
}

// The control for the test above: the versions the rest of the system actually
// writes must be ACCEPTED. Without it, "non-semver is refused" is equally
// satisfied by refusing everything.
func TestDeployPlugin_AcceptsTheVersionsTheSystemWrites(t *testing.T) {
	dir := t.TempDir()
	path := writeWASM(t, dir, []byte{0x00, 0x61, 0x73, 0x6d})

	for _, good := range []string{"1.0.0", "0.1.0", "2.1.0-rc1", "v1.0.0"} {
		t.Run(good, func(t *testing.T) {
			db := sql.OpenDB(&mockPluginConnector{})
			defer db.Close()
			stdout, stderr := captureOutputs(t, func() {
				deployPlugin(context.Background(), db, []string{"good-version-plugin", good, path})
			})
			if !strings.Contains(stdout, "Deployed plugin good-version-plugin") {
				t.Errorf("version %q was refused; stdout: %s stderr: %s", good, stdout, stderr)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Deploy: error paths — file not found
// ---------------------------------------------------------------------------

func TestDeployWorkflow_FileNotFound(t *testing.T) {
	stderr := withExitPanic(t, func() {
		deployWorkflow(context.Background(), &mockStore{}, nil, []string{"wf", "/nonexistent.wasm"})
	})
	if !strings.Contains(stderr, "error reading") {
		t.Errorf("expected 'error reading' in stderr, got: %s", stderr)
	}
}

func TestDeployPlugin_FileNotFound(t *testing.T) {
	db := sql.OpenDB(&mockPluginConnector{})
	defer db.Close()

	stderr := withExitPanic(t, func() {
		deployPlugin(context.Background(), db, []string{"plugin", "1.0.0", "/nonexistent.wasm"})
	})
	if !strings.Contains(stderr, "error reading") {
		t.Errorf("expected 'error reading' in stderr, got: %s", stderr)
	}
}

// ---------------------------------------------------------------------------
// Deploy workflow — ListWorkflowDefs error (fallback to nextVersion=1)
// ---------------------------------------------------------------------------

func TestDeployWorkflow_ListError(t *testing.T) {
	dir := t.TempDir()
	path := writeWASM(t, dir, []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00})

	var capturedDef *engine.WorkflowDef
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return nil, errors.New("list failed")
		},
		deployWorkflowDefFn: func(_ context.Context, def *engine.WorkflowDef) error {
			capturedDef = def
			return nil
		},
	}

	stdout := captureStdout(t, func() {
		deployWorkflow(context.Background(), store, nil, []string{"recover-wf", path})
	})
	if capturedDef == nil || capturedDef.Version != 1 {
		t.Errorf("expected version=1 after list failure, got %+v", capturedDef)
	}
	if !strings.Contains(stdout, "Deployed recover-wf v1") {
		t.Errorf("expected 'Deployed recover-wf v1' in stdout, got: %s", stdout)
	}
}

// ---------------------------------------------------------------------------
// Edge case: single-workflow active with CountActiveInstances error (continues)
// ---------------------------------------------------------------------------

func TestActiveInstances_WithNameCountError(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: name, Version: 1, GCEligible: false, CreatedAt: time.Now()},
			}, nil
		},
		countActiveInstancesFn: func(_ context.Context, name string, version int) (int, error) {
			return 0, errors.New("count error")
		},
	}
	stdout := captureStdout(t, func() {
		activeInstances(context.Background(), store, []string{"err-wf"})
	})
	if !strings.Contains(stdout, "Total active instances for err-wf: 0") {
		t.Errorf("expected total=0 after count error, got: %s", stdout)
	}
}

// ---------------------------------------------------------------------------
// Test that `versions gc` with errors in GC result prints them
// ---------------------------------------------------------------------------

func TestGCVersions_WithErrors(t *testing.T) {
	oldCreated := time.Now().Add(-60 * 24 * time.Hour)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: "wf", Version: 4, GCEligible: false, CreatedAt: time.Now()},
				{Name: "wf", Version: 3, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 2, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 1, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{}, nil
		},
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			return errors.New("purge failure")
		},
	}

	stdout := captureStdout(t, func() {
		gcVersions(context.Background(), store, []string{})
	})
	if !strings.Contains(stdout, "Errors") || !strings.Contains(stdout, "purge failure") {
		t.Errorf("expected error output in stdout, got: %s", stdout)
	}
}

// ---------------------------------------------------------------------------
// listVersions with name — CountActiveInstances error (uses -1)
// ---------------------------------------------------------------------------

func TestListVersions_WithNameCountError(t *testing.T) {
	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: name, Version: 1, CreatedAt: time.Now()},
			}, nil
		},
		countActiveInstancesFn: func(_ context.Context, name string, version int) (int, error) {
			return 0, errors.New("bad count")
		},
	}
	stdout := captureStdout(t, func() {
		listVersions(context.Background(), store, []string{"err-wf"})
	})
	if !strings.Contains(stdout, "-1") {
		t.Errorf("expected -1 count in output, got: %s", stdout)
	}
}

// ---------------------------------------------------------------------------
// Test captureStderr helper from existing test file also works with our tests
// ---------------------------------------------------------------------------

func TestCaptureStderrWrapper(t *testing.T) {
	out := captureStderr(t, func() {
		os.Stderr.WriteString("stderr test message\n")
	})
	if !strings.Contains(out, "stderr test message") {
		t.Errorf("expected 'stderr test message', got: %s", out)
	}
}

// ---------------------------------------------------------------------------
// Test that non-dry-run args do not trigger dry-run mode
// ---------------------------------------------------------------------------

func TestGCVersions_ArgsNotDryRun(t *testing.T) {
	oldCreated := time.Now().Add(-60 * 24 * time.Hour)

	store := &mockStore{
		listWorkflowDefsFn: func(_ context.Context, name string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{
				{Name: "wf", Version: 4, GCEligible: false, CreatedAt: time.Now()},
				{Name: "wf", Version: 3, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 2, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
				{Name: "wf", Version: 1, DisabledAt: engine.RetiredAt(time.Now()), GCEligible: true, CreatedAt: oldCreated},
			}, nil
		},
		getActiveInstanceCountsByVersionFn: func(_ context.Context) (map[string]int, error) {
			return map[string]int{}, nil
		},
		purgeWorkflowDefFn: func(_ context.Context, name string, version int) error {
			return nil
		},
	}

	// An unrecognised argument is now REFUSED rather than ignored (cleat#1315).
	//
	// This test asserted that such an argument does not turn dry-run on, which
	// remains true and is stronger now: the sweep does not run at all. It had to
	// change because `versions gc` grew a policy -- --min-versions and
	// --max-age -- and silently dropping a typo like `--min-verzions=5` would
	// run a DESTRUCTIVE sweep under the default policy while printing "GC
	// complete". Tolerating unknown arguments was harmless while --dry-run was
	// the only one; it is not harmless now.
	//
	// Note what this failure looked like before the test was updated: gcVersions
	// called the real osExit, so `go test` reported a PACKAGE-level failure with
	// zero test failures and no build error -- a third cause for that signature
	// beyond the two CLAUDE.md lists.
	stderr := withExitPanic(t, func() {
		gcVersions(context.Background(), store, []string{"--some-other-flag"})
	})
	if !strings.Contains(stderr, "unknown argument") {
		t.Errorf("an unrecognised argument was not refused: %s", strings.TrimSpace(stderr))
	}
	if strings.Contains(stderr, "dry run") {
		t.Errorf("should not have enabled dry run: %s", stderr)
	}
}
func (m *mockStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []engine.GenerationKey) ([]string, error) {
	if m.heartbeatBatchFencedFn != nil {
		return m.heartbeatBatchFencedFn(ctx, workerID, runs)
	}
	return nil, nil
}

func (m *mockStore) LoadEventHistoryPaginated(ctx context.Context, workflowID string, offset, limit int) ([]engine.EventRecord, error) {
	if m.loadEventHistoryPaginatedFn != nil {
		return m.loadEventHistoryPaginatedFn(ctx, workflowID, offset, limit)
	}
	return nil, nil
}
func (m *mockStore) VerifyWorkflowEvents(ctx context.Context, workflowID string) error { return nil }
func (m *mockStore) MoveToDeadLetterQueue(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	return nil
}
func (m *mockStore) RetryWorkflow(ctx context.Context, workflowID string) error { return nil }
func (m *mockStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	return 0, nil
}
func (m *mockStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	return true, nil
}
func (m *mockStore) CountEventHistory(ctx context.Context, workflowID string) (int, error) {
	if m.countEventHistoryFn != nil {
		return m.countEventHistoryFn(ctx, workflowID)
	}
	return 0, nil
}
func (m *mockStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	return uuid.Nil, nil
}
func (m *mockStore) CountActiveConcurrencyKeys(ctx context.Context) (int, error) { return 0, nil }
func (m *mockStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}
func (m *mockStore) CountExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockStore) CountExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockStore) CountDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockStore) CountCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}
func (m *mockStore) LoadEventHistoryBatch(ctx context.Context, workflowIDs []string) (map[string][]engine.EventRecord, error) {
	return nil, nil
}
func (m *mockStore) StreamEventHistory(ctx context.Context, workflowID string, pageSize int) (<-chan engine.EventRecord, <-chan error) {
	return nil, nil
}
func (m *mockStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return nil
}

func (m *mockStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return nil
}
func (m *mockStore) AdminForceComplete(ctx context.Context, workflowID string, generation int64, result string, operator string) error {
	return nil
}
func (m *mockStore) AdminForceFail(ctx context.Context, workflowID string, generation int64, errorMsg, errorCode string, operator string) error {
	return nil
}
func (m *mockStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	return nil
}
func (m *mockStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	return 0, nil
}

// OriginalChildRunIDs returns nothing: no cleatctl test is about cleat#1661's
// orphan check, and a double that invented children would make the check fire
// on unrelated tests.
func (m *mockStore) OriginalChildRunIDs(context.Context, string) ([]string, error) {
	return nil, nil
}
func (m *mockStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	return 0, nil
}
func (m *mockStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	return 0, nil
}
func (m *mockStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	if m.getAllowedSignalCallersFn != nil {
		return m.getAllowedSignalCallersFn(ctx, workflowID)
	}
	return nil, nil
}

func (m *mockStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	return nil
}
func (m *mockStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	return nil
}
func (m *mockStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	return 0, nil
}
func (m *mockStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	return nil, nil
}
func (m *mockStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	return nil
}
func (m *mockStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	return nil
}
func (m *mockStore) GetRoutingRules(ctx context.Context, workflowName string) ([]engine.RoutingRule, error) {
	return nil, nil
}
func (m *mockStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	return 0, nil
}
func (m *mockStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	return 0, nil
}

func (_ *mockStore) SetAllowedSignalCallers(_ context.Context, _ string, _ []string) error {
	return nil
}

// GetChildCompletedAtMs satisfies the store interface. Added with #847, which
// made PollChild derive its answer from the child's completion instant rather
// than querying live. Returning ok=false means "never completed", which keeps
// every existing test's PollChild answer at "running".
func (m *mockStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	return 0, false, nil
}

// CountWorkflows delegates to this mock's own ListWorkflows so the count and
// the page cannot disagree. A mock that reports a total its list does not
// support is a trap: it makes a paging bug look like a data bug.
func (m *mockStore) CountWorkflows(ctx context.Context, filter engine.WorkflowFilter) (int, error) {
	wfs, err := m.ListWorkflows(ctx, filter)
	if err != nil {
		return 0, err
	}
	return len(wfs), nil
}

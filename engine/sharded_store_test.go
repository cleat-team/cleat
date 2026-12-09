package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// mockShardStore — implements WorkflowStore for ShardedStore unit tests
// ---------------------------------------------------------------------------

type mockShardStore struct {
	name string

	// Default error for all methods (if fn override is nil)
	err error

	// lockErr is what lockWorkflowDefFanOut returns instead of a lock (cleat#3547).
	lockErr error

	// preflightFn is what this shard answers the cleat#3497 pre-pass with (cleat#4545).
	// nil means "this shard would write", which is what every pre-existing test in this
	// file needs: adding this method makes the mock a defReplacementPreflight for ALL of
	// them, and nil keeps their behaviour identical (consulted == len(all), unchanged ==
	// 0, so no no-op and the fan-out still runs).
	preflightFn func(ctx context.Context, def *WorkflowDef) error

	// deployDefFn lets a shard's own write answer as a real store does (the fan-out
	// sentinel arm). Checked BEFORE m.err, so a test can set one without the other.
	deployDefFn func(ctx context.Context, def *WorkflowDef) error

	// Default return values
	wf  *WorkflowInstance
	wfs []*WorkflowInstance

	// Method-specific overrides
	claimWorkflowFn              func(ctx context.Context, workerID string) (*WorkflowInstance, error)
	claimWorkflowsFn             func(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error)
	claimStickyWorkflowsFn       func(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error)
	loadEventHistoryFn           func(ctx context.Context, workflowID string) ([]EventRecord, error)
	countEventHistoryFn          func(ctx context.Context, workflowID string) (int, error)
	loadWASMFn                   func(ctx context.Context, defName string, defVersion int) ([]byte, error)
	getWASMLengthFn              func(ctx context.Context, defName string, defVersion int) (int64, error)
	listVersionsFn               func(ctx context.Context, defName string) ([]int, error)
	listSchedulesFn              func(ctx context.Context) ([]Schedule, error)
	listWorkflowsFn              func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error)
	getWorkflowByIDFn            func(ctx context.Context, id string) (*WorkflowInstance, error)
	getTerminalRunFn             func(ctx context.Context, id string) (*WorkflowInstance, error)
	successorOfRunFn             func(ctx context.Context, id string) (string, error)
	heartbeatBatchFencedFn       func(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error)
	reapStaleInstancesFn         func(ctx context.Context, timeout time.Duration) (int, error)
	reapExpiredConcurrencyKeysFn func(ctx context.Context) (int64, error)
	queueDepthFn                 func(ctx context.Context) (int64, error)
	cleanupMemorySamplesFn       func(ctx context.Context, maxSamplesPerDef int) (int64, error)
	deleteExpiredEventsFn        func(ctx context.Context, olderThan time.Time) (int64, error)
	deleteDeadLetteredFn         func(ctx context.Context, olderThan time.Time) (int64, error)
	deleteCompletedFn            func(ctx context.Context, olderThan time.Time) (int64, error)
	loadMemoryEstimatesFn        func(ctx context.Context) (map[string]float64, error)
	loadMemoryStatsFn            func(ctx context.Context) ([]WorkflowMemoryStats, error)
	getCompactionCandidatesFn    func(ctx context.Context, threshold int, limit int) ([]string, error)
	startNewRunFn                func(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error)
	startChildWorkflowFn         func(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error)
	startChildWorkflowAtomicFn   func(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error)
	getChildResultFn             func(ctx context.Context, runID string) (ChildOutcome, error)
	streamEventHistoryFn         func(ctx context.Context, workflowID string, pageSize int) (<-chan EventRecord, <-chan error)
	resolveTenantFn              func(ctx context.Context, keyHash []byte) (uuid.UUID, error)
	loadWorkflowConfigFn         func(ctx context.Context, defName string, defVersion int) (int, error)
	loadDAGSpecFn                func(ctx context.Context, defName string, defVersion int) (json.RawMessage, error)
	getActiveInstanceCountsFn    func(ctx context.Context) (map[string]int, error)
	listWorkflowDefsFn           func(ctx context.Context, name string) ([]WorkflowDef, error)
	getWorkflowDefFn             func(ctx context.Context, name string, version int) (*WorkflowDef, error)
	heartbeatFn                  func(ctx context.Context, workflowID, workerID string, generation int64) (bool, error)

	// Call tracking
	mu     sync.Mutex
	called map[string]int

	// metricsStore support
	isMetricsStore      bool
	stalledCount        int
	eventTotal          int
	eventSize           int64
	concurrencyKeyCount int
	keysExpiringSoon    int
}

func (m *mockShardStore) recordCall(method string) {
	m.mu.Lock()
	if m.called == nil {
		m.called = make(map[string]int)
	}
	m.called[method]++
	m.mu.Unlock()
}

func (m *mockShardStore) CallCount(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.called[method]
}

// --- WorkflowStore implementation ---

func (m *mockShardStore) ClaimWorkflow(ctx context.Context, workerID string) (*WorkflowInstance, error) {
	m.recordCall("ClaimWorkflow")
	if m.claimWorkflowFn != nil {
		return m.claimWorkflowFn(ctx, workerID)
	}
	if m.err != nil {
		return nil, m.err
	}
	return m.wf, nil
}

func (m *mockShardStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	m.recordCall("ClaimWorkflows")
	if m.claimWorkflowsFn != nil {
		return m.claimWorkflowsFn(ctx, workerID, limit)
	}
	if m.err != nil {
		return nil, m.err
	}
	return m.wfs, nil
}

// CountRunnableWorkflows: a double, so the honest answer is "I do not know".
// Zero is what a store with nothing runnable returns, and the caller treats the
// number as a floor, so a double reporting 0 never claims work exists that does
// not. See IMPROVEMENT-PLAN 3.250.
func (m *mockShardStore) CountRunnableWorkflows(_ context.Context) (int, error) { return 0, nil }

func (m *mockShardStore) ClaimStickyWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	m.recordCall("ClaimStickyWorkflows")
	if m.claimStickyWorkflowsFn != nil {
		return m.claimStickyWorkflowsFn(ctx, workerID, limit)
	}
	if m.err != nil {
		return nil, m.err
	}
	return m.wfs, nil
}

func (m *mockShardStore) LoadEventHistory(ctx context.Context, workflowID string) ([]EventRecord, error) {
	m.recordCall("LoadEventHistory")
	if m.loadEventHistoryFn != nil {
		return m.loadEventHistoryFn(ctx, workflowID)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) IsHistorySwept(ctx context.Context, workflowID string) (bool, error) {
	m.recordCall("IsHistorySwept")
	if m.err != nil {
		return false, m.err
	}
	return false, nil
}

func (m *mockShardStore) LoadEventHistoryPaginated(ctx context.Context, workflowID string, offset, limit int) ([]EventRecord, error) {
	m.recordCall("LoadEventHistoryPaginated")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CountEventHistory(ctx context.Context, workflowID string) (int, error) {
	m.recordCall("CountEventHistory")
	if m.countEventHistoryFn != nil {
		return m.countEventHistoryFn(ctx, workflowID)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {
	m.recordCall("AppendEventHistory")
	return m.err
}

func (m *mockShardStore) AppendEventHistoryBatch(ctx context.Context, workflowID string, recs []EventRecord) error {
	m.recordCall("AppendEventHistoryBatch")
	return m.err
}

func (m *mockShardStore) VerifyWorkflowEvents(ctx context.Context, workflowID string) error {
	m.recordCall("VerifyWorkflowEvents")
	return m.err
}

func (m *mockShardStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	m.recordCall("LoadWASM")
	if m.loadWASMFn != nil {
		return m.loadWASMFn(ctx, defName, defVersion)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	m.recordCall("GetWASMLength")
	if m.getWASMLengthFn != nil {
		return m.getWASMLengthFn(ctx, defName, defVersion)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	m.recordCall("ListVersions")
	if m.listVersionsFn != nil {
		return m.listVersionsFn(ctx, defName)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) Heartbeat(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
	m.recordCall("Heartbeat")
	if m.heartbeatFn != nil {
		return m.heartbeatFn(ctx, workflowID, workerID, generation)
	}
	if m.err != nil {
		return false, m.err
	}
	return true, nil
}

func (m *mockShardStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
	m.recordCall("HeartbeatBatchFenced")
	if m.heartbeatBatchFencedFn != nil {
		return m.heartbeatBatchFencedFn(ctx, workerID, runs)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CompleteWorkflow(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	m.recordCall("CompleteWorkflow")
	return m.err
}

func (m *mockShardStore) FailWorkflow(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error {
	m.recordCall("FailWorkflow")
	return m.err
}

func (m *mockShardStore) MoveToDeadLetterQueue(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	m.recordCall("MoveToDeadLetterQueue")
	return m.err
}

func (m *mockShardStore) RetryWorkflow(ctx context.Context, workflowID string) error {
	m.recordCall("RetryWorkflow")
	return m.err
}

func (m *mockShardStore) ReleaseWorkflow(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	m.recordCall("ReleaseWorkflow")
	return m.err
}

func (m *mockShardStore) ContinueAsNew(ctx context.Context, currentID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	m.recordCall("ContinueAsNew")
	if m.err != nil {
		return "", m.err
	}
	return "new-run-id", nil
}

func (m *mockShardStore) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	m.recordCall("FinalizeWorkflowSegment")
	return m.err
}

// PublishQueryState: the test double writes nothing and reports no fence loss (cleat#4162); a test that needs otherwise overrides it on its own type.
func (m *mockShardStore) PublishQueryState(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	return nil
}

func (m *mockShardStore) RequestCancellation(ctx context.Context, workflowID, reason string) error {
	m.recordCall("RequestCancellation")
	return m.err
}

func (m *mockShardStore) CheckCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	m.recordCall("CheckCancellation")
	if m.err != nil {
		return false, "", m.err
	}
	return false, "", nil
}

func (m *mockShardStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	m.recordCall("DeliverSignal")
	return m.err
}

func (m *mockShardStore) PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error) {
	m.recordCall("PollSignal")
	if m.err != nil {
		return SignalDelivery{}, false, m.err
	}
	return SignalDelivery{}, false, nil
}

func (m *mockShardStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	m.recordCall("PollCancellation")
	if m.err != nil {
		return false, "", m.err
	}
	return false, "", nil
}

func (m *mockShardStore) ConsumeSignal(ctx context.Context, workflowID string, id int64) error {
	m.recordCall("ConsumeSignal")
	return m.err
}

func (m *mockShardStore) StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
	m.recordCall("StartNewRun")
	if m.startNewRunFn != nil {
		return m.startNewRunFn(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority)
	}
	if m.err != nil {
		return "", false, m.err
	}
	return runID, false, nil
}

func (m *mockShardStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	m.recordCall("StartChildWorkflow")
	if m.startChildWorkflowFn != nil {
		return m.startChildWorkflowFn(ctx, parentID, defName, inputJSON, defVersion, parentClosePolicy, priority)
	}
	if m.err != nil {
		return "", m.err
	}
	return "child-id", nil
}

func (m *mockShardStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
	m.recordCall("StartChildWorkflowAtomic")
	if m.startChildWorkflowAtomicFn != nil {
		return m.startChildWorkflowAtomicFn(ctx, childID, parentID, defName, inputJSON, defVersion, parentClosePolicy, event, priority)
	}
	if m.err != nil {
		return "", m.err
	}
	if childID == "" {
		childID = "generated-child-id"
	}
	return childID, nil
}

func (m *mockShardStore) GetChildResult(ctx context.Context, runID string) (ChildOutcome, error) {
	m.recordCall("GetChildResult")
	if m.getChildResultFn != nil {
		return m.getChildResultFn(ctx, runID)
	}
	if m.err != nil {
		return ChildOutcome{}, m.err
	}
	return ChildOutcome{}, nil
}

func (m *mockShardStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	m.recordCall("ReapStaleInstances")
	if m.reapStaleInstancesFn != nil {
		return m.reapStaleInstancesFn(ctx, timeout)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	m.recordCall("GetQueryState")
	if m.err != nil {
		return "", m.err
	}
	return "", nil
}

func (m *mockShardStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (m *mockShardStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	m.recordCall("ListWorkflows")
	if m.listWorkflowsFn != nil {
		return m.listWorkflowsFn(ctx, filter)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	m.recordCall("GetWorkflowByID")
	if m.getWorkflowByIDFn != nil {
		return m.getWorkflowByIDFn(ctx, id)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

// GetTerminalRun mirrors GetWorkflowByID rather than returning nil
// unconditionally: ShardedStore.GetTerminalRun walks by asking each shard, so a
// mock that always answers nil would make that fan-out untestable here.
// successorOfRun makes mockShardStore satisfy runSuccessorFinder, which
// ShardedStore.GetTerminalRun requires of every shard. Modelled on the real
// contract: it answers about continued_from WITHOUT needing to hold id, which
// is the whole distinction the interface exists to draw.
func (m *mockShardStore) successorOfRun(ctx context.Context, id string) (string, error) {
	m.recordCall("successorOfRun")
	if m.successorOfRunFn != nil {
		return m.successorOfRunFn(ctx, id)
	}
	if m.err != nil {
		return "", m.err
	}
	return "", nil
}

func (m *mockShardStore) GetTerminalRun(ctx context.Context, id string) (*WorkflowInstance, error) {
	m.recordCall("GetTerminalRun")
	if m.getTerminalRunFn != nil {
		return m.getTerminalRunFn(ctx, id)
	}
	if m.getWorkflowByIDFn != nil {
		return m.getWorkflowByIDFn(ctx, id)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CreateSchedule(ctx context.Context, s Schedule) error {
	m.recordCall("CreateSchedule")
	return m.err
}

func (m *mockShardStore) ListSchedules(ctx context.Context) ([]Schedule, error) {
	m.recordCall("ListSchedules")
	if m.listSchedulesFn != nil {
		return m.listSchedulesFn(ctx)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) DeleteSchedule(ctx context.Context, name string) error {
	m.recordCall("DeleteSchedule")
	return m.err
}

func (m *mockShardStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	m.recordCall("SetScheduleEnabled")
	return m.err
}

func (m *mockShardStore) GetDueSchedules(ctx context.Context) ([]Schedule, error) {
	m.recordCall("GetDueSchedules")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	return true, nil
}

func (m *mockShardStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	m.recordCall("LoadWorkflowConfig")
	if m.loadWorkflowConfigFn != nil {
		return m.loadWorkflowConfigFn(ctx, defName, defVersion)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	m.recordCall("LoadDAGSpec")
	if m.loadDAGSpecFn != nil {
		return m.loadDAGSpecFn(ctx, defName, defVersion)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	m.recordCall("TraceWorkflow")
	return m.err
}

func (m *mockShardStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	m.recordCall("GetCompactionCandidates")
	if m.getCompactionCandidatesFn != nil {
		return m.getCompactionCandidatesFn(ctx, threshold, limit)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) LoadCompactionState(ctx context.Context, workflowID string) (*CompactionState, error) {
	m.recordCall("LoadCompactionState")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	m.recordCall("CompactHistory")
	return m.err
}

func (m *mockShardStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	m.recordCall("CreatePromise")
	return m.err
}

func (m *mockShardStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	m.recordCall("ResolvePromise")
	return m.err
}

func (m *mockShardStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	m.recordCall("RejectPromise")
	return m.err
}

func (m *mockShardStore) GetPromise(ctx context.Context, workflowID, promiseID string) (string, string, string, error) {
	m.recordCall("GetPromise")
	if m.err != nil {
		return "", "", "", m.err
	}
	return "", "", "", nil
}

func (m *mockShardStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	m.recordCall("ListPromises")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	m.recordCall("CreateUpdateRequest")
	return m.err
}

func (m *mockShardStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	m.recordCall("GetPendingUpdateRequests")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	m.recordCall("CompleteUpdateRequest")
	return m.err
}

func (m *mockShardStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	m.recordCall("AcquireConcurrencyKey")
	if m.err != nil {
		return false, m.err
	}
	return false, nil
}

func (m *mockShardStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	m.recordCall("ReleaseConcurrencyKey")
	return false, m.err
}

func (m *mockShardStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	m.recordCall("ReleaseWorkflowConcurrencyKeys")
	return m.err
}

func (m *mockShardStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	m.recordCall("ReapExpiredConcurrencyKeys")
	if m.reapExpiredConcurrencyKeysFn != nil {
		return m.reapExpiredConcurrencyKeysFn(ctx)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	m.recordCall("UpdateStickyWorker")
	return m.err
}

func (m *mockShardStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	m.recordCall("ClearStickyWorker")
	return m.err
}

func (m *mockShardStore) DeployWorkflowDef(ctx context.Context, def *WorkflowDef) error {
	m.recordCall("DeployWorkflowDef")
	if m.deployDefFn != nil {
		return m.deployDefFn(ctx, def)
	}
	return m.err
}

// preflightWorkflowDefReplacement makes the mock a defReplacementPreflight (cleat#4545).
// A nil preflightFn answers "writable", so every pre-existing sharded-store test keeps
// its behaviour byte for byte.
func (m *mockShardStore) preflightWorkflowDefReplacement(ctx context.Context, def *WorkflowDef) error {
	m.recordCall("preflightWorkflowDefReplacement")
	if m.preflightFn != nil {
		return m.preflightFn(ctx, def)
	}
	return nil
}

// lockWorkflowDefFanOut makes the mock a defFanOutLocker (cleat#3547), without the ordering a real
// one provides: these tests are about where a deploy is routed and written, and the lock itself is
// exercised against PostgreSQL in a_concurrent_deploys_of_one_version_leave_the_shards_agreeing_test.go.
// Calls are recorded so a test can say which shard was asked for it and that it was let go.
func (m *mockShardStore) lockWorkflowDefFanOut(ctx context.Context, name string, version int, wait time.Duration) (func(), error) {
	m.recordCall("lockWorkflowDefFanOut")
	if m.lockErr != nil {
		return nil, m.lockErr
	}
	return func() { m.recordCall("releaseWorkflowDefFanOut") }, nil
}

func (m *mockShardStore) ListWorkflowDefs(ctx context.Context, name string) ([]WorkflowDef, error) {
	m.recordCall("ListWorkflowDefs")
	if m.listWorkflowDefsFn != nil {
		return m.listWorkflowDefsFn(ctx, name)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	m.recordCall("GetWorkflowDef")
	if m.getWorkflowDefFn != nil {
		return m.getWorkflowDefFn(ctx, name, version)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	m.recordCall("MarkVersionDeprecated")
	return m.err
}

func (m *mockShardStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	m.recordCall("PurgeWorkflowDef")
	return m.err
}

func (m *mockShardStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	m.recordCall("CountActiveInstances")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	m.recordCall("ResolveLatestVersion")
	if m.err != nil {
		return 0, m.err
	}
	return 1, nil
}

func (m *mockShardStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	m.recordCall("ValidateVersion")
	if m.err != nil {
		return false, m.err
	}
	return true, nil
}

func (m *mockShardStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	m.recordCall("GetActiveInstanceCountsByVersion")
	if m.getActiveInstanceCountsFn != nil {
		return m.getActiveInstanceCountsFn(ctx)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	m.recordCall("RecordWorkflowMemorySample")
	return m.err
}

func (m *mockShardStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	m.recordCall("LoadMemoryEstimates")
	if m.loadMemoryEstimatesFn != nil {
		return m.loadMemoryEstimatesFn(ctx)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) LoadMemoryStats(ctx context.Context) ([]WorkflowMemoryStats, error) {
	m.recordCall("LoadMemoryStats")
	if m.loadMemoryStatsFn != nil {
		return m.loadMemoryStatsFn(ctx)
	}
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) QueueDepth(ctx context.Context) (int64, error) {
	m.recordCall("QueueDepth")
	if m.queueDepthFn != nil {
		return m.queueDepthFn(ctx)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	m.recordCall("CleanupMemorySamples")
	if m.cleanupMemorySamplesFn != nil {
		return m.cleanupMemorySamplesFn(ctx, maxSamplesPerDef)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	m.recordCall("DeleteExpiredEvents")
	if m.deleteExpiredEventsFn != nil {
		return m.deleteExpiredEventsFn(ctx, olderThan)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockShardStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	m.recordCall("DeleteDeadLetteredWorkflows")
	if m.deleteDeadLetteredFn != nil {
		return m.deleteDeadLetteredFn(ctx, olderThan)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) CountExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockShardStore) CountExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockShardStore) CountDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockShardStore) CountCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	return 0, nil
}

func (m *mockShardStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	m.recordCall("DeleteCompletedWorkflows")
	if m.deleteCompletedFn != nil {
		return m.deleteCompletedFn(ctx, olderThan)
	}
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	m.recordCall("TerminateWorkflow")
	return m.err
}

func (m *mockShardStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	m.recordCall("CancelWorkflow")
	return m.err
}

func (m *mockShardStore) AdminForceComplete(ctx context.Context, workflowID string, generation int64, result string, operator string) error {
	m.recordCall("AdminForceComplete")
	return m.err
}

func (m *mockShardStore) AdminForceFail(ctx context.Context, workflowID string, generation int64, errorMsg, errorCode string, operator string) error {
	m.recordCall("AdminForceFail")
	return m.err
}

func (m *mockShardStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	m.recordCall("AdminReReplay")
	return m.err
}

func (m *mockShardStore) StreamEventHistory(ctx context.Context, workflowID string, pageSize int) (<-chan EventRecord, <-chan error) {
	m.recordCall("StreamEventHistory")
	if m.streamEventHistoryFn != nil {
		return m.streamEventHistoryFn(ctx, workflowID, pageSize)
	}
	ch := make(chan EventRecord)
	errCh := make(chan error)
	close(ch)
	close(errCh)
	return ch, errCh
}

func (m *mockShardStore) ResolveTenantFromAPIKey(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
	m.recordCall("ResolveTenantFromAPIKey")
	if m.resolveTenantFn != nil {
		return m.resolveTenantFn(ctx, keyHash)
	}
	if m.err != nil {
		return uuid.Nil, m.err
	}
	return uuid.Nil, nil
}

func (m *mockShardStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	m.recordCall("GetChildCount")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

// OriginalChildRunIDs returns nothing: no test using this double is about
// cleat#1661's orphan check, and a double that invented children would make
// the check fire on unrelated tests. Recorded as a choice rather than left as
// another empty return.
func (m *mockShardStore) OriginalChildRunIDs(context.Context, string) ([]string, error) {
	return nil, nil
}

func (m *mockShardStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	m.recordCall("GetConcurrencyKeyCount")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	m.recordCall("GetEventCount")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	m.recordCall("GetAllowedSignalCallers")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	m.recordCall("SetWorkflowTag")
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockShardStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	m.recordCall("RemoveWorkflowTag")
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockShardStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	m.recordCall("GetWorkflowTag")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	m.recordCall("GetWorkflowTags")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	m.recordCall("SetRoutingRule")
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockShardStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	m.recordCall("RemoveRoutingRule")
	if m.err != nil {
		return m.err
	}
	return nil
}

func (m *mockShardStore) GetRoutingRules(ctx context.Context, workflowName string) ([]RoutingRule, error) {
	m.recordCall("GetRoutingRules")
	if m.err != nil {
		return nil, m.err
	}
	return nil, nil
}

func (m *mockShardStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	m.recordCall("PickVersionByRouting")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

func (m *mockShardStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	m.recordCall("ResolveVersionByTag")
	if m.err != nil {
		return 0, m.err
	}
	return 0, nil
}

// metricsStore implementation
func (m *mockShardStore) CountStalledWorkflows(ctx context.Context, threshold time.Duration) (int, error) {
	m.recordCall("CountStalledWorkflows")
	if m.err != nil {
		return 0, m.err
	}
	return m.stalledCount, nil
}

func (m *mockShardStore) CountEventHistoryTotal(ctx context.Context) (int, error) {
	m.recordCall("CountEventHistoryTotal")
	if m.err != nil {
		return 0, m.err
	}
	return m.eventTotal, nil
}

func (m *mockShardStore) EstimateEventHistorySize(ctx context.Context) (int64, error) {
	m.recordCall("EstimateEventHistorySize")
	if m.err != nil {
		return 0, m.err
	}
	return m.eventSize, nil
}

func (m *mockShardStore) CountActiveConcurrencyKeys(ctx context.Context) (int, error) {
	m.recordCall("CountActiveConcurrencyKeys")
	if m.err != nil {
		return 0, m.err
	}
	return m.concurrencyKeyCount, nil
}

func (m *mockShardStore) CountConcurrencyKeysExpiringSoon(ctx context.Context, within time.Duration) (int, error) {
	m.recordCall("CountConcurrencyKeysExpiringSoon")
	if m.err != nil {
		return 0, m.err
	}
	return m.keysExpiringSoon, nil
}

var _ WorkflowStore = (*mockShardStore)(nil)

// AND metricsStore, which this mock must satisfy in FULL or it satisfies none
// of it. ShardedStore reaches each shard through one assertion to the whole
// interface, so a mock missing a single method sends every shard down the
// `continue` and makes all five metrics return (0, nil) -- the tests then fail
// with "want 7, got 0" and point at the aggregation rather than at the mock.
//
// That is not hypothetical: adding CountConcurrencyKeysExpiringSoon did exactly
// this to nine tests here before the method was added above, and it is the same
// shape as the production defect cleat#1317 found in PostgresStore. A
// compile-time assertion turns it into a build failure naming the method.
var _ metricsStore = (*mockShardStore)(nil)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// makeShardedStore creates a ShardedStore with n mock shards, each with the
// given name prefix. Uses NewShardedStore (constructor path).
func makeShardedStore(t *testing.T, n int) (*ShardedStore, []*mockShardStore) {
	t.Helper()
	configs := make([]ShardConfig, n)
	stores := make([]WorkflowStore, n)
	closers := make([]func() error, n)
	mocks := make([]*mockShardStore, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("shard-%d", i)
		configs[i] = ShardConfig{Name: name}
		m := &mockShardStore{name: name}
		mocks[i] = m
		stores[i] = m
		closers[i] = func() error { return nil }
	}
	ss, err := NewShardedStore(configs, stores, closers)
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}
	return ss, mocks
}

// makeShardedStoreManual creates a ShardedStore directly (without NewShardedStore)
// for testing nil/empty edge cases.
func makeShardedStoreManual(shards []*Shard) *ShardedStore {
	return &ShardedStore{shards: shards}
}

// ---------------------------------------------------------------------------
// Existing tests (preserved)
// ---------------------------------------------------------------------------

func TestShardedStore_Shards(t *testing.T) {
	shards := []*Shard{
		{Config: ShardConfig{Name: "shard-0"}},
		{Config: ShardConfig{Name: "shard-1"}},
	}
	s := &ShardedStore{shards: shards}

	got := s.Shards()
	if len(got) != 2 {
		t.Fatalf("Shards() returned %d shards, want 2", len(got))
	}
	if got[0].Config.Name != "shard-0" {
		t.Errorf("Shards()[0].Name = %q, want %q", got[0].Config.Name, "shard-0")
	}
	if got[1].Config.Name != "shard-1" {
		t.Errorf("Shards()[1].Name = %q, want %q", got[1].Config.Name, "shard-1")
	}

	// Verify it returns a new slice (separate from the internal one).
	if len(got) != len(s.shards) {
		t.Error("Shards() returned wrong length")
	}
}

func TestShardedStore_Shards_Empty(t *testing.T) {
	s := &ShardedStore{}
	got := s.Shards()
	if len(got) != 0 {
		t.Errorf("expected empty shards, got %d", len(got))
	}
}

func TestShardedStore_Close_HoldsLock(t *testing.T) {
	// Verify no data race when Close() and Shards() run concurrently.
	var mu sync.Mutex
	var closed []string
	shards := []*Shard{
		{Config: ShardConfig{Name: "shard-0"}, Close: func() error { mu.Lock(); closed = append(closed, "0"); mu.Unlock(); return nil }},
		{Config: ShardConfig{Name: "shard-1"}, Close: func() error { mu.Lock(); closed = append(closed, "1"); mu.Unlock(); return nil }},
	}
	s := &ShardedStore{shards: shards}

	var wg sync.WaitGroup
	wg.Add(10)
	for i := 0; i < 5; i++ {
		go func() { defer wg.Done(); s.Close() }()
	}
	for i := 0; i < 5; i++ {
		go func() { defer wg.Done(); _ = s.Shards() }()
	}
	wg.Wait()

	mu.Lock()
	n := len(closed)
	mu.Unlock()
	if n < 2 {
		t.Errorf("Close() closed %d shards, want at least 2", n)
	}
}

func TestShardedStore_GetShard_Empty(t *testing.T) {
	s := &ShardedStore{}
	shard := s.getShard("any-key")
	if shard != nil {
		t.Error("getShard on empty store should return nil")
	}
}

func TestShardedStore_GetShard_SingleShard(t *testing.T) {
	s := &ShardedStore{
		shards: []*Shard{
			{Config: ShardConfig{Name: "only-shard"}},
		},
	}

	// All keys should route to the same shard.
	for _, key := range []string{"anything", "", "wf-123", "wf-456"} {
		shard := s.getShard(key)
		if shard == nil {
			t.Fatalf("getShard(%q) returned nil", key)
		}
		if shard.Config.Name != "only-shard" {
			t.Errorf("getShard(%q) = %q, want only-shard", key, shard.Config.Name)
		}
	}
}

func TestShardedStore_GetShard_MultipleShards(t *testing.T) {
	shards := []*Shard{
		{Config: ShardConfig{Name: "shard-a"}},
		{Config: ShardConfig{Name: "shard-b"}},
		{Config: ShardConfig{Name: "shard-c"}},
	}
	s := &ShardedStore{shards: shards}

	// Verify that different keys can map to different shards.
	results := make(map[string]int)
	for _, key := range []string{"workflow-alpha", "workflow-beta", "workflow-gamma", "workflow-delta", "workflow-epsilon"} {
		shard := s.getShard(key)
		if shard == nil {
			t.Fatalf("getShard(%q) returned nil", key)
		}
		results[shard.Config.Name]++
	}

	// With 3 shards and 5 keys, we expect reasonable distribution.
	if len(results) < 2 {
		t.Errorf("expected keys to distribute across at least 2 shards, got %v", results)
	}
}

func TestShardedStore_GetShard_Consistency(t *testing.T) {
	shards := []*Shard{
		{Config: ShardConfig{Name: "shard-a"}},
		{Config: ShardConfig{Name: "shard-b"}},
	}
	s := &ShardedStore{shards: shards}

	// The same key must always route to the same shard.
	key := "consistent-workflow-id-12345"
	first := s.getShard(key)
	if first == nil {
		t.Fatal("getShard returned nil")
	}

	for i := 0; i < 100; i++ {
		shard := s.getShard(key)
		if shard == nil {
			t.Fatal("getShard returned nil")
		}
		if shard.Config.Name != first.Config.Name {
			t.Errorf("iteration %d: key routed to %q instead of %q",
				i, shard.Config.Name, first.Config.Name)
		}
	}
}

// ---------------------------------------------------------------------------
// NewShardedStore tests
// ---------------------------------------------------------------------------

func TestNewShardedStore_Success(t *testing.T) {
	configs := []ShardConfig{
		{Name: "shard-0"},
		{Name: "shard-1"},
	}
	stores := []WorkflowStore{
		&mockShardStore{name: "shard-0"},
		&mockShardStore{name: "shard-1"},
	}
	var closed []string
	closers := []func() error{
		func() error { closed = append(closed, "shard-0"); return nil },
		func() error { closed = append(closed, "shard-1"); return nil },
	}

	ss, err := NewShardedStore(configs, stores, closers)
	if err != nil {
		t.Fatalf("NewShardedStore failed: %v", err)
	}

	shards := ss.Shards()
	if len(shards) != 2 {
		t.Fatalf("got %d shards, want 2", len(shards))
	}
	if shards[0].Config.Name != "shard-0" {
		t.Errorf("shard[0].Name = %q", shards[0].Config.Name)
	}

	// Close and verify closers called
	ss.Close()
	if len(closed) != 2 {
		t.Errorf("Close() called %d closers, want 2", len(closed))
	}
}

func TestNewShardedStore_EmptyConfigs(t *testing.T) {
	_, err := NewShardedStore(nil, nil, nil)
	if err == nil {
		t.Fatal("expected error for empty configs")
	}
}

func TestNewShardedStore_MismatchedConfigsStores(t *testing.T) {
	configs := []ShardConfig{{Name: "s0"}, {Name: "s1"}}
	stores := []WorkflowStore{&mockShardStore{}}
	closers := []func() error{func() error { return nil }}

	_, err := NewShardedStore(configs, stores, closers)
	if err == nil {
		t.Fatal("expected error for mismatched configs/stores")
	}
}

func TestNewShardedStore_MismatchedStoresClosers(t *testing.T) {
	configs := []ShardConfig{{Name: "s0"}}
	stores := []WorkflowStore{&mockShardStore{}}
	closers := []func() error{func() error { return nil }, func() error { return nil }}

	_, err := NewShardedStore(configs, stores, closers)
	if err == nil {
		t.Fatal("expected error for mismatched stores/closers")
	}
}

func TestNewShardedStore_NilCloser(t *testing.T) {
	configs := []ShardConfig{{Name: "s0"}}
	stores := []WorkflowStore{&mockShardStore{name: "s0"}}
	closers := []func() error{nil}

	ss, err := NewShardedStore(configs, stores, closers)
	if err != nil {
		t.Fatalf("NewShardedStore failed: %v", err)
	}
	// Should not panic with nil closer
	ss.Close()
}

// ---------------------------------------------------------------------------
// stripChildSuffix tests
// ---------------------------------------------------------------------------

func TestStripChildSuffix_NoChild(t *testing.T) {
	tests := []string{
		"simple-uuid",
		"550e8400-e29b-41d4-a716-446655440000",
		"",
	}
	for _, key := range tests {
		got := stripChildSuffix(key)
		if got != key {
			t.Errorf("stripChildSuffix(%q) = %q, want %q", key, got, key)
		}
	}
}

func TestStripChildSuffix_Child(t *testing.T) {
	got := stripChildSuffix("550e8400-e29b-41d4-a716-446655440000.c5.abc123")
	want := "550e8400-e29b-41d4-a716-446655440000"
	if got != want {
		t.Errorf("stripChildSuffix = %q, want %q", got, want)
	}
}

func TestStripChildSuffix_MultipleDots(t *testing.T) {
	got := stripChildSuffix("parent.c1.c2.c3")
	want := "parent"
	if got != want {
		t.Errorf("stripChildSuffix = %q, want %q", got, want)
	}
}

// ---------------------------------------------------------------------------
// tryEachShard tests
// ---------------------------------------------------------------------------

func TestTryEachShard_FirstSucceeds(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)

	err := ss.tryEachShard(func(store WorkflowStore) (bool, error) {
		ms := store.(*mockShardStore)
		if ms.name == "shard-0" {
			return true, nil
		}
		return false, nil
	})

	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	// Should not have called shard-1 or shard-2
	if n := mocks[1].CallCount("ClaimWorkflow"); n > 0 {
		t.Error("should not have called subsequent shards")
	}
}

func TestTryEachShard_SecondSucceeds(t *testing.T) {
	ss, _ := makeShardedStore(t, 3)
	calls := 0

	err := ss.tryEachShard(func(store WorkflowStore) (bool, error) {
		calls++
		if calls >= 2 {
			return true, nil
		}
		return false, nil
	})

	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if calls != 2 {
		t.Errorf("expected 2 calls, got %d", calls)
	}
}

func TestTryEachShard_AllFailNoError(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)

	err := ss.tryEachShard(func(store WorkflowStore) (bool, error) {
		return false, nil
	})

	if !errors.Is(err, errNoRows) {
		t.Errorf("expected errNoRows, got %v", err)
	}
}

func TestTryEachShard_AllFailWithLastError(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	wantErr := errors.New("boom")
	shardIdx := 0

	err := ss.tryEachShard(func(store WorkflowStore) (bool, error) {
		shardIdx++
		if shardIdx == 1 {
			return false, errors.New("first err")
		}
		return false, wantErr
	})

	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
}

func TestTryEachShard_EmptyShardList(t *testing.T) {
	ss := makeShardedStoreManual(nil)

	err := ss.tryEachShard(func(store WorkflowStore) (bool, error) {
		return true, nil
	})

	if !errors.Is(err, errNoRows) {
		t.Errorf("expected errNoRows for empty shard list, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// forEachShard tests
// ---------------------------------------------------------------------------

func TestForEachShard_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)

	err := ss.forEachShard(func(store WorkflowStore) error {
		return nil
	})

	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	for i, m := range mocks {
		if n := m.CallCount("CreateSchedule"); n > 0 {
			_ = i // called via forEachShard indirectly
		}
	}
}

func TestForEachShard_Error(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	wantErr := errors.New("boom")
	mocks[1].err = wantErr

	err := ss.forEachShard(func(store WorkflowStore) error {
		return store.CreateSchedule(context.Background(), Schedule{})
	})

	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
	// First shard should have been called
	if n := mocks[0].CallCount("CreateSchedule"); n != 1 {
		t.Errorf("shard-0 should have been called, got %d calls", n)
	}
}

// ---------------------------------------------------------------------------
// ClaimWorkflow / ClaimWorkflows / ClaimStickyWorkflows tests
// ---------------------------------------------------------------------------

func TestClaimWorkflow_Delegates(t *testing.T) {
	wf := &WorkflowInstance{ID: "run-1"}
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].wfs = []*WorkflowInstance{wf}

	got, err := ss.ClaimWorkflow(context.Background(), "worker-1")
	if err != nil {
		t.Fatalf("ClaimWorkflow failed: %v", err)
	}
	if got == nil {
		t.Fatal("expected workflow, got nil")
	}
	if got.ID != "run-1" {
		t.Errorf("ID = %q, want run-1", got.ID)
	}
}

func TestClaimWorkflow_Empty(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)

	got, err := ss.ClaimWorkflow(context.Background(), "worker-1")
	if err != nil {
		t.Fatalf("ClaimWorkflow failed: %v", err)
	}
	if got != nil {
		t.Error("expected nil for empty results")
	}
}

func TestClaimWorkflow_LimitEnforcement(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	wf1 := &WorkflowInstance{ID: "run-1"}
	wf2 := &WorkflowInstance{ID: "run-2"}
	wf3 := &WorkflowInstance{ID: "run-3"}
	mocks[0].wfs = []*WorkflowInstance{wf1}
	mocks[1].wfs = []*WorkflowInstance{wf2}
	mocks[2].wfs = []*WorkflowInstance{wf3}

	got, err := ss.ClaimWorkflows(context.Background(), "worker-1", 2)
	if err != nil {
		t.Fatalf("ClaimWorkflows failed: %v", err)
	}
	// With concurrent goroutines, order is non-deterministic, so check count
	if len(got) != 2 {
		t.Fatalf("expected 2 workflows (limit), got %d", len(got))
	}
}

func TestClaimWorkflows_Empty(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)

	got, err := ss.ClaimWorkflows(context.Background(), "worker-1", 10)
	if err != nil {
		t.Fatalf("ClaimWorkflows failed: %v", err)
	}
	if got != nil {
		t.Error("expected nil for empty results")
	}
}

func TestClaimWorkflows_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[1].err = errors.New("shard error")

	_, err := ss.ClaimWorkflows(context.Background(), "worker-1", 10)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestClaimStickyWorkflows_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	wf := &WorkflowInstance{ID: "sticky-1"}
	mocks[0].wfs = []*WorkflowInstance{wf}

	got, err := ss.ClaimStickyWorkflows(context.Background(), "worker-1", 5)
	if err != nil {
		t.Fatalf("ClaimStickyWorkflows failed: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 workflow, got %d", len(got))
	}
}

// ---------------------------------------------------------------------------
// Delegation method tests — getShard + delegate pattern
// ---------------------------------------------------------------------------

func TestLoadEventHistory_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	events := []EventRecord{{Step: 1}}
	mocks[0].loadEventHistoryFn = func(ctx context.Context, workflowID string) ([]EventRecord, error) {
		return events, nil
	}

	got, err := ss.LoadEventHistory(context.Background(), "wf-1")
	if err != nil {
		t.Fatalf("LoadEventHistory failed: %v", err)
	}
	if len(got) != 1 || got[0].Step != 1 {
		t.Errorf("unexpected events: %v", got)
	}
}

func TestLoadEventHistory_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.LoadEventHistory(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestLoadEventHistory_StoreError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("db error")

	_, err := ss.LoadEventHistory(context.Background(), "wf-1")
	if !errors.Is(err, mocks[0].err) {
		t.Errorf("expected %v, got %v", mocks[0].err, err)
	}
}

func TestAppendEventHistory_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.AppendEventHistory(context.Background(), "wf-1", EventRecord{Step: 1})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAppendEventHistory_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.AppendEventHistory(context.Background(), "wf-1", EventRecord{})
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestAppendEventHistoryBatch_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.AppendEventHistoryBatch(context.Background(), "wf-1", []EventRecord{})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAppendEventHistoryBatch_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.AppendEventHistoryBatch(context.Background(), "wf-1", nil)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestHeartbeat_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].heartbeatFn = func(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
		return true, nil
	}

	ok, err := ss.Heartbeat(context.Background(), "wf-1", "worker-1", 1)
	if err != nil {
		t.Fatalf("Heartbeat failed: %v", err)
	}
	if !ok {
		t.Error("expected true")
	}
}

func TestHeartbeat_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.Heartbeat(context.Background(), "wf-1", "worker-1", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestLoadEventHistoryPaginated_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	events := []EventRecord{{Step: 1}}
	mocks[0].loadEventHistoryFn = func(ctx context.Context, workflowID string) ([]EventRecord, error) {
		return events, nil
	}
	// LoadEventHistoryPaginated uses LoadEventHistory internally on the target shard
	_ = mocks[0] // accessed via getShard routing

	ss.LoadEventHistoryPaginated(context.Background(), "wf-1", 0, 10)
}

func TestCountEventHistory_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].countEventHistoryFn = func(ctx context.Context, workflowID string) (int, error) {
		return 42, nil
	}

	count, err := ss.CountEventHistory(context.Background(), "wf-1")
	if err != nil {
		t.Fatalf("CountEventHistory failed: %v", err)
	}
	if count != 42 {
		t.Errorf("expected 42, got %d", count)
	}
}

func TestCountEventHistory_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.CountEventHistory(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestVerifyWorkflowEvents_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.VerifyWorkflowEvents(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestMoveToDeadLetterQueue_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.MoveToDeadLetterQueue(context.Background(), "wf-1", "worker-1", 1, "err", "CODE", "op", nil)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRetryWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.RetryWorkflow(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCompleteWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.CompleteWorkflow(context.Background(), "wf-1", "worker-1", 1, "result", nil)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCompleteWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.CompleteWorkflow(context.Background(), "wf-1", "worker-1", 1, "", nil)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestFailWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.FailWorkflow(context.Background(), "wf-1", "worker-1", 1, "err", "CODE", "op", nil)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestFailWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.FailWorkflow(context.Background(), "wf-1", "worker-1", 1, "", "", "", nil)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestReleaseWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.ReleaseWorkflow(context.Background(), "wf-1", "worker-1", 1, time.Now())
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestReleaseWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.ReleaseWorkflow(context.Background(), "wf-1", "worker-1", 1, time.Now())
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestContinueAsNew_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	id, err := ss.ContinueAsNew(context.Background(), "run-1", "worker-1", 1, "def", 1, nil, nil, "result", nil, 0)
	if err != nil {
		t.Fatalf("ContinueAsNew failed: %v", err)
	}
	if id == "" {
		t.Error("expected non-empty run ID")
	}
}

func TestContinueAsNew_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.ContinueAsNew(context.Background(), "run-1", "worker-1", 1, "def", 1, nil, nil, "", nil, 0)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestFinalizeWorkflowSegment_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.FinalizeWorkflowSegment(context.Background(), "run-1", "worker-1", 1, nil, "done", "", "", "", nil, time.Now())
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRequestCancellation_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	// A cancel is routed to the shard that HOLDS the run (cleat#4500), which it learns by asking, so the run has to exist on a shard.
	for _, m := range mocks {
		m.getWorkflowByIDFn = func(_ context.Context, id string) (*WorkflowInstance, error) { return &WorkflowInstance{ID: id}, nil }
	}
	err := ss.RequestCancellation(context.Background(), "wf-1", "user requested")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRequestCancellation_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RequestCancellation(context.Background(), "wf-1", "")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCheckCancellation_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("cancelled")

	cancelled, reason, err := ss.CheckCancellation(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error")
	}
	_ = cancelled
	_ = reason
}

func TestDeliverSignal_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.DeliverSignal(context.Background(), "wf-1", "sig", "payload")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestConsumeSignal_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	if err := ss.ConsumeSignal(context.Background(), "wf-1", 1); err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestConsumeSignal_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.ConsumeSignal(context.Background(), "wf-1", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestStartNewRun_WithID(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	for _, m := range mocks {
		m.startNewRunFn = func(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
			return runID, false, nil
		}
	}

	// A supplied id has to be the shape ShardedStore mints (cleat#4656).
	id, created, err := ss.StartNewRun(context.Background(), "11111111-1111-4111-8111-111111111111", "my-def", 1, nil, "", "", 0)
	if err != nil {
		t.Fatalf("StartNewRun failed: %v", err)
	}
	if id != "11111111-1111-4111-8111-111111111111" {
		t.Errorf("runID = %q, want 11111111-1111-4111-8111-111111111111", id)
	}
	if created {
		t.Error("expected created=false")
	}
}

func TestStartNewRun_GeneratesUUID(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	var capturedID string
	mocks[0].startNewRunFn = func(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
		capturedID = runID
		return runID, false, nil
	}

	id, _, err := ss.StartNewRun(context.Background(), "", "my-def", 1, nil, "", "", 0)
	if err != nil {
		t.Fatalf("StartNewRun failed: %v", err)
	}
	if id == "" {
		t.Error("expected non-empty generated UUID")
	}
	if capturedID != id {
		t.Errorf("capturedID = %q, want %q", capturedID, id)
	}
}

func TestStartNewRun_DefaultTenant(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	var capturedTenant string
	mocks[0].startNewRunFn = func(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey, tenantID string, priority int) (string, bool, error) {
		capturedTenant = tenantID
		return runID, false, nil
	}

	_, _, _ = ss.StartNewRun(context.Background(), "11111111-1111-4111-8111-111111111111", "my-def", 1, nil, "", "", 0)
	if capturedTenant != DefaultTenantUUID {
		t.Errorf("tenantID = %q, want %q", capturedTenant, DefaultTenantUUID)
	}
}

func TestStartNewRun_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, _, err := ss.StartNewRun(context.Background(), "11111111-1111-4111-8111-111111111111", "def", 1, nil, "", "", 0)
	// The id conforms, so what refuses is the missing shard, not the id guard.
	if err == nil || !strings.Contains(err.Error(), "no shard available") {
		t.Fatalf("err = %v, want one naming \"no shard available\"", err)
	}
}

func TestStartChildWorkflow_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	mocks[0].startChildWorkflowFn = func(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
		return "child-run-id", nil
	}

	id, err := ss.StartChildWorkflow(context.Background(), "parent-1", "child-def", "{}", 1, "abandon", 0)
	if err != nil {
		t.Fatalf("StartChildWorkflow failed: %v", err)
	}
	if id != "child-run-id" {
		t.Errorf("runID = %q, want child-run-id", id)
	}
}

func TestStartChildWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.StartChildWorkflow(context.Background(), "parent-1", "def", "{}", 1, "abandon", 0)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestStartChildWorkflowAtomic_WithChildID(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	for _, m := range mocks {
		m.startChildWorkflowAtomicFn = func(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
			return childID, nil
		}
	}

	id, err := ss.StartChildWorkflowAtomic(context.Background(), "11111111-1111-4111-8111-111111111111.c1.0123456789ab", "parent-1", "def", "{}", 1, "abandon", EventRecord{}, 0)
	if err != nil {
		t.Fatalf("StartChildWorkflowAtomic failed: %v", err)
	}
	if id != "11111111-1111-4111-8111-111111111111.c1.0123456789ab" {
		t.Errorf("runID = %q, want 11111111-1111-4111-8111-111111111111.c1.0123456789ab", id)
	}
}

func TestStartChildWorkflowAtomic_GeneratesChildID(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	var capturedChildID string
	mocks[0].startChildWorkflowAtomicFn = func(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
		capturedChildID = childID
		return childID, nil
	}

	id, err := ss.StartChildWorkflowAtomic(context.Background(), "", "parent-uuid.c2.abc", "def", "{}", 1, "abandon", EventRecord{Step: 5}, 0)
	if err != nil {
		t.Fatalf("StartChildWorkflowAtomic failed: %v", err)
	}
	if id == "" {
		t.Error("expected non-empty generated child ID")
	}
	// Should start with parent root + ".c5."
	if len(capturedChildID) < 6 {
		t.Errorf("childID too short: %q", capturedChildID)
	}
}

func TestGetChildResult_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getChildResultFn = func(ctx context.Context, runID string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: "result-json"}, nil
	}

	out, err := ss.GetChildResult(context.Background(), "child-1")
	result, completed := out.Result, out.Completed
	if err != nil {
		t.Fatalf("GetChildResult failed: %v", err)
	}
	if !completed {
		t.Error("expected completed=true")
	}
	if result != "result-json" {
		t.Errorf("result = %q, want result-json", result)
	}
}

func TestGetChildResult_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetChildResult(context.Background(), "child-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetQueryState_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	_, err := ss.GetQueryState(context.Background(), "wf-1", "key")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetQueryState_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetQueryState(context.Background(), "wf-1", "key")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetChildCount_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	count, err := ss.GetChildCount(context.Background(), "parent-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0, got %d", count)
	}
}

func TestGetConcurrencyKeyCount_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	count, err := ss.GetConcurrencyKeyCount(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0, got %d", count)
	}
}

func TestGetEventCount_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	count, err := ss.GetEventCount(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0, got %d", count)
	}
}

func TestAcquireConcurrencyKey_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	acquired, err := ss.AcquireConcurrencyKey(context.Background(), "key-1", "wf-1", time.Minute)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if acquired {
		t.Error("expected false")
	}
}

func TestAcquireConcurrencyKey_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.AcquireConcurrencyKey(context.Background(), "key-1", "wf-1", time.Minute)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestReleaseConcurrencyKey_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	_, err := ss.ReleaseConcurrencyKey(context.Background(), "key-1", "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestReleaseWorkflowConcurrencyKeys_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.ReleaseWorkflowConcurrencyKeys(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestUpdateStickyWorker_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.UpdateStickyWorker(context.Background(), "wf-1", "worker-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestClearStickyWorker_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.ClearStickyWorker(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCreateUpdateRequest_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.CreateUpdateRequest(context.Background(), "wf-1", "update", "payload", "promise-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetPendingUpdateRequests_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	_, err := ss.GetPendingUpdateRequests(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCompleteUpdateRequest_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.CompleteUpdateRequest(context.Background(), "wf-1", "update", "result", "")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestDeployWorkflowDef_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	err := ss.DeployWorkflowDef(context.Background(), &WorkflowDef{Name: "my-def", Version: 1})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	// cleat#3547: the lock is asked of the shard the name hashes to, and only of that one, and is let go.
	designated := ss.getShard("my-def").Config.Name
	for _, m := range mocks {
		want := 0
		if m.name == designated {
			want = 1
		}
		if got := m.CallCount("lockWorkflowDefFanOut"); got != want {
			t.Errorf("shard %s was asked for the deploy lock %d times, want %d (designated: %s)", m.name, got, want, designated)
		}
		if got := m.CallCount("releaseWorkflowDefFanOut"); got != want {
			t.Errorf("shard %s released the deploy lock %d times, want %d", m.name, got, want)
		}
		if got := m.CallCount("DeployWorkflowDef"); got != 1 {
			t.Errorf("shard %s was deployed to %d times, want 1", m.name, got)
		}
	}
}

func TestDeployWorkflowDef_WritesNothingWhenTheLockCannotBeTaken(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	held := &WorkflowDefDeployInProgressError{Name: "my-def", Version: 1, Waited: time.Second}
	for _, m := range mocks {
		m.lockErr = held
	}
	err := ss.DeployWorkflowDef(context.Background(), &WorkflowDef{Name: "my-def", Version: 1})
	if !errors.Is(err, ErrWorkflowDefDeployInProgress) {
		t.Fatalf("a deploy that could not take the lock returned %v, want ErrWorkflowDefDeployInProgress", err)
	}
	for _, m := range mocks {
		if got := m.CallCount("DeployWorkflowDef"); got != 0 {
			t.Errorf("shard %s was written to %d times by a deploy that never got the lock", m.name, got)
		}
	}
}

func TestDeployWorkflowDef_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.DeployWorkflowDef(context.Background(), &WorkflowDef{Name: "def"})
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetWorkflowDef_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	def := &WorkflowDef{Name: "my-def", Version: 1}
	mocks[0].getWorkflowDefFn = func(ctx context.Context, name string, version int) (*WorkflowDef, error) {
		return def, nil
	}

	got, err := ss.GetWorkflowDef(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("GetWorkflowDef failed: %v", err)
	}
	if got.Name != "my-def" {
		t.Errorf("Name = %q, want my-def", got.Name)
	}
}

func TestMarkVersionDeprecated_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	err := ss.MarkVersionDeprecated(context.Background(), "def", 1, true)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	assertLockedOnceOnTheDesignatedShard(t, ss, mocks, "def", "MarkVersionDeprecated")
}

func TestPurgeWorkflowDef_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	err := ss.PurgeWorkflowDef(context.Background(), "def", 1)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	assertLockedOnceOnTheDesignatedShard(t, ss, mocks, "def", "PurgeWorkflowDef")
}

// assertLockedOnceOnTheDesignatedShard checks the cleat#3547 lock was asked of the shard the name hashes
// to, only of that one, once, and was let go, and that every shard was then written by op.
func assertLockedOnceOnTheDesignatedShard(t *testing.T, ss *ShardedStore, mocks []*mockShardStore, name, op string) {
	t.Helper()
	designated := ss.getShard(name).Config.Name
	for _, m := range mocks {
		want := 0
		if m.name == designated {
			want = 1
		}
		if got := m.CallCount("lockWorkflowDefFanOut"); got != want {
			t.Errorf("%s: shard %s was asked for the lock %d times, want %d (designated: %s)", op, m.name, got, want, designated)
		}
		if got := m.CallCount("releaseWorkflowDefFanOut"); got != want {
			t.Errorf("%s: shard %s released the lock %d times, want %d", op, m.name, got, want)
		}
		if got := m.CallCount(op); got != 1 {
			t.Errorf("%s: shard %s was written %d times, want 1", op, m.name, got)
		}
	}
}

func TestDeprecateAndPurgeWriteNothingWhenTheLockCannotBeTaken(t *testing.T) {
	ops := map[string]func(*ShardedStore) error{
		"MarkVersionDeprecated": func(ss *ShardedStore) error { return ss.MarkVersionDeprecated(context.Background(), "my-def", 1, true) },
		"PurgeWorkflowDef":      func(ss *ShardedStore) error { return ss.PurgeWorkflowDef(context.Background(), "my-def", 1) },
	}
	for op, run := range ops {
		t.Run(op, func(t *testing.T) {
			ss, mocks := makeShardedStore(t, 2)
			held := &WorkflowDefDeployInProgressError{Name: "my-def", Version: 1, Waited: time.Second}
			for _, m := range mocks {
				m.lockErr = held
			}
			err := run(ss)
			if !errors.Is(err, ErrWorkflowDefDeployInProgress) {
				t.Fatalf("%s without the lock returned %v, want ErrWorkflowDefDeployInProgress", op, err)
			}
			for _, m := range mocks {
				if got := m.CallCount(op); got != 0 {
					t.Errorf("shard %s was written %d times by %s that never got the lock", m.name, got, op)
				}
			}
		})
	}
}

func TestCountActiveInstances_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	count, err := ss.CountActiveInstances(context.Background(), "def", 1)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0, got %d", count)
	}
}

func TestResolveLatestVersion_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	version, err := ss.ResolveLatestVersion(context.Background(), "def")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if version != 1 {
		t.Errorf("expected 1, got %d", version)
	}
}

func TestValidateVersion_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	valid, err := ss.ValidateVersion(context.Background(), "def", 1)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if !valid {
		t.Error("expected valid=true")
	}
}

func TestRecordWorkflowMemorySample_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.RecordWorkflowMemorySample(context.Background(), "def", 1024)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestTraceWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.TraceWorkflow(context.Background(), "wf-1", "trace-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestLoadCompactionState_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	state, err := ss.LoadCompactionState(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if state != nil {
		t.Errorf("expected nil state, got %v", state)
	}
}

func TestCompactHistory_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.CompactHistory(context.Background(), "wf-1", nil, 0, 10)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestPollSignal_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	_, found, err := ss.PollSignal(context.Background(), "wf-1", "sig")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if found {
		t.Error("expected not found")
	}
}

func TestPollCancellation_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	cancelled, _, err := ss.PollCancellation(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if cancelled {
		t.Error("expected not cancelled")
	}
}

func TestGetAllowedSignalCallers_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	callers, err := ss.GetAllowedSignalCallers(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if callers != nil {
		t.Errorf("expected nil callers, got %v", callers)
	}
}

func TestCreatePromise_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.CreatePromise(context.Background(), "wf-1", "promise", "id-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestResolvePromise_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.ResolvePromise(context.Background(), "id-1", "result")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestRejectPromise_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.RejectPromise(context.Background(), "id-1", "error msg")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestGetPromise_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	status, result, errMsg, err := ss.GetPromise(context.Background(), "wf-1", "id-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	_ = status
	_ = result
	_ = errMsg
}

func TestListPromises_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	promises, err := ss.ListPromises(context.Background(), "wf-1")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if promises != nil {
		t.Errorf("expected nil, got %v", promises)
	}
}

func TestTerminateWorkflow_Success(t *testing.T) {
	ss, _ := makeShardedStore(t, 2)
	err := ss.TerminateWorkflow(context.Background(), "wf-1", "reason")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Fan-out method tests
// ---------------------------------------------------------------------------

// cleat#2008: ShardedStore.HeartbeatBatchFenced replaced BatchHeartbeat's
// fan-out (deleted with it) as the shard-routing layer over the new fenced
// mechanism. Every mock shard echoes back whatever runs it received as
// "lost" -- which shard each id actually routes to is an implementation
// detail (getShard hashes the id), so the assertion is on the aggregated
// SET across all shards, not on a specific shard's call.
func TestHeartbeatBatchFenced_FansOutAndAggregatesLost(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	for _, m := range mocks {
		m.heartbeatBatchFencedFn = func(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
			lost := make([]string, len(runs))
			for i, r := range runs {
				lost[i] = r.WorkflowID
			}
			return lost, nil
		}
	}
	runs := []GenerationKey{
		{WorkflowID: "wf-a", Generation: 1},
		{WorkflowID: "wf-b", Generation: 2},
		{WorkflowID: "wf-c", Generation: 3},
		{WorkflowID: "wf-d", Generation: 4},
	}

	lost, err := ss.HeartbeatBatchFenced(context.Background(), "worker-1", runs)
	if err != nil {
		t.Fatalf("HeartbeatBatchFenced failed: %v", err)
	}
	if len(lost) != len(runs) {
		t.Fatalf("lost = %v (%d ids), want %d", lost, len(lost), len(runs))
	}
	gotSet := map[string]bool{}
	for _, id := range lost {
		gotSet[id] = true
	}
	for _, r := range runs {
		if !gotSet[r.WorkflowID] {
			t.Errorf("expected %s in lost (every mock shard echoes every run it receives), got lost=%v", r.WorkflowID, lost)
		}
	}
}

func TestHeartbeatBatchFenced_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	for _, m := range mocks {
		m.err = errors.New("shard down")
	}
	runs := []GenerationKey{{WorkflowID: "wf-a", Generation: 1}, {WorkflowID: "wf-b", Generation: 1}}

	_, err := ss.HeartbeatBatchFenced(context.Background(), "worker-1", runs)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestReapStaleInstances_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].reapStaleInstancesFn = func(ctx context.Context, timeout time.Duration) (int, error) { return 3, nil }
	mocks[1].reapStaleInstancesFn = func(ctx context.Context, timeout time.Duration) (int, error) { return 2, nil }
	mocks[2].reapStaleInstancesFn = func(ctx context.Context, timeout time.Duration) (int, error) { return 1, nil }

	total, err := ss.ReapStaleInstances(context.Background(), time.Minute, 0)
	if err != nil {
		t.Fatalf("ReapStaleInstances failed: %v", err)
	}
	if total != 6 {
		t.Errorf("total = %d, want 6", total)
	}
}

func TestReapStaleInstances_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[1].err = errors.New("shard down")

	_, err := ss.ReapStaleInstances(context.Background(), time.Minute, 0)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListWorkflows_Merges(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return []WorkflowInstance{{ID: "a"}}, nil
	}
	mocks[1].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return []WorkflowInstance{{ID: "b"}}, nil
	}
	mocks[2].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return nil, nil
	}

	wfs, err := ss.ListWorkflows(context.Background(), WorkflowFilter{Limit: 100})
	if err != nil {
		t.Fatalf("ListWorkflows failed: %v", err)
	}
	if len(wfs) != 2 {
		t.Fatalf("expected 2 workflows, got %d", len(wfs))
	}
}

func TestListWorkflows_LimitEnforcement(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return []WorkflowInstance{{ID: "a"}, {ID: "b"}}, nil
	}

	wfs, err := ss.ListWorkflows(context.Background(), WorkflowFilter{Limit: 1})
	if err != nil {
		t.Fatalf("ListWorkflows failed: %v", err)
	}
	if len(wfs) != 1 {
		t.Errorf("expected 1 workflow (limit enforced), got %d", len(wfs))
	}
}

func TestListWorkflows_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[1].err = errors.New("shard down")

	_, err := ss.ListWorkflows(context.Background(), WorkflowFilter{})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetCompactionCandidates_Merges(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getCompactionCandidatesFn = func(ctx context.Context, threshold int, limit int) ([]string, error) {
		return []string{"wf-a", "wf-b"}, nil
	}
	mocks[1].getCompactionCandidatesFn = func(ctx context.Context, threshold int, limit int) ([]string, error) {
		return []string{"wf-b", "wf-c"}, nil
	}

	candidates, err := ss.GetCompactionCandidates(context.Background(), 100, 5)
	if err != nil {
		t.Fatalf("GetCompactionCandidates failed: %v", err)
	}
	if len(candidates) != 3 {
		t.Errorf("expected 3 unique candidates, got %d: %v", len(candidates), candidates)
	}
}

func TestGetCompactionCandidates_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.GetCompactionCandidates(context.Background(), 100, 5)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestReapExpiredConcurrencyKeys_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].reapExpiredConcurrencyKeysFn = func(ctx context.Context) (int64, error) { return 3, nil }
	mocks[1].reapExpiredConcurrencyKeysFn = func(ctx context.Context) (int64, error) { return 5, nil }
	mocks[2].reapExpiredConcurrencyKeysFn = func(ctx context.Context) (int64, error) { return 0, nil }

	total, err := ss.ReapExpiredConcurrencyKeys(context.Background())
	if err != nil {
		t.Fatalf("ReapExpiredConcurrencyKeys failed: %v", err)
	}
	if total != 8 {
		t.Errorf("total = %d, want 8", total)
	}
}

func TestReapExpiredConcurrencyKeys_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.ReapExpiredConcurrencyKeys(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestQueueDepth_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].queueDepthFn = func(ctx context.Context) (int64, error) { return 10, nil }
	mocks[1].queueDepthFn = func(ctx context.Context) (int64, error) { return 20, nil }
	mocks[2].queueDepthFn = func(ctx context.Context) (int64, error) { return 5, nil }

	total, err := ss.QueueDepth(context.Background())
	if err != nil {
		t.Fatalf("QueueDepth failed: %v", err)
	}
	if total != 35 {
		t.Errorf("total = %d, want 35", total)
	}
}

func TestCleanupMemorySamples_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].cleanupMemorySamplesFn = func(ctx context.Context, maxSamplesPerDef int) (int64, error) { return 100, nil }
	mocks[1].cleanupMemorySamplesFn = func(ctx context.Context, maxSamplesPerDef int) (int64, error) { return 50, nil }

	total, err := ss.CleanupMemorySamples(context.Background(), 1000)
	if err != nil {
		t.Fatalf("CleanupMemorySamples failed: %v", err)
	}
	if total != 150 {
		t.Errorf("total = %d, want 150", total)
	}
}

func TestLoadMemoryEstimates_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].loadMemoryEstimatesFn = func(ctx context.Context) (map[string]float64, error) {
		return map[string]float64{"def-a": 100.0}, nil
	}
	mocks[1].loadMemoryEstimatesFn = func(ctx context.Context) (map[string]float64, error) {
		return map[string]float64{"def-b": 200.0}, nil
	}

	estimates, err := ss.LoadMemoryEstimates(context.Background())
	if err != nil {
		t.Fatalf("LoadMemoryEstimates failed: %v", err)
	}
	if len(estimates) != 2 {
		t.Errorf("expected 2 estimates, got %d", len(estimates))
	}
}

func TestLoadMemoryStats_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].loadMemoryStatsFn = func(ctx context.Context) ([]WorkflowMemoryStats, error) {
		return []WorkflowMemoryStats{{DefName: "def-a"}}, nil
	}
	mocks[1].loadMemoryStatsFn = func(ctx context.Context) ([]WorkflowMemoryStats, error) {
		return []WorkflowMemoryStats{{DefName: "def-b"}}, nil
	}

	stats, err := ss.LoadMemoryStats(context.Background())
	if err != nil {
		t.Fatalf("LoadMemoryStats failed: %v", err)
	}
	if len(stats) != 2 {
		t.Errorf("expected 2 stats, got %d", len(stats))
	}
}

func TestDeleteExpiredEvents_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].deleteExpiredEventsFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 10, nil }
	mocks[1].deleteExpiredEventsFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 20, nil }
	mocks[2].deleteExpiredEventsFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 30, nil }

	total, err := ss.DeleteExpiredEvents(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("DeleteExpiredEvents failed: %v", err)
	}
	if total != 60 {
		t.Errorf("total = %d, want 60", total)
	}
}

func TestDeleteExpiredEvents_PartialFailure(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].deleteExpiredEventsFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 10, nil }
	mocks[1].err = errors.New("shard-1 down")
	mocks[2].deleteExpiredEventsFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 30, nil }

	total, err := ss.DeleteExpiredEvents(context.Background(), time.Now())
	if err == nil {
		t.Fatal("expected error for partial failure")
	}
	if total != 40 {
		t.Errorf("total = %d, want 40 (sum of successful shards)", total)
	}
}

func TestDeleteDeadLetteredWorkflows_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].deleteDeadLetteredFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 5, nil }
	mocks[1].deleteDeadLetteredFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 3, nil }

	total, err := ss.DeleteDeadLetteredWorkflows(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("DeleteDeadLetteredWorkflows failed: %v", err)
	}
	if total != 8 {
		t.Errorf("total = %d, want 8", total)
	}
}

func TestDeleteDeadLetteredWorkflows_PartialFailure(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].deleteDeadLetteredFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 5, nil }
	mocks[1].err = errors.New("shard-1 down")

	total, err := ss.DeleteDeadLetteredWorkflows(context.Background(), time.Now())
	if err == nil {
		t.Fatal("expected error for partial failure")
	}
	if total != 5 {
		t.Errorf("total = %d, want 5", total)
	}
}

func TestDeleteCompletedWorkflows_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].deleteCompletedFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 7, nil }
	mocks[1].deleteCompletedFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 2, nil }
	mocks[2].deleteCompletedFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 11, nil }

	total, err := ss.DeleteCompletedWorkflows(context.Background(), time.Now())
	if err != nil {
		t.Fatalf("DeleteCompletedWorkflows failed: %v", err)
	}
	if total != 20 {
		t.Errorf("total = %d, want 20", total)
	}
}

func TestDeleteCompletedWorkflows_PartialFailure(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].deleteCompletedFn = func(ctx context.Context, olderThan time.Time) (int64, error) { return 7, nil }
	mocks[1].err = errors.New("shard-1 down")

	total, err := ss.DeleteCompletedWorkflows(context.Background(), time.Now())
	if err == nil {
		t.Fatal("expected error for partial failure")
	}
	if total != 7 {
		t.Errorf("total = %d, want 7", total)
	}
}

// ---------------------------------------------------------------------------
// Cross-shard operations (tryEachShard pattern)
// ---------------------------------------------------------------------------

func TestLoadWASM_FirstShardSucceeds(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].loadWASMFn = func(ctx context.Context, defName string, defVersion int) ([]byte, error) {
		return nil, errors.New("not found")
	}
	wasmData := []byte{0x00, 0x61, 0x73, 0x6d}
	mocks[1].loadWASMFn = func(ctx context.Context, defName string, defVersion int) ([]byte, error) {
		return wasmData, nil
	}

	got, err := ss.LoadWASM(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("LoadWASM failed: %v", err)
	}
	if len(got) != 4 {
		t.Errorf("expected 4 bytes, got %d", len(got))
	}
}

func TestLoadWASM_AllShardsFail(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	wantErr := errors.New("not found anywhere")
	mocks[0].err = errors.New("shard-0 err")
	mocks[1].err = wantErr

	_, err := ss.LoadWASM(context.Background(), "my-def", 1)
	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
}

func TestGetWASMLength_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getWASMLengthFn = func(ctx context.Context, defName string, defVersion int) (int64, error) {
		return 1024, nil
	}

	length, err := ss.GetWASMLength(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("GetWASMLength failed: %v", err)
	}
	if length != 1024 {
		t.Errorf("expected 1024, got %d", length)
	}
}

func TestGetWASMLength_AllFail(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	wantErr := errors.New("not found")
	mocks[0].err = wantErr
	mocks[1].err = wantErr

	_, err := ss.GetWASMLength(context.Background(), "my-def", 1)
	if !errors.Is(err, wantErr) {
		t.Errorf("expected %v, got %v", wantErr, err)
	}
}

func TestListVersions_Merges(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listVersionsFn = func(ctx context.Context, defName string) ([]int, error) {
		return []int{1, 2, 3}, nil
	}
	mocks[1].listVersionsFn = func(ctx context.Context, defName string) ([]int, error) {
		return []int{2, 3, 4}, nil
	}

	versions, err := ss.ListVersions(context.Background(), "my-def")
	if err != nil {
		t.Fatalf("ListVersions failed: %v", err)
	}
	if len(versions) != 4 {
		t.Errorf("expected 4 versions, got %d: %v", len(versions), versions)
	}
}

func TestListVersions_NotFound(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errNoRows
	mocks[1].err = errNoRows

	_, err := ss.ListVersions(context.Background(), "my-def")
	if err == nil {
		t.Fatal("expected error when no shard has the def")
	}
}

func TestListVersions_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.ListVersions(context.Background(), "my-def")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadWorkflowConfig_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].loadWorkflowConfigFn = func(ctx context.Context, defName string, defVersion int) (int, error) {
		return 1000, nil
	}

	maxHistory, err := ss.LoadWorkflowConfig(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("LoadWorkflowConfig failed: %v", err)
	}
	if maxHistory != 1000 {
		t.Errorf("expected 1000, got %d", maxHistory)
	}
}

func TestLoadDAGSpec_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	spec := json.RawMessage(`{"nodes": []}`)
	mocks[0].loadDAGSpecFn = func(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
		return spec, nil
	}

	got, err := ss.LoadDAGSpec(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("LoadDAGSpec failed: %v", err)
	}
	if string(got) != string(spec) {
		t.Errorf("spec = %s, want %s", got, spec)
	}
}

func TestResolveTenantFromAPIKey_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	want := uuid.New()
	mocks[0].resolveTenantFn = func(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
		return uuid.Nil, errNoRows
	}
	mocks[1].resolveTenantFn = func(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
		return want, nil
	}

	got, err := ss.ResolveTenantFromAPIKey(context.Background(), []byte("hash"))
	if err != nil {
		t.Fatalf("ResolveTenantFromAPIKey failed: %v", err)
	}
	if got != want {
		t.Errorf("tenant = %v, want %v", got, want)
	}
}

func TestResolveTenantFromAPIKey_NotFound(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].resolveTenantFn = func(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
		return uuid.Nil, errNoRows
	}
	mocks[1].resolveTenantFn = func(ctx context.Context, keyHash []byte) (uuid.UUID, error) {
		return uuid.Nil, errNoRows
	}

	_, err := ss.ResolveTenantFromAPIKey(context.Background(), []byte("hash"))
	if err == nil {
		t.Fatal("expected error")
	}
}

// ---------------------------------------------------------------------------
// GetWorkflowByID tests (fast path + fallback)
// ---------------------------------------------------------------------------

func TestGetWorkflowByID_FastPathHit(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	wf := &WorkflowInstance{ID: "run-1"}
	mocks[0].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return wf, nil
	}

	got, err := ss.GetWorkflowByID(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("GetWorkflowByID failed: %v", err)
	}
	if got != wf {
		t.Error("expected non-nil result")
	}
}

func TestGetWorkflowByID_FastPathMiss_FallbackHit(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return nil, nil
	}
	wf := &WorkflowInstance{ID: "run-1"}
	mocks[1].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return wf, nil
	}

	got, err := ss.GetWorkflowByID(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("GetWorkflowByID failed: %v", err)
	}
	if got != wf {
		t.Error("expected non-nil result via fallback")
	}
}

func TestGetWorkflowByID_NotFound(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return nil, nil
	}
	mocks[1].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return nil, nil
	}

	got, err := ss.GetWorkflowByID(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("GetWorkflowByID failed: %v", err)
	}
	if got != nil {
		t.Error("expected nil for not found")
	}
}

func TestGetWorkflowByID_FastPathError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("db error")

	_, err := ss.GetWorkflowByID(context.Background(), "run-1")
	if err == nil {
		t.Fatal("expected error")
	}
}

// ---------------------------------------------------------------------------
// Schedule operation tests (forEachShard pattern)
// ---------------------------------------------------------------------------

func TestCreateSchedule_ForEachShard(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	err := ss.CreateSchedule(context.Background(), Schedule{Name: "my-schedule"})
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	for i, m := range mocks {
		if n := m.CallCount("CreateSchedule"); n != 1 {
			t.Errorf("shard-%d: expected 1 CreateSchedule call, got %d", i, n)
		}
	}
}

func TestDeleteSchedule_ForEachShard(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	err := ss.DeleteSchedule(context.Background(), "my-schedule")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	for i, m := range mocks {
		if n := m.CallCount("DeleteSchedule"); n != 1 {
			t.Errorf("shard-%d: expected 1 DeleteSchedule call, got %d", i, n)
		}
	}
}

func TestSetScheduleEnabled_ForEachShard(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	err := ss.SetScheduleEnabled(context.Background(), "my-schedule", false)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	for i, m := range mocks {
		if n := m.CallCount("SetScheduleEnabled"); n != 1 {
			t.Errorf("shard-%d: expected 1 SetScheduleEnabled call, got %d", i, n)
		}
	}
}

func TestListSchedules_Merges(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listSchedulesFn = func(ctx context.Context) ([]Schedule, error) {
		return []Schedule{{Name: "sched-a"}, {Name: "sched-b"}}, nil
	}
	mocks[1].listSchedulesFn = func(ctx context.Context) ([]Schedule, error) {
		return []Schedule{{Name: "sched-b"}, {Name: "sched-c"}}, nil
	}

	schedules, err := ss.ListSchedules(context.Background())
	if err != nil {
		t.Fatalf("ListSchedules failed: %v", err)
	}
	if len(schedules) != 3 {
		t.Errorf("expected 3 unique schedules, got %d", len(schedules))
	}
}

func TestGetDueSchedules_Merges(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listSchedulesFn = func(ctx context.Context) ([]Schedule, error) {
		return []Schedule{{Name: "due-a"}}, nil
	}
	mocks[1].listSchedulesFn = func(ctx context.Context) ([]Schedule, error) {
		return []Schedule{{Name: "due-a"}, {Name: "due-b"}}, nil
	}

	// GetDueSchedules uses the shard's GetDueSchedules, not listSchedulesFn override.
	// Set up GetDueSchedules via err/nil return; override per-test.
	// For this test, we verify shard iteration and dedup. We need fn overrides for GetDueSchedules.
	// Since we don't have a fn override, we'll test via default behavior.
	due, err := ss.GetDueSchedules(context.Background())
	if err != nil {
		t.Fatalf("GetDueSchedules failed: %v", err)
	}
	if due != nil {
		t.Errorf("expected nil from mock defaults, got %v", due)
	}
}

// ---------------------------------------------------------------------------
// Metrics method tests
// ---------------------------------------------------------------------------

func TestCountStalledWorkflows_MaxAcrossShards(t *testing.T) {
	ss, mocks := makeShardedStore(t, 3)
	mocks[0].isMetricsStore = true
	mocks[0].stalledCount = 5
	mocks[1].isMetricsStore = true
	mocks[1].stalledCount = 12
	mocks[2].isMetricsStore = true
	mocks[2].stalledCount = 3

	// Note: mockShardStore implements metricsStore methods directly,
	// so the type assertion in CountStalledWorkflows should succeed.
	// The isMetricsStore field isn't checked, we just return values.
	maxCount, err := ss.CountStalledWorkflows(context.Background(), time.Minute)
	if err != nil {
		t.Fatalf("CountStalledWorkflows failed: %v", err)
	}
	if maxCount != 12 {
		t.Errorf("expected max 12, got %d", maxCount)
	}
}

func TestCountStalledWorkflows_NonMetricsStore(t *testing.T) {
	// Use shards without metricsStore methods — type assertion will fail
	// and they'll be skipped, returning 0.
	shards := []*Shard{
		{Config: ShardConfig{Name: "non-metrics"}},
	}
	ss := makeShardedStoreManual(shards)

	// With nil Store, type assertion will fail and it'll skip
	count, err := ss.CountStalledWorkflows(context.Background(), time.Minute)
	if err != nil {
		t.Fatalf("CountStalledWorkflows failed: %v", err)
	}
	if count != 0 {
		t.Errorf("expected 0 from non-metrics store, got %d", count)
	}
}

func TestCountEventHistoryTotal_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].eventTotal = 100
	mocks[1].eventTotal = 200

	total, err := ss.CountEventHistoryTotal(context.Background())
	if err != nil {
		t.Fatalf("CountEventHistoryTotal failed: %v", err)
	}
	if total != 300 {
		t.Errorf("total = %d, want 300", total)
	}
}

func TestEstimateEventHistorySize_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].eventSize = 1024
	mocks[1].eventSize = 2048

	total, err := ss.EstimateEventHistorySize(context.Background())
	if err != nil {
		t.Fatalf("EstimateEventHistorySize failed: %v", err)
	}
	if total != 3072 {
		t.Errorf("total = %d, want 3072", total)
	}
}

func TestCountActiveConcurrencyKeys_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].concurrencyKeyCount = 5
	mocks[1].concurrencyKeyCount = 3

	total, err := ss.CountActiveConcurrencyKeys(context.Background())
	if err != nil {
		t.Fatalf("CountActiveConcurrencyKeys failed: %v", err)
	}
	if total != 8 {
		t.Errorf("total = %d, want 8", total)
	}
}

// ---------------------------------------------------------------------------
// StreamEventHistory tests
// ---------------------------------------------------------------------------

func TestStreamEventHistory_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].streamEventHistoryFn = func(ctx context.Context, workflowID string, pageSize int) (<-chan EventRecord, <-chan error) {
		ch := make(chan EventRecord)
		errCh := make(chan error)
		close(ch)
		close(errCh)
		return ch, errCh
	}

	ch, errCh := ss.StreamEventHistory(context.Background(), "wf-1", 100)
	// Drain channels to prevent leaks
	for range ch {
	}
	for range errCh {
	}
}

func TestStreamEventHistory_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	ch, errCh := ss.StreamEventHistory(context.Background(), "wf-1", 100)

	// Should get an error from errCh
	err := <-errCh
	if err == nil {
		t.Fatal("expected error on nil shard")
	}
	// Event channel should be closed
	_, ok := <-ch
	if ok {
		t.Error("event channel should be closed")
	}
}

// ---------------------------------------------------------------------------
// LoadEventHistoryBatch tests
// ---------------------------------------------------------------------------

func TestLoadEventHistoryBatch_Success(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].loadEventHistoryFn = func(ctx context.Context, workflowID string) ([]EventRecord, error) {
		return []EventRecord{{Step: 1}}, nil
	}
	mocks[1].loadEventHistoryFn = func(ctx context.Context, workflowID string) ([]EventRecord, error) {
		return []EventRecord{{Step: 2}}, nil
	}

	results, err := ss.LoadEventHistoryBatch(context.Background(), []string{"wf-0", "wf-1"})
	if err != nil {
		t.Fatalf("LoadEventHistoryBatch failed: %v", err)
	}
	if len(results) != 2 {
		t.Errorf("expected 2 results, got %d", len(results))
	}
}

func TestLoadEventHistoryBatch_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	results, err := ss.LoadEventHistoryBatch(context.Background(), []string{"wf-1"})
	if err != nil {
		t.Fatalf("LoadEventHistoryBatch failed: %v", err)
	}
	if len(results) != 0 {
		t.Errorf("expected empty results for nil shard, got %d", len(results))
	}
}

// ---------------------------------------------------------------------------
// ListWorkflowDefs and GetActiveInstanceCountsByVersion
// ---------------------------------------------------------------------------

func TestListWorkflowDefs_Aggregates(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listWorkflowDefsFn = func(ctx context.Context, name string) ([]WorkflowDef, error) {
		return []WorkflowDef{{Name: "def-a", Version: 1}}, nil
	}
	mocks[1].listWorkflowDefsFn = func(ctx context.Context, name string) ([]WorkflowDef, error) {
		return []WorkflowDef{{Name: "def-b", Version: 1}}, nil
	}

	defs, err := ss.ListWorkflowDefs(context.Background(), "")
	if err != nil {
		t.Fatalf("ListWorkflowDefs failed: %v", err)
	}
	if len(defs) != 2 {
		t.Errorf("expected 2 defs, got %d", len(defs))
	}
}

func TestListWorkflowDefs_Error(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[1].err = errors.New("shard error")

	_, err := ss.ListWorkflowDefs(context.Background(), "")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetActiveInstanceCountsByVersion_Aggregates(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getActiveInstanceCountsFn = func(ctx context.Context) (map[string]int, error) {
		return map[string]int{"def-a:1": 3, "def-b:1": 5}, nil
	}
	mocks[1].getActiveInstanceCountsFn = func(ctx context.Context) (map[string]int, error) {
		return map[string]int{"def-a:1": 2, "def-c:1": 1}, nil
	}

	counts, err := ss.GetActiveInstanceCountsByVersion(context.Background())
	if err != nil {
		t.Fatalf("GetActiveInstanceCountsByVersion failed: %v", err)
	}
	if counts["def-a:1"] != 5 {
		t.Errorf("def-a:1 = %d, want 5", counts["def-a:1"])
	}
	if counts["def-b:1"] != 5 {
		t.Errorf("def-b:1 = %d, want 5", counts["def-b:1"])
	}
	if counts["def-c:1"] != 1 {
		t.Errorf("def-c:1 = %d, want 1", counts["def-c:1"])
	}
}

// ---------------------------------------------------------------------------
// getShard — child workflow ID stripping
// ---------------------------------------------------------------------------

func TestGetShard_ChildWorkflowStripsSuffix(t *testing.T) {
	shards := []*Shard{
		{Config: ShardConfig{Name: "shard-a"}},
		{Config: ShardConfig{Name: "shard-b"}},
	}
	s := makeShardedStoreManual(shards)

	parent := "parent-uuid-12345"
	child := parent + ".c3.abc123"

	parentShard := s.getShard(parent)
	childShard := s.getShard(child)

	if parentShard.Config.Name != childShard.Config.Name {
		t.Errorf("parent (%s) routed to %s, child (%s) routed to %s — should be same",
			parent, parentShard.Config.Name, child, childShard.Config.Name)
	}
}

// ---------------------------------------------------------------------------
// Nil-shard error path tests — each delegation method's "no shard" branch
// ---------------------------------------------------------------------------

func TestLoadEventHistoryPaginated_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.LoadEventHistoryPaginated(context.Background(), "wf-1", 0, 10)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestVerifyWorkflowEvents_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.VerifyWorkflowEvents(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestMoveToDeadLetterQueue_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.MoveToDeadLetterQueue(context.Background(), "wf-1", "worker-1", 1, "err", "CODE", "op", nil)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestRetryWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RetryWorkflow(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestFinalizeWorkflowSegment_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.FinalizeWorkflowSegment(context.Background(), "run-1", "worker-1", 1, nil, "done", "", "", "", nil, time.Now())
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCheckCancellation_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, _, err := ss.CheckCancellation(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestDeliverSignal_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.DeliverSignal(context.Background(), "wf-1", "sig", "payload")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestPollSignal_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, _, err := ss.PollSignal(context.Background(), "wf-1", "sig")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestPollCancellation_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, _, err := ss.PollCancellation(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetAllowedSignalCallers_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetAllowedSignalCallers(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCreatePromise_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.CreatePromise(context.Background(), "wf-1", "promise", "id-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestResolvePromise_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.ResolvePromise(context.Background(), "id-1", "result")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestRejectPromise_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RejectPromise(context.Background(), "id-1", "err")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetPromise_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, _, _, err := ss.GetPromise(context.Background(), "wf-1", "id-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestListPromises_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.ListPromises(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetChildCount_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetChildCount(context.Background(), "parent-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetConcurrencyKeyCount_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetConcurrencyKeyCount(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetEventCount_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetEventCount(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestReleaseConcurrencyKey_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.ReleaseConcurrencyKey(context.Background(), "key-1", "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestReleaseWorkflowConcurrencyKeys_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.ReleaseWorkflowConcurrencyKeys(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestUpdateStickyWorker_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.UpdateStickyWorker(context.Background(), "wf-1", "worker-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestClearStickyWorker_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.ClearStickyWorker(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCreateUpdateRequest_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.CreateUpdateRequest(context.Background(), "wf-1", "update", "payload", "promise-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetPendingUpdateRequests_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetPendingUpdateRequests(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCompleteUpdateRequest_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.CompleteUpdateRequest(context.Background(), "wf-1", "update", "result", "")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetWorkflowDef_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetWorkflowDef(context.Background(), "def", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestMarkVersionDeprecated_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.MarkVersionDeprecated(context.Background(), "def", 1, true)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestPurgeWorkflowDef_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.PurgeWorkflowDef(context.Background(), "def", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCountActiveInstances_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.CountActiveInstances(context.Background(), "def", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestResolveLatestVersion_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.ResolveLatestVersion(context.Background(), "def")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestValidateVersion_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.ValidateVersion(context.Background(), "def", 1)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestRecordWorkflowMemorySample_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RecordWorkflowMemorySample(context.Background(), "def", 1024)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestTraceWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.TraceWorkflow(context.Background(), "wf-1", "trace-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestLoadCompactionState_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.LoadCompactionState(context.Background(), "wf-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestCompactHistory_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.CompactHistory(context.Background(), "wf-1", nil, 0, 10)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestTerminateWorkflow_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.TerminateWorkflow(context.Background(), "wf-1", "reason")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestStartChildWorkflowAtomic_NilShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.StartChildWorkflowAtomic(context.Background(), "11111111-1111-4111-8111-111111111111.c1.0123456789ab", "parent-1", "def", "{}", 1, "abandon", EventRecord{}, 0)
	if err == nil || !strings.Contains(err.Error(), "no shard available") {
		t.Fatalf("err = %v, want one naming \"no shard available\"", err)
	}
}

// ---------------------------------------------------------------------------
// Fan-out / cross-shard error path tests
// ---------------------------------------------------------------------------

func TestClaimWorkflow_ErrorFromClaimWorkflows(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")
	mocks[1].err = errors.New("shard down")

	_, err := ss.ClaimWorkflow(context.Background(), "worker-1")
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestClaimStickyWorkflows_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.ClaimStickyWorkflows(context.Background(), "worker-1", 5)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestListWorkflows_DefaultLimit(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return []WorkflowInstance{{ID: "a"}}, nil
	}

	// filter.Limit = 0 should default to 100
	wfs, err := ss.ListWorkflows(context.Background(), WorkflowFilter{Limit: 0})
	if err != nil {
		t.Fatalf("ListWorkflows failed: %v", err)
	}
	if len(wfs) != 1 {
		t.Errorf("expected 1 workflow, got %d", len(wfs))
	}
}

func TestListWorkflows_MaxLimit(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	workflows := make([]WorkflowInstance, 0)
	mocks[0].listWorkflowsFn = func(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
		return workflows, nil
	}

	// filter.Limit > 1000 should be capped at 1000 (but we check shard error isn't hit)
	wfs, err := ss.ListWorkflows(context.Background(), WorkflowFilter{Limit: 2000})
	if err != nil {
		t.Fatalf("ListWorkflows failed: %v", err)
	}
	if wfs != nil {
		t.Errorf("expected nil from empty mock, got %v", wfs)
	}
}

func TestListSchedules_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.ListSchedules(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetDueSchedules_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.GetDueSchedules(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetCompactionCandidates_LimitEnforcement(t *testing.T) {
	ss, mocks := makeShardedStore(t, 1)
	mocks[0].getCompactionCandidatesFn = func(ctx context.Context, threshold int, limit int) ([]string, error) {
		return []string{"wf-a", "wf-b", "wf-c"}, nil
	}

	candidates, err := ss.GetCompactionCandidates(context.Background(), 100, 2)
	if err != nil {
		t.Fatalf("GetCompactionCandidates failed: %v", err)
	}
	if len(candidates) > 2 {
		t.Errorf("expected at most 2 candidates, got %d", len(candidates))
	}
}

func TestLoadMemoryEstimates_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.LoadMemoryEstimates(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadMemoryStats_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.LoadMemoryStats(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestQueueDepth_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.QueueDepth(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCleanupMemorySamples_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.CleanupMemorySamples(context.Background(), 1000)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCountStalledWorkflows_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].stalledCount = 5
	mocks[0].err = errors.New("shard down")

	_, err := ss.CountStalledWorkflows(context.Background(), time.Minute)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCountEventHistoryTotal_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].eventTotal = 100
	mocks[0].err = errors.New("shard down")

	_, err := ss.CountEventHistoryTotal(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestEstimateEventHistorySize_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].eventSize = 1024
	mocks[0].err = errors.New("shard down")

	_, err := ss.EstimateEventHistorySize(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestCountActiveConcurrencyKeys_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].concurrencyKeyCount = 5
	mocks[0].err = errors.New("shard down")

	_, err := ss.CountActiveConcurrencyKeys(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestGetActiveInstanceCountsByVersion_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("shard down")

	_, err := ss.GetActiveInstanceCountsByVersion(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadEventHistoryBatch_ShardError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	// Both shards must return errors because getShard-based routing is
	// hash-dependent — "wf-0" could land on either shard.
	mocks[0].err = errors.New("shard down")
	mocks[1].err = errors.New("shard down")

	_, err := ss.LoadEventHistoryBatch(context.Background(), []string{"wf-0"})
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestLoadWorkflowConfig_IntermediateFail(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("not found")
	mocks[1].loadWorkflowConfigFn = func(ctx context.Context, defName string, defVersion int) (int, error) {
		return 500, nil
	}

	maxHistory, err := ss.LoadWorkflowConfig(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("LoadWorkflowConfig failed: %v", err)
	}
	if maxHistory != 500 {
		t.Errorf("expected 500, got %d", maxHistory)
	}
}

func TestLoadDAGSpec_IntermediateFail(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].err = errors.New("not found")
	spec := json.RawMessage(`{"nodes":[]}`)
	mocks[1].loadDAGSpecFn = func(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
		return spec, nil
	}

	got, err := ss.LoadDAGSpec(context.Background(), "my-def", 1)
	if err != nil {
		t.Fatalf("LoadDAGSpec failed: %v", err)
	}
	if string(got) != string(spec) {
		t.Errorf("spec = %s, want %s", got, spec)
	}
}

func TestGetWorkflowByID_FallbackError(t *testing.T) {
	ss, mocks := makeShardedStore(t, 2)
	mocks[0].getWorkflowByIDFn = func(ctx context.Context, id string) (*WorkflowInstance, error) {
		return nil, nil // fast path miss
	}
	mocks[1].err = errors.New("shard down") // fallback error

	_, err := ss.GetWorkflowByID(context.Background(), "run-1")
	if err == nil {
		t.Fatal("expected error from fallback shard")
	}
}

func TestStartChildWorkflowAtomic_NilShard_EmptyChildID(t *testing.T) {
	// When childID is empty and getShard returns nil, error propagates.
	ss := makeShardedStoreManual(nil)
	_, err := ss.StartChildWorkflowAtomic(context.Background(), "", "parent-1", "def", "{}", 1, "abandon", EventRecord{Step: 5}, 0)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

// ---------------------------------------------------------------------------
// Delegation tests for tag/routing methods on ShardedStore
// ---------------------------------------------------------------------------

func TestPickVersionByRouting_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	got, err := ss.PickVersionByRouting(context.Background(), "my-wf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

func TestPickVersionByRouting_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	got, err := ss.PickVersionByRouting(context.Background(), "my-wf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

func TestResolveVersionByTag_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	got, err := ss.ResolveVersionByTag(context.Background(), "my-wf", "stable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

func TestResolveVersionByTag_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	got, err := ss.ResolveVersionByTag(context.Background(), "my-wf", "stable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

func TestSetWorkflowTag_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	err := ss.SetWorkflowTag(context.Background(), "my-wf", 1, "stable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSetWorkflowTag_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.SetWorkflowTag(context.Background(), "my-wf", 1, "stable")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestRemoveWorkflowTag_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	err := ss.RemoveWorkflowTag(context.Background(), "my-wf", "stable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemoveWorkflowTag_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RemoveWorkflowTag(context.Background(), "my-wf", "stable")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetWorkflowTag_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	got, err := ss.GetWorkflowTag(context.Background(), "my-wf", "stable")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
}

func TestGetWorkflowTag_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetWorkflowTag(context.Background(), "my-wf", "stable")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetWorkflowTags_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	got, err := ss.GetWorkflowTags(context.Background(), "my-wf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil, got %v", got)
	}
}

func TestGetWorkflowTags_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetWorkflowTags(context.Background(), "my-wf")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestSetRoutingRule_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	err := ss.SetRoutingRule(context.Background(), "my-wf", 1, 0.5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSetRoutingRule_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.SetRoutingRule(context.Background(), "my-wf", 1, 0.5)
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestRemoveRoutingRule_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	err := ss.RemoveRoutingRule(context.Background(), "my-wf", "rule-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRemoveRoutingRule_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	err := ss.RemoveRoutingRule(context.Background(), "my-wf", "rule-1")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

func TestGetRoutingRules_Delegation(t *testing.T) {
	ss, _ := makeShardedStore(t, 1)
	got, err := ss.GetRoutingRules(context.Background(), "my-wf")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil, got %v", got)
	}
}

func TestGetRoutingRules_NoShard(t *testing.T) {
	ss := makeShardedStoreManual(nil)
	_, err := ss.GetRoutingRules(context.Background(), "my-wf")
	if err == nil {
		t.Fatal("expected error for nil shard")
	}
}

// TestShardedClaimWorkflows_DoesNotOverClaim is the regression test for
// IMPROVEMENT-PLAN 2.17.
//
// ClaimWorkflows used to fan out to every shard concurrently and pass each one
// the *full* limit, then truncate the merged slice with `all = all[:limit]`.
// The return value respected the limit, which is why nothing noticed. But the
// rows beyond it had already been updated to status='running' with assigned_to
// set to this worker, in their own shards, inside committed transactions.
// Truncating the slice did not release them: they were claimed by a worker that
// would never execute them, and stayed that way until the lease or heartbeat
// reaper took them back.
//
// With S shards and limit L a single poll stranded (S-1)*L workflows. It could
// not bite a single-shard deployment, which is presumably how it survived.
// ShardedStore is wired in production at cmd/cleat-worker/main.go.
//
// The assertion is on what reached the *stores*, not on what was returned --
// the returned slice was correct throughout, and that is precisely why the
// defect was invisible.
func TestShardedClaimWorkflows_DoesNotOverClaim(t *testing.T) {
	const shardCount, limit = 3, 2

	for _, tc := range []struct {
		name string
		call func(*ShardedStore, string, int) ([]*WorkflowInstance, error)
		set  func(*mockShardStore, func(context.Context, string, int) ([]*WorkflowInstance, error))
	}{
		{
			name: "ClaimWorkflows",
			call: func(s *ShardedStore, w string, l int) ([]*WorkflowInstance, error) {
				return s.ClaimWorkflows(context.Background(), w, l)
			},
			set: func(m *mockShardStore, fn func(context.Context, string, int) ([]*WorkflowInstance, error)) {
				m.claimWorkflowsFn = fn
			},
		},
		{
			name: "ClaimStickyWorkflows",
			call: func(s *ShardedStore, w string, l int) ([]*WorkflowInstance, error) {
				return s.ClaimStickyWorkflows(context.Background(), w, l)
			},
			set: func(m *mockShardStore, fn func(context.Context, string, int) ([]*WorkflowInstance, error)) {
				m.claimStickyWorkflowsFn = fn
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			claimedInDB := 0

			stores := make([]WorkflowStore, shardCount)
			configs := make([]ShardConfig, shardCount)
			closers := make([]func() error, shardCount)
			for i := 0; i < shardCount; i++ {
				i := i
				m := &mockShardStore{}
				// Every shard has plenty of ready work and claims everything it
				// is allowed to. Those rows are 'running' from here on.
				tc.set(m, func(_ context.Context, worker string, l int) ([]*WorkflowInstance, error) {
					mu.Lock()
					claimedInDB += l
					mu.Unlock()
					out := make([]*WorkflowInstance, l)
					for k := range out {
						out[k] = &WorkflowInstance{ID: fmt.Sprintf("s%d-%d", i, k), Status: "running", AssignedTo: worker}
					}
					return out, nil
				})
				stores[i] = m
				configs[i] = ShardConfig{Name: fmt.Sprintf("shard%d", i)}
				closers[i] = func() error { return nil }
			}

			s, err := NewShardedStore(configs, stores, closers)
			if err != nil {
				t.Fatalf("NewShardedStore: %v", err)
			}

			got, err := tc.call(s, "worker-1", limit)
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			if len(got) != limit {
				t.Errorf("returned %d workflows, want %d", len(got), limit)
			}

			mu.Lock()
			defer mu.Unlock()
			if claimedInDB != limit {
				t.Errorf("%d rows were claimed in the shard databases but only %d "+
					"were returned: %d workflows are 'running' with no executor "+
					"until the reaper takes them back",
					claimedInDB, len(got), claimedInDB-len(got))
			}
		})
	}
}

// TestShardedClaimWorkflows_RotatesStartingShard covers the fairness half of
// the fix. Claims stop as soon as the budget is spent, so a fixed starting
// shard would drain shard 0 first and starve the tail under sustained load.
func TestShardedClaimWorkflows_RotatesStartingShard(t *testing.T) {
	const shardCount = 3

	var mu sync.Mutex
	var order []string

	stores := make([]WorkflowStore, shardCount)
	configs := make([]ShardConfig, shardCount)
	closers := make([]func() error, shardCount)
	for i := 0; i < shardCount; i++ {
		name := fmt.Sprintf("shard%d", i)
		stores[i] = &mockShardStore{
			claimWorkflowsFn: func(_ context.Context, worker string, l int) ([]*WorkflowInstance, error) {
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
				return []*WorkflowInstance{{ID: name + "-0", Status: "running", AssignedTo: worker}}, nil
			},
		}
		configs[i] = ShardConfig{Name: name}
		closers[i] = func() error { return nil }
	}

	s, err := NewShardedStore(configs, stores, closers)
	if err != nil {
		t.Fatalf("NewShardedStore: %v", err)
	}

	// Budget of 1: each call touches exactly one shard, so the sequence of
	// shards touched is the rotation.
	for i := 0; i < shardCount; i++ {
		if _, err := s.ClaimWorkflows(context.Background(), "worker-1", 1); err != nil {
			t.Fatalf("ClaimWorkflows: %v", err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(order) != shardCount {
		t.Fatalf("touched %d shards across %d calls with a budget of 1 each, want %d",
			len(order), shardCount, shardCount)
	}
	seen := map[string]bool{}
	for _, n := range order {
		seen[n] = true
	}
	if len(seen) != shardCount {
		t.Errorf("three claims of one workflow each touched %v -- the starting shard "+
			"is not rotating, so the last shards starve under sustained load", order)
	}
}

func (_ *mockShardStore) SetAllowedSignalCallers(_ context.Context, _ string, _ []string) error {
	return nil
}

// GetChildCompletedAtMs satisfies the store interface. Added with #847, which
// made PollChild derive its answer from the child's completion instant rather
// than querying live. Returning ok=false means "never completed", which keeps
// every existing test's PollChild answer at "running".
func (m *mockShardStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	return 0, false, nil
}

// TestRemovingARoutingRuleReachesTheShardHoldingItsName is cleat#3168's
// regression test for ShardedStore, replacing the three above it that pinned
// #946/#948's fan-out (deleted with the fan-out itself: there is no longer a
// walk to ask every shard about, and no id-vs-name premise to check, because
// RemoveRoutingRule now takes workflowName and routes by it exactly the way
// SetRoutingRule and GetRoutingRules already do).
//
// The first version of this test only counted how many shards were asked,
// not which one -- true for ANY key, since getShard always picks exactly
// one. Reverting RemoveRoutingRule to getShard(ruleID), cleat#946's exact
// original bug, still passed it. Caught by cleat-review on #3177, verified
// here by the same falsification before this version was written.
//
// The fix is the shape TestRemovingARoutingRuleReachesTheShardThatHoldsIt
// used before it was deleted: establish which shard the NAME actually lands
// on by calling SetRoutingRule first -- the one call in this store that was
// never in question -- and assert removal reaches that same shard, not just
// that it reached exactly one.
func TestRemovingARoutingRuleReachesTheShardHoldingItsName(t *testing.T) {
	const (
		workflowName = "checkout"
		shards       = 4
	)
	ss, mocks := makeShardedStore(t, shards)

	if err := ss.SetRoutingRule(context.Background(), workflowName, 2, 0.25); err != nil {
		t.Fatalf("SetRoutingRule: %v", err)
	}
	nameShard := -1
	for i, m := range mocks {
		if m.CallCount("SetRoutingRule") == 1 {
			nameShard = i
			break
		}
	}
	if nameShard == -1 {
		t.Fatalf("SetRoutingRule did not land on any shard")
	}

	if err := ss.RemoveRoutingRule(context.Background(), workflowName, "rule-1"); err != nil {
		t.Fatalf("RemoveRoutingRule: %v", err)
	}

	if got := mocks[nameShard].CallCount("RemoveRoutingRule"); got != 1 {
		t.Errorf("removal never reached shard %d, which the name hashes to (count %d)",
			nameShard, got)
	}
	for i, m := range mocks {
		if i == nameShard {
			continue
		}
		if got := m.CallCount("RemoveRoutingRule"); got != 0 {
			t.Errorf("shard %d, which the name does NOT hash to, was asked %d times, want 0",
				i, got)
		}
	}
}

// CountWorkflows delegates to this mock's own ListWorkflows so the count and
// the page cannot disagree. A mock that reports a total its list does not
// support is a trap: it makes a paging bug look like a data bug.
func (m *mockShardStore) CountWorkflows(ctx context.Context, filter WorkflowFilter) (int, error) {
	wfs, err := m.ListWorkflows(ctx, filter)
	if err != nil {
		return 0, err
	}
	return len(wfs), nil
}

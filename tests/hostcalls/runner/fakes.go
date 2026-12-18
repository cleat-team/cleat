//go:build cgo

package runner

import (
	"context"
	"errors"
	"sync"

	"github.com/cleat-team/cleat/engine"
)

// Access is one touch of an effect boundary: which boundary, what was done, and to what key.
type Access struct{ Boundary, Op, Key string }

// AccessLog records every access to the six boundaries that have a recorder (Recording): service, log, child, promise, signal_store and update. A
// boundary the case does not name must have none, so a call that writes somewhere unexpected is a named difference and not silence.
type AccessLog struct {
	mu      sync.Mutex
	entries []Access
}

// Record appends one access.
func (l *AccessLog) Record(boundary, op, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, Access{boundary, op, key})
}

// All returns every access in order.
func (l *AccessLog) All() []Access {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Access(nil), l.entries...)
}

// Entries returns the accesses to one boundary in order.
func (l *AccessLog) Entries(boundary string) []Access {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Access
	for _, a := range l.entries {
		if a.Boundary == boundary {
			out = append(out, a)
		}
	}
	return out
}

// Boundaries is the closed set of boundary names a case may put in want.effects (the prefix before the first dot).
//
// Every one has a recorder except `clock`, which has no accessor: `service` (RecordingCaller), `log` (LogHandler, the engine's logger),
// `child` (ChildStore), `promise` (PromiseStore), `signal_store` (SignalStore) and `update` (UpdateStore). The design's plugin boundary (section 3.5,
// observed through engine.WithPluginCallObserver) is not wired at all and is not in the list. Unrecorded says so for a case that names an unrecorded
// boundary, so it is UNMEASURED and never a pass on zero evidence. No K3 case names a `clock` effect.
var Boundaries = []string{"service", "log", "child", "promise", "signal_store", "update", "clock"}

// Recording is the subset of Boundaries that has a recorder.
var Recording = []string{"service", "log", "child", "promise", "signal_store", "update"}

// RecordingCaller answers a service call from Responses (keyed "service/operation"), else with {}, and records it.
type RecordingCaller struct {
	Responses map[string]string
	Log       *AccessLog
	mu        sync.Mutex
	calls     []Access
}

// Call implements engine.ServiceCaller.
func (c *RecordingCaller) Call(_ context.Context, service, operation, _ string) (string, error) {
	c.mu.Lock()
	c.calls = append(c.calls, Access{"service", "call", service + "/" + operation})
	c.mu.Unlock()
	if c.Log != nil {
		c.Log.Record("service", "call", service+"/"+operation)
	}
	if r, ok := c.Responses[service+"/"+operation]; ok {
		return r, nil
	}
	return "{}", nil
}

// Calls returns the service calls in order.
func (c *RecordingCaller) Calls() []Access {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Access(nil), c.calls...)
}

// PromiseStore is a keyed fake of the engine's promise store. It answers as Postgres does, not as a single-status fake would: an id nobody created
// reads `pending` (engine/store_promises.go, the sql.ErrNoRows branch of GetPromise), a promise of another workflow reads `pending` too, settling an
// id nobody created is ErrPromiseNotFound, and settling a settled one is ErrPromiseAlreadySettled. Every write is logged.
type PromiseStore struct {
	mu       sync.Mutex
	workflow string
	rows     map[string]*promiseRow
	// Writes is the write log, in order: "create <id>", "resolve <id>", "reject <id>".
	Writes []string
	Log    *AccessLog
}

type promiseRow struct {
	workflow, status, result, err string
}

// NewPromiseStore creates a store whose own workflow id is workflow.
func NewPromiseStore(workflow string) *PromiseStore {
	return &PromiseStore{workflow: workflow, rows: make(map[string]*promiseRow)}
}

// Workflow is the workflow id the engine runs under.
func (s *PromiseStore) Workflow() string { return s.workflow }

func (s *PromiseStore) note(op, id string) {
	if s.Log != nil {
		s.Log.Record("promise", op, id)
	}
}

// Put creates promise id in the given state under the store's workflow without logging it as a guest write.
func (s *PromiseStore) Put(workflow, id, status, result, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[id] = &promiseRow{workflow, status, result, errMsg}
}

// CreatePromise implements engine.PromiseStore.
func (s *PromiseStore) CreatePromise(_ context.Context, workflowID, _ string, promiseID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "create "+promiseID)
	s.note("create", promiseID)
	s.rows[promiseID] = &promiseRow{workflow: workflowID, status: "pending"}
	return nil
}

func (s *PromiseStore) settle(id, status, result, errMsg string) error {
	row, ok := s.rows[id]
	if !ok {
		return engine.ErrPromiseNotFound
	}
	if row.status != "pending" {
		return engine.ErrPromiseAlreadySettled
	}
	row.status, row.result, row.err = status, result, errMsg
	return nil
}

// ResolvePromise implements engine.PromiseStore.
func (s *PromiseStore) ResolvePromise(_ context.Context, promiseID, result string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "resolve "+promiseID)
	s.note("resolve", promiseID)
	return s.settle(promiseID, "resolved", result, "")
}

// RejectPromise implements engine.PromiseStore.
func (s *PromiseStore) RejectPromise(_ context.Context, promiseID, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "reject "+promiseID)
	s.note("reject", promiseID)
	return s.settle(promiseID, "rejected", "", errMsg)
}

// GetPromise implements engine.PromiseStore. Reads are logged too: a read is an access.
func (s *PromiseStore) GetPromise(_ context.Context, workflowID, promiseID string) (string, string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("get", promiseID)
	row, ok := s.rows[promiseID]
	if !ok || row.workflow != workflowID {
		return "pending", "", "", nil
	}
	return row.status, row.result, row.err, nil
}

var _ engine.PromiseStore = (*PromiseStore)(nil)

// ChildStore is a keyed fake of the engine's child workflow store. An id nobody seeded reads as an empty outcome with no error, as
// engine/store_children.go answers sql.ErrNoRows, so a case that needs a completed child must seed one. The completion instant is a write the runner
// makes (Complete), and GetChildCompletedAtMs reports ok=false for a child that has none.
type ChildStore struct {
	mu     sync.Mutex
	rows   map[string]*childRow
	Writes []string
	Log    *AccessLog
	// DropCompletedAt is the self-test's switch for the fake that loses the completion instant.
	DropCompletedAt bool
	// DropWrites is the fake that loses every seed.
	DropWrites bool
}

type childRow struct {
	outcome engine.ChildOutcome
	at      int64
	hasAt   bool
}

// NewChildStore creates an empty store.
func NewChildStore() *ChildStore { return &ChildStore{rows: make(map[string]*childRow)} }

func (s *ChildStore) note(op, id string) {
	if s.Log != nil {
		s.Log.Record("child", op, id)
	}
}

// SeedRunning seeds a child that has not finished.
func (s *ChildStore) SeedRunning(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.DropWrites {
		s.rows[id] = &childRow{}
	}
}

// Complete seeds a terminal child with the runner's completion instant (a case never writes it).
func (s *ChildStore) Complete(id string, failed bool, result, errMsg string, completedAtMs int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.DropWrites {
		return
	}
	s.rows[id] = &childRow{outcome: engine.ChildOutcome{Completed: true, Failed: failed, Result: result, Error: errMsg}, at: completedAtMs, hasAt: !s.DropCompletedAt}
}

// StartChildWorkflow implements engine.ChildWorkflowStore. A guest that starts a child is a write, and it is logged.
func (s *ChildStore) StartChildWorkflow(_ context.Context, _, defName, _ string, _ int, _ string, _ int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := "child-" + defName
	s.Writes = append(s.Writes, "start "+id)
	s.note("start", id)
	s.rows[id] = &childRow{}
	return id, nil
}

// StartChildWorkflowAtomic implements engine.ChildWorkflowStore.
func (s *ChildStore) StartChildWorkflowAtomic(_ context.Context, childID, _, _, _ string, _ int, _ string, _ engine.EventRecord, _ int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Writes = append(s.Writes, "start "+childID)
	s.note("start", childID)
	s.rows[childID] = &childRow{}
	return childID, nil
}

// GetChildResult implements engine.ChildWorkflowStore.
func (s *ChildStore) GetChildResult(_ context.Context, runID string) (engine.ChildOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("get", runID)
	if row, ok := s.rows[runID]; ok {
		return row.outcome, nil
	}
	return engine.ChildOutcome{}, nil
}

// GetChildCompletedAtMs implements engine.ChildWorkflowStore.
func (s *ChildStore) GetChildCompletedAtMs(_ context.Context, runID string) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("completed_at", runID)
	if row, ok := s.rows[runID]; ok && row.hasAt {
		return row.at, true, nil
	}
	return 0, false, nil
}

// ResolveVersionByTag implements engine.ChildWorkflowStore; the runner has no version tags.
func (s *ChildStore) ResolveVersionByTag(context.Context, string, string) (int, error) {
	return 0, errors.New("the conformance runner has no version tags")
}

var _ engine.ChildWorkflowStore = (*ChildStore)(nil)

package engine

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/lib/pq"
)

// Gap coverage tests for PostgresStore methods not yet covered by existing tests.
// Covers 14 uncovered methods with 33 test functions.

// ---------------------------------------------------------------------------
// CountEventHistory
// ---------------------------------------------------------------------------

func TestGap_CountEventHistory(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "COUNT(*)", data: [][]driver.Value{{int64(5)}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	count, err := store.CountEventHistory(testCtx, "wf-1")
	if err != nil {
		t.Fatalf("CountEventHistory: %v", err)
	}
	if count != 5 {
		t.Errorf("expected 5, got %d", count)
	}
}

func TestGap_CountEventHistory_Error(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "COUNT(*)", err: fmt.Errorf("query failed")},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.CountEventHistory(testCtx, "wf-1")
	if err == nil {
		t.Fatal("expected error from CountEventHistory")
	}
}

// ---------------------------------------------------------------------------
// DeleteDeadLetteredWorkflows
// ---------------------------------------------------------------------------

func TestGap_DeleteDeadLetteredWorkflows(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	n, err := store.DeleteDeadLetteredWorkflows(testCtx, time.Now())
	if err != nil {
		t.Fatalf("DeleteDeadLetteredWorkflows: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

func TestGap_DeleteDeadLetteredWorkflows_Some(t *testing.T) {
	// The batch now runs as SELECT id ... (to know which event_history rows
	// need an explicit delete, since that table has no FK/CASCADE back to
	// workflow_instances -- migrations/postgres/003_procedures.sql drops it
	// deliberately) followed by two DELETEs in the same transaction, rather
	// than a single DELETE ... WHERE id IN (subquery). consume: true on each
	// match means the *second* trip around DeleteDeadLetteredWorkflows's loop
	// sees no configured SELECT result and stops, matching a real batch that
	// exhausts its matching rows.
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "SELECT id FROM workflow_instances", data: [][]driver.Value{{"wf-1"}, {"wf-2"}}, consume: true},
	}, []mockExecResult{
		{match: "DELETE FROM event_history", affected: 3, consume: true},
		{match: "DELETE FROM workflow_instances", affected: 2, consume: true},
	})
	defer db.Close()

	store := NewPostgresStore(db)
	n, err := store.DeleteDeadLetteredWorkflows(testCtx, time.Now())
	if err != nil {
		t.Fatalf("DeleteDeadLetteredWorkflows: %v", err)
	}
	if n != 2 {
		t.Errorf("expected 2, got %d", n)
	}
}

// ---------------------------------------------------------------------------
// DeleteCompletedWorkflows
// ---------------------------------------------------------------------------

func TestGap_DeleteCompletedWorkflows(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	n, err := store.DeleteCompletedWorkflows(testCtx, time.Now())
	if err != nil {
		t.Fatalf("DeleteCompletedWorkflows: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

func TestGap_DeleteCompletedWorkflows_Some(t *testing.T) {
	// Same shape as TestGap_DeleteDeadLetteredWorkflows_Some: SELECT id ...
	// followed by two DELETEs in the same transaction (event_history
	// explicitly, since it has no FK/CASCADE back to workflow_instances on
	// this dialect), rather than a single DELETE ... WHERE id IN (subquery).
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "SELECT id FROM workflow_instances", data: [][]driver.Value{{"wf-1"}, {"wf-2"}, {"wf-3"}}, consume: true},
	}, []mockExecResult{
		{match: "DELETE FROM event_history", affected: 5, consume: true},
		{match: "DELETE FROM workflow_instances", affected: 3, consume: true},
	})
	defer db.Close()

	store := NewPostgresStore(db)
	n, err := store.DeleteCompletedWorkflows(testCtx, time.Now())
	if err != nil {
		t.Fatalf("DeleteCompletedWorkflows: %v", err)
	}
	if n != 3 {
		t.Errorf("expected 3, got %d", n)
	}
}

// ---------------------------------------------------------------------------
// DeleteExpiredEvents
// ---------------------------------------------------------------------------

func TestGap_DeleteExpiredEvents(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	n, err := store.DeleteExpiredEvents(testCtx, time.Now())
	if err != nil {
		t.Fatalf("DeleteExpiredEvents: %v", err)
	}
	if n != 0 {
		t.Errorf("expected 0, got %d", n)
	}
}

func TestGap_DeleteExpiredEvents_BeginError(t *testing.T) {
	db := newMockDBWithErrors(t, nil, nil, fmt.Errorf("tx begin failed"), nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.DeleteExpiredEvents(testCtx, time.Now())
	if err == nil {
		t.Fatal("expected error from DeleteExpiredEvents when BeginTx fails")
	}
}

// ---------------------------------------------------------------------------
// GetAllowedSignalCallers
// ---------------------------------------------------------------------------

func TestGap_GetAllowedSignalCallers(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "allowed_signals", data: [][]driver.Value{{`["caller1","caller2"]`}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	callers, err := store.GetAllowedSignalCallers(testCtx, "wf-1")
	if err != nil {
		t.Fatalf("GetAllowedSignalCallers: %v", err)
	}
	if len(callers) != 2 || callers[0] != "caller1" || callers[1] != "caller2" {
		t.Errorf("unexpected callers: %v", callers)
	}
}

func TestGap_GetAllowedSignalCallers_Null(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "allowed_signals", data: [][]driver.Value{{nil}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	callers, err := store.GetAllowedSignalCallers(testCtx, "wf-1")
	if err != nil {
		t.Fatalf("GetAllowedSignalCallers (null): %v", err)
	}
	if callers != nil {
		t.Errorf("expected nil callers for null value, got %v", callers)
	}
}

func TestGap_GetAllowedSignalCallers_Empty(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "allowed_signals", data: [][]driver.Value{{""}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	callers, err := store.GetAllowedSignalCallers(testCtx, "wf-1")
	if err != nil {
		t.Fatalf("GetAllowedSignalCallers (empty): %v", err)
	}
	if callers != nil {
		t.Errorf("expected nil callers for empty string, got %v", callers)
	}
}

func TestGap_GetAllowedSignalCallers_ErrNoRows(t *testing.T) {
	// Use a noop DB so QueryRow returns ErrNoRows.
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	callers, err := store.GetAllowedSignalCallers(testCtx, "wf-1")
	// cleat#2227: a missing row now returns ErrWorkflowNotFound, matching
	// DeliverSignal's own contract, instead of the (nil, nil) this test
	// asserted before -- the getter and the setter now agree on what a
	// missing workflow means. See store_signals.go's doc comment on
	// GetAllowedSignalCallers.
	if !errors.Is(err, ErrWorkflowNotFound) {
		t.Fatalf("GetAllowedSignalCallers (no rows) err = %v, want ErrWorkflowNotFound", err)
	}
	if callers != nil {
		t.Errorf("expected nil callers, got %v", callers)
	}
}

// ---------------------------------------------------------------------------
// GetChildCount
// ---------------------------------------------------------------------------

func TestGap_GetChildCount(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "parent_workflow_id", data: [][]driver.Value{{int64(3)}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	count, err := store.GetChildCount(testCtx, "parent-1")
	if err != nil {
		t.Fatalf("GetChildCount: %v", err)
	}
	if count != 3 {
		t.Errorf("expected 3, got %d", count)
	}
}

func TestGap_GetChildCount_Error(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "parent_workflow_id", err: fmt.Errorf("query failed")},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.GetChildCount(testCtx, "parent-1")
	if err == nil {
		t.Fatal("expected error from GetChildCount")
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// GetWASMLength
// ---------------------------------------------------------------------------

func TestGap_GetWASMLength(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "length(wasm_bytes)", data: [][]driver.Value{{int64(1024), nil}}}, // length, library (NULL)
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	length, err := store.GetWASMLength(testCtx, "my-wf", 1)
	if err != nil {
		t.Fatalf("GetWASMLength: %v", err)
	}
	if length != 1024 {
		t.Errorf("expected 1024, got %d", length)
	}
}

func TestGap_GetWASMLength_Error(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "length(wasm_bytes)", err: fmt.Errorf("not found")},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.GetWASMLength(testCtx, "my-wf", 99)
	if err == nil {
		t.Fatal("expected error from GetWASMLength")
	}
}

// ---------------------------------------------------------------------------
// LoadEventHistoryPaginated
// ---------------------------------------------------------------------------

func TestGap_LoadEventHistoryPaginated(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{
			match: "event_history",
			data: [][]driver.Value{{
				int64(0), "timer_started", // step, event_type
				nil, nil, nil, nil, nil, // service, op, request, response, errMsg
				nil, nil, nil, nil, nil, // durationMs, signalNames, timeoutMs, signalName, signalPayload
				nil, nil, nil, nil, nil, nil, // deferDesc, deferID, childName, childInput, runID, newInput
				nil, nil, nil, nil, nil, // pluginName, pluginFunc, pluginInput, pluginOutput, pluginErr
				nil,                // payload
				nil,                // payload_encoding (NULL = pre-cleat#1319 row)
				nil, nil, nil, nil, // promiseName, promiseID, promiseResult, promiseError
				nil, // createdAt
			}},
		},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	history, err := store.LoadEventHistoryPaginated(testCtx, "wf-1", 0, 100)
	if err != nil {
		t.Fatalf("LoadEventHistoryPaginated: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("expected 1 event, got %d", len(history))
	}
	if history[0].Step != 0 {
		t.Errorf("expected step 0, got %d", history[0].Step)
	}
	if history[0].EventType != "timer_started" {
		t.Errorf("expected timer_started, got %q", history[0].EventType)
	}
}

func TestGap_LoadEventHistoryPaginated_Empty(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	history, err := store.LoadEventHistoryPaginated(testCtx, "wf-1", 0, 100)
	if err != nil {
		t.Fatalf("LoadEventHistoryPaginated (empty): %v", err)
	}
	if len(history) != 0 {
		t.Errorf("expected 0 events, got %d", len(history))
	}
}

func TestGap_LoadEventHistoryPaginated_BeginError(t *testing.T) {
	db := newMockDBWithErrors(t, nil, nil, fmt.Errorf("begin failed"), nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.LoadEventHistoryPaginated(testCtx, "wf-1", 0, 100)
	if err == nil {
		t.Fatal("expected error from LoadEventHistoryPaginated when BeginTx fails")
	}
}

// ---------------------------------------------------------------------------
// MoveToDeadLetterQueue
// ---------------------------------------------------------------------------

func TestGap_MoveToDeadLetterQueue(t *testing.T) {
	db := newMockDBForPostgres(t, nil, []mockExecResult{
		{match: "completed_by = assigned_to, assigned_to = NULL", affected: 1},
	})
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.MoveToDeadLetterQueue(testCtx, "wf-1", "worker-1", 0, "err msg", "ERR_CODE", "op", nil)
	if err != nil {
		t.Fatalf("MoveToDeadLetterQueue: %v", err)
	}
}

func TestGap_MoveToDeadLetterQueue_BeginError(t *testing.T) {
	db := newMockDBWithErrors(t, nil, nil, fmt.Errorf("begin failed"), nil)
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.MoveToDeadLetterQueue(testCtx, "wf-1", "worker-1", 0, "err", "code", "op", nil)
	if err == nil {
		t.Fatal("expected error from MoveToDeadLetterQueue when BeginTx fails")
	}
}

// ---------------------------------------------------------------------------
// ResolveTenantFromAPIKey
// ---------------------------------------------------------------------------

func TestGap_ResolveTenantFromAPIKey(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "tenant_api_keys", data: [][]driver.Value{{"550e8400-e29b-41d4-a716-446655440000", "7c9e6679-7425-40de-944b-e07fc1f90ae7", nil, nil, nil, nil}}},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	tid, err := store.ResolveTenantFromAPIKey(testCtx, []byte("valid-key-hash"))
	if err != nil {
		t.Fatalf("ResolveTenantFromAPIKey: %v", err)
	}
	if tid.String() != "550e8400-e29b-41d4-a716-446655440000" {
		t.Errorf("expected 550e8400-e29b-41d4-a716-446655440000, got %v", tid)
	}
}

func TestGap_ResolveTenantFromAPIKey_NoRows(t *testing.T) {
	db := newMockDBForPostgres(t, []mockRowsResult{
		{match: "tenant_api_keys", err: fmt.Errorf("not found")},
	}, nil)
	defer db.Close()

	store := NewPostgresStore(db)
	_, err := store.ResolveTenantFromAPIKey(testCtx, []byte("bad-key"))
	if err == nil {
		t.Fatal("expected error from ResolveTenantFromAPIKey for unknown key")
	}
}

// ---------------------------------------------------------------------------
// RetryWorkflow
// ---------------------------------------------------------------------------

func TestGap_RetryWorkflow(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.RetryWorkflow(testCtx, "wf-1")
	if err != nil {
		t.Fatalf("RetryWorkflow: %v", err)
	}
}

func TestGap_RetryWorkflow_BeginError(t *testing.T) {
	db := newMockDBWithErrors(t, nil, nil, fmt.Errorf("begin failed"), nil)
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.RetryWorkflow(testCtx, "wf-1")
	if err == nil {
		t.Fatal("expected error from RetryWorkflow when BeginTx fails")
	}
}

// ---------------------------------------------------------------------------
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// TerminateWorkflow
// ---------------------------------------------------------------------------

// TestGap_TerminateWorkflow asserts the not-found contract, not the absence of
// an error.
//
// It used to require nil. newNoopDB reports zero rows affected for every
// statement, and until 3.92 TerminateWorkflow ignored that and returned nil --
// so "a terminate that matched nothing succeeded" was the behaviour this test
// pinned. That is the defect, and the test encoded it.
func TestGap_TerminateWorkflow(t *testing.T) {
	db := newNoopDB(t)
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.TerminateWorkflow(testCtx, "wf-1", "user requested")
	if !errors.Is(err, ErrWorkflowNotFound) {
		t.Fatalf("TerminateWorkflow against a store that matches no rows returned %v, "+
			"want ErrWorkflowNotFound", err)
	}
}

func TestGap_TerminateWorkflow_BeginError(t *testing.T) {
	db := newMockDBWithErrors(t, nil, nil, fmt.Errorf("begin failed"), nil)
	defer db.Close()

	store := NewPostgresStore(db)
	err := store.TerminateWorkflow(testCtx, "wf-1", "error")
	if err == nil {
		t.Fatal("expected error from TerminateWorkflow when BeginTx fails")
	}
}

// ---------------------------------------------------------------------------
// isSignalsWorkflowFKViolationPG
// ---------------------------------------------------------------------------

// TestGap_IsSignalsWorkflowFKViolationPG pins the constraint-name check added
// in review of cleat#2227/#2239: a bare SQLSTATE 23503 is not enough,
// because workflow_promises (migrations/postgres/001_schema.sql) carries an
// auto-named FK to workflow_instances(id) with the identical shape and code,
// one CREATE TABLE below workflow_signals'. The known-positive uses the real
// constraint name confirmed against a live schema (`SELECT conname FROM
// pg_constraint WHERE conrelid = 'workflow_signals'::regclass AND contype =
// 'f'`); the negative control is workflow_promises' own name, which a
// bare-code check cannot tell apart from the one this function exists to
// catch.
func TestGap_IsSignalsWorkflowFKViolationPG(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "matching code and constraint",
			err:  &pq.Error{Code: "23503", Constraint: "workflow_signals_workflow_id_fkey"},
			want: true,
		},
		{
			name: "matching code, sibling table's constraint (negative control)",
			err:  &pq.Error{Code: "23503", Constraint: "workflow_promises_workflow_id_fkey"},
			want: false,
		},
		{
			name: "matching constraint name, wrong code",
			err:  &pq.Error{Code: "23505", Constraint: "workflow_signals_workflow_id_fkey"},
			want: false,
		},
		{
			name: "not a pq.Error",
			err:  fmt.Errorf("some other failure"),
			want: false,
		},
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSignalsWorkflowFKViolationPG(tc.err); got != tc.want {
				t.Errorf("isSignalsWorkflowFKViolationPG(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

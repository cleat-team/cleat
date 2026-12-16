//go:build cgo

package engine

import (
	"context"
	"database/sql"
	"testing"
)

func TestPostgresSortableStateProjectsARealGuestPublish(t *testing.T) {
	db := testDB(t)
	unmarkSortableStateForTest(t, db)
	assertSortableStateGuestPublish(t, db, NewPostgresStore(db), `SELECT sort_bytes FROM workflow_state_sort WHERE run_id = $1 AND state_key = 'rank'`)
}

func TestMySQLSortableStateProjectsARealGuestPublish(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	assertSortableStateGuestPublish(t, db, store, `SELECT sort_bytes FROM workflow_state_sort WHERE run_id = ? AND state_key = 'rank'`)
}

func assertSortableStateGuestPublish(t *testing.T, db *sql.DB, store WorkflowStore, projectionQuery string) {
	t.Helper()
	ctx := context.Background()
	const name = "state-sort-guest"
	artifact := mustWat2Wasm(t, `(module
		(import "env" "set_query_state" (func $set (param i32 i32 i32 i32) (result i64)))
		(import "env" "cleat_complete" (func $complete (param i32 i32 i32) (result i64)))
		(memory (export "memory") 1)
		(data (i32.const 2048) "rankone{}")
		(func (export "_start")
			(drop (call $set (i32.const 2048) (i32.const 4) (i32.const 2052) (i32.const 3)))
			(drop (call $complete (i32.const 0) (i32.const 2055) (i32.const 2)))))`)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, WASMBytes: artifact,
		ABIVersion: 1, MinVersion: 1, SortableStateKeys: []string{"rank"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.StartNewRun(ctx, name, name, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	claim, err := claimSpecific(t, ctx, store, name, "sort-guest")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close(ctx)
	engine := NewEngine(nil, &mockCaller{}, WithBackends(WasmtimeLanguages, backend), WithWorkflowID(name))
	result, events, suspended, _, state, err := engine.Execute(ctx, artifact, "_start", []byte(`{}`))
	if err != nil || suspended != nil || state["rank"] != "one" {
		t.Fatalf("guest before publishing: result %q, suspended=%v, state=%v, err=%v", result, suspended != nil, state, err)
	}
	if err := store.FinalizeWorkflowSegment(ctx, name, "sort-guest", claim.Generation, events, "done", result, "", "", state, claim.NextWakeAt); err != nil {
		t.Fatal(err)
	}
	var projected []byte
	err = db.QueryRow(projectionQuery, name).Scan(&projected)
	if err != nil || string(projected) != "one" {
		t.Fatalf("first guest publish projected %q: %v", projected, err)
	}
}

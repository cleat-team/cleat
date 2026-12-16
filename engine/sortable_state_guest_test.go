//go:build cgo

package engine

import (
	"context"
	"testing"
)

func TestPostgresSortableStateProjectsARealGuestPublish(t *testing.T) {
	db := testDB(t)
	unmarkSortableStateForTest(t, db)
	const name = "state-sort-guest"
	publishSortableStateGuest(t, NewPostgresStore(db), name, DefaultTenantUUID)
	var projected []byte
	err := db.QueryRow(`SELECT sort_bytes FROM workflow_state_sort WHERE run_id = $1 AND state_key = 'rank'`, name).Scan(&projected)
	if err != nil || string(projected) != "one" {
		t.Fatalf("first guest publish projected %q: %v", projected, err)
	}
}

func TestMySQLSortableStateProjectsARealGuestPublish(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	const name = "state-sort-guest"
	publishSortableStateGuest(t, store, name, DefaultTenantUUID)
	var projected []byte
	err := db.QueryRow(`SELECT sort_bytes FROM workflow_state_sort WHERE run_id = ? AND state_key = 'rank'`, name).Scan(&projected)
	if err != nil || string(projected) != "one" {
		t.Fatalf("first guest publish projected %q: %v", projected, err)
	}
}

func TestMSSQLSortableStateProjectsARealGuestPublish(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_guest")
	const name = "state-sort-guest"
	publishSortableStateGuest(t, rig.storeFor(rig.tenantA), name, rig.tenantA)
	requireMSSQLProjection(t, rig.observe(rig.tenantA), name, map[string][]byte{"rank": []byte("one")})
}

func publishSortableStateGuest(t *testing.T, store WorkflowStore, name, tenant string) {
	t.Helper()
	ctx := context.Background()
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
	if _, _, err := store.StartNewRun(ctx, name, name, 1, []byte(`{}`), "", tenant, 0); err != nil {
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
}

//go:build cgo

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

func TestDefinitionUploadMemoryLimitConstrainsFreshExecutions(t *testing.T) {
	ctx := context.Background()
	db := testutil.SuiteTestDB(t, "cleat_worker")
	settleRunsLeftBehind(t, db)
	const name = "deploy-guest-memory"
	store := engine.NewPostgresStore(db, name)
	worker := newTestWorkerFromStore(store)
	t.Cleanup(worker.cancel)
	capMB := 8
	worker.wasmMemoryMaxMB = &capMB
	backend, err := engine.NewWasmtimeBackend(ctx, engine.WithWasmtimeMemoryLimits(int64(capMB)<<20, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close(ctx) })
	worker.wasmtimeBackend = backend
	worker.servedCallIDs = map[string]bool{"call.cleat_complete": true}
	worker.storeTenantID = engine.DefaultTenantUUID
	worker.db = db
	api := &apiServer{store: store, worker: worker, maxBodySize: 1 << 20,
		capabilityReg: &recordingCapabilityRecord{known: map[string]engine.CapabilityState{
			"call.cleat_complete": {Served: true},
		}},
	}

	// Return a guest result for either branch so an unrelated trap cannot prove
	// enforcement. Five MiB of growth plus the initial page fits only the default.
	module := mustWat(t, `(module
	  (import "env" "cleat_complete" (func $complete (param i32 i32 i32) (result i64)))
	  (memory (export "memory") 1)
	  (data (i32.const 16) "true")
	  (data (i32.const 32) "false")
	  (func (export "_start")
	    (if (i32.eq (memory.grow (i32.const 80)) (i32.const -1))
	      (then (drop (call $complete (i32.const 0) (i32.const 32) (i32.const 5))))
	      (else (drop (call $complete (i32.const 0) (i32.const 16) (i32.const 4)))))))`)
	module, err = wasm.WriteMetadata(module, &wasm.Metadata{
		WorkflowName: name, WorkflowVersion: 1, ABIVersion: 1, MinCompatibleVersion: 1, Language: "go", EntryPoints: []string{"run"},
	})
	if err != nil {
		t.Fatal(err)
	}
	deploy := func(t *testing.T, request *int, expected int) {
		t.Helper()
		fields := map[string]any{
			"name": name, "task_queue": name, "wasm_bytes_base64": base64.StdEncoding.EncodeToString(module),
		}
		if request != nil {
			fields["max_memory_mb"] = *request
		}
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/definitions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		api.handleCreateDefinition(resp, req)
		if resp.Code != http.StatusCreated {
			t.Fatalf("upload: HTTP %d %s", resp.Code, resp.Body.String())
		}
		if got, err := store.LoadWorkflowMaxMemoryMB(ctx, name, 1); err != nil || got != expected {
			t.Fatalf("stored request %d, %v; want %d", got, err, expected)
		}
	}
	execute := func(t *testing.T, want string) {
		t.Helper()
		id, _, err := store.StartNewRun(ctx, "", name, 1, json.RawMessage(`{"__entry_point":"run"}`), "", engine.DefaultTenantUUID, 0)
		if err != nil {
			t.Fatal(err)
		}
		wf, err := store.ClaimWorkflow(ctx, worker.id)
		if err != nil || wf == nil || wf.ID != id {
			t.Fatalf("claim %s: %+v, %v", id, wf, err)
		}
		runExecuteWorkflow(worker, wf)
		got, err := store.GetWorkflowByID(ctx, id)
		if err != nil || got == nil || got.Status != "done" || got.Result != want {
			t.Fatalf("guest growth result should be %s: %+v, %v", want, got, err)
		}
	}
	lowering, zero := 4, 0
	t.Run("omitted", func(t *testing.T) {
		deploy(t, &lowering, 4)
		execute(t, "false")
		deploy(t, nil, 0)
		execute(t, "true")
	})
	t.Run("explicit_zero", func(t *testing.T) {
		deploy(t, &lowering, 4)
		execute(t, "false")
		deploy(t, &zero, 0)
		execute(t, "true")
	})
}

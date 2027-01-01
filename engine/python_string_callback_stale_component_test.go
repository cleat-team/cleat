//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// cleat#5145: a component built before 0.8.0 declares durable-poll-update `func() -> string` and set-scope `-> string`. This host
// no longer serves either, and the refusal has to name the import and the remedy. Left to wasmtime, the guest gets "type mismatch:
// expected string, found result" -- and only AFTER the host has delivered the update or taken the scope, because wasmtime checks a
// dynamically-typed host function against its caller when it RETURNS. It is the cleat#5170 precedent
// (python_create_promise_stale_component_test.go) applied to two more imports, and the old-shaped component is built the same way:
// from a copy of the SDK with one WIT signature reverted, rather than shipped as a 19 MB binary.

// runStaleStringCallback builds the fixture entry against an SDK whose one signature is reverted and runs it, returning the run's
// error and history.
func runStaleStringCallback(t *testing.T, entry, newSig, oldSig string, opts ...EngineOption) ([]EventRecord, error) {
	t.Helper()
	in := json.RawMessage(`{}`)
	if entry == "set_scope_outcome" {
		in = setScopeInput
	}
	return runStaleComponent(t, stringCallbackOutcomeFixture, entry, in, newSig, oldSig, opts...)
}

// runStaleComponent is runStaleStringCallback for any fixture and input: cleat#5185's child awaits are built from the pending-child fixture.
func runStaleComponent(t *testing.T, fixture, entry string, in json.RawMessage, newSig, oldSig string, opts ...EngineOption) ([]EventRecord, error) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	helper := newPythonWasmTestHelper(t)
	if !helper.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s",
				requireToolchainEnv, helper.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + helper.missingTools())
	}

	old := &pythonWasmTestHelper{t: t, repoRoot: helper.repoRoot,
		sdkRoot: copyPythonSDKWithOneSignatureReverted(t, helper.sdkRoot, newSig, oldSig)}
	wasmBytes, err := os.ReadFile(old.compileWorkflow(t, fixture, entry))
	if err != nil {
		t.Fatalf("read compiled WASM: %v", err)
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	eng := NewEngine(rt, &mockCaller{}, append([]EngineOption{WithBackends(WasmtimeLanguages, wt)}, opts...)...)

	_, hist, _, _, _, err := eng.Execute(ctx, wasmBytes, entry, in)
	if err == nil {
		t.Fatal("a pre-0.8.0 component ran to completion against a host that no longer serves its import")
	}
	return hist, err
}

func assertStaleStringCallbackRefusal(t *testing.T, err error, importName string) {
	t.Helper()
	for _, want := range []string{
		importName,
		"pre-0.8.0",
		"Rebuild the workflow with the 0.8.0 Python SDK",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "type mismatch") {
		t.Errorf("the refusal is wasmtime's own type-mismatch message, not ours:\n%v", err)
	}
}

// S1. The refusal comes BEFORE the host runs: anchor on the EVENT TYPE, not a string, since a string scan would pass on a message
// that merely mentioned the call.
func TestPythonGuestBuiltBeforePollUpdateOutcomeIsRefusedByNameAndBeforeThePollRuns(t *testing.T) {
	hist, err := runStaleStringCallback(t, "poll_update_outcome",
		"durable-poll-update: func() -> result<string, call-failure>;",
		"durable-poll-update: func() -> string;",
		WithWorkflowID(pendingRequest.WorkflowID), WithUpdateStore(&fakeUpdateStore{pending: []UpdateRequestInfo{pendingRequest}}))
	assertStaleStringCallbackRefusal(t, err, "durable-poll-update")
	for _, rec := range hist {
		if rec.EventType == EventTypeUpdateReceived {
			t.Errorf("the host delivered an update (recorded update_received) before refusing the component: %v", rec)
		}
	}
}

// S2. The same for set-scope: no scope_acquired event and no concurrency key taken.
func TestPythonGuestBuiltBeforeSetScopeOutcomeIsRefusedByNameAndBeforeTheScopeIsTaken(t *testing.T) {
	store := &heldKeysStore{}
	hist, err := runStaleStringCallback(t, "set_scope_outcome",
		"set-scope: func(\n        obj-type: string,\n        inst-key: string,\n    ) -> result<string, call-failure>;",
		"set-scope: func(\n        obj-type: string,\n        inst-key: string,\n    ) -> string;",
		WithWorkflowID("wf-string-callbacks"), WithConcurrencyKeyStore(store))
	assertStaleStringCallbackRefusal(t, err, "set-scope")
	for _, rec := range hist {
		if rec.EventType == EventTypeScopeAcquired {
			t.Errorf("the host took a scope (recorded scope_acquired) before refusing the component: %v", rec)
		}
	}
	if len(store.acquired) != 0 {
		t.Errorf("the host reached the concurrency-key store (%+v) before refusing the component", store.acquired)
	}
}

// S3. cleat#5185: a component built with a Python SDK at 0.8.1 or earlier declares the three child awaits `-> string`. The host no longer serves
// them, and the refusal has to name the import, the old and the new signature and the remedy -- BEFORE the host runs, so no await_* row
// reaches the history (anchored on the event types, not on a string). Left to wasmtime the guest would get a type mismatch only after
// AwaitChild had recorded its row.
func TestPythonGuestBuiltBeforeTheChildAwaitResultIsRefusedByNameAndBeforeTheAwaitRuns(t *testing.T) {
	for _, c := range []struct {
		entry, importName, newSig, oldSig string
	}{
		{"await_child_pending", "durable-await-child",
			"durable-await-child: func(run-id: string) -> result<string, call-failure>;",
			"durable-await-child: func(run-id: string) -> string;"},
		{"await_all_children_pending", "durable-await-all-children",
			"durable-await-all-children: func(run-ids-json: string) -> result<string, call-failure>;",
			"durable-await-all-children: func(run-ids-json: string) -> string;"},
		{"await_any_child_pending", "durable-await-any-child",
			"durable-await-any-child: func(run-ids-json: string) -> result<string, call-failure>;",
			"durable-await-any-child: func(run-ids-json: string) -> string;"},
	} {
		t.Run(c.importName, func(t *testing.T) {
			hist, err := runStaleComponent(t, pendingChildFixture, c.entry, pendingChildInput, c.newSig, c.oldSig,
				WithChildWorkflowStore(&mockChildStore{}))
			for _, want := range []string{c.importName, "-> string", "result<string, call-failure>", "0.8.1 or earlier", "rebuild the workflow"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error does not contain %q:\n%v", want, err)
				}
			}
			if strings.Contains(err.Error(), "type mismatch") {
				t.Errorf("the refusal is wasmtime's own type-mismatch message, not ours:\n%v", err)
			}
			for _, rec := range hist {
				switch rec.EventType {
				case EventTypeAwaitChild, EventTypeAwaitAllChildren, EventTypeAwaitAnyChild:
					t.Errorf("the host recorded %s before refusing the component: %v", rec.EventType, rec)
				}
			}
		})
	}
}

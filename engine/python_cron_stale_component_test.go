//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// cleat#5176, cleat#5177: a component built before 0.8.0 declares durable-delete-cron `func(schedule-id: string)` with no return
// value and durable-list-crons `func() -> string`. This host no longer serves either. Left to wasmtime the guest gets "type
// mismatch" only AFTER the host has run the call, and a void delete reaches the host with nothing to refuse it by. The old-shaped
// component is built as the cleat#5170 and cleat#5145 tests build theirs: from a copy of the SDK with one WIT signature reverted.

// runStaleCronComponent builds the fixture entry against an SDK whose one signature is reverted and runs it, returning the run's
// error and history.
func runStaleCronComponent(t *testing.T, entry string, in json.RawMessage, newSig, oldSig string, opts ...EngineOption) ([]EventRecord, error) {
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
	wasmBytes, err := os.ReadFile(old.compileWorkflow(t, cronOutcomeFixture, entry))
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

// S1. The refusal comes BEFORE the host runs: anchor on the EVENT TYPE and the store, since a string scan would pass on a message
// that merely mentioned the call. The old delete is void, so the message says "no return value".
func TestPythonGuestBuiltBeforeDeleteCronResultIsRefusedByNameAndBeforeTheDeleteRuns(t *testing.T) {
	st := cronStoreWith("cron-1")
	hist, err := runStaleCronComponent(t, "delete_cron_outcome", deleteInput("cron-1"),
		"durable-delete-cron: func(schedule-id: string) -> result<_, call-failure>;",
		"durable-delete-cron: func(schedule-id: string);",
		WithWorkflowStore(st))
	assertStaleStringCallbackRefusal(t, err, "durable-delete-cron")
	if !strings.Contains(err.Error(), "no return value") {
		t.Errorf("the refusal does not describe the old void shape:\n%v", err)
	}
	for _, rec := range hist {
		if rec.EventType == EventTypeDeleteCron {
			t.Errorf("the host deleted a schedule (recorded delete_cron) before refusing the component: %v", rec)
		}
	}
	if st.deletes != 0 || len(st.schedules) != 1 {
		t.Errorf("the host reached the schedule store (deletes=%d, schedules=%+v) before refusing the component", st.deletes, st.schedules)
	}
}

// S2. The same for list-crons: no list_crons event and no store read.
func TestPythonGuestBuiltBeforeListCronsResultIsRefusedByNameAndBeforeTheListRuns(t *testing.T) {
	st := cronStoreWith("cron-1")
	hist, err := runStaleCronComponent(t, "list_crons_outcome", noInput,
		"durable-list-crons: func() -> result<string, call-failure>;",
		"durable-list-crons: func() -> string;",
		WithWorkflowStore(st))
	assertStaleStringCallbackRefusal(t, err, "durable-list-crons")
	for _, rec := range hist {
		if rec.EventType == EventTypeListCrons {
			t.Errorf("the host listed schedules (recorded list_crons) before refusing the component: %v", rec)
		}
	}
	if st.lists != 0 {
		t.Errorf("the host reached the schedule store (%d lists) before refusing the component", st.lists)
	}
}

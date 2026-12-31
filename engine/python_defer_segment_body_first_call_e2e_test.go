//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
)

// cleat#4101: what a Python guest sees when the call under test is the FIRST call of a defer segment's body, one row per mode, and
// what an in-memory fake store was asked afterwards. Go-side real-store rows are in a_defer_segment_body_promise_and_cron_calls_test.go; the stores
// here are in-memory fakes that record what the engine was asked. They are fakes by choice, not because a real store is unavailable (the
// Tier 1 engine job has componentize-py and all three DSNs): the store effect is already measured on real stores by the Go file, and this
// test measures only the SDK's side. The question this test answers is the Python one: does the SDK stop the guest where the host
// refuses, and let it run on where the host answers? The defer body's operation name says how far the guest got (`saw-` is "stopped at
// the call"; `saw-returned` is "ran on past it"), so a check on the suspension alone, which passes for a guest that ignored the stop, is not
// what decides.
//
// PINNED AS MEASURED, not as a decision: await_promise and list_crons answer in a segment body (Refuse: neverRefuse). await_promise_ms's
// FIRST host call is poll_update, though, which the dispatcher refuses in a segment when an update store is set (the worker always sets
// one), so on a worker the SDK stops there and never reaches the await; the arm with no update store measures the await import alone.

const firstCallFixture = "defer_segment_first_call_workflow.py"

// settleCountingPromiseStore counts the settlements that reach it.
type settleCountingPromiseStore struct {
	mockPromiseStore
	mu       sync.Mutex
	resolves int
	rejects  int
}

func (s *settleCountingPromiseStore) ResolvePromise(context.Context, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resolves++
	return nil
}

func (s *settleCountingPromiseStore) RejectPromise(context.Context, string, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejects++
	return nil
}

// firstCallCompiled compiles the fixture once and returns what an engine per arm needs. It skips, once, when the toolchain is absent.
func firstCallCompiled(t *testing.T) ([]byte, *Runtime, *wasmtimeBackend) {
	t.Helper()
	pythonWasm := newPythonWasmTestHelper(t)
	if !pythonWasm.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python, so this job "+
				"installs componentize-py/wasm-tools and treats Python as first-class: %s",
				requireToolchainEnv, pythonWasm.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + pythonWasm.missingTools())
	}
	wasmBytes, err := os.ReadFile(pythonWasm.compileWorkflow(t, firstCallFixture, "first_call"))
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
		t.Fatalf("NewWasmtimeBackend: %v (python routes here; there is no fallback to test)", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	return wasmBytes, rt, wt
}

type firstCallRow struct {
	name        string
	mode, arg   string
	noUpdates   bool // the isolation arm: no update store, so poll_update is not the first host call
	stores      func() ([]EngineOption, func() string)
	wantOrdOps  []string
	wantOrdSusp bool
	wantOrdSt   string
	wantSegOps  []string
	wantSegSusp bool
	wantSegSt   string
}

func firstCallRows() []firstCallRow {
	settle := func() ([]EngineOption, func() string) {
		st := &settleCountingPromiseStore{}
		return []EngineOption{WithPromiseStore(st)}, func() string {
			st.mu.Lock()
			defer st.mu.Unlock()
			return fmt.Sprintf("resolves=%d rejects=%d", st.resolves, st.rejects)
		}
	}
	awaitOf := func(status string) func() ([]EngineOption, func() string) {
		return func() ([]EngineOption, func() string) {
			st := &mockPromiseStore{status: status, result: `"x"`}
			return []EngineOption{WithPromiseStore(st)}, func() string { return "-" }
		}
	}
	return []firstCallRow{
		{name: "resolve_promise", mode: "resolve_promise", arg: "p1", stores: settle,
			wantOrdOps: []string{"after", "saw-returned"}, wantOrdSt: "resolves=1 rejects=0",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "resolves=0 rejects=0"},
		{name: "reject_promise", mode: "reject_promise", arg: "p1", stores: settle,
			wantOrdOps: []string{"after", "saw-returned"}, wantOrdSt: "resolves=0 rejects=1",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "resolves=0 rejects=0"},
		{name: "reply_to_signal", mode: "reply_to_signal", arg: "p1", stores: settle,
			wantOrdOps: []string{"after", "saw-returned"}, wantOrdSt: "resolves=1 rejects=0",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "resolves=0 rejects=0"},
		{name: "await_promise_ms settled", mode: "await_promise_ms", arg: "p1", stores: awaitOf("resolved"),
			wantOrdOps: []string{"after", "saw-resolved-returned"}, wantOrdSt: "-",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "-"},
		{name: "await_promise_ms pending", mode: "await_promise_ms", arg: "p1", stores: awaitOf(""),
			wantOrdSusp: true, wantOrdSt: "-",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "-"},
		{name: "await_promise_ms settled/no update store", mode: "await_promise_ms", arg: "p1", noUpdates: true, stores: awaitOf("resolved"),
			wantOrdOps: []string{"after", "saw-resolved-returned"}, wantOrdSt: "-",
			wantSegOps: []string{"saw-resolved-returned"}, wantSegSusp: true, wantSegSt: "-"},
		{name: "list_crons", mode: "list_crons", stores: func() ([]EngineOption, func() string) {
			st := cronStoreWith("cron-1")
			return []EngineOption{WithWorkflowStore(st)}, func() string { return fmt.Sprintf("schedules=%d lists=%d", len(st.schedules), st.lists) }
		},
			wantOrdOps: []string{"after", "saw-n1-returned"}, wantOrdSt: "schedules=1 lists=1",
			wantSegOps: []string{"saw-n1-returned"}, wantSegSusp: true, wantSegSt: "schedules=1 lists=1"},
		{name: "acquire_lock_ms", mode: "acquire_lock_ms", arg: "k", stores: func() ([]EngineOption, func() string) {
			st := &heldKeysStore{}
			return []EngineOption{WithConcurrencyKeyStore(st)}, func() string { return heldState(st) }
		},
			wantOrdOps: []string{"after", "saw-true-returned"}, wantOrdSt: "held=[k] released=[]",
			wantSegOps: []string{"saw-"}, wantSegSusp: true, wantSegSt: "held=[] released=[]"},
		{name: "release_lock", mode: "release_lock", arg: "k", stores: func() ([]EngineOption, func() string) {
			st := &heldKeysStore{held: map[string]string{"k": "wf-first-call"}}
			return []EngineOption{WithConcurrencyKeyStore(st)}, func() string { return heldState(st) }
		},
			wantOrdOps: []string{"after", "saw-returned"}, wantOrdSt: "held=[] released=[k]",
			wantSegOps: []string{"saw-returned"}, wantSegSusp: true, wantSegSt: "held=[] released=[k]"},
	}
}

func heldState(st *heldKeysStore) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var held []string
	for k := range st.held {
		held = append(held, k)
	}
	sort.Strings(held)
	return fmt.Sprintf("held=[%s] released=[%s]", strings.Join(held, ","), strings.Join(st.released, ","))
}

func TestPythonDeferSegmentBodyFirstCallStopsOrAnswersAsTheHostDecides(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	wasmBytes, rt, wt := firstCallCompiled(t)

	for _, row := range firstCallRows() {
		for _, inSegment := range []bool{false, true} {
			name := row.name + "/ordinary"
			wantOps, wantSusp, wantSt := row.wantOrdOps, row.wantOrdSusp, row.wantOrdSt
			if inSegment {
				name = row.name + "/defer segment body"
				wantOps, wantSusp, wantSt = row.wantSegOps, row.wantSegSusp, row.wantSegSt
			}
			t.Run(name, func(t *testing.T) {
				caller := &mockCaller{}
				storeOpts, observe := row.stores()
				opts := append([]EngineOption{WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-first-call")}, storeOpts...)
				if !row.noUpdates {
					// The worker always sets an update store (cmd/cleat-worker/setup.go), and await_promise_ms dispatches updates first.
					opts = append(opts, WithUpdateStore(&fakeUpdateStore{}))
				}
				if inSegment {
					opts = append(opts, WithDeferPhase())
				}
				input, err := json.Marshal(map[string]string{"mode": row.mode, "arg": row.arg})
				if err != nil {
					t.Fatalf("marshal input: %v", err)
				}
				eng := NewEngine(rt, caller, opts...)
				_, _, suspended, _, _, err := eng.Execute(t.Context(), wasmBytes, "first_call", input)
				if err != nil {
					t.Fatalf("Execute: %v", err)
				}

				if got := operationsCalled(caller); strings.Join(got, ",") != strings.Join(wantOps, ",") {
					t.Errorf("the guest made %v, want %v", got, wantOps)
				}
				if (suspended != nil) != wantSusp {
					t.Errorf("suspended = %v, want %v", suspended, wantSusp)
				}
				if got := observe(); got != wantSt {
					t.Errorf("the fake store was asked %q afterwards, want %q", got, wantSt)
				}
			})
		}
	}
}

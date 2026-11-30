//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4533. cleat#4524 shipped a wrong argument order in the Java SDK's completeUpdate through a pure-Java test of the ordering only
// (CompleteUpdateArgumentOrderTest), because the import cannot be called off a WASM guest. Nothing ran a Java guest's update handler against the real engine, so a
// regression that is not in the ordering (a changed envelope, a missed dispatch point, a host-side change) passed every Java and Go test. This is the crossing: the
// real TeaVM module (examples/saga-java-port's `claim_update` entry), the real wasmtime backend, and an UpdateStore holding one pending request.
//
// What 4524 looked like from here, measured on the issue against the old order and the same guest: the host read the request id at the wrong length, found no such
// update and left it pending, and the dispatch loop took the unanswered poll for a fresh delivery and handled the same update again -- 51 polls against a store capped
// at 50, no completion, the promise unresolved, one request still pending. With the order fixed: 2 polls, one completion, the promise resolved, nothing pending.
//
// The poll bound is what makes a hot loop FAIL BY COUNT rather than hang: the store answers "nothing" after maxPolls, so a loop that never completes ends, and the
// assertion below names the number.
//
// Named TestJava... on purpose: e2e-cross-language.yml is the only job that installs Java and selects by that prefix, and
// TestEveryToolchainBuildingTestIsExcludedFromTier1AndRunByTheE2EJob requires this test to be excluded from the tier-1 gate (tiers.yaml exclude_tests) and selected there.

// probeUpdateStore holds requests, hands them out until one is completed, and records what the engine did with them. It stops handing anything out after maxPolls so a
// guest that never completes a request cannot spin the test forever.
type probeUpdateStore struct {
	mu        sync.Mutex
	pending   []UpdateRequestInfo
	polls     int
	maxPolls  int
	completed []probeCompletion
	resolved  map[string]string
	rejected  map[string]string
}

type probeCompletion struct{ RequestID, Result, ErrMsg string }

func (s *probeUpdateStore) GetPendingUpdateRequests(_ context.Context, _ string) ([]UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.polls++
	if s.polls > s.maxPolls {
		return nil, nil
	}
	return append([]UpdateRequestInfo(nil), s.pending...), nil
}

func (s *probeUpdateStore) CompleteUpdateRequest(_ context.Context, _, requestID, result, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completed = append(s.completed, probeCompletion{requestID, result, errMsg})
	kept := s.pending[:0]
	for _, p := range s.pending {
		if p.RequestID != requestID {
			kept = append(kept, p)
		}
	}
	s.pending = kept
	return nil
}

func (s *probeUpdateStore) ResolvePromise(_ context.Context, promiseID, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resolved == nil {
		s.resolved = map[string]string{}
	}
	s.resolved[promiseID] = value
	return nil
}

func (s *probeUpdateStore) RejectPromise(_ context.Context, promiseID, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rejected == nil {
		s.rejected = map[string]string{}
	}
	s.rejected[promiseID] = errMsg
	return nil
}

func TestJavaUpdateHandlerRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Java WASM integration test in short mode")
	}
	wasmBytes, err := os.ReadFile(buildJavaWasm(t))
	if err != nil {
		t.Fatalf("read Java WASM: %v", err)
	}
	// The module must declare java: the engine's backend selection and the fences key off what the guest says, so a module that stopped declaring it would take this
	// test down another path while it kept reading as the Java one.
	if lang := wasm.DetectLanguage(wasmBytes); lang != "java" {
		t.Fatalf("the built module declares language %q, not \"java\"; this test would be measuring another code path than the one it names", lang)
	}

	const maxPolls = 50
	store := &probeUpdateStore{
		maxPolls: maxPolls,
		pending: []UpdateRequestInfo{{
			RequestID: "req-1", UpdateName: "claim", Payload: `{"x":1}`, PromiseID: "prom-1", Status: "pending",
		}},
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

	eng := NewEngine(rt, &mockCaller{},
		WithBackends(WasmtimeLanguages, wt),
		WithWorkflowID("wf-java-update"),
		WithUpdateStore(store),
	)
	result, _, susp, _, _, err := eng.Execute(ctx, wasmBytes, "claim_update", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute claim_update: %v", err)
	}
	if susp != nil {
		t.Fatalf("the guest suspended (%v); it dispatches once and returns", susp.Reason)
	}
	if result == "" {
		t.Errorf("the guest returned no result")
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	// A hot loop first: it is the failure 4524 produced, and it has to be reported as a number, not as the symptoms it leaves behind.
	if store.polls >= maxPolls {
		t.Fatalf("the store was polled %d times (cap %d): the guest never completed the request and re-took it as a fresh delivery -- the cleat#4524 shape", store.polls, maxPolls)
	}
	// Bounded and small. One poll finds the request, one finds nothing; the SDK may poll once more at a later dispatch point, so the bound is a few, not an exact 2.
	if store.polls > 5 {
		t.Errorf("the store was polled %d times for one request; want a handful (measured 2 when written)", store.polls)
	}
	if len(store.completed) != 1 {
		t.Fatalf("CompleteUpdateRequest called %d times (%+v); want exactly once", len(store.completed), store.completed)
	}
	if got, want := store.completed[0], (probeCompletion{"req-1", `{"claimed":true}`, ""}); got != want {
		t.Errorf("the request was completed as %+v; want %+v (the handler's own result, no error)", got, want)
	}
	if got := store.resolved["prom-1"]; got != `{"claimed":true}` {
		t.Errorf("the caller's promise prom-1 was resolved with %q; want the handler's result {\"claimed\":true} (resolved=%v rejected=%v)", got, store.resolved, store.rejected)
	}
	if len(store.rejected) != 0 {
		t.Errorf("a promise was rejected: %v", store.rejected)
	}
	if len(store.pending) != 0 {
		t.Errorf("%d request(s) still pending after the segment: %+v", len(store.pending), store.pending)
	}
}

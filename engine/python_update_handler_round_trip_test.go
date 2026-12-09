//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4615, Python guest: a Python update handler runs on the REAL engine. This is the first test that does that. The SDK's own tests drive `dispatch_updates` through LocalHost, which has no
// host to complete a request against, so nothing ran a Python handler end to end, and a change to the handler's type could have broken the wire with every Python test green. It is the
// Python twin of TestJavaUpdateHandlerRoundTrip and TestRustUpdateHandlerRoundTrip, over python-sdk/examples/update_claim_workflow.py.
//
// ON A MAC THIS SKIPS: componentize-py cannot run on Darwin (EXC_GUARD). Run it in the repo's container, as TestPythonAllHostCallsWorkflowCompiles says:
//
//	docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=1 cleat-py-toolchain go test ./engine/ -run TestPythonUpdateHandlerRoundTrip
//
// A job that declares "python" in CLEAT_REQUIRE_TOOLCHAINS fails here instead of skipping.
//
// cleat#4672 added two subtests that pin what a Python GUEST observes when the host refuses a bare-text update result, over python-sdk/tests/guests/update_bare_text_workflow.py. The
// host-side outcome (the request completed with the rule's message, the promise rejected) was pinned already, for a Go guest, by TestAHandlerResultThatIsNotJSON... and by the
// every-dialect worker test; what nobody had observed was the Python side. The task that opened #4672 supposed that the in-memory probeUpdateStore bypasses the JSON check. It does
// not: the check is in completeUpdateStep.Fresh, upstream of every store, so this store sees the refusal as the outcome it is, and the guest-side answer is measurable here without a
// database. The guest-side answer cannot depend on the dialect for the same reason: the refusal precedes the store, and a stored outcome answers 0.
//
// The subtests are subtests, not tests of their own, on purpose: they run after this test's toolchain gate, so the only skip is this test's own, already in the skip ledger. They must
// Fatal, never Skip, once past that gate.

// buildPythonClaimWasm compiles examples/update_claim_workflow.py and returns the component's bytes, skipping (or failing, when python is required) if the toolchain is absent.
func buildPythonClaimWasm(t *testing.T) []byte {
	t.Helper()
	return buildPythonGuestWasm(t, "update_claim_workflow.py", "claim_update")
}

// buildPythonGuestWasm compiles pyFile:entry (pyFile relative to python-sdk/examples/, which compileWorkflow joins it onto) and returns the component's bytes, skipping (or failing,
// when python is required) if the toolchain is absent.
func buildPythonGuestWasm(t *testing.T, pyFile, entry string) []byte {
	t.Helper()
	py := newPythonWasmTestHelper(t)
	if !py.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, py.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + py.missingTools())
	}
	b, err := os.ReadFile(py.compileWorkflow(t, pyFile, entry))
	if err != nil {
		t.Fatalf("read Python WASM: %v", err)
	}
	return b
}

const pythonClaimInput = `{"request":{"user_id":"u"}}`

func pythonClaimEngine(t *testing.T, store UpdateStore) *Engine {
	t.Helper()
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
	opts := []EngineOption{WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-python-update")}
	if store != nil {
		opts = append(opts, WithUpdateStore(store))
	}
	return NewEngine(rt, &mockCaller{}, opts...)
}

func TestPythonUpdateHandlerRoundTrip(t *testing.T) {
	wasmBytes := buildPythonClaimWasm(t)
	// The module must declare python: backend selection and the fences key off what the guest says, so a module that stopped declaring it would take this test down another path.
	if lang := wasm.DetectLanguage(wasmBytes); lang != "python" {
		t.Fatalf("the built module declares language %q, not \"python\"; this test would be measuring another code path than the one it names", lang)
	}

	// cleat#4672: what the Python guest itself observes when the host refuses a bare-text result. Built here, after this test's toolchain gate, so a missing tool is a failure and
	// never a second skip. One build serves both subtests.
	bareText := buildPythonBareTextWasm(t)
	t.Run("a bare-text result is refused and the Python guest sees no error", func(t *testing.T) {
		assertPythonBareTextRefusedWithoutAGuestError(t, bareText)
	})
	t.Run("complete_update raises when the host can store neither the outcome nor the failure", func(t *testing.T) {
		assertPythonCompleteUpdateRaisesWhenNothingCanBeStored(t, bareText)
	})

	const maxPolls = 50
	store := &probeUpdateStore{
		maxPolls: maxPolls,
		pending: []UpdateRequestInfo{{
			RequestID: "req-1", UpdateName: "claim", Payload: `{"x":1}`, PromiseID: "prom-1", Status: "pending",
		}},
	}
	result, _, susp, _, _, err := pythonClaimEngine(t, store).Execute(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput))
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

	// A hot loop first: it is the failure cleat#4524 produced in Java, and it has to be reported as a number, not as the symptoms it leaves behind.
	if store.polls >= maxPolls {
		t.Fatalf("the store was polled %d times (cap %d): the guest never completed the request and re-took it as a fresh delivery", store.polls, maxPolls)
	}
	if store.polls > 5 {
		t.Errorf("the store was polled %d times for one request; want a handful", store.polls)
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

// buildPythonBareTextWasm compiles python-sdk/tests/guests/update_bare_text_workflow.py. It never skips: its caller has passed the toolchain gate, so a missing tool here is a defect,
// and a second skip would be one the skip ledger does not declare.
func buildPythonBareTextWasm(t *testing.T) []byte {
	t.Helper()
	py := newPythonWasmTestHelper(t)
	if !py.toolsAvailable() {
		t.Fatalf("Python WASM prerequisites not met after the parent test's gate passed: %s", py.missingTools())
	}
	// compileWorkflow joins its file argument onto python-sdk/examples/, and filepath.Join cleans the "..".
	b, err := os.ReadFile(py.compileWorkflow(t, "../tests/guests/update_bare_text_workflow.py", "bare_text_update"))
	if err != nil {
		t.Fatalf("read Python WASM: %v", err)
	}
	return b
}

// pythonBareTextObservation is what update_bare_text_workflow.py returns as its own result: the guest's view, serialised by the guest. Its tags match the guest's keys.
type pythonBareTextObservation struct {
	HandlerRuns          int              `json:"handler_runs"`
	RawReturns           map[string]int64 `json:"raw_returns"`
	CompleteUpdateRaised json.RawMessage  `json:"complete_update_raised"`
	Events               []string         `json:"events"`
}

// decodePythonBareTextObservation decodes the guest's result, and fails with the raw text when it does not decode (no substring matching on it). The guest returns a str holding the
// observation as JSON text, and the SDK encodes a str result as a JSON string, so the result is decoded twice: once to the text, once to the document (measured 2026-12-09).
func decodePythonBareTextObservation(t *testing.T, result string) pythonBareTextObservation {
	t.Helper()
	var text string
	if err := json.Unmarshal([]byte(result), &text); err != nil {
		t.Fatalf("the guest's result is not a JSON string (%v); raw result: %q", err, result)
	}
	var obs pythonBareTextObservation
	if err := json.Unmarshal([]byte(text), &obs); err != nil {
		t.Fatalf("the guest's result text is not the observation document (%v); raw result: %q", err, result)
	}
	return obs
}

// assertPythonBareTextRefusedWithoutAGuestError: a Python handler returns bare text, the host refuses it, and the guest is told nothing is wrong. wasmBytes is the built
// update_bare_text_workflow.py.
func assertPythonBareTextRefusedWithoutAGuestError(t *testing.T, wasmBytes []byte) {
	t.Helper()
	if lang := wasm.DetectLanguage(wasmBytes); lang != "python" {
		t.Fatalf("the built module declares language %q, not \"python\"", lang)
	}
	// The refused request is served FIRST (the host serves pending[0]), so the control request is served after a refusal: that is what shows dispatch_updates goes on.
	reqP := UpdateRequestInfo{RequestID: "req-p", UpdateName: "plain", Payload: `{}`, PromiseID: "prom-p", Status: "pending"}
	reqJ := UpdateRequestInfo{RequestID: "req-j", UpdateName: "json", Payload: `{}`, PromiseID: "prom-j", Status: "pending"}
	// The guest's spy is handed the host's composite key (poll_update hands out updateRequestKey), not the row id.
	keyP, keyJ := updateRequestKey(reqP), updateRequestKey(reqJ)

	const maxPolls = 50
	store := &probeUpdateStore{maxPolls: maxPolls, pending: []UpdateRequestInfo{reqP, reqJ}}
	result, _, susp, _, _, err := pythonClaimEngine(t, store).Execute(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput))
	if err != nil {
		t.Fatalf("Execute bare_text_update: %v", err)
	}
	if susp != nil {
		t.Fatalf("the guest suspended (%v); it dispatches once and returns", susp.Reason)
	}
	obs := decodePythonBareTextObservation(t, result)

	// What the guest saw.
	if obs.HandlerRuns != 1 {
		t.Errorf("the bare-text handler ran %d times; want exactly once (a refused result must not be re-delivered)", obs.HandlerRuns)
	}
	if want := map[string]int64{keyP: 0, keyJ: 0}; !reflect.DeepEqual(obs.RawReturns, want) {
		t.Errorf("the guest's complete_update words were %v; want %v: the docs say a Python guest is answered 0, no error, when the host refuses bare text, the same word a JSON result gets", obs.RawReturns, want)
	}
	if got := string(obs.CompleteUpdateRaised); got != "false" {
		t.Errorf("dispatch_updates raised in the guest: %s; want false (the guest is not told the host refused its result)", got)
	}
	if want := []string{"handler entered", "dispatch_updates returned to the workflow body"}; !reflect.DeepEqual(obs.Events, want) {
		t.Errorf("the guest's events were %q; want %q", obs.Events, want)
	}

	store.mu.Lock()
	defer store.mu.Unlock()
	if store.polls >= maxPolls {
		t.Fatalf("the store was polled %d times (cap %d): the guest never completed a request and re-took it as a fresh delivery", store.polls, maxPolls)
	}
	if store.polls > 5 {
		t.Errorf("the store was polled %d times for two requests; want a handful", store.polls)
	}

	// What the host did, which is what the docs tell a Python author to read instead. The message is a literal because the docs quote it.
	const msg = `an update handler's result must be a JSON document; got "done"`
	if got := notJSONUpdateResult("done"); got != msg {
		t.Fatalf("notJSONUpdateResult(\"done\") = %q; the docs quote %q", got, msg)
	}
	wantCompleted := []probeCompletion{{"req-p", "", msg}, {"req-j", `{"ok":true}`, ""}}
	if !reflect.DeepEqual(store.completed, wantCompleted) {
		t.Errorf("the requests were completed as %+v; want %+v (the refused one with the rule's message and no result, then the one behind it with its own result)", store.completed, wantCompleted)
	}
	if want := map[string]string{"prom-p": msg}; !reflect.DeepEqual(store.rejected, want) {
		t.Errorf("rejected promises = %v; want %v", store.rejected, want)
	}
	if want := map[string]string{"prom-j": `{"ok":true}`}; !reflect.DeepEqual(store.resolved, want) {
		t.Errorf("resolved promises = %v; want %v (the request behind the refused one is still served)", store.resolved, want)
	}
	if len(store.pending) != 0 {
		t.Errorf("%d request(s) still pending after the segment: %+v", len(store.pending), store.pending)
	}
}

// assertPythonCompleteUpdateRaisesWhenNothingCanBeStored is the known-positive for the test above: the same guest, a store that fails every write with an error that is not transient
// (so nothing is retried and nothing waits), so the host answers complete_update with a non-zero word and the SDK raises. Without it a 0 and a "false" above could be an
// instrument that cannot see a failure.
func assertPythonCompleteUpdateRaisesWhenNothingCanBeStored(t *testing.T, wasmBytes []byte) {
	t.Helper()
	down := errors.New("the store is down")
	if isTransientStoreError(down) {
		t.Fatalf("the injected error counts as transient, so each failed write would be retried after a wait")
	}
	reqP := UpdateRequestInfo{RequestID: "req-p", UpdateName: "plain", Payload: `{}`, PromiseID: "prom-p", Status: "pending"}
	store := &failingUpdateStore{
		maxPolls:    5,
		pending:     []UpdateRequestInfo{reqP},
		completeErr: func(string, string) error { return down },
		resolveErr:  func(string) error { return down },
		rejectErr:   func(string) error { return down },
	}
	result, _, susp, _, _, err := pythonClaimEngine(t, store).Execute(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput))
	if err != nil {
		t.Fatalf("Execute bare_text_update: %v", err)
	}
	if susp != nil {
		t.Fatalf("the guest suspended (%v)", susp.Reason)
	}
	obs := decodePythonBareTextObservation(t, result)

	if obs.HandlerRuns != 1 {
		t.Errorf("the handler ran %d times; want exactly once", obs.HandlerRuns)
	}
	if word, ok := obs.RawReturns[updateRequestKey(reqP)]; !ok || word == 0 {
		t.Errorf("the guest's complete_update word for the request was %d (seen=%v); want non-zero: with the outcome and the failure both unstorable the host answers an error code (raw_returns=%v)", word, ok, obs.RawReturns)
	}
	var raised string
	if err := json.Unmarshal(obs.CompleteUpdateRaised, &raised); err != nil {
		t.Fatalf("dispatch_updates did not raise in the guest (complete_update_raised=%s); want a RuntimeError", obs.CompleteUpdateRaised)
	}
	if !strings.HasPrefix(raised, "RuntimeError: complete_update(") {
		t.Errorf("the guest saw %q; want a RuntimeError naming complete_update", raised)
	}
}

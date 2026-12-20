//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// cleat#5170: durable-create-promise was `-> string`, so a Python component
// guest could not tell a refusal or a divergence from an id. Measured on a real
// componentized guest BEFORE this change (h.create_promise, develop at 7f974242,
// with the WIT typed and the dispatcher not yet):
//
//	fresh create, working store   id, then the follow-up call ran   completed
//	no promise store              the error text used AS the id     completed, ops=[]
//	defer-segment refusal         CallFailure_Suspended() leaked; run COMPLETED
//	                             (nothing reached _run_step's unwind)
//
// After the change the defer-segment row is `suspended=true` and the guest does
// not run on. It is the whole point of the task, and the row the plan calls its
// known-positive.
//
// The four rows are separate top-level functions on purpose: a t.Run loop skips
// as SUBTESTS while its parent reports PASS, which the skip ledger cannot match
// (cleat#3437).

const createPromiseOutcomeFixture = "create_promise_outcomes_workflow.py"

var createPromiseInput = json.RawMessage(`{"name":"p"}`)

type createPromiseDoc struct {
	ID      string `json:"id"`
	Raised  string `json:"raised"`
	Message string `json:"message"`
}

func decodeCreatePromiseDoc(t *testing.T, result string) createPromiseDoc {
	t.Helper()
	var d createPromiseDoc
	if err := json.Unmarshal([]byte(unwrapPythonResult(t, result)), &d); err != nil {
		t.Fatalf("workflow result %q is not the fixture's JSON document: %v", result, err)
	}
	return d
}

// runCreatePromise executes the fixture through a real component and reports the
// guest's answer, whether the run suspended and why, the operations it made, and
// the history. A suspended run has no result document, so the doc is empty.
func runCreatePromise(t *testing.T, in json.RawMessage, opts ...EngineOption) (createPromiseDoc, bool, string, []string, []EventRecord) {
	t.Helper()
	caller := &mockCaller{}
	wasmBytes, eng := pythonEntryEngine(t, createPromiseOutcomeFixture, "create_promise_outcome", caller, opts...)
	result, hist, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, "create_promise_outcome", in)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if suspended != nil {
		return createPromiseDoc{}, true, suspended.Reason, operationsCalled(caller), hist
	}
	return decodeCreatePromiseDoc(t, result), false, "", operationsCalled(caller), hist
}

func TestPythonGuestCreatePromiseFreshReturnsTheMintedID(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	store := &mockPromiseStore{}
	doc, suspended, _, ops, hist := runCreatePromise(t, createPromiseInput, WithPromiseStore(store))
	if suspended {
		t.Fatalf("a fresh create suspended the run")
	}
	if doc.Raised != "" {
		t.Fatalf("a fresh create raised %s: %s", doc.Raised, doc.Message)
	}
	if doc.ID == "" {
		t.Fatalf("the guest got an EMPTY promise id from a create that succeeded")
	}
	if store.lastCreatedPromiseID != doc.ID {
		t.Errorf("the guest was handed id %q; the store created %q", doc.ID, store.lastCreatedPromiseID)
	}
	if len(ops) != 1 || ops[0] != "side_effect" {
		t.Errorf("a create that succeeded must let the guest run on; operations = %v", ops)
	}
	if len(hist) != 2 || hist[0].EventType != EventTypeCreatePromise || hist[1].EventType != EventTypeCall {
		var got []EventType
		for _, r := range hist {
			got = append(got, r.EventType)
		}
		t.Errorf("history = %v, want exactly [create_promise call]", got)
	}
}

func TestPythonGuestCreatePromiseStoreRefusalIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	// No WithPromiseStore: the engine has none, so the host reports an error.
	doc, suspended, _, ops, _ := runCreatePromise(t, createPromiseInput)
	if suspended {
		t.Fatalf("a store refusal suspended the run; it is a failure the guest handles")
	}
	if doc.Raised == "" {
		t.Fatalf("a store refusal reached the guest as a value, id=%q (before the change this was "+
			"the error text used AS the id)", doc.ID)
	}
	if !strings.Contains(doc.Message, "no promise store configured") {
		t.Errorf("raised %s with message %q, want the host's reason in it", doc.Raised, doc.Message)
	}
	if !strings.Contains(doc.Message, "[0]") {
		t.Errorf("raised %s with message %q, want code 0 in it: this path carries no classification, "+
			"and a nonzero code reaches Python as a TIMEOUT", doc.Raised, doc.Message)
	}
	if len(ops) != 0 {
		t.Errorf("the guest ran on after a store refusal and made %v", ops)
	}
}

// TestPythonGuestCreatePromiseDeferSegmentRefusalIsASuspension is the task's
// known-positive. Before the change the same probe leaked
// CallFailure_Suspended() as a value and the run COMPLETED.
func TestPythonGuestCreatePromiseDeferSegmentRefusalIsASuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	_, suspended, reason, ops, hist := runCreatePromise(t, createPromiseInput,
		WithPromiseStore(&mockPromiseStore{}), WithDeferPhase())
	if !suspended {
		t.Fatalf("the defer segment did not suspend: a create in a segment's body must reach the "+
			"guest as err(suspended) and unwind it, not return an empty id the guest runs on past "+
			"(measured before the change: the run completed). operations = %v", ops)
	}
	if !strings.Contains(reason, "suspended") {
		t.Errorf("the run suspended (%s); the refusal should be the host's stop", reason)
	}
	if len(ops) != 0 {
		t.Errorf("the guest ran on past a refused create and made %v", ops)
	}
	if len(hist) != 0 {
		t.Errorf("the refusal recorded %v; a call the host refused must leave nothing to replay", hist)
	}
}

func TestPythonGuestCreatePromiseReplayDivergenceIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	caller := &mockCaller{}
	wasmBytes, eng := pythonEntryEngine(t, createPromiseOutcomeFixture, "create_promise_outcome", caller,
		WithPromiseStore(&mockPromiseStore{}))
	ctx := context.Background()
	_, hist, _, _, _, err := eng.Execute(ctx, wasmBytes, "create_promise_outcome", createPromiseInput)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}

	// The replay asks for a DIFFERENT name, so it diverges at the recorded create.
	caller2 := &mockCaller{}
	store2 := &mockPromiseStore{}
	_, engReplay := pythonEntryEngine(t, createPromiseOutcomeFixture, "create_promise_outcome", caller2,
		WithPromiseStore(store2))
	res, _, suspended, _, _, err := engReplay.Replay(ctx, wasmBytes, "create_promise_outcome",
		json.RawMessage(`{"name":"q"}`), hist)
	if err != nil {
		t.Fatalf("the replay FAILED rather than reporting a divergence the guest can see: %v", err)
	}
	if suspended != nil {
		t.Fatalf("the replay suspended instead of diverging")
	}
	doc := decodeCreatePromiseDoc(t, res)
	if doc.Raised == "" {
		t.Fatalf("the replay divergence reached the guest as a value, id=%q (before the change the "+
			"divergence message arrived AS the id)", doc.ID)
	}
	if !strings.Contains(doc.Message, "replay divergence") {
		t.Errorf("raised %s with message %q, want a replay divergence named", doc.Raised, doc.Message)
	}
	if store2.lastCreatedPromiseName != "" {
		t.Errorf("the diverged create wrote a promise row for %q; a divergence must not do the work",
			store2.lastCreatedPromiseName)
	}
	if ops := operationsCalled(caller2); len(ops) != 0 {
		t.Errorf("the guest ran on after a divergence and made %v", ops)
	}
}

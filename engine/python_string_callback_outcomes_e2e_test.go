//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// cleat#5145: durable-poll-update and set-scope were `-> string`, so a Python component guest could not tell a
// refusal from an answer. What each row looked like BEFORE this change, and how that is known:
//
//	poll, defer-segment refusal      "" -- read as "nothing pending"; the guest ran on. MEASURED: the Python d0 conformance
//	                                 tuple observed `close 1` where the template has `drain host` (cleat#4193 S2, 2026-12-18).
//	set-scope, defer-segment refusal "" -- the same string a run's first set-scope returns. READ from the dispatcher, not run
//	                                 before the change; the mutant M2 in the PR body shows the tests go red without the fix.
//	set-scope, store failure         "" -- an ordinary return, with the run suspended behind it. READ, as above.
//
// After the change the refusal rows are `suspended=true` and the guest does not run on.
//
// The rows are separate top-level functions on purpose: a t.Run loop skips as SUBTESTS while its parent reports PASS,
// which the skip ledger cannot match (cleat#3437).

const stringCallbackOutcomeFixture = "string_callback_outcomes_workflow.py"

type stringCallbackDoc struct {
	Value   string `json:"value"`
	First   string `json:"first"`
	Raised  string `json:"raised"`
	Message string `json:"message"`
}

func decodeStringCallbackDoc(t *testing.T, result string) stringCallbackDoc {
	t.Helper()
	var d stringCallbackDoc
	if err := json.Unmarshal([]byte(unwrapPythonResult(t, result)), &d); err != nil {
		t.Fatalf("workflow result %q is not the fixture's JSON document: %v", result, err)
	}
	return d
}

// stringCallbackRun is what a run of the fixture left behind. A suspended run has no result document, so doc is empty.
type stringCallbackRun struct {
	doc       stringCallbackDoc
	suspended bool
	reason    string
	ops       []string
	hist      []EventRecord
}

func (r stringCallbackRun) has(et EventType) bool {
	for _, rec := range r.hist {
		if rec.EventType == et {
			return true
		}
	}
	return false
}

func runStringCallback(t *testing.T, entry string, in json.RawMessage, opts ...EngineOption) stringCallbackRun {
	t.Helper()
	caller := &mockCaller{}
	wasmBytes, eng := pythonEntryEngine(t, stringCallbackOutcomeFixture, entry, caller, opts...)
	result, hist, suspended, _, _, err := eng.Execute(context.Background(), wasmBytes, entry, in)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if suspended != nil {
		return stringCallbackRun{suspended: true, reason: suspended.Reason, ops: operationsCalled(caller), hist: hist}
	}
	return stringCallbackRun{doc: decodeStringCallbackDoc(t, result), ops: operationsCalled(caller), hist: hist}
}

var (
	noInput        = json.RawMessage(`{}`)
	setScopeInput  = json.RawMessage(`{"object_type":"account","instance_key":"acct-1"}`)
	setScopeTwice  = json.RawMessage(`{"object_type":"account","instance_key":"acct-1","then_type":"order","then_key":"o-7"}`)
	badScopeInput  = json.RawMessage(`{"object_type":"bad type!","instance_key":"acct-1"}`)
	pendingRequest = UpdateRequestInfo{WorkflowID: "wf-string-callbacks", RequestID: "u:1:p", UpdateName: "rename", Payload: `{"to":"x"}`}
)

// E1. Nothing pending is ok(""), not a failure and not a stop: the guest runs on.
func TestPythonGuestPollUpdateWithNothingPendingReturnsEmpty(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	r := runStringCallback(t, "poll_update_outcome", noInput, WithUpdateStore(&fakeUpdateStore{}))
	if r.suspended {
		t.Fatalf("an empty poll suspended the run: %s", r.reason)
	}
	if r.doc.Raised != "" || r.doc.Value != "" {
		t.Fatalf("an empty poll gave %+v, want value \"\" and nothing raised", r.doc)
	}
	if len(r.ops) != 1 || r.ops[0] != "side_effect" {
		t.Errorf("an empty poll must let the guest run on; operations = %v", r.ops)
	}
	if r.has(EventTypeUpdateReceived) {
		t.Errorf("an empty poll recorded an update_received event")
	}
}

// E2. A pending request reaches the guest as ok(envelope), whose low byte is zero: it is not a failure.
func TestPythonGuestPollUpdatePendingReturnsTheEnvelope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	r := runStringCallback(t, "poll_update_outcome", noInput,
		WithWorkflowID(pendingRequest.WorkflowID), WithUpdateStore(&fakeUpdateStore{pending: []UpdateRequestInfo{pendingRequest}}))
	if r.suspended {
		t.Fatalf("a pending poll suspended the run: %s", r.reason)
	}
	if r.doc.Raised != "" {
		t.Fatalf("a delivery raised %s: %s", r.doc.Raised, r.doc.Message)
	}
	var env struct {
		Name      string `json:"name"`
		Payload   string `json:"payload"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(r.doc.Value), &env); err != nil {
		t.Fatalf("the poll returned %q, which is not the envelope: %v", r.doc.Value, err)
	}
	// The request id is the host's own encoding of the pending request's id, so it is matched by content rather than by equality.
	if env.Name != "rename" || !strings.Contains(env.RequestID, pendingRequest.RequestID) || env.Payload != `{"to":"x"}` {
		t.Errorf("envelope = %+v, want the pending request's name, request_id and payload", env)
	}
	if len(r.ops) != 1 || r.ops[0] != "side_effect" {
		t.Errorf("a delivery must let the guest run on; operations = %v", r.ops)
	}
	n := 0
	for _, rec := range r.hist {
		if rec.EventType == EventTypeUpdateReceived {
			n++
		}
	}
	if n != 1 {
		t.Errorf("a delivery recorded %d update_received events, want 1", n)
	}
}

// E3. The known-positive for poll-update: before the change the same run completed, the poll answered "" and the guest made
// its follow-up call.
func TestPythonGuestPollUpdateDeferSegmentRefusalIsASuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	r := runStringCallback(t, "poll_update_outcome", noInput,
		WithWorkflowID(pendingRequest.WorkflowID), WithUpdateStore(&fakeUpdateStore{pending: []UpdateRequestInfo{pendingRequest}}), WithDeferPhase())
	if !r.suspended {
		t.Fatalf("the defer segment did not suspend: a poll in a segment's body must reach the guest as err(suspended) and "+
			"unwind it, not return \"\" (nothing pending) for the guest to run on past. doc = %+v, operations = %v", r.doc, r.ops)
	}
	if !strings.Contains(r.reason, "suspended") {
		t.Errorf("the run suspended (%s); the refusal should be the host's stop", r.reason)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on past a refused poll and made %v", r.ops)
	}
	if r.has(EventTypeUpdateReceived) {
		t.Errorf("a refused poll recorded an update_received event: %v", r.hist)
	}
}

// E4. ok(previous scope): the first set returns "", the second returns what the first took, in the host's spelling.
func TestPythonGuestSetScopeReturnsThePreviousScope(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	store := &heldKeysStore{}
	r := runStringCallback(t, "set_scope_outcome", setScopeTwice, WithWorkflowID("wf-string-callbacks"), WithConcurrencyKeyStore(store))
	if r.suspended {
		t.Fatalf("a set-scope suspended the run: %s", r.reason)
	}
	if r.doc.Raised != "" {
		t.Fatalf("a set-scope raised %s: %s", r.doc.Raised, r.doc.Message)
	}
	if r.doc.First != "" {
		t.Errorf("the first set-scope of a run returned %q, want \"\"", r.doc.First)
	}
	if want := "vo:account:acct-1:"; r.doc.Value != want {
		t.Errorf("the second set-scope returned previous scope %q, want %q", r.doc.Value, want)
	}
	n := 0
	for _, rec := range r.hist {
		if rec.EventType == EventTypeScopeAcquired {
			n++
		}
	}
	if n != 2 {
		t.Errorf("two set-scopes recorded %d scope_acquired events, want 2", n)
	}
	if len(r.ops) != 1 || r.ops[0] != "side_effect" {
		t.Errorf("a set-scope that succeeded must let the guest run on; operations = %v", r.ops)
	}
}

// E5. The known-positive for set-scope: before the change the refusal arrived as "", which is what a run's first set-scope
// returns, and the guest ran on holding no scope.
func TestPythonGuestSetScopeDeferSegmentRefusalIsASuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	store := &heldKeysStore{}
	r := runStringCallback(t, "set_scope_outcome", setScopeInput, WithWorkflowID("wf-string-callbacks"), WithConcurrencyKeyStore(store), WithDeferPhase())
	if !r.suspended {
		t.Fatalf("the defer segment did not suspend: a set-scope in a segment's body must reach the guest as err(suspended) and "+
			"unwind it, not return an empty previous scope the guest runs on past. doc = %+v, operations = %v", r.doc, r.ops)
	}
	if !strings.Contains(r.reason, "suspended") {
		t.Errorf("the run suspended (%s); the refusal should be the host's stop", r.reason)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on past a refused set-scope and made %v", r.ops)
	}
	if r.has(EventTypeScopeAcquired) {
		t.Errorf("a refused set-scope recorded a scope_acquired event: %v", r.hist)
	}
	if len(store.acquired) != 0 {
		t.Errorf("a refused set-scope reached the concurrency-key store: %+v", store.acquired)
	}
}

// E6. A name the engine refuses is err(failed) code 4, which Python maps to CleatCallPermanentError. It used to trap.
func TestPythonGuestSetScopeInvalidNameIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	store := &heldKeysStore{}
	r := runStringCallback(t, "set_scope_outcome", badScopeInput, WithWorkflowID("wf-string-callbacks"), WithConcurrencyKeyStore(store))
	if r.suspended {
		t.Fatalf("a refused name suspended the run (%s); it is a failure the guest handles", r.reason)
	}
	if r.doc.Raised != "CleatCallPermanentError" || !strings.Contains(r.doc.Message, "[4]") ||
		!strings.Contains(r.doc.Message, "is not a valid name") {
		t.Errorf("raised %q with message %q, want CleatCallPermanentError carrying code 4 and the name's refusal", r.doc.Raised, r.doc.Message)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on after a refused name and made %v", r.ops)
	}
	if len(r.hist) != 0 || len(store.acquired) != 0 {
		t.Errorf("a refused name left history %v and store asks %+v; it must leave nothing", r.hist, store.acquired)
	}
}

// E7. A concurrency-key store failure is err(failed) too, but the run is suspended by the armed suspension, which discards
// the guest's result and refuses every later call (executor.go), so the guest's exception class is not observable end to
// end. What is observable is the suspension and the trace: a failed outcome sets the abi_code to 0 and marks its source,
// which the plain-string path never did (setResultString records no code).
func TestPythonGuestSetScopeStoreFailureIsACallFailureAndTheRunSuspends(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	trace, events := traceCapture(nil)
	r := runStringCallback(t, "set_scope_outcome", setScopeInput,
		WithWorkflowID("wf-string-callbacks"), WithConcurrencyKeyStore(&acquireErrorStore{}), trace.AsEngineOption())
	if !r.suspended || !strings.Contains(r.reason, "could not be acquired") {
		t.Fatalf("a store failure must suspend the run with the store's reason; suspended=%v reason=%q doc=%+v", r.suspended, r.reason, r.doc)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest made %v after a store failure", r.ops)
	}
	e := traceEvent(t, *events, "wit:set-scope")
	if e.ABICode == nil || *e.ABICode != 0 || !e.FlagSources.ABICode {
		t.Errorf("the set-scope trace event has abi_code=%v flag_sources.abi_code=%v, want 0 and true: the dispatcher built an err(failed) outcome",
			e.ABICode, e.FlagSources.ABICode)
	}
}

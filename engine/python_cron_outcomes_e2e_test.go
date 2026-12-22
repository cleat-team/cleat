//go:build cgo

package engine

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// cleat#5176 and cleat#5177: durable-delete-cron had no return value and durable-list-crons was `-> string`, so a Python component
// guest could not tell a failed or refused call from an answer. What each row looked like BEFORE this change, and how that is known:
//
//	delete, store failure             a normal return: the guest saw nothing and ran on. READ from the dispatcher (a void import has
//	                                  no result slot, and setResultU64 returns before writing when nresults is 0); the mutants in the
//	                                  PR body show these tests red without the fix.
//	delete, defer-segment refusal     the same normal return: the schedule was untouched and the guest ran on. MEASURED: the d0
//	                                  conformance template showed `close 1` where a stopped call has `drain host` (cleat#4193 S2).
//	delete, bad id                    a TRAP, from refuseNameWithoutAResult. READ.
//	list, store failure               a SUCCESSFUL string holding the refusal message, so list_crons() tried to parse it as JSON. READ.
//
// After the change the refusals are err(suspended) and err(failed). The rows are separate top-level functions on purpose: a t.Run
// loop skips as SUBTESTS while its parent reports PASS, which the skip ledger cannot match (cleat#3437).

const cronOutcomeFixture = "cron_outcomes_workflow.py"

// cronOutcomeDoc is the fixture's result document. Value is the SDK's return, whatever its type: nothing for a delete, the parsed
// array for a list.
type cronOutcomeDoc struct {
	Value   json.RawMessage `json:"value"`
	Raised  string          `json:"raised"`
	Message string          `json:"message"`
}

type cronOutcomeRun struct {
	doc       cronOutcomeDoc
	suspended bool
	reason    string
	ops       []string
	hist      []EventRecord
}

func (r cronOutcomeRun) has(et EventType) bool {
	for _, rec := range r.hist {
		if rec.EventType == et {
			return true
		}
	}
	return false
}

func runCronOutcome(t *testing.T, entry string, in json.RawMessage, opts ...EngineOption) cronOutcomeRun {
	t.Helper()
	caller := &mockCaller{}
	wasmBytes, eng := pythonEntryEngine(t, cronOutcomeFixture, entry, caller, opts...)
	result, hist, suspended, _, _, err := eng.Execute(t.Context(), wasmBytes, entry, in)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if suspended != nil {
		return cronOutcomeRun{suspended: true, reason: suspended.Reason, ops: operationsCalled(caller), hist: hist}
	}
	var d cronOutcomeDoc
	if err := json.Unmarshal([]byte(unwrapPythonResult(t, result)), &d); err != nil {
		t.Fatalf("workflow result %q is not the fixture's JSON document: %v", result, err)
	}
	return cronOutcomeRun{doc: d, ops: operationsCalled(caller), hist: hist}
}

func cronStoreWith(ids ...string) *g1cStore {
	st := &g1cStore{}
	for _, id := range ids {
		st.schedules = append(st.schedules, Schedule{Name: id, DefName: "nightly-report", CronExpression: "0 3 * * *"})
	}
	return st
}

func deleteInput(id string) json.RawMessage {
	b, _ := json.Marshal(map[string]string{"schedule_id": id})
	return b
}

// E1. A delete that succeeds is a unit ok: the SDK hands back None and the guest runs on. This is also the measurement that
// wasmtime accepts a NULL payload for the ok of a `result<_, call-failure>`.
func TestPythonGuestDeleteCronSuccessIsAUnitOkAndTheScheduleIsGone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1", "cron-2")
	r := runCronOutcome(t, "delete_cron_outcome", deleteInput("cron-1"), WithWorkflowStore(st))
	if r.suspended {
		t.Fatalf("a delete suspended the run: %s", r.reason)
	}
	if r.doc.Raised != "" || string(r.doc.Value) != "null" {
		t.Fatalf("a delete gave %+v, want value null (None) and nothing raised", r.doc)
	}
	if len(r.ops) != 1 || r.ops[0] != "side_effect" {
		t.Errorf("a delete that succeeded must let the guest run on; operations = %v", r.ops)
	}
	if !r.has(EventTypeDeleteCron) {
		t.Errorf("a delete recorded no delete_cron event: %v", r.hist)
	}
	if len(st.schedules) != 1 || st.schedules[0].Name != "cron-2" {
		t.Errorf("schedules left = %+v, want only cron-2", st.schedules)
	}
}

// E2. A store failure was invisible to the guest. It is now err(failed) code 0, which the SDK raises as a CleatCallError. The
// run does not suspend: a failed delete is not a stop.
func TestPythonGuestDeleteCronStoreFailureIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1")
	st.deleteErr = errors.New("connection refused")
	r := runCronOutcome(t, "delete_cron_outcome", deleteInput("cron-1"), WithWorkflowStore(st))
	if r.suspended {
		t.Fatalf("a failed delete suspended the run (%s); it is a failure the guest handles", r.reason)
	}
	if r.doc.Raised != "CleatCallError" || !strings.Contains(r.doc.Message, "delete_cron") {
		t.Errorf("raised %q with message %q, want CleatCallError naming delete_cron: the store failure must reach the guest", r.doc.Raised, r.doc.Message)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on past a failed delete and made %v", r.ops)
	}
}

// E3. The known-positive for delete-cron: a delete in a defer segment's body is refused with the schedule untouched, and the guest must
// STOP at it. The fixture's defer body names how far the guest got in the operation of its call: `saw-` when it stopped at the delete,
// `saw-deleted` when it ran on past it, which is what a guest that never received the refusal does (the import had no return value). The
// run suspends either way, because the host refuses every later call of a stopped workflow, so a check on the suspension or on the calls the
// guest could still make passes against a guest that ignored the stop; the body's name does not.
func TestPythonGuestDeleteCronDeferSegmentRefusalIsASuspension(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1")
	r := runCronOutcome(t, "delete_cron_after_defer", deleteInput("cron-1"), WithWorkflowStore(st), WithDeferPhase())
	if !r.suspended {
		t.Fatalf("the defer segment did not suspend: doc = %+v, operations = %v", r.doc, r.ops)
	}
	if !strings.Contains(r.reason, "suspended") {
		t.Errorf("the run suspended (%s); the refusal should be the host's stop", r.reason)
	}
	var saw []string
	for _, op := range r.ops {
		switch {
		case op == "after":
			t.Errorf("the guest ran on past the refused delete and made its next call: %v", r.ops)
		case strings.HasPrefix(op, "saw-"):
			saw = append(saw, op)
		}
	}
	if len(saw) != 1 || saw[0] != "saw-" {
		t.Errorf("the defer body ran %v, want exactly saw- (the guest stopped at the delete): a delete in a segment's body must reach the guest as "+
			"err(suspended) and unwind it, not return for the guest to run on past. operations = %v", saw, r.ops)
	}
	if r.has(EventTypeDeleteCron) {
		t.Errorf("a refused delete recorded a delete_cron event: %v", r.hist)
	}
	if len(st.schedules) != 1 || st.deletes != 0 {
		t.Errorf("a refused delete reached the store: schedules=%+v deletes=%d", st.schedules, st.deletes)
	}
}

// E4. An id the engine refuses is err(failed) code 4, which Python maps to CleatCallPermanentError. It used to trap.
func TestPythonGuestDeleteCronInvalidIDIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1")
	r := runCronOutcome(t, "delete_cron_outcome", deleteInput("bad name!"), WithWorkflowStore(st))
	if r.suspended {
		t.Fatalf("a refused id suspended the run (%s); it is a failure the guest handles", r.reason)
	}
	if r.doc.Raised != "CleatCallPermanentError" || !strings.Contains(r.doc.Message, "[4]") ||
		!strings.Contains(r.doc.Message, "is not a valid name") {
		t.Errorf("raised %q with message %q, want CleatCallPermanentError carrying code 4 and the id's refusal", r.doc.Raised, r.doc.Message)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on after a refused id and made %v", r.ops)
	}
	if len(r.hist) != 0 || st.deletes != 0 {
		t.Errorf("a refused id left history %v and %d store deletes; it must leave nothing", r.hist, st.deletes)
	}
}

// E5. A list that succeeds is ok(JSON): the SDK hands back the parsed array.
func TestPythonGuestListCronsSuccessReturnsTheParsedArray(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1", "cron-2")
	r := runCronOutcome(t, "list_crons_outcome", noInput, WithWorkflowStore(st))
	if r.suspended || r.doc.Raised != "" {
		t.Fatalf("a list failed: suspended=%v reason=%q doc=%+v", r.suspended, r.reason, r.doc)
	}
	var got []struct {
		ScheduleID string `json:"schedule_id"`
	}
	if err := json.Unmarshal(r.doc.Value, &got); err != nil {
		t.Fatalf("list_crons returned %s, which is not the schedule array: %v", r.doc.Value, err)
	}
	if len(got) != 2 || got[0].ScheduleID != "cron-1" || got[1].ScheduleID != "cron-2" {
		t.Errorf("list_crons returned %+v, want cron-1 and cron-2", got)
	}
	if len(r.ops) != 1 || r.ops[0] != "side_effect" {
		t.Errorf("a list that succeeded must let the guest run on; operations = %v", r.ops)
	}
}

// E5b. No schedules is ok(JSON "[]"), which the SDK returns as an empty list.
func TestPythonGuestListCronsWithNoSchedulesReturnsAnEmptyList(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	r := runCronOutcome(t, "list_crons_outcome", noInput, WithWorkflowStore(cronStoreWith()))
	if r.suspended || r.doc.Raised != "" || string(r.doc.Value) != "[]" {
		t.Errorf("an empty list gave suspended=%v doc=%+v, want value [] and nothing raised", r.suspended, r.doc)
	}
}

// E6. The known-positive for list-crons (cleat#5177): a store failure used to arrive as a SUCCESSFUL string holding the message,
// which list_crons() then tried to parse as JSON. It is now err(failed) and the SDK raises it with the host's message.
func TestPythonGuestListCronsStoreFailureIsACallFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	st := cronStoreWith("cron-1")
	st.listErr = errors.New("connection refused")
	r := runCronOutcome(t, "list_crons_outcome", noInput, WithWorkflowStore(st))
	if r.suspended {
		t.Fatalf("a failed list suspended the run (%s); it is a failure the guest handles", r.reason)
	}
	if r.doc.Raised != "CleatCallError" || !strings.Contains(r.doc.Message, "list_crons") || !strings.Contains(r.doc.Message, "connection refused") {
		t.Errorf("raised %q with message %q, want CleatCallError carrying the store's message: the failure must not arrive as a successful string",
			r.doc.Raised, r.doc.Message)
	}
	if len(r.ops) != 0 {
		t.Errorf("the guest ran on past a failed list and made %v", r.ops)
	}
}

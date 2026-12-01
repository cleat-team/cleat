//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// cleat#4615: a Python update handler's result gets a type (`JsonText`). The wire is the same text, so a run recorded by the OLD SDK must replay on the NEW one, and the new guest must write the
// history the old one wrote.
//
// testdata/python_claim_update_history_recorded_before_4615.json is the history the pre-change Python SDK wrote for python-sdk/examples/update_claim_workflow.py with one `claim` update delivered: the
// handler's registration, the delivery, and its completion `{"claimed":true}`. It was recorded by compiling that guest with componentize-py (in the repo's cleat-py-toolchain container, since
// componentize-py cannot run on macOS) and running it once through Engine.Execute with one pending request, unedited, on develop at 69f6f4ba with this PR's first commit, which adds the entry
// and these tests and does not touch the SDK. Both tests pass there, which is the evidence that they work before the SDK changes; the SDK commit then passes them unchanged.
//
// WHAT EACH TEST CAN AND CANNOT SAY, measured with SDK-level mutants while writing this (not assumed):
//   - TestPythonGuestOfTheCurrentSDKWritesTheHistoryTheOldSDKWrote is the one that carries the evidence. It fails when the SDK writes different completion text (a trailing space) and when it
//     makes a different sequence of host calls (the handler's registration with the host dropped).
//   - TestPythonHistoryRecordedByTheOldSDKReplaysOnTheCurrentOne is weaker. The engine serves the RECORDED completion text and does not compare it with what the guest computes, and it tolerates a
//     guest that skips the registration call: both mutants above still replay. What it shows is that the old history is accepted by the new guest and finishes with the same result, which is what an
//     in-flight run at upgrade time needs; it does not by itself pin the guest's calls. Its control (delivery and completion swapped) shows the comparison can fail.
// The Go twin (engine/a_history_recorded_before_the_update_result_type_replays_unchanged_test.go) has the same shape, and so do the Java and Rust ones that cleat#4663 and cleat#4666 add.

func loadPre4615PythonClaimHistory(t *testing.T) []EventRecord {
	t.Helper()
	b, err := os.ReadFile("testdata/python_claim_update_history_recorded_before_4615.json")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: %v", err)
	}
	var h []EventRecord
	if err := json.Unmarshal(b, &h); err != nil || len(h) != 3 {
		t.Fatalf("PRECONDITION FAILED: the fixture decodes to %d events (err %v), want the 3 it was recorded with", len(h), err)
	}
	want := []EventType{EventTypeUpdateHandler, EventTypeUpdateReceived, EventTypeUpdateCompleted}
	for i, e := range h {
		if e.EventType != want[i] {
			t.Fatalf("PRECONDITION FAILED: event %d is %q, want %q: this is not the history the test was written for", i, e.EventType, want[i])
		}
	}
	return h
}

func pythonClaimSignature(h []EventRecord) string {
	var parts []string
	for _, e := range h {
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%s", e.EventType, e.UpdateHandlerName, e.UpdatePayload, e.UpdateResponse))
	}
	return strings.Join(parts, "\n")
}

func TestPythonGuestOfTheCurrentSDKWritesTheHistoryTheOldSDKWrote(t *testing.T) {
	recorded := loadPre4615PythonClaimHistory(t)
	wasmBytes := buildPythonClaimWasm(t)
	store := &probeUpdateStore{maxPolls: 50, pending: []UpdateRequestInfo{{RequestID: "req-1", UpdateName: "claim", Payload: `{"x":1}`, PromiseID: "prom-1", Status: "pending"}}}
	_, got, susp, _, _, err := pythonClaimEngine(t, store).Execute(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput))
	if err != nil || susp != nil {
		t.Fatalf("Execute claim_update: err=%v suspended=%v", err, susp)
	}
	if pythonClaimSignature(got) != pythonClaimSignature(recorded) {
		t.Errorf("the Python guest wrote a different history than the old SDK did:\n got:\n%s\n want:\n%s", pythonClaimSignature(got), pythonClaimSignature(recorded))
	}
}

func TestPythonHistoryRecordedByTheOldSDKReplaysOnTheCurrentOne(t *testing.T) {
	recorded := loadPre4615PythonClaimHistory(t)
	wasmBytes := buildPythonClaimWasm(t)
	eng := pythonClaimEngine(t, nil)
	result, out, susp, _, _, err := eng.Replay(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput), recorded)
	if err != nil {
		t.Fatalf("the history the old SDK wrote does not replay: %v", err)
	}
	if susp != nil {
		t.Fatalf("the replay suspended (%v); the guest dispatches once and returns", susp.Reason)
	}
	var inner string
	if json.Unmarshal([]byte(result), &inner) != nil {
		inner = result
	}
	if !strings.Contains(inner, `"status": "done"`) && !strings.Contains(inner, `"status":"done"`) {
		t.Errorf("the replay's result is %q, want one carrying status done", result)
	}
	if pythonClaimSignature(out) != pythonClaimSignature(recorded) {
		t.Errorf("the replay changed the recorded events:\n got:\n%s\n want:\n%s", pythonClaimSignature(out), pythonClaimSignature(recorded))
	}

	// The control: the same events with the delivery and the completion swapped are another program's history. Replayed through this guest they must NOT come out as the recorded sequence,
	// or the comparison above reads nothing.
	swapped := append([]EventRecord(nil), recorded...)
	swapped[1], swapped[2] = swapped[2], swapped[1]
	_, outSwapped, _, _, _, _ := eng.Replay(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput), swapped)
	if pythonClaimSignature(outSwapped) == pythonClaimSignature(recorded) {
		t.Fatalf("a history with its delivery and completion swapped replayed to the recorded sequence, so the comparison above reads nothing: %s", pythonClaimSignature(outSwapped))
	}
}

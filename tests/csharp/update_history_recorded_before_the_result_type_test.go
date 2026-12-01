//go:build cgo

package csharp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4615: a C# update handler's result gets a type (JsonResult). The wire is the same text, so a run recorded by the OLD SDK must replay on
// the NEW one, and the new guest must write the history the old one wrote. A result is a recorded value, not re-derived on replay.
//
// testdata/csharp_claim_update_history_recorded_before_4615.json is the history the pre-change C# SDK wrote for the conformance entry
// `e_claim_update` with one `claim` update delivered: the handler's registration, the delivery, and its completion `{"claimed":true}`. It was
// recorded by building the conformance component in the pinned container (`cleat build --target csharp`, through runConformanceEntry) and running the
// entry once through Engine.Execute with one pending request, unedited, on develop at a3bf03d8 (string handlers) with this PR's first commit, which
// adds the entry and these tests and does not touch the SDK. Both tests pass there, which is the evidence that they work before the SDK changes; the
// SDK commit then passes them unchanged.
//
// WHAT EACH TEST CAN AND CANNOT SAY, measured with an SDK-level mutant while writing this (not assumed): with the completion text given a trailing
// space, TestCSharpGuestOfTheCurrentSDKWritesTheHistoryTheOldSDKWrote and TestCSharpGroupEDispatchServesEveryEndingAndSettlesEachCallersPromise go red
// and TestCSharpHistoryRecordedByTheOldSDKReplaysOnTheCurrentOne stays green. The replay test is the weak one: the engine serves the RECORDED completion
// text on replay and does not compare it with what the guest computes. What it shows is that the old history is accepted by the new guest and finishes
// with the same result, which is what an in-flight run at upgrade time needs. The first test carries the evidence.

func loadPre4615CSharpClaimHistory(t *testing.T) []engine.EventRecord {
	t.Helper()
	b, err := os.ReadFile("testdata/csharp_claim_update_history_recorded_before_4615.json")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: %v", err)
	}
	var h []engine.EventRecord
	if err := json.Unmarshal(b, &h); err != nil || len(h) != 3 {
		t.Fatalf("PRECONDITION FAILED: the fixture decodes to %d events (err %v), want the 3 it was recorded with", len(h), err)
	}
	want := []engine.EventType{engine.EventTypeUpdateHandler, engine.EventTypeUpdateReceived, engine.EventTypeUpdateCompleted}
	for i, e := range h {
		if e.EventType != want[i] {
			t.Fatalf("PRECONDITION FAILED: event %d is %q, want %q: this is not the history the test was written for", i, e.EventType, want[i])
		}
	}
	return h
}

func csharpClaimSignature(h []engine.EventRecord) string {
	var parts []string
	for _, e := range h {
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%s", e.EventType, e.UpdateHandlerName, e.UpdatePayload, e.UpdateResponse))
	}
	return strings.Join(parts, "\n")
}

func TestCSharpGuestOfTheCurrentSDKWritesTheHistoryTheOldSDKWrote(t *testing.T) {
	recorded := loadPre4615CSharpClaimHistory(t)
	store := newFakeUpdateStore()
	store.add("claim", `{"x":1}`)
	res := runConformanceEntry(t, "e_claim_update", entryRun{WorkflowID: "wf-cs-update", Options: withUpdates(store)})
	if res.Err != nil || res.Suspended != nil {
		t.Fatalf("Execute e_claim_update: err=%v suspended=%v", res.Err, res.Suspended != nil)
	}
	if csharpClaimSignature(res.History) != csharpClaimSignature(recorded) {
		t.Errorf("the C# guest wrote a different history than the old SDK did:\n got:\n%s\n want:\n%s", csharpClaimSignature(res.History), csharpClaimSignature(recorded))
	}
}

func TestCSharpHistoryRecordedByTheOldSDKReplaysOnTheCurrentOne(t *testing.T) {
	recorded := loadPre4615CSharpClaimHistory(t)
	res := runConformanceEntry(t, "e_claim_update", entryRun{WorkflowID: "wf-cs-update", Replay: recorded})
	if res.Err != nil {
		t.Fatalf("the history the old SDK wrote does not replay: %v", res.Err)
	}
	if res.Suspended != nil {
		t.Fatalf("the replay suspended (%v); the guest dispatches once and returns", res.Suspended.Reason)
	}
	if res.Result != `{"ok":true}` {
		t.Errorf("the replay's result is %q, want {\"ok\":true}", res.Result)
	}
	if csharpClaimSignature(res.History) != csharpClaimSignature(recorded) {
		t.Errorf("the replay changed the recorded events:\n got:\n%s\n want:\n%s", csharpClaimSignature(res.History), csharpClaimSignature(recorded))
	}

	// The control: the same events with the delivery and the completion swapped are another program's history. Replayed through this guest they
	// must NOT come out as the recorded sequence, or the comparison above reads nothing.
	swapped := append([]engine.EventRecord(nil), recorded...)
	swapped[1], swapped[2] = swapped[2], swapped[1]
	sw := runConformanceEntry(t, "e_claim_update", entryRun{WorkflowID: "wf-cs-update", Replay: swapped})
	if csharpClaimSignature(sw.History) == csharpClaimSignature(recorded) {
		t.Fatalf("a history with its delivery and completion swapped replayed to the recorded sequence, so the comparison above reads nothing: %s", csharpClaimSignature(sw.History))
	}
}

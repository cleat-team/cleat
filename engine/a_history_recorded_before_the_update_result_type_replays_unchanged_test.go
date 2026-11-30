package engine

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// cleat#4615: a Go update handler now returns a cleat.JSONResult instead of a string. The wire is the same text, so a run recorded by the OLD SDK must replay on the NEW one.
//
// testdata/update_history_recorded_before_4615.json is the history the pre-change SDK wrote for testdata/updatedispatch with one `bump` update delivered: the handler's
// registration, the delivery, its completion `{"applied":1}`, and the wait it suspended on. It was recorded by building that guest from develop at a5d67f7c (string handlers) and
// running it once through Engine.Execute with one pending request, then writing the history out, unedited.
//
// THIS TEST BUILDS THE GUEST FROM THE CURRENT TREE (cleat.RawJSON handlers) and replays that history through it.
//
// WHAT A REPLAY CAN AND CANNOT SAY HERE, measured while writing this and not assumed. The engine serves the RECORDED completion text and does not compare it with what the guest
// computes: a history whose update_completed reads {"applied":99} replays to the same four events and no error, and so does one that registers a different handler name. What a
// replay does pin is the SEQUENCE of host calls the guest makes (register, poll, complete, wait): a guest that added, dropped or reordered one would write different events at
// the steps that follow. So the property tested is that the new SDK issues the same calls, in the same order, as the old one for an update. The wait the history ends on is
// unanswered, which replay reads as a timeout, so the guest's loop goes round once more and the replay ends with a fifth event, a second await_signals: that is the continuation,
// not a change.

func loadPre4615UpdateHistory(t *testing.T) []EventRecord {
	t.Helper()
	b, err := os.ReadFile("testdata/update_history_recorded_before_4615.json")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: %v", err)
	}
	var h []EventRecord
	if err := json.Unmarshal(b, &h); err != nil || len(h) != 4 {
		t.Fatalf("PRECONDITION FAILED: the fixture decodes to %d events (err %v), want the 4 it was recorded with", len(h), err)
	}
	want := []EventType{EventTypeUpdateHandler, EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypeAwaitSignals}
	for i, e := range h {
		if e.EventType != want[i] {
			t.Fatalf("PRECONDITION FAILED: event %d is %q, want %q: this is not the history the test was written for", i, e.EventType, want[i])
		}
	}
	return h
}

func replayUpdateDispatch(t *testing.T, history []EventRecord) (result string, out []EventRecord, suspended *SuspendResult, err error) {
	t.Helper()
	wasmBytes, rerr := os.ReadFile(buildFixtureWasm(t, "updatedispatch"))
	if rerr != nil {
		t.Fatalf("read wasm: %v", rerr)
	}
	ctx := context.Background()
	rt, rterr := NewRuntime(ctx, 0, 0)
	if rterr != nil {
		t.Fatalf("NewRuntime: %v", rterr)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, wterr := NewWasmtimeBackend(ctx)
	if wterr != nil {
		t.Fatalf("NewWasmtimeBackend: %v", wterr)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	// No update store: replay serves the recorded delivery and completion, and anything it asked the store for would be a fresh poll past the history.
	eng := NewEngine(rt, &mockCaller{}, WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-4615"))
	result, out, suspended, _, _, err = eng.Replay(ctx, wasmBytes, "Run", json.RawMessage(`{}`), history)
	return result, out, suspended, err
}

func TestAHistoryRecordedByTheOldSDKReplaysOnTheNewOne(t *testing.T) {
	history := loadPre4615UpdateHistory(t)
	_, out, suspended, err := replayUpdateDispatch(t, history)
	if err != nil {
		t.Fatalf("the history the old SDK wrote does not replay on the new one: %v", err)
	}
	if suspended == nil {
		t.Fatal("the replay did not reach a wait, so it did not replay the update before it")
	}
	if !sameUpdateSequence(out, history) {
		t.Errorf("the replay changed the recorded events (it must keep all %d, in order, with the same completion):\n got  %s\n want %s", len(history), describeEvents(out), describeEvents(history))
	}
	// The continuation past the recorded history: one more wait, nothing else.
	if len(out) != len(history)+1 || out[len(history)].EventType != EventTypeAwaitSignals {
		t.Errorf("after the recorded events the replay wrote %s; want exactly one more await_signals (the loop's next iteration)", describeEvents(out[min(len(out), len(history)):]))
	}
}

// The control that the comparison above can fail. The same four events with the completion and the wait swapped are a different program's history: replayed through this guest they
// must NOT come out as the recorded sequence. (The engine does not refuse them: the SDK logs a failed completion and carries on, so the evidence is in what was written, which
// is what the test above reads.)
func TestTheReplayControlDoesNotReproduceAReorderedHistory(t *testing.T) {
	history := loadPre4615UpdateHistory(t)
	history[2], history[3] = history[3], history[2]
	_, out, _, _ := replayUpdateDispatch(t, history)
	if sameUpdateSequence(out, loadPre4615UpdateHistory(t)) {
		t.Fatalf("a history with its completion and wait swapped replayed to the recorded sequence, so TestAHistoryRecordedByTheOldSDKReplaysOnTheNewOne reads nothing: %s", describeEvents(out))
	}
}

// sameUpdateSequence reports whether got begins with exactly the recorded events: the same types in the same order, and the same completion text.
func sameUpdateSequence(got, recorded []EventRecord) bool {
	if len(got) < len(recorded) {
		return false
	}
	for i := range recorded {
		if got[i].EventType != recorded[i].EventType || got[i].UpdateResponse != recorded[i].UpdateResponse {
			return false
		}
	}
	return true
}

func describeEvents(evs []EventRecord) string {
	var parts []string
	for _, e := range evs {
		parts = append(parts, string(e.EventType)+"("+e.UpdateResponse+")")
	}
	return "[" + strings.Join(parts, " ") + "]"
}

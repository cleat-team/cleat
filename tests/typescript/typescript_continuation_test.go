package typescript

// The continue-as-new binding (cleat#3827, group G). What the HOST does is not what "suspends" suggests: it records the event, sets
// the segment's suspension reason to continue_as_new with the new input, and returns SUCCESS to the guest, which runs on until it
// returns. The binding resolves, as Go's and Python's do (cleat#5212), so these tests read the history (not only the result) for what the
// guest did AFTER the call, and the suspension (reason and new input) for what the host was told.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

const continuationEntries = "continuation,continuation_versioned,continuation_bad_version,continuation_late,continuation_then_another_call,continuation_versioned_then_another_call," +
	"continuation_defer_then_return,continuation_then_return_value,continuation_in_defer_body,continuation_twice,continuation_then_defer"

func buildContinuation(t *testing.T) []byte {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/continuation.ts"
	res := build(t, root, src, continuationEntries)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

func continuationTypes(h []engine.EventRecord) []string {
	var out []string
	for _, ev := range h {
		out = append(out, string(ev.EventType))
	}
	return out
}

func TestTypeScriptContinueAsNewEndsTheSegmentWithTheNewInputAndRecordsNothingAfterIt(t *testing.T) {
	wasm := buildContinuation(t)
	e, closeRT := newEngineWith(t)
	defer closeRT()
	raw, history, susp, _, _, err := e.Execute(context.Background(), wasm, "continuation", json.RawMessage(`{"n":1,"limit":5}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if susp == nil || susp.Reason != "continue_as_new" {
		t.Fatalf("suspension = %+v, want reason continue_as_new", susp)
	}
	// The new input is what the guest passed, JSON-encoded: the worker starts the next run with exactly this text.
	var in map[string]any
	if err := json.Unmarshal([]byte(susp.NewInput), &in); err != nil || in["n"] != float64(2) || in["limit"] != float64(5) {
		t.Fatalf("new input %q, want {n:2, limit:5}", susp.NewInput)
	}
	if raw != "" {
		t.Errorf("the segment returned a result %q: a run that continues as new has no result of its own", raw)
	}
	// Nothing after the call is RECORDED: the host returned success to the guest, so the promise settles and the next statement
	// runs (`createPromise`), but the host refuses that call because the run has been replaced (cleat#4285), so the history
	// carries nothing for it.
	if got := strings.Join(continuationTypes(history), ","); got != "continue_as_new" {
		t.Fatalf("history = %s, want exactly continue_as_new: a call after the continuation was recorded", got)
	}
	if history[0].NewVersion != 0 {
		t.Errorf("the plain form recorded NewVersion %d, want 0 (the current version)", history[0].NewVersion)
	}
}

func TestTypeScriptContinueAsNewIsNotRecordedAgainOnReplay(t *testing.T) {
	wasm := buildContinuation(t)
	e, closeRT := newEngineWith(t)
	defer closeRT()
	input := json.RawMessage(`{"n":1,"limit":5}`)
	_, history, _, _, _, err := e.Execute(context.Background(), wasm, "continuation", input)
	if err != nil {
		t.Fatal(err)
	}
	_, history2, susp, _, _, err := e.Replay(context.Background(), wasm, "continuation", input, history)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if susp == nil || susp.Reason != "continue_as_new" || !strings.Contains(susp.NewInput, `"n":2`) {
		t.Fatalf("replay suspension = %+v, want the same continue_as_new with the recorded input", susp)
	}
	if a, b := strings.Join(continuationTypes(history), ","), strings.Join(continuationTypes(history2), ","); a != b {
		t.Errorf("replay recorded a different history: first %s, replay %s", a, b)
	}
}

func TestTypeScriptContinueAsNewRecordsTheVersionItWasGiven(t *testing.T) {
	wasm := buildContinuation(t)
	e, closeRT := newEngineWith(t)
	defer closeRT()
	_, history, susp, _, _, err := e.Execute(context.Background(), wasm, "continuation_versioned", json.RawMessage(`{"version":3}`))
	if err != nil {
		t.Fatal(err)
	}
	if susp == nil || susp.Reason != "continue_as_new" || susp.NewVersion != 3 {
		t.Fatalf("suspension = %+v, want continue_as_new carrying version 3", susp)
	}
	if len(history) != 1 || history[0].NewVersion != 3 || !strings.Contains(history[0].NewInput, `"carried":true`) {
		t.Fatalf("history = %+v, want one continue_as_new event with version 3 and the carried input", history)
	}
}

func TestTypeScriptAVersionThatCannotBeOneIsRefusedBeforeTheHost(t *testing.T) {
	wasm := buildContinuation(t)
	e, closeRT := newEngineWith(t)
	defer closeRT()
	raw, history, susp, _, _, err := e.Execute(context.Background(), wasm, "continuation_bad_version", json.RawMessage(`{}`))
	if err != nil || susp != nil {
		t.Fatalf("susp=%v err=%v: a refused version must not continue the run", susp, err)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"zero", "negative", "fractional", "nan"} {
		if !strings.Contains(got[k], "options.version must be a whole number from 1") {
			t.Errorf("%s: %q, want the version refusal; accepted, it would be truncated or wrapped into another version", k, got[k])
		}
	}
	if len(history) != 0 {
		t.Errorf("a refused version recorded %v: it must not reach the host", continuationTypes(history))
	}
}

// What `guarded` buys, and the strongest case in this PR: a continue_as_new made after the segment suspended would record an event
// AND overwrite the suspension's reason, so the run would restart instead of waiting out its sleep.
func TestTypeScriptAContinueAsNewAfterASuspensionNeitherRecordsNorReplacesTheSuspension(t *testing.T) {
	wasm := buildContinuation(t)
	e, closeRT := newEngineWith(t)
	defer closeRT()
	_, history, susp, _, _, err := e.Execute(context.Background(), wasm, "continuation_late", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if susp == nil || !strings.Contains(susp.Reason, "cleat_sleep(60000ms)") {
		t.Fatalf("suspension = %+v, want the sleep's (cleat_sleep(60000ms)); a continue_as_new reason here means the late call replaced it", susp)
	}
	if len(history) != 0 {
		t.Fatalf("the segment recorded %v AFTER the call that suspended it; cleat_continue_as_new must be guarded", continuationTypes(history))
	}
}

// cleat-review's probe on cleat#4043. The host accepts a continuation and returns success WITHOUT marking the SDK's segment suspended, and
// the binding no longer does either (cleat#5212): a call made after an accepted continuation is REFUSED BY THE HOST (cleat#4285), which records
// nothing. Asserted on the history, and on the suspension still being the continuation's.
func TestTypeScriptACallAfterAnAcceptedContinueAsNewRecordsNothing(t *testing.T) {
	wasm := buildContinuation(t)
	for _, entry := range []string{"continuation_then_another_call", "continuation_versioned_then_another_call"} {
		t.Run(entry, func(t *testing.T) {
			e, closeRT := newEngineWith(t)
			defer closeRT()
			_, history, susp, _, _, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			if susp == nil || susp.Reason != "continue_as_new" {
				t.Fatalf("suspension = %+v, want continue_as_new", susp)
			}
			if got := strings.Join(continuationTypes(history), ","); got != "continue_as_new" {
				t.Fatalf("history = %s, want exactly continue_as_new: a call after an accepted continuation reached the host", got)
			}
		})
	}
}

// continuationRun executes one entry on an engine with a promise store, and returns what the host reported: the result, the history, the
// suspension, and the query state (the fixtures that record a refusal's text keep it there).
func continuationRun(t *testing.T, wasm []byte, entry string) (raw string, history []engine.EventRecord, susp *engine.SuspendResult, queryState map[string]string) {
	t.Helper()
	e, closeRT := newEngineWith(t, engine.WithPromiseStore(newMemPromises()))
	defer closeRT()
	raw, history, susp, _, queryState, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("%s: Execute: %v", entry, err)
	}
	return raw, history, susp, queryState
}

// cleat#5212: the body returns after the call and its defers run, because the call resolved. The `create_promise` event the defer BODY records
// is the observable: the `defer` registration is recorded before the call, so it is one on the old behaviour too.
func TestTypeScriptADeferRunsWhenTheBodyReturnsAfterContinueAsNew(t *testing.T) {
	wasm := buildContinuation(t)
	_, history, susp, _ := continuationRun(t, wasm, "continuation_defer_then_return")
	if susp == nil || susp.Reason != "continue_as_new" {
		t.Fatalf("suspension = %+v, want continue_as_new", susp)
	}
	if n := len(eventsOfType(history, engine.EventTypeDefer)); n != 1 {
		t.Errorf("%d defer registrations recorded, want 1 (recorded before the call)", n)
	}
	if got := eventsOfType(history, engine.EventTypeCreatePromise); len(got) != 1 || got[0].PromiseName != "deferred-ran" {
		t.Fatalf("create_promise events = %+v, want exactly one, \"deferred-ran\": the deferred body did not run after the continuation", got)
	}
	// Replayed, the same history yields the same suspension and records nothing more.
	e, closeRT := newEngineWith(t, engine.WithPromiseStore(newMemPromises()))
	defer closeRT()
	_, history2, susp2, _, _, err := e.Replay(context.Background(), wasm, "continuation_defer_then_return", json.RawMessage(`{}`), history)
	if err != nil || susp2 == nil || susp2.Reason != "continue_as_new" {
		t.Fatalf("Replay: susp=%+v err=%v, want the same continue_as_new", susp2, err)
	}
	if a, b := strings.Join(continuationTypes(history), ","), strings.Join(continuationTypes(history2), ","); a != b {
		t.Errorf("replay recorded a different history: first %s, replay %s", a, b)
	}
}

// cleat#5253: a defer registered after an accepted continuation is refused by the host (cleat#4285). The SDK used to read the refusal as an empty
// successful id, push the closure, and the continuation's drain ran a body the host never recorded. The run now suspends at the refused call, so
// the history is the continuation alone: no `defer` registration and no `create_promise` from the body. The control for "a defer registered
// BEFORE the continuation still runs" is TestTypeScriptADeferRunsWhenTheBodyReturnsAfterContinueAsNew above.
func TestTypeScriptADeferRegisteredAfterContinueAsNewIsRefusedAndItsBodyDoesNotRun(t *testing.T) {
	wasm := buildContinuation(t)
	raw, history, susp, _ := continuationRun(t, wasm, "continuation_then_defer")
	if susp == nil || susp.Reason != "continue_as_new" {
		t.Fatalf("PRECONDITION FAILED: suspension = %+v, want continue_as_new, so the run was not in the state under test", susp)
	}
	if raw != "" {
		t.Errorf("the run returned %q: a run that continues as new has no result of its own", raw)
	}
	if got := strings.Join(continuationTypes(history), ","); got != "continue_as_new" {
		t.Fatalf("history = %s, want exactly continue_as_new: the refused defer registration was taken and its body ran in the drain (cleat#5253)", got)
	}
	// Replayed, the same history yields the same suspension and records nothing more.
	e, closeRT := newEngineWith(t, engine.WithPromiseStore(newMemPromises()))
	defer closeRT()
	_, history2, susp2, _, _, err := e.Replay(context.Background(), wasm, "continuation_then_defer", json.RawMessage(`{}`), history)
	if err != nil || susp2 == nil || susp2.Reason != "continue_as_new" {
		t.Fatalf("Replay: susp=%+v err=%v, want the same continue_as_new", susp2, err)
	}
	if a, b := strings.Join(continuationTypes(history), ","), strings.Join(continuationTypes(history2), ","); a != b {
		t.Errorf("replay recorded a different history: first %s, replay %s", a, b)
	}
}

// cleat#5212: a value returned after the call is not a result. Suspension wins over the guest's result (engine/executor.go).
func TestTypeScriptAValueReturnedAfterContinueAsNewIsNotTheResult(t *testing.T) {
	wasm := buildContinuation(t)
	raw, history, susp, _ := continuationRun(t, wasm, "continuation_then_return_value")
	if susp == nil || susp.Reason != "continue_as_new" || susp.NewInput != `{"n":1}` {
		t.Fatalf("suspension = %+v, want continue_as_new with input {\"n\":1}", susp)
	}
	if raw != "" {
		t.Errorf("the run returned %q: a run that continues as new has no result of its own", raw)
	}
	if got := strings.Join(continuationTypes(history), ","); got != "continue_as_new" {
		t.Errorf("history = %s, want exactly continue_as_new", got)
	}
	e, closeRT := newEngineWith(t)
	defer closeRT()
	_, _, susp2, _, _, err := e.Replay(context.Background(), wasm, "continuation_then_return_value", json.RawMessage(`{}`), history)
	if err != nil || susp2 == nil || susp2.Reason != "continue_as_new" {
		t.Fatalf("Replay: susp=%+v err=%v, want the same continue_as_new", susp2, err)
	}
}

// cleat#5212: in the drain after a continuation the host refuses nothing, so the SDK refuses a defer body's `continueAsNew` and `defer` before
// any host call. Without the refusal the second continuation would overwrite the first input and the nested registration would be recorded
// and never run.
func TestTypeScriptADeferBodyCannotContinueAsNewOrDeferAgain(t *testing.T) {
	wasm := buildContinuation(t)
	_, history, susp, state := continuationRun(t, wasm, "continuation_in_defer_body")
	if susp == nil || susp.Reason != "continue_as_new" || susp.NewInput != `"first"` {
		t.Fatalf("suspension = %+v, want continue_as_new carrying the FIRST input \"first\"", susp)
	}
	if n := len(eventsOfType(history, engine.EventTypeContinueAsNew)); n != 1 {
		t.Errorf("%d continue_as_new events, want 1: a defer body's continuation reached the host", n)
	}
	if n := len(eventsOfType(history, engine.EventTypeDefer)); n != 1 {
		t.Errorf("%d defer events, want 1: a defer body's registration reached the host", n)
	}
	const refusal = " is not allowed from inside a defer body"
	for key, member := range map[string]string{"continue-refused": "continueAsNew", "defer-refused": "defer"} {
		if got := state[key]; !strings.HasPrefix(got, "cleat: "+member+refusal) {
			t.Errorf("query state %q = %q, want the SDK's refusal text beginning %q", key, got, "cleat: "+member+refusal)
		}
	}
}

// cleat#5212: two continuations in one body. The first input stands: the host takes one and refuses the second.
func TestTypeScriptASecondContinueAsNewInOneBodyDoesNotReplaceTheFirst(t *testing.T) {
	wasm := buildContinuation(t)
	_, history, susp, _ := continuationRun(t, wasm, "continuation_twice")
	if susp == nil || susp.Reason != "continue_as_new" || susp.NewInput != `"a"` {
		t.Fatalf("suspension = %+v, want continue_as_new carrying the first input \"a\"", susp)
	}
	if got := strings.Join(continuationTypes(history), ","); got != "continue_as_new" {
		t.Errorf("history = %s, want exactly one continue_as_new", got)
	}
}

//go:build cgo

package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

func mk(log *AccessLog) func() Input {
	return func() Input {
		return Input{Nonce: "n2", Caller: &RecordingCaller{Log: log}}
	}
}

// TestReplayRunsEachHalfOnItsOwnScript: the fresh half runs the case's own script and the replay half the variant, so the two builders are not
// interchangeable (section 3.5). A single shared builder would run `now` on both halves here.
func TestReplayRunsEachHalfOnItsOwnScript(t *testing.T) {
	ctx := context.Background()
	wasm, err := BuildGoGuest(ctx)
	if err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	build := func(steps ...guard.Step) func() Input {
		return func() Input { return Input{Nonce: "n4", Args: scriptInput("n4", false, steps)} }
	}
	run, err := RunReplay(ctx, wasm, build(guard.Step{Op: "version"}), build(guard.Step{Op: "now"}), Recorded, nil)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := ParseOutcomes(run.Fresh.Result)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := ParseOutcomes(run.Replay.Result)
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh) != 1 || fresh[0].Op != "version" || len(replay) != 1 || replay[0].Op != "now" {
		t.Fatalf("fresh ran %+v, replay ran %+v: the fresh half must run the fresh script and the replay its variant", fresh, replay)
	}
	if string(fresh[0].Value) == string(replay[0].Value) {
		t.Errorf("both halves read %s: the replay ran the fresh script", fresh[0].Value)
	}
}

func TestReplayModes(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, serviceWat("n2"))
	t.Run("recorded", func(t *testing.T) {
		run, err := RunReplay(ctx, wasm, mk(nil), mk(nil), Recorded, nil)
		if err != nil {
			t.Fatal(err)
		}
		if run.Fresh.Err != "" || run.Replay.Err != "" {
			t.Fatalf("engine errors: %q, %q", run.Fresh.Err, run.Replay.Err)
		}
		if len(run.Fresh.History) == 0 {
			t.Fatal("the fresh run recorded no history, so the replay replayed nothing")
		}
		if run.Fresh.Result != run.Replay.Result {
			t.Errorf("replay result %q, fresh %q", run.Replay.Result, run.Fresh.Result)
		}
		if got := Same(Observed{History: run.Fresh.History}, Observed{History: run.Replay.History}); got != "" {
			t.Errorf("replay rewrote the history: %s differs", got)
		}
	})
	t.Run("a replay makes no service call", func(t *testing.T) {
		var fresh, replay AccessLog
		if _, err := RunReplay(ctx, wasm, func() Input { return Input{Nonce: "n2", Caller: &RecordingCaller{Log: &fresh}} }, mk(nil), Recorded, nil); err != nil {
			t.Fatal(err)
		}
		// RunReplay builds one Input per run, so the shared log holds the fresh run's call and, if the replay reached the service, a second.
		run, err := RunReplay(ctx, wasm, mk(&replay), mk(&replay), Recorded, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(replay.Entries("service")); got != 1 {
			t.Errorf("fresh run + replay made %d service calls, want 1 (the replay answers from history)", got)
		}
		_ = run
	})
	t.Run("two fresh runs are byte-identical at the pinned S0", func(t *testing.T) {
		a, err := Run(ctx, wasm, mk(nil)())
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
		b, err := Run(ctx, wasm, mk(nil)())
		if err != nil {
			t.Fatal(err)
		}
		if got := Same(a, b); got != "" {
			t.Errorf("two runs of one script differ in %s: the clock is not pinned", got)
		}
	})
	t.Run("reenter", func(t *testing.T) {
		run, err := RunReplay(ctx, wasm, mk(nil), mk(nil), Reenter, nil)
		if err != nil || run.Again == nil {
			t.Fatalf("%v, %v", run.Again, err)
		}
		if got := Same(run.Replay, *run.Again); got != "" {
			t.Errorf("a re-entry changed the %s: S0 pins every timestamp, so two replays of one history are byte-identical", got)
		}
	})
	t.Run("diverge", func(t *testing.T) {
		run, err := RunReplay(ctx, wasm, mk(nil), mk(nil), Diverge, func(h []engine.EventRecord) []engine.EventRecord {
			for i := range h {
				if h[i].Service != "" {
					h[i].EventType = engine.EventTypeAcquireLock
				}
			}
			return h
		})
		if err != nil {
			t.Fatal(err)
		}
		if run.Fresh.Err != "" {
			t.Fatalf("the fresh run failed: %s", run.Fresh.Err)
		}
		// The engine reports a divergence to the guest as the failed call's message, so here it is the guest's result.
		if !strings.Contains(run.Replay.Result, "replay divergence at step") || strings.Contains(run.Fresh.Result, "replay divergence") {
			t.Errorf("an altered history was not reported as a divergence: fresh %q, replay %q", run.Fresh.Result, run.Replay.Result)
		}
		if _, err := RunReplay(ctx, wasm, mk(nil), mk(nil), Diverge, nil); err == nil {
			t.Error("diverge with no altered history was accepted")
		}
	})
}

// logThenCallWat logs one plain line (no bracket prefix) and then makes a durable call. The call records an event, so the history is not empty and
// a replay over it is a real replay; a guest that only logged would have an empty history and its "replay" would be another fresh run.
func logThenCallWat() string {
	return `(module
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (import "env" "cleat_call" (func $call (param i32 i32 i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) "svc")
  (data (i32.const 32) "op")
  (data (i32.const 64) "a plain line with no bracket prefix")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $log (i32.const 64) (i32.const 35)))
    (drop (call $call (i32.const 16) (i32.const 3) (i32.const 32) (i32.const 2) (i32.const 0) (i32.const 0) (i32.const 1024) (i32.const 64)))
    (i64.const 0)))`
}

func TestUndeclaredLogAccessOnReplay(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, logThenCallWat())
	run, err := RunReplay(ctx, wasm, func() Input { return Input{Nonce: "n3"} }, func() Input { return Input{Nonce: "n3"} }, Recorded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Fresh.History) == 0 {
		t.Fatal("the fresh run recorded no history, so the replay below is not a replay")
	}
	// The undeclared access is on the FRESH run's handler; the replay's handler sees none, because DurableLog returns before it logs.
	assertViolations(t, Unnamed(run.Fresh.Accesses, guard.Effects{"service": {}}), "boundary log has 1 access the case did not name")
	assertViolations(t, Unnamed(run.Fresh.Accesses, guard.Effects{"log": {"x"}, "service": {"svc/op"}}))
	if got := accessesTo(run.Replay.Accesses, "log"); len(got) != 0 {
		t.Errorf("the replay logged %v, want nothing: DurableLog returns before it logs on replay", got)
	}
}

func accessesTo(all []Access, boundary string) []Access {
	var out []Access
	for _, a := range all {
		if a.Boundary == boundary {
			out = append(out, a)
		}
	}
	return out
}

// TestLogHandlerSkipsBrackets: the one recorder of the `log` boundary counts a record carrying source=workflow and ignores the runner's own bracket
// carriers, so a probe's brackets are not accesses and durable-log's credits can only come from a real dispatch (section 3.5).
func TestLogHandlerSkipsBrackets(t *testing.T) {
	ctx := context.Background()
	probe, err := ProbeGuest("n3", false)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := Run(ctx, probe, Input{Nonce: "n3"})
	if err != nil {
		t.Fatal(err)
	}
	got := accessesTo(fresh.Accesses, "log")
	if len(got) != 1 || got[0].Key != "probe" {
		t.Errorf("the probe's brackets must not count, and its one real line must: %v", got)
	}
	// A bracketed history with a recorded call: the carriers are not accesses on the fresh run, and the replay's handler sees nothing at all.
	run, err := RunReplay(ctx, mustWat(t, serviceWat("n3")), func() Input { return Input{Nonce: "n3"} }, func() Input { return Input{Nonce: "n3"} }, Recorded, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Fresh.History) == 0 {
		t.Fatal("no recorded history: the replay below would be a fresh run")
	}
	if got := accessesTo(run.Fresh.Accesses, "log"); len(got) != 0 {
		t.Errorf("bracket carriers counted as accesses: %v", got)
	}
	if got := accessesTo(run.Replay.Accesses, "log"); len(got) != 0 {
		t.Errorf("the replay's handler recorded %v, want zero (R.recorded of durable-log)", got)
	}
}

func assertViolations(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(want) == 0 && len(got) != 0 {
		t.Errorf("clean control: %v", got)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			found = found || strings.Contains(g, w)
		}
		if !found {
			t.Errorf("missing %q in %v", w, got)
		}
	}
}

// TestUnrecordedBoundariesAreNamed: `clock` is the only boundary in Boundaries without a recorder, so it is the one a case naming it gets
// UNMEASURED for. Every other boundary is in Recording, which is what makes an effect assertion on it measured rather than UNMEASURED; the loop
// below checks the other direction (every recorder is a boundary a case may name).
func TestUnrecordedBoundariesAreNamed(t *testing.T) {
	for _, b := range Recording {
		if !slices.Contains(Boundaries, b) {
			t.Errorf("recording boundary %s is not in Boundaries", b)
		}
	}
	assertViolations(t, Unrecorded(guard.Effects{"service": {"x"}, "log": {}, "child.started": {"y"}, "promise": {}, "update.pending": {"w"}, "signal_store.poll": {}, "schedule_store.list": {}, "fetch.get": {}, "plugin.call": {}}))
	assertViolations(t, Unrecorded(guard.Effects{"clock": {}, "service": {}}),
		"boundary clock is named in want.effects and the runner records no accesses to it: UNMEASURED")
}

// TestPluginBoundaryIsRecorded is the positive half the fixture above no longer asserts: `plugin` was UNMEASURED before the plugin fakes landed,
// and a case that names it now has a recorder to be measured against.
func TestPluginBoundaryIsRecorded(t *testing.T) {
	if !slices.Contains(Recording, "plugin") {
		t.Fatalf("Recording %v does not name plugin: every plugin.call effect is UNMEASURED", Recording)
	}
	assertViolations(t, Unrecorded(guard.Effects{"plugin.call": {"conformance/echo"}}))
}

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

func TestReplayModes(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, serviceWat("n2"))
	t.Run("recorded", func(t *testing.T) {
		run, err := RunReplay(ctx, wasm, mk(nil), Recorded, nil)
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
		if _, err := RunReplay(ctx, wasm, func() Input { return Input{Nonce: "n2", Caller: &RecordingCaller{Log: &fresh}} }, Recorded, nil); err != nil {
			t.Fatal(err)
		}
		// RunReplay builds one Input per run, so the shared log holds the fresh run's call and, if the replay reached the service, a second.
		run, err := RunReplay(ctx, wasm, mk(&replay), Recorded, nil)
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
		run, err := RunReplay(ctx, wasm, mk(nil), Reenter, nil)
		if err != nil || run.Again == nil {
			t.Fatalf("%v, %v", run.Again, err)
		}
		if got := Same(run.Replay, *run.Again); got != "" {
			t.Errorf("a re-entry changed the %s: S0 pins every timestamp, so two replays of one history are byte-identical", got)
		}
	})
	t.Run("diverge", func(t *testing.T) {
		run, err := RunReplay(ctx, wasm, mk(nil), Diverge, func(h []engine.EventRecord) []engine.EventRecord {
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
		if _, err := RunReplay(ctx, wasm, mk(nil), Diverge, nil); err == nil {
			t.Error("diverge with no altered history was accepted")
		}
	})
}

func TestUndeclaredLogAccessOnReplay(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, `(module
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "a plain line with no bracket prefix")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $log (i32.const 64) (i32.const 35)))
    (i64.const 0)))`)
	run, err := RunReplay(ctx, wasm, func() Input { return Input{Nonce: "n3"} }, Recorded, nil)
	if err != nil {
		t.Fatal(err)
	}
	accesses := LogAccesses(run.Replay.Raw)
	assertViolations(t, Unnamed(accesses, guard.Effects{"service": {}}), "boundary log has 1 access the case did not name")
	assertViolations(t, Unnamed(accesses, guard.Effects{"log": {"x"}}))
	// A bracket carrier is the runner's own and is not an access.
	probe, _ := ProbeGuest("n3", false)
	fresh, err := Run(ctx, probe, Input{Nonce: "n3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := LogAccesses(fresh.Raw); len(got) != 1 {
		t.Errorf("the probe's brackets must not count: %v", got)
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

func TestUnrecordedBoundariesAreNamed(t *testing.T) {
	for _, b := range Recording {
		if !slices.Contains(Boundaries, b) {
			t.Errorf("recording boundary %s is not in Boundaries", b)
		}
	}
	assertViolations(t, Unrecorded(guard.Effects{"service": {"x"}, "log": {}, "child.started": {"y"}, "promise": {}}))
	assertViolations(t, Unrecorded(guard.Effects{"update.sent": {"x"}, "clock": {}, "plugin.call": {}, "service": {}}),
		"boundary update is named in want.effects and the runner records no accesses to it: UNMEASURED",
		"boundary clock is named", "boundary plugin is named")
}

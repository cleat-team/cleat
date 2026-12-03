package cleattest

import (
	"testing"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// cleat#4539 step 1: WaitForEvent dispatches pending updates BEFORE its call, as AwaitSignals does. cleattest wires no WaitForEvent hook, so it runs the
// SDK's fallback loop; the engine-hook path is shown by TestWaitForEventPollsForUpdatesBeforeItCallsTheEngineHook in package cleat.

func registerBump(h cleat.HostCalls, env *TestEnv, ran *bool, callsAtHandle *int) {
	h.RegisterUpdateHandler("bump",
		func(payload string) (cleat.JSONResult, error) {
			*ran = true
			*callsAtHandle = len(env.CallHistory())
			return cleat.RawJSON(`{"ok":true}`)
		},
		nil,
	)
}

// The claim answers found=true at once, so the fallback never reaches AwaitSignals: without the dispatch before the call, no other dispatch point runs.
// The order is read from the recorded calls (the handler saw an empty history), not from a clock.
func TestAnUpdatePendingBeforeWaitForEventIsHandledBeforeTheClaim(t *testing.T) {
	env := NewTestEnv()
	h := env.H()
	env.OnPluginCall("webhook-ingest", "await_webhook").Return(`{"found":true,"payload":"PAID"}`, nil)

	ran, callsAtHandle := false, -1
	registerBump(h, env, &ran, &callsAtHandle)
	reqID := env.EnqueueUpdate("bump", `{"i":1}`, "")

	out, err := h.WaitForEvent("webhook-ingest", "await_webhook", "{}", []string{"__evt:payment"}, time.Minute)
	if err != nil {
		t.Fatalf("WaitForEvent: %v", err)
	}
	if out != `{"found":true,"payload":"PAID"}` {
		t.Errorf("WaitForEvent returned %q, want the claimed output", out)
	}
	done := env.CompletedUpdates()
	if len(done) != 1 || done[0].RequestID != reqID {
		t.Fatalf("update %s was still pending after WaitForEvent returned: no dispatch point ran before the claim (cleat#4539 step 1); completed: %+v", reqID, done)
	}
	if !ran || callsAtHandle != 0 {
		t.Errorf("handler ran=%v with %d plugin calls recorded before it, want it to run before the claim's plugin call (0)", ran, callsAtHandle)
	}
	if n := len(env.CallHistory()); n != 1 {
		t.Errorf("%d plugin calls recorded, want 1 (the claim)", n)
	}
}

// PINS A KNOWN LIMITATION of cleat#4539 (open). MEASURED here for the in-process fallback only, and only for a claim that succeeds on the first re-claim after
// the wake. A claim that missed again would reach AwaitSignals, which dispatches on entry, so on this host the update could then be handled before WaitForEvent
// returns (READ: cleat/runtime_signals.go, the fallback loop). On a worker, the replayed poll lands at the claim row instead; the engine-path equivalent is pinned on a
// hand-built history by TestAnUpdateDuringAWaitForEventIsNotDeliveredYetBecauseThePollSitsInFrontOfItsClaimRow, and by
// TestAnOldWaitForEventHistoryReplaysUnderAPollBeforeTheCall, which shows the replayed poll landing at the claim row. A real worker is UNMEASURED.
// This pins the fallback loop's shape, not the engine cause: the engine's interruption of a wait (cleat#4539 part 1) leaves cleattest's loop alone, because
// cleattest leaves WaitForEventResumable unset and an in-process host never interrupts a wait, so this test stays green after it. The engine's own coverage is
// TestAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake.
func TestKnownLimit4539AnUpdateArrivingDuringWaitForEventIsHandledAfterItReturnsWhenTheReClaimAfterTheWakeSucceeds(t *testing.T) {
	env := NewTestEnv()
	h := env.H()
	env.OnPluginCall("webhook-ingest", "await_webhook").
		Return(`{"found":false}`, nil).
		Return(`{"found":true,"payload":"PAID"}`, nil)

	ran, callsAtHandle := false, -1
	registerBump(h, env, &ran, &callsAtHandle)

	type result struct {
		out string
		err error
	}
	resCh := make(chan result, 1)
	t.Cleanup(func() { env.Signal("__evt:payment", "") }) // frees the goroutine if the test fails before the wake
	go func() {
		out, err := h.WaitForEvent("webhook-ingest", "await_webhook", "{}", []string{"__evt:payment"}, time.Hour)
		resCh <- result{out, err}
	}()

	env.WaitForParked(t)
	env.EnqueueUpdate("bump", `{"i":1}`, "")
	env.Signal("__evt:payment", "")

	select {
	case r := <-resCh:
		if r.err != nil {
			t.Fatalf("WaitForEvent: %v", r.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitForEvent did not return after its wake signal")
	}

	if n := len(env.CompletedUpdates()); n != 0 {
		t.Fatalf("%d update(s) were handled inside WaitForEvent: cleat#4539 may be fixed, so this pin is stale (delete or invert it deliberately)", n)
	}
	h.DispatchUpdates() // the run's next dispatch point
	if n := len(env.CompletedUpdates()); n != 1 {
		t.Errorf("%d update(s) handled at the next dispatch point, want 1", n)
	}
}

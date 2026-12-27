// Package main is a fixture for defer execution.
//
// Each entry point registers defer bodies whose only observable effect is a
// DurableCall, because a DurableCall is what the host can see. A defer that
// did not run leaves its call absent from the recorded history; a defer that
// ran leaves it present, in a position that also pins the ORDER.
package main

import (
	"strings"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// DeferOrder registers two defer bodies and then makes one call of its own.
// A correct run records: body, then the two defers in LIFO order --
// "body", "second", "first".
func DeferOrder(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "first", `{}`)
	}); err != nil {
		return "", err
	}
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "second", `{}`)
	}); err != nil {
		return "", err
	}

	if _, err := h.DurableCall("work", "body", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// DeferOnError is the case a defer exists for: the entry point fails after
// registering cleanup. The cleanup must still run.
func DeferOnError(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "on_error", `{}`)
	}); err != nil {
		return "", err
	}
	return "", errFailed
}

// DeferSurvivesSuspension registers cleanup and then sleeps. A suspension is
// not workflow exit, so the first segment must leave the cleanup unrun; the
// segment that finally completes must run it.
func DeferSurvivesSuspension(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_sleep", `{}`)
	}); err != nil {
		return "", err
	}

	h.DurableSleepMs(300000)

	if _, err := h.DurableCall("work", "body", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// DeferThenCall registers cleanup and then makes a call of its OWN, with nothing that waits in between.
//
// cleat#4143. A run killed after the registration and before the call has the history [defer]. A terminate's defer segment replays that
// and the body's next call arrives at the REPLAY FRONTIER. That call is new work for a workflow that is being terminated, and
// work/body is its observable: a segment that performs it has broken the contract that a segment runs the defers and nothing else.
//
// Nothing waits between the two on purpose. A sleep or an await is also a dispatch point: the SDK polls for updates before it, and a
// defer segment refuses that poll, which stops the body there. So a body that waits before its call never reaches the frontier with the
// call to make (measured: a registered defer, a 200ms sleep and then a call was stopped at the sleep in a terminate's segment).
func DeferThenCall(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_defer_then_call", `{}`)
	}); err != nil {
		return "", err
	}

	if _, err := h.DurableCall("work", "body", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// DeferRegistration checks the registration contract rather than the body: the
// ID handed back is the host's, and it is what the body is keyed by.
func DeferRegistration(h cleat.HostCalls, input string) (string, error) {
	id, err := h.DurableDeferFunc(func() {})
	if err != nil {
		return "", err
	}
	return `{"defer_id":"` + id + `"}`, nil
}

var errFailed = &workflowError{"the workflow failed"}

type workflowError struct{ msg string }

func (e *workflowError) Error() string { return e.msg }

// DeferOnPanic registers cleanup and then panics.
//
// A panic is not a trap: the generated dispatcher recovers it and reports the
// failure through cleat_complete, so the guest still leaves through its own
// wrapper and its defers still have somewhere to run.
func DeferOnPanic(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "on_panic", `{}`)
	}); err != nil {
		return "", err
	}
	panic("the workflow panicked")
}

// DeferRegistersDefer has a defer body that tries to register another defer.
//
// IMPROVEMENT-PLAN 3.35 phase 4. Measured before the guard: the host minted an
// ID and wrote a durable defer event for the inner registration, and nothing
// ever ran it -- _cleatRunDeferred drains the table before the first body
// starts, so the new entry landed in a table nobody walks again. A completed
// workflow's history carried a pending defer that could not be executed.
//
// "refused" is the observable: the inner DurableDeferFunc must return an
// error, and no second defer event may appear in the history.
func DeferRegistersDefer(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "outer_defer_ran", `{}`)
		if _, err := h.DurableDeferFunc(func() {
			h.DurableCall("cleanup", "inner_defer_body", `{}`)
		}); err != nil {
			h.DurableCall("cleanup", "inner_defer_refused", `{}`)
		}
	}); err != nil {
		return "", err
	}
	h.DurableCall("cleanup", "body", `{}`)
	return `{"ok":true}`, nil
}

// DeferContinuesAsNew has a defer body that tries to continue-as-new.
//
// Measured before the guard: a continue_as_new event was recorded AND the
// wrapper reported the workflow's already-decided result, so one history
// carried two contradictory terminal facts. The worker stores "done" because a
// result is present, and the continuation is silently never taken.
func DeferContinuesAsNew(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "defer_ran", `{}`)
		if err := h.ContinueAsNew(`{"round":2}`); err != nil {
			h.DurableCall("cleanup", "continue_as_new_refused", `{}`)
		}
	}); err != nil {
		return "", err
	}
	h.DurableCall("cleanup", "body", `{}`)
	return `{"ok":true}`, nil
}

// DeferThenContinueAsNew registers cleanup and then, in the BODY, continues as new, with nothing that waits in between.
//
// cleat#4143. A defer segment replays [defer] and the body's next call, here a ContinueAsNew, arrives at the REPLAY FRONTIER. Unlike
// DeferContinuesAsNew, whose continue-as-new is inside the defer body, this one is the workflow's own: new work for a workflow that is being
// terminated. Its observables are the history (a continue_as_new event) and the run chain (a new run).
func DeferThenContinueAsNew(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_defer_then_continue", `{}`)
	}); err != nil {
		return "", err
	}
	if err := h.ContinueAsNew(`{"round":2}`); err != nil {
		return "", err
	}
	return `{"ok":true}`, nil
}

// DeferChildWorkflow starts a CHILD WORKFLOW as its body's new work, and
// registers cleanup first.
//
// IMPROVEMENT-PLAN 3.84. The other entry points here reach the host through
// cleat_call, which is the one path 3.83's stop sentinel covered. A child
// workflow goes through cleat_child_workflow, returns a different result
// layout, and -- unlike a durable call, whose side effect is somebody else's
// problem -- leaves a workflow_instances row behind that outlives the segment.
// So it is the sharpest test of whether the stop reaches a second path: the
// assertion is that no child is started while the defers still run.
func DeferChildWorkflow(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_child", `{}`)
	}); err != nil {
		return "", err
	}

	if _, err := h.ChildWorkflow("some-child", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// DeferCallHeartbeat registers cleanup and then makes a HEARTBEAT call.
//
// IMPROVEMENT-PLAN 3.111. The eighth fresh path, and the last one in the
// durable-call family: 3.84 guarded DurableCall and DurableCallWithRetry and
// its inventory did not list this one.
//
// Two things make it a sharper test than DeferChildWorkflow rather than a
// duplicate of it. The heartbeat call reaches a service through cleat_call_
// heartbeat, which decodes the SAME layout as cleat_call -- so unlike the
// child-workflow path, nothing about the result shape excuses a missing check.
// And freshCallWithHeartbeat starts a ticker whose every tick appends an
// EventTypeHeartbeat to history, so an unstopped one does not perform its side
// effect once; it keeps writing to a workflow that has already terminated.
//
// The interval is long relative to the call so the assertion is about the call
// being refused, not about how many ticks a loaded machine fits into it.
func DeferCallHeartbeat(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_heartbeat", `{}`)
	}); err != nil {
		return "", err
	}

	if _, err := h.DurableCallWithHeartbeat(
		"billing", "charge", `{}`, time.Hour); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// DeferOnRetriesExhausted registers cleanup and then exhausts a retry policy.
//
// Two things are observable in one run, and IMPROVEMENT-PLAN 3.88 needs both:
// whether an exhausting retry stays inside one segment, and whether the terminal
// error it produces is one the worker would dead-letter.
//
// The intervals are 1ms rather than the default second because the point is the
// exhaustion, not the wait. That does NOT make the backoff cheap -- see
// engine/retry_backoff_test.go, where a 1ms backoff suspends the workflow like
// any other durable sleep whenever its deadline is ahead of the engine's clock.
//
// It does make the interval too short to decide anything on the REAL clock: 1ms
// is less than the time a loaded machine takes to get from recording the failed
// call event to evaluating the sleep deadline, so on a real clock this fixture
// suspends or exhausts depending on the load. Both tests over it pin a clock.
// Raising the interval here would hide that rather than fix it -- the tests
// choose which side of the deadline they want, and neither waits.
func DeferOnRetriesExhausted(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_exhaustion", `{}`)
	}); err != nil {
		return "", err
	}

	_, err := h.DurableCallWithOptions(cleat.CallOptions{
		Retry: &cleat.RetryPolicy{
			MaxAttempts:        2,
			InitialInterval:    time.Millisecond,
			BackoffCoefficient: 1.0,
			MaxInterval:        time.Millisecond,
		},
	}, "always-fails", "op", `{}`)
	return "", err
}

// DeferOnLongRetryPolicy is DeferOnRetriesExhausted with a policy too long to
// hold a worker for.
//
// IMPROVEMENT-PLAN 3.88. The SDK decides between the host-side retry loop (one
// segment, worker held) and its own DurableSleep loop (one segment per backoff)
// from the policy's worst-case total backoff, against cleat.hostRetryBudget.
// Three attempts two minutes apart is four minutes of waiting, which is not
// something to keep a worker for -- so this must take the SDK path and suspend,
// where DeferOnRetriesExhausted's 1ms policy takes the host path and does not.
//
// The pair is the test: either entry point alone would pass against a build
// that ignored the threshold and always picked one path.
func DeferOnLongRetryPolicy(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "after_long_policy", `{}`)
	}); err != nil {
		return "", err
	}

	_, err := h.DurableCallWithOptions(cleat.CallOptions{
		Retry: &cleat.RetryPolicy{
			MaxAttempts:        3,
			InitialInterval:    2 * time.Minute,
			BackoffCoefficient: 1.0,
			MaxInterval:        2 * time.Minute,
		},
	}, "always-fails", "op", `{}`)
	return "", err
}

// RetryOnHostFirstAttemptSucceeds calls the LOW-LEVEL retry entry directly, which the Go SDK documents as having NO
// fallback: a refusal comes back as a CallError with CallErrorRetryPolicyTooLong and the caller must handle it.
//
// It exists for cleat#4032's regression test, and for the SDKs that behave the same way -- AssemblyScript, Java and
// Python have no code-6 fallback at all. A refused policy is a hard failure for them, so a replay that refuses a call
// the host actually ran is a regression on shipped code rather than a retry.
func RetryOnHostFirstAttemptSucceeds(h cleat.HostCalls, input string) (string, error) {
	return h.DurableCallWithRetry("succeeds", "op", `{}`, cleat.RetryPolicy{
		MaxAttempts:        3,
		InitialInterval:    time.Millisecond,
		BackoffCoefficient: 2.0,
		MaxInterval:        time.Millisecond,
	})
}

// TwoSequentialCalls has no defer at all -- it is cleat#2008's fixture, not
// 3.112's. It makes two plain DurableCalls back to back, so a test can put an
// external side effect (the first call reaching the service) between them and
// check whether the second one ever arrives.
func TwoSequentialCalls(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("work", "first", `{}`); err != nil {
		return "", err
	}
	if _, err := h.DurableCall("work", "second", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

// RetryOnceOnFailure is cleat#1984's acceptance fixture for the
// AmbiguityNotSent retry hazard engine/callintent.go's resolveAmbiguity
// documents (coordinator + cleat-review, cleat#1984 round 1): a guest's own
// retry after a resolved "not sent" failure is a NEW DurableCall at a NEW
// step, and therefore a NEW idempotency key -- unlike the engine's internal
// MaxAttempts loop, which deliberately keeps the same step/key across
// attempts (durablecalls.go's retryStep). No layer test below the guest can
// show that retry happening, because it is the guest's own code that issues
// it.
//
// This is the simplest guest code that does it: try once, and on a
// RETRYABLE failure try exactly once more. Retryable, not any error --
// cleat-review measured that retrying unconditionally makes the "404"
// acceptance-table row pass even when the lookup is broken (degraded to
// CannotSay, or a lookup answering 500): an [AMBIGUOUS] (non-retryable)
// failure got retried too, producing the same "2 charges, 2 keys, done"
// shape as a correct not-sent resolution, which is also what an unsafe
// guest would do -- retrying an outcome that is genuinely unknown, not
// confirmed-safe-to-retry. A real workflow would not retry [AMBIGUOUS]
// either, for the same reason.
func RetryOnceOnFailure(h cleat.HostCalls, input string) (string, error) {
	resp, err := h.DurableCall("billing", "charge", `{"amount":100}`)
	if err == nil {
		return resp, nil
	}
	if ce, ok := err.(*cleat.CallError); !ok || !ce.Retryable() {
		return "", err
	}
	resp, err = h.DurableCall("billing", "charge", `{"amount":100}`)
	if err != nil {
		return "", err
	}
	return resp, nil
}

// RetryBacksOffOnHost is cleat#2020's fixture, not 3.88's -- it shares
// DeferOnLongRetryPolicy's host-vs-SDK retry split (see that comment), but
// on the HOST side of it deliberately: one attempt, then a 10s backoff short
// enough to stay under --host-retry-budget's default (60s worst-case), so
// the wait happens in durablecalls.go's freshCall loop, worker-held, rather
// than as a guest-side DurableSleep. 10s is long enough for a test to
// observe the first attempt, cancel the worker, and still leave most of the
// interval as margin between "aborted promptly" and "ran to completion".
//
// No defer: this is about the backoff wait itself, not what runs after it.
func RetryBacksOffOnHost(h cleat.HostCalls, input string) (string, error) {
	_, err := h.DurableCallWithOptions(cleat.CallOptions{
		Retry: &cleat.RetryPolicy{
			MaxAttempts:        2,
			InitialInterval:    10 * time.Second,
			BackoffCoefficient: 1.0,
			MaxInterval:        10 * time.Second,
		},
	}, "always-fails", "op", `{}`)
	return "", err
}

// SleepThenRetryCall is cleat#4152's fixture: one recorded call, a durable sleep, then a call under a retry policy that is short enough to
// run on the host. The run suspends on the sleep, and the claim that resumes it replays [work/before] and meets the retried call at the
// replay frontier. The same call in a run's first segment gets its whole policy.
//
// THE FIRST CALL IS LOAD-BEARING. A sleep records no event, so a run that sleeps and has recorded nothing resumes with an EMPTY history and
// a session that is not replaying; the retried call is then fresh and gets its policy. The defect needs at least one recorded event ahead
// of the suspension.
//
// 5 attempts at 1ms, so a service that fails twice and then succeeds is retried to success in a few milliseconds, and a call that gets
// ONE attempt fails.
func SleepThenRetryCall(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("work", "before", `{}`); err != nil {
		return "", err
	}
	h.DurableSleepMs(300)
	return RetryCallOnly(h, input)
}

// CallThenRetryCall is cleat#4152's fixture without the wait: one recorded call and then the retried call, nothing in between that waits.
// A run lost after the first call (a worker crash, a reclaim, a deploy) resumes with history [work/before] and meets the retried call at
// the replay frontier with no dispatch point ahead of it.
func CallThenRetryCall(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("work", "before", `{}`); err != nil {
		return "", err
	}
	return RetryCallOnly(h, input)
}

// RetryCallOnly is SleepThenRetryCall's control: the same call under the same policy, made by a session that has nothing to replay.
func RetryCallOnly(h cleat.HostCalls, input string) (string, error) {
	return h.DurableCallWithOptions(cleat.CallOptions{
		Retry: &cleat.RetryPolicy{
			MaxAttempts:        5,
			InitialInterval:    time.Millisecond,
			BackoffCoefficient: 1.0,
			MaxInterval:        time.Millisecond,
		},
	}, "flaky", "op", `{}`)
}

// RetryThenCompensate is cleat#2285's fixture: RetryBacksOffOnHost, plus what a saga does when a call fails.
// If a shutdown that interrupts the backoff reaches the guest as a failed call, this workflow runs its
// compensation and finishes "compensated" -- COMPLETED, on a fault that never happened -- and the service
// sees a "compensate" call that nothing justified. The property under test is that it never does.
func RetryThenCompensate(h cleat.HostCalls, input string) (string, error) {
	_, err := h.DurableCallWithOptions(cleat.CallOptions{
		Retry: &cleat.RetryPolicy{
			MaxAttempts:        2,
			InitialInterval:    10 * time.Second,
			BackoffCoefficient: 1.0,
			MaxInterval:        10 * time.Second,
		},
	}, "always-fails", "op", `{}`)
	if err != nil {
		if _, cerr := h.DurableCall("always-fails", "compensate", `{}`); cerr != nil {
			return "", cerr
		}
		return "compensated", nil
	}
	return "ok", nil
}

// ScheduleInvokeAfterAMarker is cleat#2020's fixture for the
// DurableScheduleInvoke half of the fix -- the half the backoff-wait
// acceptance test does not reach, because that one is about the retry loop's
// own wait and this is about a goroutine the host starts and lets outlive the
// call that made it.
//
// THE MARKER CALL IS WHAT MAKES THE TEST DETERMINISTIC, and it is here rather
// than in the test because only the guest can place it. The thing under test
// is a wait: the host's goroutine sits in a select over the delay before
// dispatching, and a shutdown that reaches that select returns instead of
// dispatching. To observe that, the test has to cancel the worker while the
// wait is still pending -- and it can only know the guest got that far by
// watching something the guest did on the way. By the time the service has
// seen the marker, DurableScheduleInvoke is at most microseconds behind it;
// the delay below is seconds. So the test has room to cancel, and the margin
// between "aborted" and "the delay simply elapsed" is most of the interval,
// exactly as the 10s backoff is for RetryBacksOffOnHost.
//
// 3s rather than 10s: this wait is cancelled from the test, not raced against
// a human-scale retry budget, and the control case (no shutdown -- the
// deferred call must still land) has to sit through the whole delay. Long
// enough to cancel inside reliably, short enough that the control is not the
// slowest test in the package.
func ScheduleInvokeAfterAMarker(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("marker", "marker", `{}`); err != nil {
		return "", err
	}
	if err := h.ScheduleInvoke("marker", "deferred", `{}`, 3000); err != nil {
		return "", err
	}
	return `{"status":"scheduled"}`, nil
}

// BranchOnServiceVersion is cleat#3581's fixture: a guest that decides what to
// do next from a value a service returned, then suspends, so the NEXT segment
// has to replay that decision from the durable history.
//
// The service answers {"api_key":"sk-live-SECRET123","version":"1.2.3"}. The
// guest takes one branch if it sees the key's value and the other if it does
// not, and the two branches are
// different calls, so a replay that reads a different value than the first
// execution did is visible as a different call.
func BranchOnServiceVersion(h cleat.HostCalls, input string) (string, error) {
	v, err := h.DurableCall("info", "version", `{}`)
	if err != nil {
		return "", err
	}
	branch := "saw-redacted"
	if strings.Contains(v, "SECRET123") {
		branch = "saw-live"
	}
	if _, err := h.DurableCall("info", branch, `{}`); err != nil {
		return "", err
	}
	h.DurableSleep(time.Second)
	return `{"branch":"` + branch + `"}`, nil
}

// BranchOnChildResult is BranchOnServiceVersion for a CHILD's result: the
// guest awaits a child, branches on what it returned, then suspends so the
// next segment replays the await (cleat#3581).
func BranchOnChildResult(h cleat.HostCalls, input string) (string, error) {
	runID, err := h.ChildWorkflow("replay-reads-child", `{"__entry_point":"ChildAnswersVersion"}`)
	if err != nil {
		return "", err
	}
	res, err := h.AwaitChild(runID)
	if err != nil {
		return "", err
	}
	branch := "saw-redacted"
	if strings.Contains(res, "SECRET123") {
		branch = "saw-live"
	}
	if _, err := h.DurableCall("info", branch, `{}`); err != nil {
		return "", err
	}
	h.DurableSleep(time.Second)
	return `{"branch":"` + branch + `"}`, nil
}

// ChildAnswersVersion is the child BranchOnChildResult awaits.
func ChildAnswersVersion(h cleat.HostCalls, input string) (string, error) {
	return `{"api_key":"sk-live-SECRET123","version":"1.2.3"}`, nil
}

// DeferSuspendsInDrain is the cross-SDK fixture for the defer-suspension rule (ABI.md section 2.10c, cleat#4183).
//
// OLDER is registered first, so it runs last. NEWER calls, sleeps a minute and calls again. Nothing here catches: a
// suspension unwinds the body that saw it, so a body that handles its own suspension (O2) is not exercised.
func DeferSuspendsInDrain(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		if _, err := h.DurableCall("cleanup", "older", `{}`); err != nil {
			panic(err)
		}
	}); err != nil {
		return "", err
	}
	if _, err := h.DurableDeferFunc(func() {
		if _, err := h.DurableCall("cleanup", "newer_before", `{}`); err != nil {
			panic(err)
		}
		h.DurableSleepMs(60000)
		if _, err := h.DurableCall("cleanup", "newer_after", `{}`); err != nil {
			panic(err)
		}
	}); err != nil {
		return "", err
	}
	if _, err := h.DurableCall("work", "body", `{}`); err != nil {
		return "", err
	}
	return `{"result":"done"}`, nil
}

// WaitAcrossTheEventCap records two side effects and then holds a WaitForEvent whose timeout is longer than a run can record under a small
// --max-quota-events. The cap continues the run as new with the wait's ORIGINAL deadline; each successor replays the same path and reaches the same
// wait, so a deadline that survives every rollover is what ends the chain.
//
// cleat#5066. Its observables are the run chain (workflow_leases.continued_from), each successor's seed row, and the terminal run's timeout.
func WaitAcrossTheEventCap(h cleat.HostCalls, input string) (string, error) {
	for i := 0; i < 2; i++ {
		if _, err := h.SideEffect(func() (string, error) { return "1", nil }); err != nil {
			return "", err
		}
	}
	return h.WaitForEvent("webhook-ingest", "await_webhook", `{}`, []string{"__evt:payment"}, 3*time.Second)
}

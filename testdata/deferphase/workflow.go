// Package main is the fixture for cleat#5192: a Go guest that calls the public DeferPhase bracket around one of three service calls.
//
// The SDK's own drain brackets every deferred function with the same host call. This guest makes the bracket itself, around the middle call only, so the
// host marks that call (in_defer_phase) and neither of its neighbours. It is the Go half of
// engine/a_public_defer_phase_call_marks_only_the_calls_it_brackets_test.go.
package main

import "github.com/cleat-team/cleat/cleat"

// DeferPhaseProbe makes three calls, the middle one inside a DeferPhase bracket.
func DeferPhaseProbe(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("before", "run", `{}`); err != nil {
		return "", err
	}
	h.DeferPhase(true)
	_, err := h.DurableCall("inside", "run", `{}`)
	h.DeferPhase(false)
	if err != nil {
		return "", err
	}
	if _, err := h.DurableCall("after", "run", `{}`); err != nil {
		return "", err
	}
	return `{"status":"ok"}`, nil
}

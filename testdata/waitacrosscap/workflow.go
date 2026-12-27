// Package main is a fixture for a WaitForEvent that spans event-cap continuations.
//
// It is a fixture of its own, not an entry point of testdata/deferfunc, because a build records every plugin its
// workflow names: the worker's claim-time check (pluginDepProblems) releases any run whose binary names a plugin the
// worker has not loaded, so one WaitForEvent entry in a shared fixture would make every other entry of it unrunnable
// on a worker that does not load webhook-ingest.
package main

import (
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// WaitAcrossTheEventCap records two side effects and then holds a WaitForEvent whose timeout is longer than a run can record under
// --max-quota-events=1. The cap continues the run as new with the wait's ORIGINAL deadline; each successor reaches the same wait along the same
// path, so a deadline that survives every rollover is what ends the chain (cleat#5066). Its observables are the run chain
// (workflow_leases.continued_from), each successor's seed row and claim stamp, and the terminal run's timeout.
func WaitAcrossTheEventCap(h cleat.HostCalls, input string) (string, error) {
	for i := 0; i < 2; i++ {
		if _, err := h.SideEffect(func() (string, error) { return "1", nil }); err != nil {
			return "", err
		}
	}
	return h.WaitForEvent("webhook-ingest", "await_webhook", `{}`, []string{"__evt:payment"}, 3*time.Second)
}

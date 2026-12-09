// Package main is a fixture for the event-write bound (cleat#4167): a guest that records exactly one event per segment, so a test can refuse
// the write of that one event cycle after cycle.
//
// A durable sleep records NO event (it only ends the segment), so the event each cycle writes has to come from somewhere else: a SideEffect is a
// recorded step that needs no service. The sleep is only the segment boundary.
package main

import (
	"strconv"

	"github.com/cleat-team/cleat/cleat"
)

// EventWriteLoop registers one cleanup defer, then for i in 0..n-1 records one side effect and sleeps 300ms. n is read from the input as the
// first run of digits, `{"n":25}`.
//
// Each iteration's SideEffect is the ONE fresh recorded event of its segment: the segment before it ended at the sleep, and on replay the
// sleep has elapsed and the side effect before it is served from history. The cleanup defer's only effect is a DurableCall, which is what a test
// can see: it is observed when the run ends through its defer segment.
func EventWriteLoop(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableDeferFunc(func() {
		h.DurableCall("cleanup", "bound", `{}`)
	}); err != nil {
		return "", err
	}
	n := digits(input)
	for i := 0; i < n; i++ {
		if _, err := h.SideEffect(func() (string, error) { return strconv.Itoa(i), nil }); err != nil {
			return "", err
		}
		h.DurableSleepMs(300)
	}
	return `{"status":"ok"}`, nil
}

// digits reads the first run of digits in the input, so a test can size the loop without a JSON dependency.
func digits(input string) int {
	start := -1
	for i := 0; i < len(input); i++ {
		if input[i] >= '0' && input[i] <= '9' {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			n, _ := strconv.Atoi(input[start:i])
			return n
		}
	}
	if start >= 0 {
		n, _ := strconv.Atoi(input[start:])
		return n
	}
	return 0
}

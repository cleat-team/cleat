// Package guest is the workload of the step-throughput benchmark (cleat#4885): one run that does nothing but record durable steps, one after
// another.
//
// The step is h.SideEffect. It is the cheapest durable step that needs no service: a DurableCall must be answered by a registered service, a
// plugin or --bench-svc-url, so on a stock worker it fails with "service ... not configured" (and a benchmark that registered a service would be
// measuring that service). The SDK's SideEffect is two host calls: SideEffectRecorded, a lookup that records nothing on a fresh run, then
// SideEffect, which records one event_history row (EventType side_effect) holding the value the guest computed. testdata/eventwritebound uses
// SideEffect for the same reason.
//
// The guest times its own steps, once per step, inside the side-effect function (the analyzer refuses time.Now() anywhere else, E003). What
// time.Now() returns there is the engine's durable clock, not the CPU's: the WASI clock_time_get is intercepted (engine/wasi_policy.go) and served
// by execSession.Now (engine/lifecycle.go), which returns the later of the session clock and the timestamp of the previous visible recorded
// event, in whole milliseconds. So stamp k is the recorded time of the event before step k. The window first_ns..last_ns spans the recordings of
// steps 1..N-1, it excludes the final step's own cost, and every gap is a whole number of milliseconds. A step's latency is the gap between two
// consecutive stamps, at 1 ms resolution; nothing finer is available to a guest without an engine change.
//
// The run's last act is to return the summary as its result, because a completed run's event_history is deleted by finalize_workflow_status
// (its latest definition is migrations/postgres/016_the_change_feed_is_written_by_triggers.sql), so the store cannot be asked for per-step
// timestamps afterwards.
//
// If any step was served from history instead of run (a replay), stamp did not run for it and the loop measured the replay, not the steps. The
// guest then returns {"error":"replayed",...} with no timing fields, and the harness classifies the row as unmeasured.
package guest

import (
	"slices"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// stamps is the durable clock, in nanoseconds, read INSIDE each step's function.
var stamps []int64

//cleat:entry
func StepLoop(h cleat.HostCalls, input string) (string, error) {
	n := parseN(input)
	if n <= 0 {
		return `{"error":"no n in the input"}`, nil
	}
	stamps = make([]int64, 0, n)
	for i := 0; i < n; i++ {
		if _, err := h.SideEffect(stamp); err != nil {
			return "", err
		}
	}
	if len(stamps) != n {
		return `{"error":"replayed","steps":` + strconv.Itoa(n) + `,"stamped":` + strconv.Itoa(len(stamps)) + `}`, nil
	}
	gaps := make([]int64, 0, n)
	for i := 1; i < n; i++ {
		gaps = append(gaps, stamps[i]-stamps[i-1])
	}
	slices.Sort(gaps)
	first, last := stamps[0], stamps[n-1]
	return `{"steps":` + strconv.Itoa(n) + `,"first_ns":` + strconv.FormatInt(first, 10) + `,"last_ns":` + strconv.FormatInt(last, 10) +
		`,"p50_ns":` + strconv.FormatInt(quantile(gaps, 0.5), 10) + `,"p90_ns":` + strconv.FormatInt(quantile(gaps, 0.9), 10) +
		`,"p99_ns":` + strconv.FormatInt(quantile(gaps, 0.99), 10) + `,"max_ns":` + strconv.FormatInt(quantile(gaps, 1), 10) + `}`, nil
}

func stamp() (string, error) {
	stamps = append(stamps, time.Now().UnixNano())
	return "1", nil
}

// quantile reads the p-th quantile of a sorted slice by the nearest-rank-below rule, index int(p*(n-1)). It is a named function and not a closure
// because the cleat analyzer refuses a call through a function value (E009).
func quantile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(p*float64(len(sorted)-1))]
}

// parseN reads the digits after the key "n": in the input, so the harness sizes the loop without a JSON dependency in the guest. It returns 0 when
// the key is absent or not followed by a digit, and the guest then refuses to run.
func parseN(input string) int {
	const key = `"n":`
	for i := 0; i+len(key) <= len(input); i++ {
		if input[i:i+len(key)] != key {
			continue
		}
		j := i + len(key)
		for j < len(input) && input[j] == ' ' {
			j++
		}
		k := j
		for k < len(input) && input[k] >= '0' && input[k] <= '9' {
			k++
		}
		if k == j {
			return 0
		}
		n, _ := strconv.Atoi(input[j:k])
		return n
	}
	return 0
}

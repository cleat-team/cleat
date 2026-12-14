// Package guest supplies the WASM workloads for the PostgreSQL wake benchmark.
package guest

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

type options struct {
	Mode       string `json:"mode"`
	Cycles     int    `json:"cycles"`
	Wait       int64  `json:"wait_ms"`
	Iterations int    `json:"iters"`
}

type sample struct {
	Cycle      int   `json:"i"`
	Park       int64 `json:"park_ms"`
	Due        int64 `json:"due_ms"`
	Wake       int64 `json:"wake_ms"`
	AfterSleep int64 `json:"after_sleep_ms"`
	Replayed   bool  `json:"replayed"`
}

//cleat:entry
func WakeLoop(h cleat.HostCalls, input string) (string, error) {
	var opts options
	if err := json.Unmarshal([]byte(input), &opts); err != nil {
		return "", err
	}
	samples := make([]sample, 0, opts.Cycles)
	for i := 1; i <= opts.Cycles; i++ {
		index := strconv.Itoa(i)
		if _, err := h.SideEffect(func() (string, error) { return "p:" + index, nil }); err != nil {
			return "", err
		}
		s := sample{Cycle: i, Park: h.NowMs()}
		if opts.Mode == "timer" {
			s.Due = s.Park + opts.Wait
			h.DurableSleep(time.Duration(opts.Wait) * time.Millisecond)
			s.AfterSleep = h.NowMs()
		} else {
			_, _, timedOut, err := h.DurableAwaitSignals([]string{"wake"}, opts.Wait)
			if err != nil {
				return "", err
			}
			if timedOut {
				return `{"error":"signal timed out","i":` + index + `}`, nil
			}
		}
		ran := false
		if _, err := h.SideEffect(func() (string, error) {
			ran = true
			return "w:" + index, nil
		}); err != nil {
			return "", err
		}
		// The record advances the durable clock. Earlier iterations are
		// normally replayed when a parked run is claimed for the final cycle.
		s.Wake = h.NowMs()
		s.Replayed = i == opts.Cycles && !ran
		samples = append(samples, s)
	}
	result, err := json.Marshal(struct {
		Cycles []sample `json:"cycles"`
	}{Cycles: samples})
	return string(result), err
}

//cleat:entry
func StartOnce(h cleat.HostCalls) (string, error) {
	ran := false
	if _, err := h.SideEffect(func() (string, error) {
		ran = true
		return "start", nil
	}); err != nil {
		return "", err
	}
	return `{"wake_ms":` + strconv.FormatInt(h.NowMs(), 10) + `,"replayed":` + strconv.FormatBool(!ran) + `}`, nil
}

//cleat:entry
func Quick(h cleat.HostCalls) (string, error) {
	if _, err := h.SideEffect(func() (string, error) { return "q", nil }); err != nil {
		return "", err
	}
	return "{}", nil
}

//cleat:entry
func Busy(h cleat.HostCalls, input string) (string, error) {
	var opts options
	if err := json.Unmarshal([]byte(input), &opts); err != nil {
		return "", err
	}
	x := uint64(1)
	for i := 0; i < opts.Iterations; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
	}
	cooked := strconv.FormatUint(x, 10)
	if _, err := h.SideEffect(func() (string, error) { return cooked, nil }); err != nil {
		return "", err
	}
	return `{"value":` + cooked + `}`, nil
}

//cleat:entry
func HoldLoop(h cleat.HostCalls) (string, error) {
	for {
		h.DurableSleep(8 * time.Second)
	}
}

//cleat:entry
func HoldSignalLoop(h cleat.HostCalls) (string, error) {
	for {
		// Re-await on timeout. Eight seconds fits the default residency window.
		if _, _, _, err := h.DurableAwaitSignals([]string{"cap"}, 8000); err != nil {
			return "", err
		}
	}
}

// HoldOnce records one effect and then sleeps once, so a harness can offer
// arrivals to the residency set at a chosen rate. SameExecution is true when
// the effect's closure ran in this execution: the wait was held or already
// due. It is false when the run was suspended and replayed, which is the
// observable a refused wait leaves behind.
//
//cleat:entry
func HoldOnce(h cleat.HostCalls, input string) (string, error) {
	var opts options
	if err := json.Unmarshal([]byte(input), &opts); err != nil {
		return "", err
	}
	same := false
	if _, err := h.SideEffect(func() (string, error) {
		same = true
		return "p", nil
	}); err != nil {
		return "", err
	}
	h.DurableSleep(time.Duration(opts.Wait) * time.Millisecond)
	return `{"same_execution":` + strconv.FormatBool(same) + `}`, nil
}

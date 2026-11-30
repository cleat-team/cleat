// Package clientroundtrip is the guest of cleat#4544's regression test: a workflow a Python CleatClient can start, signal, update, list and read, on a real worker.
//
// It publishes query state, registers update handlers that answer, refuse (the handler returns an error) and are refused (the validator returns an error), and
// waits for a "done" signal in one-second slices. The slicing is deliberate: a dispatch point arrives at least once a second, so an update is answered whether or not
// the run is held, and the test does not depend on how a suspended run is woken (cleat#4511).
package clientroundtrip

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

var applied int

//cleat:entry
func ClientRoundTrip(h cleat.HostCalls, input string) (string, error) {
	var in struct {
		Tag string `json:"tag"`
	}
	_ = json.Unmarshal([]byte(input), &in)
	h.SetQueryState("tag", strconv.Quote(in.Tag))
	h.SetQueryState("applied", "0")

	h.RegisterUpdateHandler("bump",
		func(payload string) (cleat.JSONResult, error) {
			applied++
			h.SetQueryState("applied", strconv.Itoa(applied))
			return cleat.RawJSON(fmt.Sprintf(`{"n":%d}`, applied))
		},
		func(payload string) error {
			var p struct {
				Invalid bool `json:"invalid"`
			}
			if err := json.Unmarshal([]byte(payload), &p); err == nil && p.Invalid {
				return errors.New("the validator refuses an invalid bump")
			}
			return nil
		})
	h.RegisterUpdateHandler("refuse",
		func(payload string) (cleat.JSONResult, error) {
			return cleat.JSONResult{}, errors.New("the handler refuses this update")
		}, nil)

	var signalPayload string
	for {
		r := h.AwaitSignals([]string{"done"}, time.Second)
		if !r.TimedOut {
			signalPayload = r.Payload
			break
		}
	}

	// The signal ends the first phase. The second waits on a promise that only the API can resolve, so a client's resolve_promise has something to reach.
	pid, err := h.CreatePromise("approval")
	if err != nil {
		return "", err
	}
	h.SetQueryState("promise", strconv.Quote(pid))
	approval, timedOut, err := h.AwaitPromise(pid, time.Hour)
	if err != nil {
		return "", err
	}
	if timedOut {
		return "", errors.New("the approval promise was never resolved")
	}
	return fmt.Sprintf(`{"applied":%d,"signal":%s,"approval":%s}`, applied, strconv.Quote(signalPayload), strconv.Quote(approval)), nil
}

// Package updatewaitforevent is the guest of cleat#4539's end-to-end known-positive (the spike's T0): an update that arrives while a run is suspended
// INSIDE WaitForEvent.
//
// It registers an update handler that counts the updates it has applied, then waits for an external event through a claim-shaped plugin function
// (claimplug/claim answers {"found":false} until the test sets a flag). testdata/updatelongwait waits with ONE AwaitSignals and testdata/updatedispatch
// waits in one-second AwaitSignals slices; neither goes through the loop in engine/wait_for_event.go, whose claim row (a plugin_call) sits in front of every
// wait row (READ, at develop 215e80e2), so neither could show what that loop does with an update.
//
// Input {"mode":"own"} writes the loop's two rows BY HAND instead: a dispatch point, the claim, then an AwaitSignals of the loop's first slice. The
// hazard test compares the rows the two modes record (cleat#4539, the spike's item 4).
//
// The guest sees how many updates were handled only after its wait returns, because the SDK dispatches updates at the dispatch points it has (READ:
// cleat/runtime_signals.go; the test in engine/an_update_during_a_wait_for_event_waits_for_the_wait_test.go is the MEASUREMENT of when an update is handled).
package updatewaitforevent

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

var applied int

//cleat:entry
func UpdateDuringWaitForEvent(h cleat.HostCalls, input string) (string, error) {
	var in struct {
		Mode string `json:"mode"` // "" = WaitForEvent; "own" = the same two rows written by the guest itself
	}
	_ = json.Unmarshal([]byte(input), &in)

	h.RegisterUpdateHandler("bump",
		func(payload string) (cleat.JSONResult, error) {
			applied++
			return cleat.RawJSON(fmt.Sprintf(`{"n":%d}`, applied))
		}, nil)

	names := []string{"__evt:claim"}
	var event string
	var waitFailed bool
	if in.Mode == "own" {
		h.DispatchUpdates()
		out, err := h.PluginCall("claimplug", "claim", `{}`)
		if err != nil {
			waitFailed = true
		} else {
			event = out
			h.AwaitSignals(names, 6000*time.Millisecond)
		}
	} else {
		e, err := h.WaitForEvent("claimplug", "claim", `{}`, names, 60*time.Second)
		event = e
		if err != nil {
			waitFailed = true
		}
	}
	// A dispatch point AFTER the wait: an update that arrived during it is handled here at the latest.
	h.DispatchUpdates()
	return fmt.Sprintf(`{"n":%d,"event":%q,"failed":%t}`, applied, event, waitFailed), nil
}

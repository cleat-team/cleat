// Package updatewindow is the guest of cleat#4546's real-worker tests: a long-running run with update handlers that publish query state.
//
// "first" sets v to "1" and returns; "second" works for a while (a fixed-iteration loop, so the window between its work and the end of the segment is wide enough to read
// in) and then sets v to "2"; "bump" counts how many times it has run and publishes the count. The run waits for a "done" signal in one-second slices, so an update is
// answered at the next slice, and two updates sent together are handled in ONE wake.
package updatewindow

import (
	"fmt"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

var sink, applied int

//cleat:entry
func UpdateWindow(h cleat.HostCalls, input string) (string, error) {
	h.SetQueryState("v", `"0"`)
	h.SetQueryState("applied", "0")
	h.RegisterUpdateHandler("first", func(payload string) (cleat.JSONResult, error) {
		h.SetQueryState("v", `"1"`)
		return cleat.RawJSON(`{"n":1}`)
	}, nil)
	h.RegisterUpdateHandler("second", func(payload string) (cleat.JSONResult, error) {
		for i := 0; i < 150_000_000; i++ {
			sink = sink*31 + i
		}
		h.SetQueryState("v", `"2"`)
		return cleat.RawJSON(`{"n":2}`)
	}, nil)
	h.RegisterUpdateHandler("bump", func(payload string) (cleat.JSONResult, error) {
		applied++
		h.SetQueryState("applied", strconv.Itoa(applied))
		return cleat.RawJSON(fmt.Sprintf(`{"n":%d}`, applied))
	}, nil)
	for {
		if r := h.AwaitSignals([]string{"done"}, time.Second); !r.TimedOut {
			return "ok", nil
		}
	}
}

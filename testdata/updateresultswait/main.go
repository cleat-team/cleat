// Package updateresultswait is the guest of cleat#4611's end-to-end test: the update handlers of testdata/updateresults, but the run stays alive (waiting in one-second slices for a
// "done" signal) so an update can arrive through the worker's API after it started, and it reports at the end how many times its handlers ran.
package updateresultswait

import (
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func UpdateResultsWait(h cleat.HostCalls, input string) (string, error) {
	runs := 0
	h.RegisterUpdateHandler("json", func(payload string) (string, error) {
		runs++
		return `{"ok":true}`, nil
	}, nil)
	h.RegisterUpdateHandler("plain", func(payload string) (string, error) {
		runs++
		return "done", nil // plain text, not a JSON document
	}, nil)
	for {
		if r := h.AwaitSignals([]string{"done"}, time.Second); !r.TimedOut {
			break
		}
	}
	return fmt.Sprintf(`{"runs":%d}`, runs), nil
}

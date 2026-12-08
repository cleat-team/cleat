// Package updateresultswait is the guest of cleat#4611's end-to-end test: the update handlers of testdata/updateresults, but the run stays alive (waiting in one-second slices for a
// "done" signal) so an update can arrive through the worker's API after it started, and it reports at the end how many times its handlers ran.
package updateresultswait

import (
	"fmt"
	"time"
	"unsafe"

	"github.com/cleat-team/cleat/cleat"
)

// The "plain" handler returns text that is NOT a JSON document, which cleat.JSONResult exists to make inexpressible (cleat#4615), and this fixture's job is to test the host's
// refusal of exactly that (cleat#4611). There is no exported constructor for it, on purpose, and the guest cannot import an internal one because `cleat build` compiles it as a
// module of its own. So it writes the result type's one field directly. The check fails the run loudly if the type ever stops being a single string, and then reads the
// result back, so a layout change cannot turn this into a handler that quietly returns something else.
func plainText(text string) cleat.JSONResult {
	var r cleat.JSONResult
	if unsafe.Sizeof(r) != unsafe.Sizeof(text) {
		panic("cleat.JSONResult is no longer a single string: update plainText")
	}
	*(*string)(unsafe.Pointer(&r)) = text
	if r.String() != text {
		panic("cleat.JSONResult's one field is no longer its document: update plainText")
	}
	return r
}

//cleat:entry
func UpdateResultsWait(h cleat.HostCalls, input string) (string, error) {
	runs := 0
	h.RegisterUpdateHandler("json", func(payload string) (cleat.JSONResult, error) {
		runs++
		return cleat.RawJSON(`{"ok":true}`)
	}, nil)
	h.RegisterUpdateHandler("plain", func(payload string) (cleat.JSONResult, error) {
		runs++
		return plainText("done"), nil // plain text, not a JSON document: only plainText can say so
	}, nil)
	for {
		if r := h.AwaitSignals([]string{"done"}, time.Second); !r.TimedOut {
			break
		}
	}
	return fmt.Sprintf(`{"runs":%d}`, runs), nil
}

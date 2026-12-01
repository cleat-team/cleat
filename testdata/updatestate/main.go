// Package updatestate is the guest of cleat#4546's regression tests: update handlers that publish query state and return, so a test can ask when that state reached the
// store relative to the moment the caller's promise settled.
//
// "first" and "second" each set the key "v" to their own number, "noop" sets nothing, and "fail" sets "v" and then refuses. The guest dispatches every pending request in
// one wake and returns how many handlers ran.
package updatestate

import (
	"errors"
	"fmt"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func UpdateState(h cleat.HostCalls, input string) (string, error) {
	runs := 0
	h.SetQueryState("v", `"0"`)
	h.RegisterUpdateHandler("first", func(payload string) (cleat.JSONResult, error) {
		runs++
		h.SetQueryState("v", `"1"`)
		return cleat.RawJSON(`{"n":1}`)
	}, nil)
	h.RegisterUpdateHandler("second", func(payload string) (cleat.JSONResult, error) {
		runs++
		h.SetQueryState("v", `"2"`)
		return cleat.RawJSON(`{"n":2}`)
	}, nil)
	h.RegisterUpdateHandler("noop", func(payload string) (cleat.JSONResult, error) {
		runs++
		return cleat.RawJSON(`{"n":0}`)
	}, nil)
	h.RegisterUpdateHandler("fail", func(payload string) (cleat.JSONResult, error) {
		runs++
		h.SetQueryState("v", `"3"`)
		return cleat.JSONResult{}, errors.New("the handler refused")
	}, nil)
	h.DispatchUpdates()
	return fmt.Sprintf(`{"runs":%d}`, runs), nil
}

// Package updateresults is the guest of cleat#4611's regression tests: update handlers whose results are good, not JSON, or an error, and a count of how many times a handler ran.
//
// The count is the point. A handler that ran twice for one request is the defect, and the guest's own return value is the one place the test can read it from the same execution.
package updateresults

import (
	"errors"
	"fmt"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func UpdateResults(h cleat.HostCalls, input string) (string, error) {
	runs := 0
	h.RegisterUpdateHandler("json", func(payload string) (string, error) {
		runs++
		return `{"ok":true}`, nil
	}, nil)
	h.RegisterUpdateHandler("plain", func(payload string) (string, error) {
		runs++
		return "done", nil // plain text, not a JSON document
	}, nil)
	h.RegisterUpdateHandler("empty", func(payload string) (string, error) {
		runs++
		return "", nil // no result at all
	}, nil)
	h.RegisterUpdateHandler("fail", func(payload string) (string, error) {
		runs++
		return "", errors.New("the handler refused")
	}, nil)
	h.DispatchUpdates()
	return fmt.Sprintf(`{"runs":%d}`, runs), nil
}

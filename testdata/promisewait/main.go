// Package promisewait is the guest of cleat#4618's end-to-end test: it creates one promise and waits for it (five minutes, far longer than the test), so the test can settle the
// promise through the worker's API and watch whether the run is woken.
package promisewait

import (
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func PromiseWait(h cleat.HostCalls, input string) (string, error) {
	id, err := h.CreatePromise("gate")
	if err != nil {
		return "", err
	}
	res, timedOut, err := h.AwaitPromise(id, 5*time.Minute)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`{"result":%q,"timed_out":%v}`, res, timedOut), nil
}

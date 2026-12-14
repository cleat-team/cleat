package contractcancel

import (
	"errors"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Wait(h cleat.HostCalls, input string) (string, error) {
	h.SetQueryState("phase", "waiting")
	for {
		if cancelled, _ := h.PollCancellation(); cancelled {
			// Holding here keeps the run open after it saw the request, so the stored
			// request is observable on a run that has not settled (cleat#4883 scenario 10).
			h.SetQueryState("phase", "cancel_observed")
			r := h.AwaitSignals([]string{"release"}, 2*time.Minute)
			if r.Err != nil {
				return "", r.Err
			}
			if r.TimedOut {
				return "", errors.New("contractcancel: no release signal within 2m")
			}
			return `{"cancelled":true}`, nil
		}
		h.DurableSleepMs(1000)
	}
}

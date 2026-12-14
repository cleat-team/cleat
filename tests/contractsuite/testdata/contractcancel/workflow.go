package contractcancel

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Wait(h cleat.HostCalls, input string) (string, error) {
	h.SetQueryState("phase", "waiting")
	for {
		if cancelled, _ := h.PollCancellation(); cancelled {
			return `{"cancelled":true}`, nil
		}
		h.DurableSleepMs(1000)
	}
}

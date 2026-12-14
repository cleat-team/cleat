package contractcrash

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("recorder", "A", `{"step":"A"}`); err != nil {
		return "", err
	}
	h.SetQueryState("phase", "sleeping")
	// Pinned at 10s. The held case raises A's --resident-window-floor so this is held.
	h.DurableSleepMs(10000)
	if _, err := h.DurableCall("recorder", "B", `{"step":"B"}`); err != nil {
		return "", err
	}
	return `{"status":"completed"}`, nil
}

package contractcrash

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.DurableCall("recorder", "A", `{"step":"A"}`); err != nil {
		return "", err
	}
	h.SetQueryState("phase", "sleeping")
	// Leave margin inside the worker's default 10-second resident wait window.
	h.DurableSleepMs(8000)
	if _, err := h.DurableCall("recorder", "B", `{"step":"B"}`); err != nil {
		return "", err
	}
	return `{"status":"completed"}`, nil
}

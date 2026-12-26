package contractsignal

import (
	"encoding/json"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Wait(h cleat.HostCalls) (string, error) {
	h.SetQueryState("phase", "waiting")
	signal := h.AwaitSignals([]string{"go"}, 90*time.Second)
	if signal.Err != nil {
		return "", signal.Err
	}
	out, err := json.Marshal(struct {
		Name     string `json:"name"`
		Payload  string `json:"payload"`
		TimedOut bool   `json:"timed_out"`
	}{Name: signal.Name, Payload: signal.Payload, TimedOut: signal.TimedOut})
	return string(out), err
}

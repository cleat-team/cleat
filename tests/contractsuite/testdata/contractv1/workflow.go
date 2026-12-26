package contractv1

import (
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Wait(h cleat.HostCalls, input string) (string, error) {
	h.SetQueryState("phase", "waiting")
	signal := h.AwaitSignals([]string{"go"}, 90*time.Second)
	if signal.Err != nil {
		return "", signal.Err
	}
	if signal.TimedOut || signal.Name != "go" {
		return "", fmt.Errorf("expected go signal, got %q (timed out: %t)", signal.Name, signal.TimedOut)
	}
	return `{"version":1}`, nil
}

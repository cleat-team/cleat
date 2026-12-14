// Package guest is the workload for cleat#3806's measurement: one durable WaitForEvent on the event-triggers plugin, and nothing else.
package guest

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// WaitLong waits for the event "__evt:<event_type>" for timeout_ms and returns what it received, or the wait's error.
// Input: {"event_type":"wec3806-L","timeout_ms":7200000}
//
//cleat:entry
func WaitLong(h cleat.HostCalls, input string) (string, error) {
	var in struct {
		EventType string `json:"event_type"`
		TimeoutMs int64  `json:"timeout_ms"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	args, _ := json.Marshal(map[string]any{"event_type": in.EventType, "timeout_ms": in.TimeoutMs})
	out, err := h.WaitForEvent("event-triggers", "await_event", string(args), []string{"__evt:" + in.EventType},
		time.Duration(in.TimeoutMs)*time.Millisecond)
	if err != nil {
		return "", fmt.Errorf("wait failed: %w", err)
	}
	return out, nil
}

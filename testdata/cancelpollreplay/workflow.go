// Package cancelpollreplay is the guest of cleat#4691's real-worker determinism test: a cancel poll made after a resume must see the cancel, and the answer it
// gives must be the answer every later replay of that run gives.
//
// Run starts a long child L (a recorded call), sleeps (which records nothing and forces a resume that replays), then polls for cancellation. If cancelled it awaits L,
// which records an await_child and suspends while L runs; if not, it makes a durable call to a service nobody serves. The cancel is requested during the sleep by the
// test, so the poll after the resume must find it at the end of recorded history.
//
// The branch taken is returned in the result, because "the service call never ran" is true on BOTH sides: a durable call made while the run is cancelled is refused
// without being recorded (durablecalls.go freshCall), so the absence of the call cannot tell a missed cancel from a seen one.
package cancelpollreplay

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/cleat"
)

type runIn struct {
	LeafMs  int64 `json:"leaf_ms"`
	SleepMs int64 `json:"sleep_ms"`
}

// Leaf sleeps durably and ends.
func Leaf(h cleat.HostCalls, input string) (string, error) {
	var in runIn
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	h.DurableSleepMs(in.LeafMs)
	return `{"leaf":"done"}`, nil
}

// Run is described in the package comment.
func Run(h cleat.HostCalls, input string) (string, error) {
	var in runIn
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return "", err
	}
	leafIn, err := json.Marshal(map[string]any{"__entry_point": "leaf", "name": "L", "leaf_ms": in.LeafMs})
	if err != nil {
		return "", err
	}
	l, err := h.ChildWorkflowWithOptions("cancelpollreplay", string(leafIn), cleat.ChildWorkflowOptions{ParentClosePolicy: cleat.ParentClosePolicyTerminate})
	if err != nil {
		return "", err
	}
	h.DurableSleep(time.Duration(in.SleepMs) * time.Millisecond)
	cancelled, reason := h.PollCancellation()
	if cancelled {
		res, aerr := h.AwaitChild(l)
		if aerr != nil {
			return "", aerr
		}
		return fmt.Sprintf(`{"branch":"cancel","reason":%q,"leaf":%q}`, reason, res), nil
	}
	_, cerr := h.DurableCall("svc", "op", "{}")
	return fmt.Sprintf(`{"branch":"else","err":%q}`, fmt.Sprint(cerr)), nil
}

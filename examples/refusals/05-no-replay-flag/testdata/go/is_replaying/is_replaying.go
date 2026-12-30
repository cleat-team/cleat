package is_replaying

import (
	"github.com/cleat-team/cleat/cleat"
)

// Workflow asks whether it is being replayed, to skip a side effect on replay.
// HostCalls has no such method on purpose: a workflow that behaves differently
// on a replay is the thing the engine exists to prevent. This does not compile.
func Workflow(h cleat.HostCalls) error {
	if !h.IsReplaying() {
		_, err := h.DurableCall("s", "op", "{}")
		return err
	}
	return nil
}

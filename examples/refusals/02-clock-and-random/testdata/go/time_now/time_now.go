package time_now

import (
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// Workflow reads the wall clock directly. A replay would read a different
// time, so the build refuses it (E003). The replayable clock is h.Now().
func Workflow(h cleat.HostCalls) error {
	_ = time.Now()
	_, err := h.DurableCall("s", "op", "{}")
	return err
}

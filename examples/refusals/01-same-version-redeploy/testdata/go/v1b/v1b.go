package v1b

import (
	"time"

	"github.com/cleat-team/cleat/cleat"
)

// Greeter parks on a durable sleep, so a run started from it stays open while
// a second deploy of the same name and version is attempted. Build "b" answers
// "goodbye"; the two builds differ in nothing else.
func Greeter(h cleat.HostCalls) (string, error) {
	h.DurableSleep(time.Hour)
	return "goodbye", nil
}

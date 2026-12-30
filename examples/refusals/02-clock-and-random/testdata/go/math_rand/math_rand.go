package math_rand

import (
	"math/rand"

	"github.com/cleat-team/cleat/cleat"
)

// Workflow draws a random number from the process generator. A replay would
// draw a different one, so the build refuses it (E007).
func Workflow(h cleat.HostCalls) error {
	_ = rand.Intn(10)
	_, err := h.DurableCall("s", "op", "{}")
	return err
}

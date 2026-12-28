package map_iteration

import (
	"github.com/cleat-team/cleat/cleat"
)

// Workflow ranges over a map. Go randomises map iteration order, so two runs
// of the same code can do their durable work in a different order (E021).
func Workflow(h cleat.HostCalls) error {
	scores := map[string]int{"alice": 95, "bob": 87}
	for name, score := range scores {
		_ = name
		_ = score
	}
	_, err := h.DurableCall("s", "op", "{}")
	return err
}

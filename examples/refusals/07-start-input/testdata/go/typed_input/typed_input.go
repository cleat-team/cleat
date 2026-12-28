package typed_input

import (
	"fmt"

	"github.com/cleat-team/cleat/cleat"
)

// Order is the workflow's input. Its field types become the entry point's input
// schema at build time, and the worker checks every start against that schema.
type Order struct {
	ID       string `json:"id"`
	Quantity int    `json:"quantity"`
}

// Place takes a typed input. A start whose input is not an Order is refused
// with a 400 before a run exists, not when the run first reads the field.
func Place(h cleat.HostCalls, order Order) (string, error) {
	return fmt.Sprintf("%s x%d", order.ID, order.Quantity), nil
}

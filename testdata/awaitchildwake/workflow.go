// Package awaitchildwake is the guest of cleat#3782's real-worker test: a parent that starts one child and awaits it. The child's entry point returns at once, and the test
// finishes the child through the store at the moment the parent's segment ends, so the parent finalizes `ready` on an await_child for a child that has already finished.
package awaitchildwake

import (
	"github.com/cleat-team/cleat/cleat"
)

// Leaf returns a fixed result.
func Leaf(h cleat.HostCalls, input string) (string, error) {
	return `{"leaf":"done"}`, nil
}

// Run starts the child and returns what it returns.
func Run(h cleat.HostCalls, input string) (string, error) {
	id, err := h.ChildWorkflowWithOptions("awaitchildwake", `{"__entry_point":"leaf"}`, cleat.ChildWorkflowOptions{ParentClosePolicy: cleat.ParentClosePolicyTerminate})
	if err != nil {
		return "", err
	}
	return h.AwaitChild(id)
}

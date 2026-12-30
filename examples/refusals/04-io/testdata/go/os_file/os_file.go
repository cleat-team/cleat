package os_file

import (
	"os"

	"github.com/cleat-team/cleat/cleat"
)

// Workflow reads a file from the worker's disk. The contents are not recorded,
// so a replay on another worker can see different bytes (E010).
func Workflow(h cleat.HostCalls) error {
	_, fileErr := os.ReadFile("config.txt")
	_, err := h.DurableCall("s", "op", "{}")
	if err != nil {
		return err
	}
	return fileErr
}

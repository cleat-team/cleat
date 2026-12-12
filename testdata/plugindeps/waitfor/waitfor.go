// Package waitfor is a fixture for cleat#4526: WaitForEvent names a plugin the engine calls at run time.
package waitfor

import (
	"time"

	"github.com/cleat-team/cleat/cleat"
)

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	return h.WaitForEvent("webhook-ingest", "await_webhook", input, []string{"evt"}, time.Minute)
}

//cleat:entry
func Dynamic(h cleat.HostCalls, name string) (string, error) {
	return h.WaitForEvent(name, "await_webhook", "{}", []string{"evt"}, time.Minute)
}

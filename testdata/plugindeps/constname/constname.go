// Package constname is a fixture for cleat#4526: a plugin named through a constant is still a name.
package constname

import "github.com/cleat-team/cleat/cleat"

const (
	prefix = "audit"
	named  = prefix + "-log"
)

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	return h.PluginCall(named, "record_event", "{}")
}

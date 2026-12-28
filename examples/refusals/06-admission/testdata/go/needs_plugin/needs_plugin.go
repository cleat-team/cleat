package needs_plugin

import (
	"github.com/cleat-team/cleat/cleat"
)

// Workflow calls a plugin by a constant name. No worker has a plugin called
// "no-such-plugin", so the deploy is refused before any run can be released
// for ever waiting for one.
func Workflow(h cleat.HostCalls) (string, error) {
	return h.PluginCall("no-such-plugin", "ping", "{}")
}

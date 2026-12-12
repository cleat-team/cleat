// Package methodvalue is a fixture for cleat#4526: a plugin-call method taken as a value, so the plugin it is
// later called with is not readable at the call.
package methodvalue

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	// A plain host call makes this function durable, so the build reads its body. A function whose only
	// host-call reference is a method value is not seen as durable at all, which is older than this fixture.
	h.Log("start")
	pc := h.PluginCall
	return pc("hidden", "run", input)
}

// Package nonliteral is a fixture for cleat#4526: a workflow whose plugin is chosen at run time. Its deploy
// output must say `unknown`, never an empty plugin list. It also names one plugin by literal, which must still
// be recorded.
package nonliteral

import "github.com/cleat-team/cleat/cleat"

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.PluginCall("audit-log", "record_event", "{}"); err != nil {
		return "", err
	}
	return callIt(h, input)
}

func callIt(h cleat.HostCalls, name string) (string, error) {
	return h.PluginCall(name, "run", "{}")
}

//cleat:entry
func Streaming(h cleat.HostCalls, name string) (string, error) {
	_, err := h.PluginCallStreaming(name, "run", "{}")
	return "", err
}

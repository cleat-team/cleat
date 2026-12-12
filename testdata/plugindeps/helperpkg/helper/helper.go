// Package helper holds plugin calls a workflow makes on its behalf (cleat#4526 fixture).
package helper

import "github.com/cleat-team/cleat/cleat"

// Notify calls one plugin by literal name.
func Notify(h cleat.HostCalls, body string) (string, error) {
	return h.PluginCall("helper-plugin", "notify", body)
}

// NotifyNamed calls whichever plugin it is given.
func NotifyNamed(h cleat.HostCalls, plugin, body string) (string, error) {
	return h.PluginCall(plugin, "notify", body)
}

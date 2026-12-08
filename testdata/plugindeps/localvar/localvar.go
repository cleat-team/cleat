// Package localvar is a fixture for cleat#4526: plugin clients held in variables.
package localvar

import "github.com/cleat-team/cleat/cleat"

// ownClient is a package-level client in the workflow's own package.
var ownClient = cleat.NewPluginFunc[string, string]("own-package", "echo")

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := ownClient.Call(h, input); err != nil {
		return "", err
	}
	f := cleat.NewPluginFunc[string, string]("local-single", "echo")
	_, err := f.Call(h, input)
	return "", err
}

//cleat:entry
func Param(h cleat.HostCalls, input string) (string, error) {
	return call(h, ownClient, input)
}

// call takes the client as a parameter: which plugin it names is decided by the caller, not here.
func call(h cleat.HostCalls, c *cleat.PluginFunc[string, string], input string) (string, error) {
	return c.Call(h, input)
}

//cleat:entry
func Reassigned(h cleat.HostCalls, input string) (string, error) {
	f := cleat.NewPluginFunc[string, string]("first", "echo")
	if input != "" {
		f = cleat.NewPluginFunc[string, string]("second", "echo")
	}
	return f.Call(h, input)
}

// Package helperpkg is a fixture for cleat#4526: the plugin call sits in a helper PACKAGE the workflow only
// calls, so the name is read from the dependency's own body.
package helperpkg

import (
	"github.com/cleat-team/cleat/cleat"
	"github.com/cleat-team/cleat/testdata/plugindeps/helperpkg/helper"
)

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	return helper.Notify(h, input)
}

//cleat:entry
func RunDynamic(h cleat.HostCalls, input string) (string, error) {
	return helper.NotifyNamed(h, "who", input)
}

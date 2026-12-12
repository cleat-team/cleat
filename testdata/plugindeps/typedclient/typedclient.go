// Package typedclient is a fixture for cleat#4526: plugin names read through typed clients and the typed
// generic helper.
package typedclient

import (
	"github.com/cleat-team/cleat/cleat"
	"github.com/cleat-team/cleat/cleat/pluginclients/auditlog"
	"github.com/cleat-team/cleat/cleat/pluginclients/email"
	"github.com/cleat-team/cleat/cleat/pluginclients/notifications"
)

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := auditlog.RecordEvent.Call(h, auditlog.RecordEventInput{EventType: "x"}); err != nil {
		return "", err
	}
	if _, err := notifications.SendWebhook.Call(h, notifications.SendWebhookInput{}); err != nil {
		return "", err
	}
	// The bound form: Bind returns another PluginCaller, so the name is read through it.
	if _, err := email.Send.Bind(h).Call(email.SendInput{}); err != nil {
		return "", err
	}
	_, err := cleat.PluginCallTyped[string](h, "typed-helper", "run", "x")
	return "", err
}

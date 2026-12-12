// Package literal is a fixture for cleat#4526: a workflow that names two plugins with literals, one through
// the host call and one through a typed client. A deploy of it must print both names.
package literal

import (
	"github.com/cleat-team/cleat/cleat"
	"github.com/cleat-team/cleat/cleat/pluginclients/notifications"
)

//cleat:entry
func Run(h cleat.HostCalls, input string) (string, error) {
	if _, err := h.PluginCall("audit-log", "record_event", `{"event_type":"x"}`); err != nil {
		return "", err
	}
	if _, err := notifications.SendWebhook.Call(h, notifications.SendWebhookInput{WebhookID: "w", EventType: "x"}); err != nil {
		return "", err
	}
	return `{"ok":true}`, nil
}

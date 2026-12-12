package notifications_test

import (
	"encoding/json"
	"sort"
	"testing"

	"github.com/cleat-team/cleat/cleat/cleattest"
	"github.com/cleat-team/cleat/cleat/pluginclients/notifications"
)

// cleat#4526: the typed client round-trips through the SDK's own plugin-call path. The call must target
// notifications/send_webhook, carry exactly the keys the plugin decodes, and decode the plugin's reply.
func TestSendWebhookRoundTrips(t *testing.T) {
	env := cleattest.NewTestEnv()
	env.OnPluginCall("notifications", "send_webhook").Return(`{"delivery_id":"d-1"}`, nil)

	out, err := notifications.SendWebhook.Call(env.H(), notifications.SendWebhookInput{
		WebhookID: "6f0c3f6e-0000-4000-8000-000000000001",
		EventType: "order.shipped",
		Payload:   json.RawMessage(`{"n":1}`),
	})
	if err != nil {
		t.Fatalf("SendWebhook.Call: %v", err)
	}
	if out.DeliveryID != "d-1" {
		t.Errorf("DeliveryID = %q, want the reply's d-1", out.DeliveryID)
	}

	hist := env.CallHistory()
	if len(hist) != 1 || hist[0].Service != "notifications" || hist[0].Operation != "send_webhook" {
		t.Fatalf("call history = %+v, want exactly one notifications/send_webhook call", hist)
	}
	var req map[string]json.RawMessage
	if err := json.Unmarshal([]byte(hist[0].Request), &req); err != nil {
		t.Fatalf("request %q is not a JSON object: %v", hist[0].Request, err)
	}
	var keys []string
	for k := range req {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"event_type", "payload", "webhook_id"}
	if len(keys) != len(want) || keys[0] != want[0] || keys[1] != want[1] || keys[2] != want[2] {
		t.Errorf("request keys = %v, want %v", keys, want)
	}
}

// Package notifications is a typed client for the notifications plugin's send_webhook.
//
// Hand-written, not generated: the plugin registers its function with a raw scope.Register and unexported
// types, which cmd/cleat-gen plugin-client cannot read. plugins/notifications/the_typed_client_matches_the_registration_test.go
// keeps the two in step by comparing their JSON tag names.
//
// Naming the client in a workflow is what lets `cleat build` record "notifications" as a plugin dependency
// (cleat#4526): the build reads the plugin's name from this package-level variable.
package notifications

import (
	"encoding/json"

	"github.com/cleat-team/cleat/cleat"
)

// SendWebhookInput is send_webhook's request. WebhookID must be a UUID: the plugin decodes it into a uuid.UUID,
// so a value that is not one is not caught here and fails inside the plugin at run time. It is a string here
// for the same reason the sibling clients use one, so that a workflow importing this package does not need the
// uuid package.
type SendWebhookInput struct {
	WebhookID string          `json:"webhook_id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// SendWebhookOutput is send_webhook's reply.
type SendWebhookOutput struct {
	DeliveryID string `json:"delivery_id"`
}

// SendWebhook queues a webhook delivery. The plugin records it as pending and delivers it in the background.
var SendWebhook = cleat.NewPluginFunc[SendWebhookInput, SendWebhookOutput]("notifications", "send_webhook")

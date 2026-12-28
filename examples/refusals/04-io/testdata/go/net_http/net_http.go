package net_http

import (
	"net/http"

	"github.com/cleat-team/cleat/cleat"
)

// Workflow makes an HTTP request straight from workflow code. The response is
// not recorded, so a replay would repeat the request (E005). The recorded
// route is a plugin call through the host.
func Workflow(h cleat.HostCalls) error {
	_, httpErr := http.Get("https://example.com")
	_, err := h.DurableCall("s", "op", "{}")
	if err != nil {
		return err
	}
	return httpErr
}

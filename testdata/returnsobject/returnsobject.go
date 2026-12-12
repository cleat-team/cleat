// Package returnsobject is the fixture for cleat#4526: what a Go entry point's string result becomes in the store.
//
// A Go entry's `string` result IS the result document (the generated entry hands it to completion unchanged), so
// returning JSON text once stores the object, and passing that text through json.Marshal again stores a JSON
// STRING, which decodes to text rather than to the object. ReturnsReencoded is that anti-pattern, kept so a test
// can show the difference is real and the quick start's warning is about something.
package returnsobject

import (
	"encoding/json"

	"github.com/cleat-team/cleat/cleat"
)

// ReturnsObject returns JSON text once.
//
//cleat:entry
func ReturnsObject(h cleat.HostCalls, input string) (string, error) {
	h.Log("returning an object")
	return `{"status":"ok","n":1}`, nil
}

// ReturnsReencoded passes that same text through json.Marshal again.
//
//cleat:entry
func ReturnsReencoded(h cleat.HostCalls, input string) (string, error) {
	h.Log("returning re-encoded text")
	b, err := json.Marshal(`{"status":"ok","n":1}`)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

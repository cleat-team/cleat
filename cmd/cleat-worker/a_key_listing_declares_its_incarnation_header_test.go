package main

import "testing"

// cleat#3552 S5e-1. The document declares X-Cleat-Tenant-Incarnation on GET /api/keys, as an optional
// integer header beside Cache-Control. Optional because it is absent on MySQL, on a worker that predates it
// and under an engine store as the key resolver. TestTheCoreDocumentedHeadersAreTheServedOnes checks the
// handler serves what this declares.
func TestTheKeyListingDeclaresTheIncarnationHeader(t *testing.T) {
	doc := fixtureDocument(t)
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths["/api/keys"].(map[string]any)
	op, _ := item["get"].(map[string]any)
	responses, _ := op["responses"].(map[string]any)
	// The document may spell the range as "2XX" or expand it; take whichever 2xx slot is there.
	var headers map[string]any
	for code, r := range responses {
		if len(code) > 0 && code[0] == '2' {
			slot, _ := r.(map[string]any)
			headers, _ = slot["headers"].(map[string]any)
		}
	}
	if headers == nil {
		t.Fatalf("GET /api/keys documents no 2xx headers: %v", responses)
	}
	if _, ok := headers["Cache-Control"]; !ok {
		t.Errorf("Cache-Control is no longer declared: %v", headers)
	}
	h, ok := headers[tenantIncarnationHeader].(map[string]any)
	if !ok {
		t.Fatalf("%s is not declared on GET /api/keys: %v", tenantIncarnationHeader, headers)
	}
	if schema, _ := h["schema"].(map[string]any); schema["type"] != "integer" {
		t.Errorf("%s schema = %v, want integer", tenantIncarnationHeader, h["schema"])
	}
	if req, _ := h["required"].(bool); req {
		t.Errorf("%s is declared required, but it is absent on MySQL and on an older worker", tenantIncarnationHeader)
	}
}

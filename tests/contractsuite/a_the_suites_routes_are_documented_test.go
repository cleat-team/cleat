package contractsuite

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTheSuitesRoutesAreDocumented(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			// Populate the calling tenant with a definition uploaded through HTTP.
			c, name := protocolDeploy(t, d, "contractbasic", "")
			t.Logf("Checking OpenAPI after HTTP deployment of %s", name)
			status, body := c.openapi(t)
			if status != http.StatusOK {
				t.Fatalf("OpenAPI returned HTTP %d, want 200: %s", status, body)
			}
			var doc struct {
				OpenAPI string                                `json:"openapi"`
				Paths   map[string]map[string]json.RawMessage `json:"paths"`
			}
			if err := json.Unmarshal(body, &doc); err != nil {
				t.Fatalf("decoding OpenAPI: %v", err)
			}
			if doc.OpenAPI == "" {
				t.Fatalf("OpenAPI document has no openapi version field")
			}
			for _, op := range []struct{ method, path string }{
				{"post", "/api/definitions"},
				{"get", "/api/workflows"},
				{"get", "/api/workflows/{id}"},
				{"get", "/api/workflows/{id}/query"},
				{"post", "/api/workflows/{id}/signal"},
				{"post", "/api/workflows/{id}/cancel"},
				{"get", "/api/openapi.json"},
			} {
				if raw := bytes.TrimSpace(doc.Paths[op.path][op.method]); len(raw) == 0 || raw[0] != '{' {
					t.Errorf("OpenAPI is missing %s %s", strings.ToUpper(op.method), op.path)
				}
			}
			// HTTP deployment cannot store the entry-point schemas that generate start paths.
			for path := range doc.Paths {
				if strings.HasSuffix(path, "/start") {
					t.Errorf("unexpected OpenAPI start path %q after HTTP deployment", path)
				}
			}
		})
	}
}

package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestARedeployOfANewVersionWhileARunIsInFlight(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			hardRequireDialect(t, d)
			v1 := buildGuest(t, "testdata/contractv1", 1)
			v2 := buildGuest(t, "testdata/contractv2", 2)
			w := startWorker(t, d, workerOpts{residentMaxRuns: -1})
			c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
			name := "contract-redeploy-" + randomSuffix()

			if status, version := c.deploy(t, name, v1, "1"); status != http.StatusCreated || version != "1" {
				t.Fatalf("deploy v1 returned HTTP %d and version %q, want 201 and version 1", status, version)
			}
			hardRequireOpenAPIRoutes(t, c, name)
			idV1 := hardStart(t, c, name)
			hardWaitForPhase(t, c, w, idV1, "waiting")

			if status, version := c.deploy(t, name, v2, "2"); status != http.StatusCreated || version != "2" {
				t.Fatalf("deploy v2 returned HTTP %d and version %q, want 201 and version 2", status, version)
			}
			hardSignalAndRequireVersion(t, c, w, idV1, 1)

			idV2 := hardStart(t, c, name)
			hardWaitForPhase(t, c, w, idV2, "waiting")
			hardSignalAndRequireVersion(t, c, w, idV2, 2)
		})
	}
}

func hardSignalAndRequireVersion(t *testing.T, c *client, w *workerProc, id string, want int) {
	t.Helper()
	if status := c.signal(t, id, "go", ""); status != http.StatusOK {
		t.Fatalf("signal run %s returned HTTP %d, want 200", id, status)
	}
	run := hardWaitForDone(t, c, w, id, 60*time.Second)
	if run.DefVersion != want {
		t.Fatalf("run %s def_version = %d, want %d", id, run.DefVersion, want)
	}
	var result struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal([]byte(run.Result), &result); err != nil || result.Version != want {
		t.Fatalf("run %s result = %q, want version %d (decode error: %v)", id, run.Result, want, err)
	}
}

// Check the static operations used here against the worker's published document.
func hardRequireOpenAPIRoutes(t *testing.T, c *client, name string) {
	t.Helper()
	status, body := c.openapi(t)
	if status != http.StatusOK {
		t.Fatalf("OpenAPI returned HTTP %d, want 200", status)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	decodeReply(t, status, body, &doc)
	for _, route := range []struct{ method, path string }{
		{"post", "/api/definitions"},
		{"get", "/api/workflows"},
		{"get", "/api/workflows/{id}"},
		{"get", "/api/workflows/{id}/query"},
		{"post", "/api/workflows/{id}/signal"},
	} {
		if len(doc.Paths[route.path][route.method]) == 0 {
			t.Errorf("OpenAPI missing %s %s", route.method, route.path)
		}
	}
	// HTTP deploy does not persist entry point schemas. The document should
	// omit both the dynamic template and this untyped definition's literal path.
	for _, path := range []string{"/api/workflows/{name}/start", runPath(name) + "/start"} {
		if _, ok := doc.Paths[path]; ok {
			t.Errorf("OpenAPI unexpectedly includes start path %s", path)
		}
	}
}

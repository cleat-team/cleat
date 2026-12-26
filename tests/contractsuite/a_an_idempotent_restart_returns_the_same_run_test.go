package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestAnIdempotentRestartReturnsTheSameRun(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			c, name := protocolDeploy(t, d, "contractbasic", "")
			key := "contract-idem-" + randomSuffix()
			input := map[string]string{"value": "original"}
			status, id, replay, body := c.start(t, name, input, startOpts{idempotencyKey: key})
			if status != http.StatusCreated || id == "" || replay {
				t.Fatalf("first start returned HTTP %d, id %q, replay %t, want 201 with a new id: %s", status, id, replay, body)
			}
			status, restartedID, replay, body := c.start(t, name, input, startOpts{idempotencyKey: key})
			if status != http.StatusCreated || restartedID != id || !replay {
				t.Fatalf("second start returned HTTP %d, id %q, replay %t, want 201, id %q, replay true: %s", status, restartedID, replay, id, body)
			}
			status, _, _, body = c.start(t, name, map[string]string{"value": "changed"}, startOpts{idempotencyKey: key})
			var reply struct {
				Detail string `json:"detail"`
			}
			if status != http.StatusConflict {
				t.Fatalf("changed input returned HTTP %d, want 409: %s", status, body)
			}
			if err := json.Unmarshal(body, &reply); err != nil {
				t.Fatalf("decoding idempotency conflict %q: %v", body, err)
			}
			if reply.Detail != "idempotency_key_input_mismatch" {
				t.Fatalf("changed input detail = %q, want idempotency_key_input_mismatch: %s", reply.Detail, body)
			}
		})
	}
}

func protocolDeploy(t *testing.T, d dialect, fixture, recorderURL string) (*client, string) {
	t.Helper()
	if scratchDB(t, d) == "" {
		reason := d.env + " is unset"
		if d.name == "postgres" {
			reason += " and CLEAT_TEST_DB is unset"
		}
		skipDialect(t, d, reason)
	}
	wasm := buildGuest(t, "testdata/"+fixture, 1)
	w := startWorker(t, d, workerOpts{residentMaxRuns: -1, benchSvcURL: recorderURL})
	c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
	name := fixture + "-" + randomSuffix()
	if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
		t.Fatalf("deploy %s returned HTTP %d, want 201", name, status)
	}
	return c, name
}

func protocolStart(t *testing.T, c *client, name string) string {
	t.Helper()
	status, id, _, body := c.start(t, name, map[string]string{}, startOpts{})
	if status != http.StatusCreated || id == "" {
		t.Fatalf("start %s returned HTTP %d and id %q, want 201 and an id: %s", name, status, id, body)
	}
	return id
}

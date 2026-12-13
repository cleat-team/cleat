package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestStartWorkflowAndReadItsResult(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			if scratchDB(t, d) == "" {
				reason := d.env + " is unset"
				if d.name == "postgres" {
					reason += " and CLEAT_TEST_DB is unset"
				}
				skipDialect(t, d, reason)
			}
			wasm := buildGuest(t, "testdata/contractbasic", 1)
			w := startWorker(t, d, workerOpts{residentMaxRuns: -1})
			c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
			suffix := randomSuffix()
			name := "contractbasic-" + suffix
			if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
				t.Fatalf("deploy returned HTTP %d, want 201", status)
			}
			value := "contract-" + suffix
			status, id, _, body := c.start(t, name, map[string]string{"value": value}, startOpts{})
			if status != http.StatusCreated || id == "" {
				t.Fatalf("start returned HTTP %d and id %q, want 201 and an id: %s", status, id, body)
			}
			run := c.waitForTerminal(t, id, 30*time.Second)
			if run.Status != "done" {
				t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
			}
			var result struct {
				Value string `json:"value"`
			}
			if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
				t.Fatalf("decoding result %q: %v", run.Result, err)
			}
			if result.Value != value {
				t.Fatalf("result value = %q, want %q", result.Value, value)
			}
		})
	}
}

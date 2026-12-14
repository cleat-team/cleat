package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestAChildWorkflowCompletes(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			if scratchDB(t, d) == "" {
				reason := d.env + " is unset"
				if d.name == "postgres" {
					reason += " and CLEAT_TEST_DB is unset"
				}
				skipDialect(t, d, reason)
			}
			wasm := buildGuest(t, "testdata/contractparent", 1)
			childWasm := buildGuest(t, "testdata/contractchild", 1)
			w := startWorker(t, d, workerOpts{residentMaxRuns: -1})
			c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
			suffix := randomSuffix()
			name := "contractparent-" + suffix
			childName := "contractchild-" + suffix
			if status, _ := c.deploy(t, childName, childWasm, ""); status != http.StatusCreated {
				t.Fatalf("child deploy returned HTTP %d, want 201", status)
			}
			if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
				t.Fatalf("deploy returned HTTP %d, want 201", status)
			}
			value := "child-result-" + suffix
			status, id, _, body := c.start(t, name, map[string]string{"child_name": childName, "value": value}, startOpts{})
			if status != http.StatusCreated || id == "" {
				t.Fatalf("start returned HTTP %d and id %q, want 201 and an id: %s", status, id, body)
			}
			run := c.waitForTerminal(t, id, 60*time.Second)
			if run.Status != "done" {
				t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
			}
			var result map[string]string
			if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
				t.Fatalf("decoding child result %q: %v", run.Result, err)
			}
			if len(result) != 1 || result["value"] != value {
				t.Fatalf("child result = %s, want exactly one field value=%q", run.Result, value)
			}
		})
	}
}

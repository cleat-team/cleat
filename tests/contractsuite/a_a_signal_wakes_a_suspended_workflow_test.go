package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestASignalWakesASuspendedWorkflow(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			if scratchDB(t, d) == "" {
				reason := d.env + " is unset"
				if d.name == "postgres" {
					reason += " and CLEAT_TEST_DB is unset"
				}
				skipDialect(t, d, reason)
			}
			wasm := buildGuest(t, "testdata/contractsignal", 1)
			// Disable residency so the signal wait goes through suspension.
			w := startWorker(t, d, workerOpts{residentMaxRuns: 0})
			c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
			suffix := randomSuffix()
			name := "contractsignal-" + suffix
			if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
				t.Fatalf("deploy returned HTTP %d, want 201", status)
			}
			status, id, _, body := c.start(t, name, map[string]string{}, startOpts{})
			if status != http.StatusCreated || id == "" {
				t.Fatalf("start returned HTTP %d and id %q, want 201 and an id: %s", status, id, body)
			}
			lifecycleWaitForPhase(t, c, id, "waiting")
			if status, run := c.get(t, id); status != http.StatusOK || run.Status != "ready" {
				t.Fatalf("get run %s before signal returned HTTP %d and status %q, want 200 and ready\n%s", id, status, run.Status, c.logs())
			}
			if status := c.signal(t, id, "go", "ping"); status != http.StatusOK {
				t.Fatalf("signal returned HTTP %d, want 200", status)
			}
			run := c.waitForTerminal(t, id, 60*time.Second)
			if run.Status != "done" {
				t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
			}
			var result struct {
				Name     string `json:"name"`
				Payload  string `json:"payload"`
				TimedOut bool   `json:"timed_out"`
			}
			if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
				t.Fatalf("decoding signal result %q: %v", run.Result, err)
			}
			if result.Payload != "ping" {
				t.Fatalf("signal payload = %q, want %q", result.Payload, "ping")
			}
			if result.Name != "go" || result.TimedOut {
				t.Fatalf("signal result = %+v, want go delivered before timeout", result)
			}
		})
	}
}

// With residency disabled, the suspension publishes phase as query state.
func lifecycleWaitForPhase(t *testing.T, c *client, runID, want string) {
	t.Helper()
	const budget = 30 * time.Second
	deadline := time.NewTimer(budget)
	defer deadline.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		status, value := c.query(t, runID, "phase")
		if status == http.StatusOK && value == want {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("run %s never published phase=%q within %s (last HTTP %d, value %q)\n%s",
				runID, want, budget, status, value, c.logs())
		case <-tick.C:
		}
	}
}

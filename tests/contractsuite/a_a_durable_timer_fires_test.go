package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestADurableTimerFires(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			if scratchDB(t, d) == "" {
				reason := d.env + " is unset"
				if d.name == "postgres" {
					reason += " and CLEAT_TEST_DB is unset"
				}
				skipDialect(t, d, reason)
			}
			wasm := buildGuest(t, "testdata/contracttimer", 1)
			w := startWorker(t, d, workerOpts{residentMaxRuns: -1})
			c := newClientForWorker(t, w.apiURL(""), mintKey(t, d, defaultTenantUUID), w)
			suffix := randomSuffix()
			name := "contracttimer-" + suffix
			if status, _ := c.deploy(t, name, wasm, ""); status != http.StatusCreated {
				t.Fatalf("deploy returned HTTP %d, want 201", status)
			}
			status, id, _, body := c.start(t, name, map[string]string{}, startOpts{})
			if status != http.StatusCreated || id == "" {
				t.Fatalf("start returned HTTP %d and id %q, want 201 and an id: %s", status, id, body)
			}
			run := c.waitForTerminal(t, id, 60*time.Second)
			if run.Status != "done" {
				t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
			}
			var result struct {
				BeforeMs int64 `json:"before_ms"`
				AfterMs  int64 `json:"after_ms"`
			}
			if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
				t.Fatalf("decoding timer result %q: %v", run.Result, err)
			}
			if result.BeforeMs <= 0 {
				t.Fatalf("virtual time before sleep = %d ms, want a positive timestamp", result.BeforeMs)
			}
			const minDeltaMs = 2000
			if delta := result.AfterMs - result.BeforeMs; delta < minDeltaMs {
				t.Fatalf("virtual time delta = %d ms (%d to %d), want at least %d ms", delta, result.BeforeMs, result.AfterMs, minDeltaMs)
			}
		})
	}
}

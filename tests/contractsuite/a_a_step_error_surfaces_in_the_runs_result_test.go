package contractsuite

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAStepErrorSurfacesInTheRunsResult(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			r := newRecorder(t)
			text := "contractfail-refused-" + randomSuffix()
			r.setOp("Fail", http.StatusBadRequest, text)
			c, name := protocolDeploy(t, d, "contractfail", r.url())
			id := protocolStart(t, c, name)
			run := c.waitForTerminal(t, id, 30*time.Second)
			if run.Status != "failed" {
				t.Fatalf("run %s settled as %q, want failed: %s\n%s", id, run.Status, run.Error, c.logs())
			}
			if !strings.Contains(run.Error, text) {
				t.Fatalf("run %s error = %q, want it to contain %q", id, run.Error, text)
			}
			if count := r.count("contract", "Fail"); count != 1 {
				t.Fatalf("recorder received %d contract.Fail calls, want 1", count)
			}
		})
	}
}

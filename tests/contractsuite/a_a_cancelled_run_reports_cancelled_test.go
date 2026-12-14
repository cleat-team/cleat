package contractsuite

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestACancelledRunReportsCancelled(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			c, name := protocolDeploy(t, d, "contractcancel", "")

			cooperative := protocolStart(t, c, name)
			protocolWaitForPhase(t, c, cooperative, "waiting")
			protocolCancel(t, c, cooperative, false, http.StatusOK, "cancellation_requested")
			// The request flag persists even if the fixture has already settled.
			if status, run := c.get(t, cooperative); status != http.StatusOK || !run.CancellationRequested {
				t.Fatalf("cooperative run %s returned HTTP %d, cancellation_requested=%t, want 200 and true", cooperative, status, run.CancellationRequested)
			}
			run := c.waitForTerminal(t, cooperative, 30*time.Second)
			if run.Status != "done" {
				t.Fatalf("cooperative run %s settled as %q, want done: %s", cooperative, run.Status, run.Error)
			}
			var result map[string]bool
			if err := json.Unmarshal([]byte(run.Result), &result); err != nil {
				t.Fatalf("decoding cooperative result %q: %v", run.Result, err)
			}
			if len(result) != 1 || !result["cancelled"] {
				t.Fatalf("cooperative result = %s, want {\"cancelled\":true}", run.Result)
			}
			protocolCancel(t, c, cooperative, false, http.StatusConflict, "state_conflict")

			preemptive := protocolStart(t, c, name)
			protocolWaitForPhase(t, c, preemptive, "waiting")
			protocolCancel(t, c, preemptive, true, http.StatusOK, "cancelled")
			run = c.waitForTerminal(t, preemptive, 30*time.Second)
			if run.Status != "cancelled" {
				t.Fatalf("preemptive run %s settled as %q, want cancelled: %s", preemptive, run.Status, run.Error)
			}
			protocolCancel(t, c, preemptive, false, http.StatusConflict, "state_conflict")
			protocolCancel(t, c, preemptive, true, http.StatusConflict, "state_conflict")
			if status, run := c.get(t, preemptive); status != http.StatusOK || run.Status != "cancelled" {
				t.Fatalf("preemptive run %s after refusals returned HTTP %d and status %q, want 200 and cancelled", preemptive, status, run.Status)
			}
		})
	}
}

func protocolWaitForPhase(t *testing.T, c *client, id, want string) {
	t.Helper()
	const budget = 15 * time.Second
	deadline := time.Now().Add(budget)
	for {
		status, value := c.query(t, id, "phase")
		if status == http.StatusOK && value == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("run %s did not publish phase %q in %s, last query returned HTTP %d and %q\n%s", id, want, budget, status, value, c.logs())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func protocolCancel(t *testing.T, c *client, id string, preemptive bool, wantHTTP int, wantValue string) {
	t.Helper()
	input := map[string]any{"reason": "contract cancellation"}
	if preemptive {
		input["preemptive"] = true
	}
	status, body := c.do(t, http.MethodPost, runPath(id)+"/cancel", input, "")
	if status != wantHTTP {
		t.Fatalf("cancel %s (preemptive=%t) returned HTTP %d, want %d: %s", id, preemptive, status, wantHTTP, body)
	}
	var reply struct {
		Status string `json:"status"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatalf("decoding cancel response %q: %v", body, err)
	}
	field, value := "status", reply.Status
	if status == http.StatusConflict {
		field, value = "detail", reply.Detail
	}
	if value != wantValue {
		t.Fatalf("cancel %s (preemptive=%t) returned %s %q, want %q: %s", id, preemptive, field, value, wantValue, body)
	}
}

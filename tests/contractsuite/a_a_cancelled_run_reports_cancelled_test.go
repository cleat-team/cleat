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
			protocolWaitForPhase(t, c, cooperative, "cancel_observed")
			// The fixture has seen the request and cannot finalize until released, so one
			// read must show the stored request on a run that has not settled.
			status, open := c.get(t, cooperative)
			if status != http.StatusOK || !open.CancellationRequested || protocolSettled(open.Status) {
				t.Fatalf("cooperative run %s read HTTP %d, status %q, cancellation_requested=%t, want 200, an open status and true\n%s", cooperative, status, open.Status, open.CancellationRequested, c.logs())
			}
			t.Logf("cooperative cancel stored on an open run: status %q, cancellation_requested=true", open.Status)
			if s := c.signal(t, cooperative, "release", "{}"); s != http.StatusOK {
				t.Fatalf("release signal to %s returned HTTP %d, want 200", cooperative, s)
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
			protocolHoldStatus(t, c, preemptive, "cancelled", 2500*time.Millisecond)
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

// protocolSettled mirrors waitForTerminal's settled set (engine/status_vocabulary.go isSettledStatus).
func protocolSettled(status string) bool {
	switch status {
	case "done", "failed", "dead_lettered", "terminated", "cancelled":
		return true
	}
	return false
}

// protocolHoldStatus fails on the first read in the window whose status is not want.
func protocolHoldStatus(t *testing.T, c *client, id, want string, window time.Duration) {
	t.Helper()
	deadline := time.Now().Add(window)
	reads := 0
	for {
		status, run := c.get(t, id)
		reads++
		if status != http.StatusOK || run.Status != want {
			t.Fatalf("run %s read HTTP %d status %q on read %d of the %s hold, want 200 and %q\n%s",
				id, status, run.Status, reads, window, want, c.logs())
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

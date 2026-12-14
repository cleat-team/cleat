package contractsuite

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func hardRequireDialect(t *testing.T, d dialect) {
	t.Helper()
	if scratchDB(t, d) != "" {
		return
	}
	reason := d.env + " is unset"
	if d.name == "postgres" {
		reason += " and CLEAT_TEST_DB is unset"
	}
	skipDialect(t, d, reason)
}

func hardWaitForPhase(t *testing.T, c *client, w *workerProc, id, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	path := runPath(id) + "/query?key=phase"
	for {
		status, body, err := c.request(t, ctx, http.MethodGet, path, nil, "")
		var reply struct {
			Value string `json:"value"`
		}
		if err == nil && status == http.StatusOK {
			decodeReply(t, status, body, &reply)
			if reply.Value == want {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("run %s did not publish phase %q within 30s: last HTTP %d: %s (request error: %v)\n%s",
				id, want, status, body, err, w.logTail(40))
		case <-tick.C:
		}
	}
}

func hardStart(t *testing.T, c *client, name string) string {
	t.Helper()
	status, id, _, body := c.start(t, name, map[string]string{"value": name}, startOpts{})
	if status != http.StatusCreated || id == "" {
		t.Fatalf("start %s returned HTTP %d and id %q, want 201 and an id: %s", name, status, id, body)
	}
	return id
}

func hardWaitForDone(t *testing.T, c *client, w *workerProc, id string, budget time.Duration) runWire {
	t.Helper()
	run := c.waitForTerminal(t, id, budget)
	if run.Status != "done" {
		t.Fatalf("run %s settled as %q, want done: %s (%s)\n%s", id, run.Status, run.Error, run.ErrorCode, w.logTail(40))
	}
	return run
}

type hardKillCase struct {
	name            string
	residentMaxRuns int      // workerOpts.residentMaxRuns for both workers
	argsA, argsB    []string // workerOpts.extraArgs for worker A and worker B
	wantHeld        bool     // A must log the hold-admitted record for this run before the kill
	wantPreKill     string   // run status just before the kill
	wantReclaims    int64    // reclaim_count once the run is done
}

var hardKillCases = []hardKillCase{
	{name: "released", residentMaxRuns: 0, wantPreKill: "ready", wantReclaims: 0},
	{name: "held", residentMaxRuns: -1,
		argsA:    []string{"--held-reclaim-after=-1s", "--resident-window-floor=20s", "--log-level=debug"},
		argsB:    []string{"--held-reclaim-after=-1s"},
		wantHeld: true, wantPreKill: "running", wantReclaims: 1},
}

// hardHoldAdmittedMsg is the worker's debug record from the HoldAdmitted hook
// (cmd/cleat-worker/setup.go, holdAdmittedFor). It is logged only after the run is in the resident set.
const hardHoldAdmittedMsg = "held run released its executing slot"

// hardHoldAdmitted reports whether w's captured log holds hardHoldAdmittedMsg for workflow id.
func hardHoldAdmitted(w *workerProc, id string) bool {
	for _, line := range strings.Split(w.logTail(1<<20), "\n") {
		var rec struct {
			Msg        string `json:"msg"`
			WorkflowID string `json:"workflow_id"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if rec.Msg == hardHoldAdmittedMsg && rec.WorkflowID == id {
			return true
		}
	}
	return false
}

// hardWaitForHoldAdmitted polls hardHoldAdmitted every 50ms for up to `within`.
func hardWaitForHoldAdmitted(t *testing.T, w *workerProc, id string, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if hardHoldAdmitted(w, id) {
			return
		}
		select {
		case <-w.exited:
			t.Fatalf("run %s: worker A exited before logging %q\n%s", id, hardHoldAdmittedMsg, w.logTail(60))
		case <-deadline:
			t.Fatalf("run %s: worker A never logged %q for this run within %s, so the hold was not admitted (refused: window, memory pressure (ResidencyConfig.Pressure), limits or code cache) and a kill now would not test a held run\n%s",
				id, hardHoldAdmittedMsg, within, w.logTail(60))
		case <-tick.C:
		}
	}
}

// hardReclaimCount reads the database tier's reclaim_count (non-contract; see README).
func hardReclaimCount(t *testing.T, c *client, id string) int64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	status, body, err := c.request(t, ctx, http.MethodGet, runPath(id), nil, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET run %s: HTTP %d, error %v: %s", id, status, err, body)
	}
	var reply struct {
		ReclaimCount *int64 `json:"reclaim_count"`
	}
	decodeReply(t, status, body, &reply)
	if reply.ReclaimCount == nil {
		t.Fatalf("the worker did not report reclaim_count, which scenario 5 reads to tell a reclaim from a due claim: %s", body)
	}
	return *reply.ReclaimCount
}

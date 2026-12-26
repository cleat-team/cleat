package contractsuite

import (
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestAWorkerKilledMidRunCompletesExactlyOnceElsewhere(t *testing.T) {
	for _, d := range contractDialects {
		t.Run(d.name, func(t *testing.T) {
			hardRequireDialect(t, d)
			wasm := buildGuest(t, "testdata/contractcrash", 1)
			for _, c := range hardKillCases {
				t.Run(c.name, func(t *testing.T) { hardKillCaseRun(t, d, wasm, c) })
			}
		})
	}
}

func hardKillCaseRun(t *testing.T, d dialect, wasm string, c hardKillCase) {
	rec := newRecorder(t)
	a := startWorker(t, d, workerOpts{residentMaxRuns: c.residentMaxRuns, benchSvcURL: rec.url(), extraArgs: c.argsA})
	key := mintKey(t, d, defaultTenantUUID)
	ca := newClientForWorker(t, a.apiURL(""), key, a)
	name := "contractcrash-" + randomSuffix()
	if status, _ := ca.deploy(t, name, wasm, ""); status != http.StatusCreated {
		t.Fatalf("deploy returned HTTP %d, want 201", status)
	}
	id := hardStart(t, ca, name)
	hardWaitForPhase(t, ca, a, id, "sleeping")

	if c.wantHeld {
		hardWaitForHoldAdmitted(t, a, id, 15*time.Second)
	}
	// Poll for the pre-kill status rather than sampling once after a fixed
	// delay (cleat#5017 review): seeing phase "sleeping" does not prove the
	// suspension write has landed, and a fixed sleep flakes on a loaded
	// runner. Both cases poll: "ready" for a released run, "running" for a
	// held one; the deadline is the same 15s the hold wait uses.
	var preStatus int
	var preRun runWire
	deadline := time.Now().Add(15 * time.Second)
	for {
		preStatus, preRun = ca.get(t, id)
		if preStatus == http.StatusOK && preRun.Status == c.wantPreKill {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("before kill: run %s returned HTTP %d and status %q, want 200 and %q within 15s (ready = the run released its worker (residency off, or a refused hold); running = still assigned)\n%s",
				id, preStatus, preRun.Status, c.wantPreKill, a.logTail(40))
		}
		time.Sleep(200 * time.Millisecond)
	}
	if countA, countB := rec.count("recorder", "A"), rec.count("recorder", "B"); countA != 1 || countB != 0 {
		t.Fatalf("before kill: recorder counts A=%d B=%d, want A=1 B=0", countA, countB)
	}
	if err := a.kill(); err != nil {
		t.Fatalf("kill worker A: %v", err)
	}
	var exitErr *exec.ExitError
	if !errors.As(a.exitErr, &exitErr) || exitErr.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("worker A exit = %v, want SIGKILL", a.exitErr)
	}
	if count := rec.count("recorder", "B"); count != 0 {
		t.Fatalf("after killing worker A: recorder B=%d, want 0 before worker B starts", count)
	}

	b := startWorker(t, d, workerOpts{residentMaxRuns: c.residentMaxRuns, benchSvcURL: rec.url(), extraArgs: c.argsB})
	cb := newClientForWorker(t, b.apiURL(""), key, b)
	run := hardWaitForDone(t, cb, b, id, 150*time.Second)
	var result struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal([]byte(run.Result), &result); err != nil || result.Status != "completed" {
		t.Fatalf("run %s result = %q, want status completed (decode error: %v)", id, run.Result, err)
	}
	if countA, countB := rec.count("recorder", "A"), rec.count("recorder", "B"); countA != 1 || countB != 1 {
		t.Fatalf("after recovery: recorder counts A=%d B=%d, want A=1 B=1", countA, countB)
	}
	if got := hardReclaimCount(t, cb, id); got != c.wantReclaims {
		t.Fatalf("run %s (%s): reclaim_count = %d, want %d: a run held on a killed worker is recovered only by a reclaim, a released one by a due claim",
			id, c.name, got, c.wantReclaims)
	}
}

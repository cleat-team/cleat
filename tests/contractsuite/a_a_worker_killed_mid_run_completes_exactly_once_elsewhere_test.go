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
	} else {
		// Settle time for the status read below.
		time.Sleep(time.Second)
	}
	if status, run := ca.get(t, id); status != http.StatusOK || run.Status != c.wantPreKill {
		t.Fatalf("before kill: run %s returned HTTP %d and status %q, want 200 and %q (ready = the run released its worker (residency off, or a refused hold); running = still assigned)\n%s",
			id, status, run.Status, c.wantPreKill, a.logTail(40))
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

//go:build chaos

package chaos

import (
	"fmt"
	"testing"
	"time"
)

// cleat#4311, held at pull-request time (cleat#4476). A worker at its --concurrency limit slept a whole --poll in the dispatch loop, and nothing could end that sleep, so a slot freed a
// moment after it began went unused until the tick: on a --concurrency 1 worker a suspended run's resume waited for it.
//
// The timing row beside this one (TestAWorkerAtItsConcurrencyLimitResumesASignalWaitWithoutWaitingForItsPollTickOnPostgres) measures HOW MUCH sooner, against a 500 ms poll, and so lives
// behind the `timing` tag and runs only in the scheduled sweep. This asks only WHETHER: a real worker binary on a real PostgreSQL, residency OFF (so the wait suspends and a signal
// redispatches the run), --concurrency 1 and --poll 1h. If the at-capacity wait is a plain sleep, the run's resume waits for an hour and the signal below is never acted on inside the
// budget; if a freed slot wakes the loop, the resume is a few hundred milliseconds. The budget is 30 s against a 3600 s tick, a margin of 120x that only runs one way, so a slow runner
// cannot turn a working worker red: the only way to miss it is for the wake to be missing. (A slow runner can still make the FIRST step slow, which is why the park wait has its own,
// longer budget and reports UNMEASURED, not a verdict, when it is not met.)
//
// WHAT THIS DOES NOT SHOW: how much faster (that is the timing row), MySQL and SQL Server (no NOTIFY, so their resume is poll-bound by design), or a worker with several busy slots.
const (
	atLimitWakePoll   = time.Hour
	atLimitWakeBudget = 30 * time.Second
	atLimitParkBudget = 120 * time.Second // how long the run may take to reach its park: the first run on a fresh worker compiles the module
)

func TestAWorkerAtItsConcurrencyLimitWakesForAFreedSlotWithAnHourlyPollOnPostgres(t *testing.T) {
	env := newEnv(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	queue := "chaos-atlimit-wake-" + suffix
	addr := freeLoopbackAddr(t)
	deploy(t, env.db, env.wasm, queue)
	sc := scenario{"await_signal_then_call", []op{{Op: "call", Name: "A"}, {Op: "await_signal", Name: "go", Ms: 120000, Hit: "HIT", Miss: "MISS"}, {Op: "call", Name: "B"}}, nil}

	// The run is seeded BEFORE the worker starts. startRun inserts the row without a NOTIFY, and with --poll 1h a worker whose first claim pass ran before the insert committed would find
	// nothing and sleep the whole hour, so the park wait below would end UNMEASURED for a reason that has nothing to do with the wake under test. Seeded first, the first claim pass finds it.
	run := "chaos-atlimit-wake-" + suffix
	startRun(t, env.db, run, scriptInput(run, sc), queue)
	startWorker(t, env.bin, queue, env.svc.srv.URL, "--api-addr", addr, "--resident-max-runs", "0", "--poll", atLimitWakePoll.String(), "--concurrency", "1")
	key := apiKey(t, env.bin)

	// The run is parked and the worker holds nothing: its first step (A) has been served, and the store says it is asleep. The first run on a fresh worker compiles the module, hence the
	// generous budget; missing it is UNMEASURED.
	asleep, detail := false, ""
	for deadline := time.Now().Add(atLimitParkBudget); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		sawA := false
		for _, r := range env.svc.requestsOf(run) {
			if r.Op == "A" && !r.Failed {
				sawA = true
			}
		}
		if !sawA {
			continue
		}
		n, ok := residentRuns(addr)
		parked := parkedNow(env.db, run)
		asleep = ok && n == 0 && parked
		detail = fmt.Sprintf("cleat_resident_runs=%v (readable=%v) parked in the store=%v", n, ok, parked)
		if asleep {
			break
		}
	}
	if !asleep {
		t.Fatalf("UNMEASURED: the run was never parked with the worker holding nothing (%s)", detail)
	}

	t0 := time.Now()
	if err := signalOverHTTP(addr, key, run, "go"); err != nil {
		t.Fatalf("UNMEASURED: delivering the signal: %v", err)
	}
	var at time.Time
	for time.Now().Before(t0.Add(atLimitWakeBudget)) && at.IsZero() {
		for _, r := range env.svc.requestsOf(run) {
			if r.Op == "HIT" && !r.Failed {
				at = r.At
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if at.IsZero() {
		t.Fatalf("the guest's next step (HIT) did not arrive within %s of the signal on a --concurrency 1 worker with --poll %s: the dispatch loop's at-capacity wait is not woken when a slot is freed, so the "+
			"resume is waiting for the poll tick (cleat#4311)", atLimitWakeBudget, atLimitWakePoll)
	}
	t.Logf("a signal's commit to the guest's next step on a --concurrency 1 worker with --poll %s: %s (budget %s)", atLimitWakePoll, at.Sub(t0).Round(time.Millisecond), atLimitWakeBudget)
}

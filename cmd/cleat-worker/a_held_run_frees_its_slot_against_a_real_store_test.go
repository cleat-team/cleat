package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4684, T3: runs held through a long sleep do not occupy --concurrency slots, against a real store and a real guest. Concurrency is 4; four runs of a guest that
// sleeps for ten minutes are held; then 100 quick runs of the same tenant must ALL complete while the four are still held. The test is causal and compares no time across builds:
// it fails if any held run wakes first (their sleep is far longer than the quick runs take), and the known positive is the old behaviour, under which none of the 100 completes
// because the four held runs occupy every slot.
//
// The dispatch loop is upstream of the store, so the three dialects check that the held-run bookkeeping does not depend on the store, not three different gates. The subtests call
// testutil.TestDB, which skips a dialect whose DSN is not set.
func TestAHeldRunFreesItsSlotAgainstARealStore(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		dialect := dialect
		t.Run(string(dialect), func(t *testing.T) {
			db := testutil.TestDB(t, dialect)
			store := openHeldSlotStore(t, dialect, db)
			elapsed := runHeldSlotScenario(t, db, store, true)
			t.Logf("MEASURED %s: 100 quick runs completed in %s with 4 runs held (residency on)", dialect, elapsed.Round(time.Millisecond))
		})
	}
}

func openHeldSlotStore(t *testing.T, dialect testutil.Dialect, db *sql.DB) engine.WorkflowStore {
	t.Helper()
	switch dialect {
	case testutil.DialectPostgres:
		return engine.NewPostgresStore(db)
	case testutil.DialectMySQL:
		return engine.NewMySQLStore(db)
	default:
		// A plain pool sets no SESSION_CONTEXT on SQL Server, so the store comes from the factory (see a_purged_awaiter_unregisters_across_dialects_test.go).
		store, closer, err := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL")).OpenStore(context.Background(), engine.DefaultTenantUUID)
		if err != nil {
			t.Fatalf("opening the SQL Server store: %v", err)
		}
		t.Cleanup(func() { _ = closer.Close() })
		return store
	}
}

// runHeldSlotScenario runs the scenario and returns how long the 100 quick runs took once the four were held. residency=false is the control the PR body measures (the same
// scenario with every sleep suspending): it is not asserted here, only timed, because with residency off the four runs are not held and the assertion about them does not apply.
func runHeldSlotScenario(t *testing.T, db *sql.DB, store engine.WorkflowStore, residency bool) time.Duration {
	t.Helper()
	const concurrency, quick = 4, 100
	ctx := context.Background()

	wasmBytes := buildResidentSleepFixture(t)
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	suffix := time.Now().UnixNano()
	defName := fmt.Sprintf("held-slot-%d", suffix)
	if err := store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	start := func(id, entry, n string) {
		t.Helper()
		in := json.RawMessage(fmt.Sprintf(`{"__entry_point":%q,"n":%s}`, entry, n))
		if _, _, err := store.StartNewRun(ctx, id, defName, meta.WorkflowVersion, in, "", engine.DefaultTenantUUID, 0); err != nil {
			t.Fatalf("StartNewRun %s: %v", id, err)
		}
	}

	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, db, store, logs)
	w.id = fmt.Sprintf("held-slot-worker-%d", suffix)
	w.concurrency = concurrency
	w.memoryController = NewMemoryController(NewMemoryMonitor(5*time.Second), store, w.id, concurrency, 1<<40, 1<<40)
	w.slotFreedCh = newSlotFreedChannel()
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	if residency {
		cfg := engine.DefaultResidencyConfig()
		cfg.MaxRuns = 8
		cfg.WindowFloor, cfg.WindowCap = 15*time.Minute, 15*time.Minute
		set, err := engine.NewResidentSet(cfg)
		if err != nil {
			t.Fatalf("NewResidentSet: %v", err)
		}
		w.resident = set
	}

	var heldIDs []string
	for i := 0; i < concurrency; i++ {
		id := fmt.Sprintf("held-slot-%d-held-%d", suffix, i)
		heldIDs = append(heldIDs, id)
		start(id, "SleepMsThenCall", "600000")
	}
	w.wg.Add(1)
	loopDone := make(chan struct{})
	go func() { w.dispatchLoop(); close(loopDone) }()
	t.Cleanup(func() {
		// Drain sends the held runs back (they suspend); terminate them so no ready run outlives the test in a shared database, then stop the loop.
		w.resident.Drain()
		for _, id := range heldIDs {
			_ = store.TerminateWorkflow(ctx, id, "held-slot test cleanup")
		}
		w.cancel()
		select {
		case <-loopDone:
		case <-time.After(60 * time.Second):
			t.Errorf("the dispatch loop did not stop\n%s", dumpGoroutines())
		}
		// The 100 quick runs and the terminated held runs are completed rows in the shared default tenant. Leaving them made the next test in this package that purges completed workflows (TestPurgedAwaiterUnregistersAcrossDialects, on MySQL) delete 105 rows where it expected 1. Purge them here, once the loop has stopped and nothing is writing.
		if _, err := store.DeleteCompletedWorkflows(ctx, time.Now()); err != nil {
			t.Logf("cleanup: DeleteCompletedWorkflows: %v", err)
		}
	})

	if residency {
		deadline := time.Now().Add(120 * time.Second)
		for w.resident.Len() < concurrency {
			if time.Now().After(deadline) {
				t.Fatalf("UNMEASURED: only %d of %d runs were held after 120s, so the scenario never reached its starting state\nworker logs:\n%s", w.resident.Len(), concurrency, logs.String())
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	began := time.Now()
	var quickIDs []string
	for i := 0; i < quick; i++ {
		id := fmt.Sprintf("held-slot-%d-quick-%d", suffix, i)
		quickIDs = append(quickIDs, id)
		start(id, "SpinOnly", "0")
	}
	deadline := time.Now().Add(180 * time.Second)
	done := 0
	for done < quick {
		done = 0
		for _, id := range quickIDs {
			if statusOf(t, ctx, store, id) == "done" {
				done++
			}
		}
		if done == quick {
			break
		}
		if time.Now().After(deadline) {
			heldNow := 0
			if w.resident != nil {
				heldNow = w.resident.Len()
			}
			t.Fatalf("completed %d of %d quick runs in 180s while %d runs were held (residency=%v)\nworker logs:\n%s", done, quick, heldNow, residency, logs.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
	elapsed := time.Since(began)

	if residency {
		if n := w.resident.Len(); n != concurrency {
			t.Errorf("%d runs are held after the quick runs finished, want %d: a held run woke first, so the test did not measure what it claims", n, concurrency)
		}
		for _, id := range heldIDs {
			if st := statusOf(t, ctx, store, id); st != "running" {
				t.Errorf("held run %s has status %q, want running (held, not woken or finished)", id, st)
			}
		}
	}
	return elapsed
}

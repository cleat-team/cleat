//go:build heldmeasure

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4684, row R2: tenant A's runs are HELD (10 of them, --concurrency 10), and tenant B's runs are the probes. The held runs wait for a signal that never comes, inside the
// residency window. The control (no_held) is the same worker and probes with no run held. Build tag heldmeasure; it fails, not skips, when CLEAT_TEST_POSTGRES is unset. It uses
// only symbols that exist on the parent of the #4684 fix, so the same file runs there as the known positive.

func TestHeldRunsOfOneTenantLeaveAnotherTenantsRunsAlonePostgres(t *testing.T) {
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" {
		t.Fatal("CLEAT_TEST_POSTGRES is not set: a measurement that was asked for must not skip")
	}
	for i, mode := range []string{"held", "no_held"} {
		mode, i := mode, i
		t.Run(mode, func(t *testing.T) { htRun(t, mode, i) })
	}
}

func htRun(t *testing.T, mode string, idx int) {
	ctx := context.Background()
	const conc, nHeld, nProbe = 10, 10, 20
	tenantA := fmt.Sprintf("aaaa4684-0000-4000-8000-00000000000%d", idx+1)
	tenantB := fmt.Sprintf("bbbb4684-0000-4000-8000-00000000000%d", idx+1)

	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		fmt.Fprint(rw, `{"ok":true}`)
	}))
	defer srv.Close()
	old := *benchSvcURL
	*benchSvcURL = srv.URL
	defer func() { *benchSvcURL = old }()

	owner := testutil.SuiteTestDB(t, "cleat_worker_heldtenants")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, owner)
	rig := postgresHBRig(t, owner, rlsDB, true, tenantA)
	rig.register(t, tenantA)
	rig.register(t, tenantB)

	wasmBytes := buildResidentSleepFixture(t)
	meta, err := wasm.ReadMetadata(wasmBytes)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	defName := fmt.Sprintf("held-tenants-%s-%d", mode, time.Now().UnixNano())
	stores := map[string]engine.WorkflowStore{}
	for _, tn := range []string{tenantA, tenantB} {
		st, closer, err := rig.factory.OpenStore(ctx, tn, "default")
		if err != nil {
			t.Fatalf("opening the store of %s: %v", tn, err)
		}
		defer closer.Close()
		if err := st.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: defName, Version: meta.WorkflowVersion, WASMBytes: wasmBytes, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion}); err != nil {
			t.Fatalf("DeployWorkflowDef for %s: %v", tn, err)
		}
		stores[tn] = st
	}
	start := func(tn, id, entry, n string) {
		t.Helper()
		in := json.RawMessage(fmt.Sprintf(`{"__entry_point":%q,"n":%s}`, entry, n))
		if _, _, err := stores[tn].StartNewRun(ctx, id, defName, meta.WorkflowVersion, in, "", tn, 0); err != nil {
			t.Fatalf("StartNewRun %s: %v", id, err)
		}
	}

	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, rig.db, rig.ownStore, logs)
	w.id = fmt.Sprintf("held-tenants-%s-%d", mode, time.Now().UnixNano())
	w.storeTenantID = engine.DefaultTenantUUID
	w.storeFactory = rig.factory
	w.claimAcrossTenants = true
	w.concurrency = conc
	w.memoryController = NewMemoryController(NewMemoryMonitor(5*time.Second), rig.ownStore, w.id, conc, 1<<40, 1<<40)
	w.slotFreedCh = newSlotFreedChannel()
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	seedRecentlyConfirmedHealthy(w)
	cfg := engine.DefaultResidencyConfig()
	cfg.MaxRuns = 32
	cfg.WindowFloor, cfg.WindowCap = 15*time.Minute, 15*time.Minute
	set, err := engine.NewResidentSet(cfg)
	if err != nil {
		t.Fatalf("NewResidentSet: %v", err)
	}
	w.resident = set

	var heldIDs []string
	w.wg.Add(1)
	loopDone := make(chan struct{})
	go func() { w.dispatchLoop(); close(loopDone) }()
	t.Cleanup(func() {
		w.resident.Drain()
		for _, id := range heldIDs {
			_ = stores[tenantA].TerminateWorkflow(ctx, id, "held tenants measurement cleanup")
		}
		w.cancel()
		select {
		case <-loopDone:
		case <-time.After(15 * time.Second):
			t.Errorf("the dispatch loop did not stop")
		}
	})

	waitDone := func(tn, id string, bound time.Duration) (time.Duration, bool) {
		began := time.Now()
		for time.Since(began) < bound {
			if wf, err := stores[tn].GetWorkflowByID(ctx, id); err == nil && wf != nil && wf.Status == "done" {
				return time.Since(began), true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return time.Since(began), false
	}
	// Warm-up: compile both tenants' modules before anything is held.
	for i, tn := range []string{tenantB, tenantA} {
		id := fmt.Sprintf("ht-%s-%d-warm-%d", mode, idx, i)
		start(tn, id, "SpinOnly", "0")
		if _, ok := waitDone(tn, id, 30*time.Second); !ok {
			t.Fatalf("UNMEASURED: the warm-up run of %s was not done in 30s (logs:\n%s)", tn, logs.String())
		}
	}

	held := 0
	if mode == "held" {
		for i := 0; i < nHeld; i++ {
			id := fmt.Sprintf("ht-%s-%d-held-%d", mode, idx, i)
			heldIDs = append(heldIDs, id)
			start(tenantA, id, "AwaitGoThenCall", "600000")
		}
		for deadline := time.Now().Add(30 * time.Second); w.resident.Len() < conc; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("UNMEASURED: %d of %d runs of tenant A were held after 30s, want %d (logs:\n%s)", w.resident.Len(), nHeld, conc, logs.String())
			}
		}
		held = w.resident.Len()
	}

	var lat []float64
	for i := 0; i < nProbe; i++ {
		id := fmt.Sprintf("ht-%s-%d-probe-%d", mode, idx, i)
		start(tenantB, id, "SpinOnly", "0")
		d, ok := waitDone(tenantB, id, 15*time.Second)
		if !ok {
			t.Fatalf("probe %d of %d in tenant B not done in 15s while %d runs of tenant A were held at --concurrency %d (logs:\n%s)", i+1, nProbe, held, conc, logs.String())
		}
		lat = append(lat, float64(d.Microseconds())/1000)
	}
	sort.Float64s(lat)
	p := func(q float64) float64 { return lat[int(float64(len(lat)-1)*q+0.5)] }
	fmt.Printf("HELDMEASURE| r2 mode=%s held=%d probes=%d/%d p50_ms=%.1f p95_ms=%.1f max_ms=%.1f\n", mode, held, len(lat), nProbe, p(0.5), p(0.95), p(1))
}

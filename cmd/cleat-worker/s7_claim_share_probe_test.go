//go:build tenantscale

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// TestS7ClaimSharePostgres reproduces the PostgreSQL measurement from #5086.
// In the repository root, prepare pinned Wasmtime with
// scripts/wasmtime-archive.sh prepare and install the Go workflow build tools
// used by cleat build --target go. Set CLEAT_TEST_POSTGRES to a disposable
// PostgreSQL 17 instance with max_connections=300 and a role that can create
// databases and install the test RLS role. Run without -short:
//
//	go test -tags tenantscale ./cmd/cleat-worker -run '^TestS7ClaimSharePostgres$' -count=1 -timeout=90m -v
//
// This checkout supplies the after arm. For the before arm, run the following
// from its root with baseline set to an unused path for a temporary worktree:
//
//	probe_rev=$(git rev-parse HEAD)
//	git worktree add --detach "$baseline" a6d1818112f04ba68d1ae44810c2e212879a4998
//	git show "$probe_rev:cmd/cleat-worker/s7_claim_share_probe_test.go" > "$baseline/cmd/cleat-worker/s7_claim_share_probe_test.go"
//
// Prepare Wasmtime in the baseline worktree and run the same command there
// against a fresh PostgreSQL instance. The tenant-list digest is the invariant:
// check it matches before comparing claim counts. The fixture (worktree-built
// WASM) digest is not deterministic across worktrees or revisions: five arm runs
// at different revisions produced five different fixture digests (b9fc1415...,
// f356cf1d..., 6562c29c..., bca0d39c..., d0f046f8...), so an as-written pair can
// always mismatch on the fixture digest. Control for it by building the guest
// once with `go run ./cmd/cleat build --target go -o "$fixture_dir"
// "$PWD/testdata/deferfunc"`, checking its digest against the current test
// run's logged WASM SHA-256, and in the copied baseline probe replacing
// buildDeferFixture with an os.ReadFile of those same bytes (the pinned
// adjustment used for the recorded pair). Remove the copied test and use
// git worktree remove "$baseline" when finished. To reproduce the after arm
// at the original S7 merge, use the same copying procedure with revision
// cc7f872b57f8dd6010a4b09c0b6de786426360bd.
func TestS7ClaimSharePostgres(t *testing.T) {
	const registered, batch, backlog = 1000, 20, 100
	if !testing.Short() && os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Fatal("set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB to run the S7 PostgreSQL claim-share probe")
	}
	owner := testutil.ScratchDatabase(t, testutil.DialectPostgres, "cleat_s7")
	rlsDB := testutil.OpenPostgresRLSTestDB(t, owner)
	rlsDB.SetMaxOpenConns(40)
	rig := postgresHBRig(t, owner, rlsDB, true, scaleTenant(1))
	for i := 1; i <= registered; i++ {
		rig.register(t, scaleTenant(i))
	}
	w := newTestWorkerFromStore(rig.ownStore)
	defer w.cancel()
	w.id = "s7-claim-share-worker"
	w.storeTenantID = engine.DefaultTenantUUID
	w.storeFactory = rig.factory
	w.claimAcrossTenants = true
	seedRecentlyConfirmedHealthy(w)

	listed, err := w.listTenantsToServe()
	if err != nil || len(listed) != registered+1 {
		t.Fatalf("listed %d tenants: %v", len(listed), err)
	}
	defaultListed := false
	for _, id := range listed {
		defaultListed = defaultListed || id == engine.DefaultTenantUUID
	}
	hotIndex := len(listed) / 2
	hot := listed[hotIndex]
	if !defaultListed || hot == engine.DefaultTenantUUID {
		t.Fatalf("invalid fixture: default listed=%t hot=%s", defaultListed, hot)
	}
	const k = defaultClaimTenantsPerTick
	sweepTicks := (len(listed) + k - 1) / k
	tick := func(i int) []*engine.WorkflowInstance {
		t.Helper()
		w.memoryController.Tick(w.ctx)
		sticky, err := w.store.ClaimStickyWorkflows(w.ctx, w.id, batch)
		if err != nil || len(sticky) != 0 {
			t.Fatalf("tick %d: sticky=%d err=%v", i, len(sticky), err)
		}
		claims, err := w.claimGeneral(batch - len(sticky))
		if err != nil || len(claims) > batch {
			t.Fatalf("tick %d: general=%d err=%v", i, len(claims), err)
		}
		if want := listed[(i*k-1)%len(listed)]; w.tenantRotation.lastServed != want {
			t.Fatalf("tick %d: cursor=%s want=%s", i, w.tenantRotation.lastServed, want)
		}
		return claims
	}
	for i := 1; i <= sweepTicks; i++ {
		if claims := tick(i); len(claims) != 0 {
			t.Fatalf("warm tick %d returned %d claims", i, len(claims))
		}
	}
	w.tenantRotation = tenantRotation{}

	data := buildDeferFixture(t)
	meta, err := wasm.ReadMetadata(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture_sha256=%x workflow_version=%v abi_version=%v",
		sha256.Sum256(data), meta.WorkflowVersion, meta.ABIVersion)
	st, closer, err := rig.factory.OpenStore(w.ctx, hot, "default")
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	const defName = "s7-claim-share"
	if err := st.DeployWorkflowDef(w.ctx, &engine.WorkflowDef{
		Name: defName, Version: meta.WorkflowVersion, WASMBytes: data,
		ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= backlog; i++ {
		id := fmt.Sprintf("%s-%03d", defName, i)
		if _, _, err := st.StartNewRun(w.ctx, id, defName, meta.WorkflowVersion,
			json.RawMessage(`{"__entry_point":"TwoSequentialCalls"}`), "", hot, 0); err != nil {
			t.Fatal(err)
		}
	}
	hotTick := 1 + hotIndex/k
	counts := make([]int, 0, sweepTicks)
	seen := make(map[string]bool)
	zeros := 0
	for i := 1; i <= sweepTicks; i++ {
		claims := tick(i)
		counts = append(counts, len(claims))
		if len(claims) == 0 {
			zeros++
		}
		if (i == hotTick) != (len(claims) > 0) {
			t.Fatalf("tick %d: got %d claims; only tick %d should find work", i, len(claims), hotTick)
		}
		for _, claim := range claims {
			if claim.TenantID != hot || claim.ID == "" || seen[claim.ID] {
				t.Fatalf("tick %d: invalid claim tenant=%s run=%s", i, claim.TenantID, claim.ID)
			}
			seen[claim.ID] = true
		}
	}
	var version string
	if err := owner.QueryRow("SHOW server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("postgres=%s N_idle=%d listed=%d list_sha256=%x hot_index=%d hot=%s k=%d batch=%d backlog=%d warm_ticks=%d",
		version, registered, len(listed), sha256.Sum256([]byte(strings.Join(listed, "\n"))), hotIndex, hot, k, batch, backlog, sweepTicks)
	t.Logf("counts=%v hot_tick=%d hot_claims=%d zero_ticks=%d sweep_total=%d",
		counts, hotTick, counts[hotTick-1], zeros, len(seen))
}

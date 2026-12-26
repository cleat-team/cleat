package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4946 slice 3c. A worker that does not serve a capability the run's module requires releases the run for another worker (design
// §9.9 item 3). If no worker in the pool serves it, that release would repeat for ever. This drives a REAL guest binary through the
// worker's executeWorkflow, claim after claim, against a REAL store of each dialect, with workers that do not serve the required ids:
//
//	bounded        N releases, the count rising by one each and persisting across two workers; the (N+1)th claim fails the run naming the
//	               required capabilities no claiming worker served, and cleat_workflow_releases_total{check="capability_check"} is
//	               exactly N (the failing claim is not a release)
//	reset          a claim by a worker that DOES serve them executes the guest and sets the count to zero
//	other_reasons  a release for any other reason leaves the count where it was -- the routing comparison op == opCapabilityCheck, which
//	               TestNeitherPreflightCheckTerminatesTheRun does not see
//
// What it does not show (UNMEASURED beyond this): a real pool. Two Worker values over one store stand in for two processes; the count is
// in the store, which is what makes that sound, but the claim race between real processes is not exercised.
func TestARunNoWorkerCanServeItsRequiredCapabilitiesFailsAtTheBound(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		dialect := dialect
		t.Run(string(dialect), func(t *testing.T) {
			env := newCapabilityBoundEnv(t, dialect)
			t.Run("bounded", func(t *testing.T) { env.bounded(t) })
			t.Run("reset", func(t *testing.T) { env.reset(t) })
			t.Run("other_reasons", func(t *testing.T) { env.otherReasons(t) })
		})
	}
}

type capabilityBoundEnv struct {
	dialect  testutil.Dialect
	db       *sql.DB
	admin    *sql.DB
	store    engine.WorkflowStore
	suffix   string
	meta     *wasm.Metadata
	defName  string
	required []string
}

func newCapabilityBoundEnv(t *testing.T, dialect testutil.Dialect) *capabilityBoundEnv {
	t.Helper()
	ctx := context.Background()
	e := &capabilityBoundEnv{dialect: dialect, suffix: fmt.Sprintf("%d", time.Now().UnixNano())}
	if dialect == testutil.DialectPostgres {
		e.db = testutil.SuiteTestDB(t, "cleat_worker")
		// The reset leg deliberately leaves its run ready (the guest suspended), and a ready run is claimable by the next test on this
		// suite database (cleat#3614). Settle only the runs this test created.
		settleRunsLeftBehind(t, e.db)
	} else {
		e.db = testutil.TestDB(t, dialect)
	}
	e.admin = testutil.AdminDB(t, e.db, dialect)
	switch dialect {
	case testutil.DialectPostgres:
		e.store = engine.NewPostgresStore(e.db)
	case testutil.DialectMySQL:
		e.store = engine.NewMySQLStore(e.db)
	default:
		s, closer, err := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL")).OpenStore(ctx, engine.DefaultTenantUUID)
		if err != nil {
			t.Fatalf("opening the SQL Server store: %v", err)
		}
		t.Cleanup(func() { _ = closer.Close() })
		e.store = s
	}

	built := buildEventWriteBoundFixture(t)
	meta, err := wasm.ReadMetadata(built)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	if meta.WorkflowVersion == 0 || meta.ABIVersion == 0 {
		t.Fatalf("UNMEASURED: the fixture's own metadata carries WorkflowVersion=%d ABIVersion=%d; a zero would make the version pre-flight pass by construction", meta.WorkflowVersion, meta.ABIVersion)
	}
	// PRECONDITION: the fixture must yield a judgeable, NON-EMPTY required set, or every claim below would take the unmeasured skip and
	// this test would measure nothing about the backstop.
	ids, reason, err := requiredCallIDsFor(built)
	if err != nil {
		t.Fatalf("requiredCallIDsFor: %v", err)
	}
	if reason != "" || len(ids) == 0 {
		t.Fatalf("UNMEASURED: the fixture yields required ids %v with unmeasured reason %q; the backstop is not exercised when the set is unknown or empty", ids, reason)
	}
	e.required = ids
	e.meta = meta
	e.defName = "capability-bound-" + e.suffix
	if err := e.store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: e.defName, Version: meta.WorkflowVersion, WASMBytes: built, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	return e
}

// worker builds a worker of its own, so its metrics registry starts at zero. served is the capability set it claims; nil serves NOTHING.
func (e *capabilityBoundEnv) worker(t *testing.T, name string, served map[string]bool) (*Worker, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, e.db, e.store, logs)
	w.id = "ccb-" + name + "-" + e.suffix
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	w.flushRetryWindow = time.Nanosecond
	if served == nil {
		served = map[string]bool{}
	}
	w.servedCallIDs = served
	return w, logs
}

func (e *capabilityBoundEnv) start(t *testing.T, name string, n int) string {
	t.Helper()
	id := fmt.Sprintf("ccb-%s-%s", name, e.suffix)
	in := json.RawMessage(fmt.Sprintf(`{"__entry_point":"event_write_loop","n":%d}`, n))
	if _, _, err := e.store.StartNewRun(context.Background(), id, e.defName, e.meta.WorkflowVersion, in, "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	return id
}

func (e *capabilityBoundEnv) makeDue(t *testing.T, id string) {
	t.Helper()
	var q string
	switch e.dialect {
	case testutil.DialectPostgres:
		q = `UPDATE workflow_leases SET next_wake_at = now() - interval '1 second' WHERE id = $1`
	case testutil.DialectMySQL:
		q = `UPDATE workflow_instances SET next_wake_at = NOW(6) - INTERVAL 1 SECOND WHERE id = ?`
	default:
		q = `UPDATE workflow_instances SET next_wake_at = DATEADD(SECOND, -1, SYSUTCDATETIME()) WHERE id = @p1`
	}
	res, err := e.admin.Exec(q, id)
	if err != nil {
		t.Fatalf("making %s due: %v", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		t.Fatalf("UNMEASURED: the UPDATE that makes %s due matched no row, so the run would not be claimed", id)
	}
}

func (e *capabilityBoundEnv) count(t *testing.T, id string) int64 {
	t.Helper()
	var q string
	switch e.dialect {
	case testutil.DialectPostgres:
		q = `SELECT capability_check_releases FROM workflow_leases WHERE id = $1`
	case testutil.DialectMySQL:
		q = `SELECT capability_check_releases FROM workflow_instances WHERE id = ?`
	default:
		q = `SELECT capability_check_releases FROM workflow_instances WHERE id = @p1`
	}
	var n int64
	if err := e.admin.QueryRow(q, id).Scan(&n); err != nil {
		t.Fatalf("reading capability_check_releases of %s: %v", id, err)
	}
	return n
}

// cycle makes the run due, claims it as w, and executes it. It returns what the claim read.
func (e *capabilityBoundEnv) cycle(t *testing.T, w *Worker, id string) *engine.WorkflowInstance {
	t.Helper()
	e.makeDue(t, id)
	wf := claimOne(t, context.Background(), e.store, w.id, id)
	if wf.CapabilityCheckReleases == nil {
		t.Fatalf("the claim did not read capability_check_releases (nil), so the worker could not bound anything")
	}
	runExecuteWorkflow(w, wf)
	return wf
}

func (e *capabilityBoundEnv) state(t *testing.T, id string) *engine.WorkflowInstance {
	t.Helper()
	got, err := e.store.GetWorkflowByID(context.Background(), id)
	if err != nil || got == nil {
		t.Fatalf("GetWorkflowByID(%s) = (%v, %v)", id, got, err)
	}
	return got
}

func (e *capabilityBoundEnv) bounded(t *testing.T) {
	id := e.start(t, "bounded", 1000)
	a, logsA := e.worker(t, "a", nil) // serves nothing
	b, logsB := e.worker(t, "b", nil)
	limit := int(engine.MaxConsecutiveCapabilityCheckReleases)
	logs := func() string { return "A:\n" + logsA.String() + "\nB:\n" + logsB.String() }

	for k := 1; k <= limit; k++ {
		w := a
		if k%2 == 0 {
			w = b // alternate, so the count is shown to persist across workers
		}
		wf := e.cycle(t, w, id)
		if got := *wf.CapabilityCheckReleases; got != int64(k-1) {
			t.Fatalf("claim %d read %d, want %d: the count did not persist across the release (logs:\n%s)", k, got, k-1, logs())
		}
		if got := e.count(t, id); got != int64(k) {
			t.Fatalf("after release %d the stored count is %d, want %d (logs:\n%s)", k, got, k, logs())
		}
		st := e.state(t, id)
		if st.Status != "ready" {
			t.Fatalf("after release %d the run is %q, want ready (logs:\n%s)", k, st.Status, logs())
		}
	}

	// The (N+1)th claim fails the run.
	wf := e.cycle(t, a, id)
	if got := *wf.CapabilityCheckReleases; got != int64(limit) {
		t.Fatalf("the last claim read %d, want %d", got, limit)
	}
	st := e.state(t, id)
	if st.Status != "failed" {
		t.Fatalf("after claim %d the run is %q, want failed -- not dead_lettered, not ready (logs:\n%s)", limit+1, st.Status, logs())
	}
	if st.ErrorCode != engine.ErrPermanent.String() || st.ErrorOp != "capability_check" {
		t.Errorf("error_code=%q error_op=%q, want %q / capability_check", st.ErrorCode, st.ErrorOp, engine.ErrPermanent.String())
	}
	for _, sub := range append([]string{"capability_check_releases_exhausted", a.id, fmt.Sprintf("%d consecutive", limit)}, e.required...) {
		if !strings.Contains(st.Error, sub) {
			t.Errorf("error_msg %q does not contain %q", st.Error, sub)
		}
	}
	// Pins cleat_workflow_releases_total{check="capability_check"}: N releases across the two workers, and the failing claim is not one.
	if got := releaseSamples(t, a, "capability_check") + releaseSamples(t, b, "capability_check"); got != float64(limit) {
		t.Errorf("cleat_workflow_releases_total{check=\"capability_check\"} summed over both workers = %v, want %d", got, limit)
	}
	// A failed run is not claimed again.
	again, err := e.store.ClaimWorkflows(context.Background(), a.id, 50)
	if err != nil {
		t.Fatalf("ClaimWorkflows: %v", err)
	}
	for _, c := range again {
		if c.ID == id {
			t.Errorf("a failed run was claimed again")
		}
		_ = e.store.ReleaseWorkflow(context.Background(), c.ID, a.id, c.Generation, c.NextWakeAt)
	}
}

func (e *capabilityBoundEnv) reset(t *testing.T) {
	id := e.start(t, "reset", 5)
	a, logsA := e.worker(t, "ra", nil) // serves nothing
	c, logsC := e.worker(t, "rc", map[string]bool{})
	for _, r := range e.required {
		c.servedCallIDs[r] = true // serves exactly the required set
	}
	logs := func() string { return "A:\n" + logsA.String() + "\nC:\n" + logsC.String() }

	for k := 1; k <= 3; k++ {
		e.cycle(t, a, id)
	}
	if got := e.count(t, id); got != 3 {
		t.Fatalf("PRECONDITION: three releases left the count at %d, want 3 (logs:\n%s)", got, logs())
	}

	// A worker that serves the required set claims and executes: the check passes, and the count is set to zero.
	wf := e.cycle(t, c, id)
	if *wf.CapabilityCheckReleases != 3 {
		t.Fatalf("the passing claim read %d, want 3", *wf.CapabilityCheckReleases)
	}
	st := e.state(t, id)
	if st.Status != "ready" {
		// The fixture suspends at its first sleep and is ready. Anything else means the tail of this subtest cannot run.
		t.Fatalf("UNMEASURED: the reset fixture did not suspend (status=%q, error=%q); the tail of this subtest cannot run, so it measured nothing about the reset (logs:\n%s)", st.Status, st.Error, logs())
	}
	if got := e.count(t, id); got != 0 {
		t.Fatalf("after a claim that passed the check the count is %d, want 0: a healthy run would be failed by a later, unrelated string of releases (logs:\n%s)", got, logs())
	}
}

func (e *capabilityBoundEnv) otherReasons(t *testing.T) {
	ctx := context.Background()
	id := e.start(t, "other", 1000)
	a, logsA := e.worker(t, "oa", nil) // serves nothing
	for k := 1; k <= 3; k++ {
		e.cycle(t, a, id)
	}
	if got := e.count(t, id); got != 3 {
		t.Fatalf("PRECONDITION: three capability_check releases left the count at %d, want 3 (logs:\n%s)", got, logsA.String())
	}
	releases := []struct {
		name    string
		release func(wf *engine.WorkflowInstance)
	}{
		{"history_decrypt", func(wf *engine.WorkflowInstance) { a.releaseForAnotherWorker(wf, "x", "history_decrypt") }},
		{"compaction_state_decrypt", func(wf *engine.WorkflowInstance) { a.releaseForAnotherWorker(wf, "x", "compaction_state_decrypt") }},
		{"version_check", func(wf *engine.WorkflowInstance) { a.releaseForAnotherWorker(wf, "x", "version_check") }},
		{"returnToQueueAfter", func(wf *engine.WorkflowInstance) { a.returnToQueueAfter(wf, 0) }},
		{"releaseWorkflow", func(wf *engine.WorkflowInstance) { a.releaseWorkflow(wf) }},
	}
	for _, r := range releases {
		e.makeDue(t, id)
		wf := claimOne(t, ctx, e.store, a.id, id)
		r.release(wf)
		if st := e.state(t, id); st.Status != "ready" || st.AssignedTo != "" {
			t.Fatalf("%s: the run is %q assigned to %q after the release, want ready and unassigned -- the release did not happen, so the count below proves nothing", r.name, st.Status, st.AssignedTo)
		}
		if got := e.count(t, id); got != 3 {
			t.Fatalf("a %s release left the count at %d, want 3: only capability_check counts", r.name, got)
		}
	}
	// Leave nothing behind: the package refuses to finish with a run ready in its databases.
	if err := e.store.TerminateWorkflow(ctx, id, "cleat#4946 test cleanup"); err != nil {
		t.Fatalf("TerminateWorkflow: %v", err)
	}
}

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
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4857. A worker that lacks a plugin the run's binary names releases the run for another worker (cleat#1710). If no worker in the
// pool has it, that release used to repeat for ever. This drives a REAL guest binary through the worker's executeWorkflow, claim after
// claim, against a REAL store of each dialect, with workers that lack the plugins:
//
//	bounded        N releases, the count rising by one each and persisting across two workers; the (N+1)th claim fails the run naming every
//	               missing plugin, and cleat_workflow_releases_total{check="plugin_check"} is exactly N (the failing claim is not a release)
//	reset          a claim that passes the check sets the count to zero, so a run that is later released again starts from 0
//	other_reasons  a release for any other reason leaves the count where it was
//
// What it does not show (UNMEASURED beyond this): a real pool. Two Worker values over one store stand in for two processes; the count is
// in the store, which is what makes that sound, but the claim race between real processes is not exercised.
func TestARunNoWorkerCanServeFailsNamingItsMissingPlugins(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		dialect := dialect
		t.Run(string(dialect), func(t *testing.T) {
			env := newPluginCheckEnv(t, dialect)
			t.Run("bounded", func(t *testing.T) { env.bounded(t) })
			t.Run("reset", func(t *testing.T) { env.reset(t) })
			t.Run("other_reasons", func(t *testing.T) { env.otherReasons(t) })
		})
	}
}

const (
	absentA = "cleat4857-absent-a"
	absentB = "cleat4857-absent-b"
)

// versionedPlugin is a plugin whose Info carries a real version, so a constraint like ">=1.0.0" is satisfied by it without relying on how an
// empty version is compared.
type versionedPlugin struct{ healthPlugin }

func (p *versionedPlugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{Name: p.name, Version: "1.0.0"}
}

type pluginCheckEnv struct {
	dialect testutil.Dialect
	db      *sql.DB
	admin   *sql.DB
	store   engine.WorkflowStore
	suffix  string
	meta    *wasm.Metadata
	defName string
}

func newPluginCheckEnv(t *testing.T, dialect testutil.Dialect) *pluginCheckEnv {
	t.Helper()
	ctx := context.Background()
	e := &pluginCheckEnv{dialect: dialect, suffix: fmt.Sprintf("%d", time.Now().UnixNano())}
	if dialect == testutil.DialectPostgres {
		e.db = testutil.SuiteTestDB(t, "cleat_worker")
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

	// The fixture's own metadata is READ first and only PluginDeps is set: WriteMetadata replaces the whole section, so a Metadata built
	// from scratch would zero WorkflowVersion and ABIVersion, and the version pre-flight (a) would then compare 0 with 0 and pass by
	// construction.
	built := buildEventWriteBoundFixture(t)
	meta, err := wasm.ReadMetadata(built)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	if meta.WorkflowVersion == 0 || meta.ABIVersion == 0 {
		t.Fatalf("UNMEASURED: the fixture's own metadata carries WorkflowVersion=%d ABIVersion=%d; a zero would make the version check pass by construction, so this test would not prove it reached the plugin check for the right reason", meta.WorkflowVersion, meta.ABIVersion)
	}
	meta.PluginDeps = map[string]string{absentA: "*", absentB: ">=1.0.0"}
	withDeps, err := wasm.WriteMetadata(built, meta)
	if err != nil {
		t.Fatalf("WriteMetadata: %v", err)
	}
	if got, err := wasm.ReadMetadata(withDeps); err != nil || got.WorkflowVersion != meta.WorkflowVersion || len(got.PluginDeps) != 2 {
		t.Fatalf("UNMEASURED: the binary read back as (%+v, %v), so the fixture does not carry the dependencies this test is about", got, err)
	}
	e.meta = meta
	e.defName = "plugin-check-bound-" + e.suffix
	if err := e.store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: e.defName, Version: meta.WorkflowVersion, WASMBytes: withDeps, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	return e
}

// worker builds a worker of its own, so its metrics registry starts at zero. withPlugins gives it both plugins the binary names.
func (e *pluginCheckEnv) worker(t *testing.T, name string, withPlugins bool) (*Worker, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, e.db, e.store, logs)
	w.id = "pcb-" + name + "-" + e.suffix
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	w.flushRetryWindow = time.Nanosecond
	if withPlugins {
		w.plugList = []*plugin.LoadedPlugin{
			{Plugin: &versionedPlugin{healthPlugin{name: absentA}}, Healthy: true},
			{Plugin: &versionedPlugin{healthPlugin{name: absentB}}, Healthy: true},
		}
	}
	return w, logs
}

func (e *pluginCheckEnv) start(t *testing.T, name string, n int) string {
	t.Helper()
	id := fmt.Sprintf("pcb-%s-%s", name, e.suffix)
	in := json.RawMessage(fmt.Sprintf(`{"__entry_point":"event_write_loop","n":%d}`, n))
	if _, _, err := e.store.StartNewRun(context.Background(), id, e.defName, e.meta.WorkflowVersion, in, "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	return id
}

func (e *pluginCheckEnv) makeDue(t *testing.T, id string) {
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

func (e *pluginCheckEnv) count(t *testing.T, id string) int64 {
	t.Helper()
	var q string
	switch e.dialect {
	case testutil.DialectPostgres:
		q = `SELECT plugin_check_releases FROM workflow_leases WHERE id = $1`
	case testutil.DialectMySQL:
		q = `SELECT plugin_check_releases FROM workflow_instances WHERE id = ?`
	default:
		q = `SELECT plugin_check_releases FROM workflow_instances WHERE id = @p1`
	}
	var n int64
	if err := e.admin.QueryRow(q, id).Scan(&n); err != nil {
		t.Fatalf("reading plugin_check_releases of %s: %v", id, err)
	}
	return n
}

// cycle makes the run due, claims it as w, and executes it. It returns what the claim read.
func (e *pluginCheckEnv) cycle(t *testing.T, w *Worker, id string) *engine.WorkflowInstance {
	t.Helper()
	e.makeDue(t, id)
	wf := claimOne(t, context.Background(), e.store, w.id, id)
	if wf.PluginCheckReleases == nil {
		t.Fatalf("the claim did not read plugin_check_releases (nil), so the worker could not bound anything")
	}
	runExecuteWorkflow(w, wf)
	return wf
}

func (e *pluginCheckEnv) state(t *testing.T, id string) *engine.WorkflowInstance {
	t.Helper()
	got, err := e.store.GetWorkflowByID(context.Background(), id)
	if err != nil || got == nil {
		t.Fatalf("GetWorkflowByID(%s) = (%v, %v)", id, got, err)
	}
	return got
}

func releaseSamples(t *testing.T, w *Worker, check string) float64 {
	t.Helper()
	var n float64
	for _, s := range samplesOf(t, w.Metrics, "cleat_workflow_releases_total") {
		if s.labels["check"] == check {
			n += s.value
		}
	}
	return n
}

func (e *pluginCheckEnv) bounded(t *testing.T) {
	id := e.start(t, "bounded", 1000)
	a, logsA := e.worker(t, "a", false)
	b, logsB := e.worker(t, "b", false)
	limit := int(engine.MaxConsecutivePluginCheckReleases)
	logs := func() string { return "A:\n" + logsA.String() + "\nB:\n" + logsB.String() }

	for k := 1; k <= limit; k++ {
		w := a
		if k%2 == 0 {
			w = b // alternate, so the count is shown to persist across workers
		}
		before := time.Now()
		wf := e.cycle(t, w, id)
		if got := *wf.PluginCheckReleases; got != int64(k-1) {
			t.Fatalf("claim %d read %d, want %d: the count did not persist across the release (logs:\n%s)", k, got, k-1, logs())
		}
		if got := e.count(t, id); got != int64(k) {
			t.Fatalf("after release %d the stored count is %d, want %d (logs:\n%s)", k, got, k, logs())
		}
		st := e.state(t, id)
		if st.Status != "ready" {
			t.Fatalf("after release %d the run is %q, want ready (logs:\n%s)", k, st.Status, logs())
		}
		if st.NextWakeAt.Before(before.Add(defaultUnservableBackoff - time.Second)) {
			t.Fatalf("after release %d next_wake_at is %v, want at least %v after the claim: the backoff must be unchanged", k, st.NextWakeAt.Sub(before), defaultUnservableBackoff)
		}
	}

	// The (N+1)th claim fails the run.
	wf := e.cycle(t, a, id)
	if got := *wf.PluginCheckReleases; got != int64(limit) {
		t.Fatalf("the last claim read %d, want %d", got, limit)
	}
	st := e.state(t, id)
	if st.Status != "failed" {
		t.Fatalf("after claim %d the run is %q, want failed -- not dead_lettered, not ready (logs:\n%s)", limit+1, st.Status, logs())
	}
	if st.ErrorCode != engine.ErrPermanent.String() || st.ErrorOp != "plugin_check" {
		t.Errorf("error_code=%q error_op=%q, want %q / plugin_check", st.ErrorCode, st.ErrorOp, engine.ErrPermanent.String())
	}
	for _, sub := range []string{"plugin_check_releases_exhausted", absentA, absentB, a.id, fmt.Sprintf("%d consecutive", limit)} {
		if !strings.Contains(st.Error, sub) {
			t.Errorf("error_msg %q does not contain %q", st.Error, sub)
		}
	}
	// Pins cleat_workflow_releases_total{check="plugin_check"}: N releases across the two workers, and the failing claim is not one.
	if got := releaseSamples(t, a, "plugin_check") + releaseSamples(t, b, "plugin_check"); got != float64(limit) {
		t.Errorf("cleat_workflow_releases_total{check=\"plugin_check\"} summed over both workers = %v, want %d", got, limit)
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

func (e *pluginCheckEnv) reset(t *testing.T) {
	id := e.start(t, "reset", 5)
	a, logsA := e.worker(t, "ra", false)
	c, logsC := e.worker(t, "rc", true)
	logs := func() string { return "A:\n" + logsA.String() + "\nC:\n" + logsC.String() }
	limit := int(engine.MaxConsecutivePluginCheckReleases)

	for k := 1; k <= 3; k++ {
		e.cycle(t, a, id)
	}
	if got := e.count(t, id); got != 3 {
		t.Fatalf("PRECONDITION: three releases left the count at %d, want 3 (logs:\n%s)", got, logs())
	}

	// A worker that HAS both plugins claims and executes: the check passes, and the count is set to zero.
	wf := e.cycle(t, c, id)
	if *wf.PluginCheckReleases != 3 {
		t.Fatalf("the passing claim read %d, want 3", *wf.PluginCheckReleases)
	}
	st := e.state(t, id)
	if st.Status != "ready" {
		// The fixture suspends at its first sleep and is ready. Anything else means the tail of this subtest cannot run.
		t.Fatalf("UNMEASURED: the reset fixture did not suspend (status=%q); the tail of this subtest cannot run, so it measured nothing about the reset (logs:\n%s)", st.Status, logs())
	}
	if got := e.count(t, id); got != 0 {
		t.Fatalf("after a claim that passed the check the count is %d, want 0: a healthy run would be failed by a later, unrelated string of releases (logs:\n%s)", got, logs())
	}

	// Released again by workers without the plugins: it starts from zero, so it takes N more releases and then one claim to fail it.
	for k := 1; k <= limit; k++ {
		e.cycle(t, a, id)
		if got := e.count(t, id); got != int64(k) {
			t.Fatalf("release %d after the reset: count %d, want %d (logs:\n%s)", k, got, k, logs())
		}
		if st := e.state(t, id); st.Status != "ready" {
			t.Fatalf("release %d after the reset: the run is %q, want ready -- the count was not reset, so the run was failed early (logs:\n%s)", k, st.Status, logs())
		}
	}
	e.cycle(t, a, id)
	if st := e.state(t, id); st.Status != "failed" || !strings.Contains(st.Error, "plugin_check_releases_exhausted") {
		t.Fatalf("after N more releases the run is %q (%q), want failed with plugin_check_releases_exhausted (logs:\n%s)", st.Status, st.Error, logs())
	}
}

func (e *pluginCheckEnv) otherReasons(t *testing.T) {
	ctx := context.Background()
	id := e.start(t, "other", 1000)
	a, logsA := e.worker(t, "oa", false)
	for k := 1; k <= 3; k++ {
		e.cycle(t, a, id)
	}
	if got := e.count(t, id); got != 3 {
		t.Fatalf("PRECONDITION: three plugin_check releases left the count at %d, want 3 (logs:\n%s)", got, logsA.String())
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
			t.Fatalf("a %s release left the count at %d, want 3: only plugin_check counts", r.name, got)
		}
	}
	// Leave nothing behind: the package refuses to finish with a run ready in its databases.
	if err := e.store.TerminateWorkflow(ctx, id, "cleat#4857 test cleanup"); err != nil {
		t.Fatalf("TerminateWorkflow: %v", err)
	}
}

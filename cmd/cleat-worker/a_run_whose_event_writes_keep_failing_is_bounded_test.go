package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
)

// cleat#4167. A run whose recorded events keep failing to persist is suspended and reclaimed (cleat#4166), and until this change it did so every
// 5 seconds for ever. This drives a REAL guest through the worker's executeWorkflow, cycle after cycle, against a REAL store, with the refusal
// made by the database itself (a trigger on event_history that raises for a run id in a control table).
//
// What the refusal models, and what it does not (UNMEASURED beyond this). A per-step write of ONE event is refused and the segment's terminal
// write is not, so the refused event lands in the same segment and the run is reclaimed: exactly the loop the issue describes. The terminal
// write is allowed by the store wrapper deleting the control row at FinalizeWorkflowSegment (and at MarkFailureForDeferPhase), because the
// per-step write and the terminal write happen inside ONE executeWorkflow call and only a store-level hook can lift the refusal between them.
// So this shows the bound on a loop the TEST created. It does not show that a real store refusal produces that per-step / terminal split.
//
// Scenarios, each its own worker, run and metrics registry:
//
//	persistent   refuse cycles 1-20: the backoff doubles to its ceiling, the 20th failure ends the run with the named error, its defers run
//	transient    refuse cycles 1-3: the count rises to 3 and is cleared by the first clean segment
//	interleaved  refuse every other cycle, 25 times (more than the bound): a clean segment between failures resets the count, so the run never fails
//	stopped      the stop check: a stopped worker counts nothing, and a worker that is not stopped does fire the bound
func TestARunWhoseEventWritesKeepFailingIsBounded(t *testing.T) {
	for _, dialect := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		dialect := dialect
		t.Run(string(dialect), func(t *testing.T) {
			env := newEventWriteBoundEnv(t, dialect)
			t.Run("persistent", func(t *testing.T) { env.persistent(t) })
			t.Run("transient", func(t *testing.T) { env.transient(t) })
			t.Run("interleaved", func(t *testing.T) { env.interleaved(t) })
			t.Run("stopped", func(t *testing.T) { env.stopped(t) })
		})
	}
}

// ---- store wrappers ------------------------------------------------------------------------------------------------------------------------

// Each wrapper embeds the concrete store, so every optional interface (and the unexported per-step flusher) is still promoted, and overrides the two
// writes that end a segment: it lifts the refusal (the control row is deleted) and then does the real write.
type liftingPostgres struct {
	*engine.PostgresStore
	lift func()
}

func (s *liftingPostgres) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.lift()
	return s.PostgresStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

func (s *liftingPostgres) MarkFailureForDeferPhase(ctx context.Context, runID, workerID string, generation int64, f engine.DeferPhaseFailure, newEvents []engine.EventRecord) error {
	s.lift()
	return s.PostgresStore.MarkFailureForDeferPhase(ctx, runID, workerID, generation, f, newEvents)
}

type liftingMySQL struct {
	*engine.MySQLStore
	lift func()
}

func (s *liftingMySQL) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.lift()
	return s.MySQLStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

func (s *liftingMySQL) MarkFailureForDeferPhase(ctx context.Context, runID, workerID string, generation int64, f engine.DeferPhaseFailure, newEvents []engine.EventRecord) error {
	s.lift()
	return s.MySQLStore.MarkFailureForDeferPhase(ctx, runID, workerID, generation, f, newEvents)
}

type liftingMSSQL struct {
	*engine.MSSQLStore
	lift func()
}

func (s *liftingMSSQL) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []engine.EventRecord, finalStatus, result, errorCode, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	s.lift()
	return s.MSSQLStore.FinalizeWorkflowSegment(ctx, runID, workerID, generation, newEvents, finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
}

func (s *liftingMSSQL) MarkFailureForDeferPhase(ctx context.Context, runID, workerID string, generation int64, f engine.DeferPhaseFailure, newEvents []engine.EventRecord) error {
	s.lift()
	return s.MSSQLStore.MarkFailureForDeferPhase(ctx, runID, workerID, generation, f, newEvents)
}

// ---- the environment of one dialect --------------------------------------------------------------------------------------------------------

type eventWriteBoundEnv struct {
	dialect testutil.Dialect
	db      *sql.DB // the raw pool: DDL and the control table
	admin   *sql.DB // sees every tenant's rows (SQL Server applies its security policies to the raw pool)
	store   engine.WorkflowStore
	base    engine.WorkflowStore // the unwrapped store, for the direct calls of the `stopped` scenario
	suffix  string
	ctl     string // the control table: a run id in it has its event inserts refused
	calls   *recordedCalls
	meta    *wasm.Metadata
	defName string
	wasm    []byte
	// liftNow is read by the wrappers; the scenario points it at its own control-row delete.
	liftNow func()
}

func newEventWriteBoundEnv(t *testing.T, dialect testutil.Dialect) *eventWriteBoundEnv {
	t.Helper()
	ctx := context.Background()
	e := &eventWriteBoundEnv{dialect: dialect, calls: &recordedCalls{}, liftNow: func() {}}

	// The cleanup defer's only effect is a DurableCall; the test's service makes it succeed and makes it visible.
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.calls.add(strings.TrimPrefix(r.URL.Path, "/call/"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(svc.Close)
	oldSvcURL := *benchSvcURL
	*benchSvcURL = svc.URL
	t.Cleanup(func() { *benchSvcURL = oldSvcURL })

	if dialect == testutil.DialectPostgres {
		e.db = testutil.SuiteTestDB(t, "cleat_worker") // a database of this run's own: the trigger below is on a shared table
	} else {
		e.db = testutil.TestDB(t, dialect)
	}
	e.admin = testutil.AdminDB(t, e.db, dialect)
	e.suffix = fmt.Sprintf("%d", time.Now().UnixNano())
	e.ctl = "cleat4167_refuse_" + e.suffix

	lift := func() { e.liftNow() }
	switch dialect {
	case testutil.DialectPostgres:
		pg := engine.NewPostgresStore(e.db)
		e.base, e.store = pg, &liftingPostgres{PostgresStore: pg, lift: lift}
	case testutil.DialectMySQL:
		my := engine.NewMySQLStore(e.db)
		e.base, e.store = my, &liftingMySQL{MySQLStore: my, lift: lift}
	default:
		// The factory's store carries the SESSION_CONTEXT, and the concrete pointer is what the wrapper embeds.
		s, closer, err := engine.NewMSSQLStoreFactory(os.Getenv("CLEAT_TEST_MSSQL")).OpenStore(ctx, engine.DefaultTenantUUID)
		if err != nil {
			t.Fatalf("opening the SQL Server store: %v", err)
		}
		t.Cleanup(func() { _ = closer.Close() })
		ms, ok := s.(*engine.MSSQLStore)
		if !ok {
			t.Fatalf("the SQL Server factory returned %T, want *engine.MSSQLStore (the wrapper embeds the concrete pointer)", s)
		}
		e.base, e.store = ms, &liftingMSSQL{MSSQLStore: ms, lift: lift}
	}

	e.installRefusal(t)

	e.wasm = buildEventWriteBoundFixture(t)
	meta, err := wasm.ReadMetadata(e.wasm)
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}
	e.meta = meta
	e.defName = "event-write-bound-" + e.suffix
	if err := e.store.DeployWorkflowDef(ctx, &engine.WorkflowDef{
		Name: e.defName, Version: meta.WorkflowVersion, WASMBytes: e.wasm, ABIVersion: meta.ABIVersion, MinVersion: meta.MinCompatibleVersion,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}
	return e
}

// installRefusal creates the control table and the trigger that refuses an event_history insert whose workflow_id is in it. It touches no other
// row, because a database may be shared with other tests. The trigger is dropped BEFORE its control table on every exit path: a trigger left over
// a dropped table would fail every event insert in the database.
func (e *eventWriteBoundEnv) installRefusal(t *testing.T) {
	t.Helper()
	trg := "cleat4167_trg_" + e.suffix
	var create, drop []string
	switch e.dialect {
	case testutil.DialectPostgres:
		fn := "cleat4167_fn_" + e.suffix
		create = []string{
			`CREATE TABLE ` + e.ctl + ` (workflow_id text PRIMARY KEY)`,
			// RETURN NEW is mandatory: a BEFORE row trigger that returns NULL silently DROPS the row, which would discard every other test's events.
			`CREATE FUNCTION ` + fn + `() RETURNS trigger LANGUAGE plpgsql AS $f$ BEGIN
				IF EXISTS (SELECT 1 FROM ` + e.ctl + ` WHERE workflow_id = NEW.workflow_id) THEN RAISE EXCEPTION 'cleat4167 test refusal'; END IF;
				RETURN NEW; END $f$`,
			`CREATE TRIGGER ` + trg + ` BEFORE INSERT ON event_history FOR EACH ROW EXECUTE FUNCTION ` + fn + `()`,
		}
		drop = []string{`DROP TRIGGER IF EXISTS ` + trg + ` ON event_history`, `DROP FUNCTION IF EXISTS ` + fn + `()`, `DROP TABLE IF EXISTS ` + e.ctl}
	case testutil.DialectMySQL:
		create = []string{
			`CREATE TABLE ` + e.ctl + ` (workflow_id VARCHAR(255) PRIMARY KEY)`,
			`CREATE TRIGGER ` + trg + ` BEFORE INSERT ON event_history FOR EACH ROW BEGIN
				IF EXISTS (SELECT 1 FROM ` + e.ctl + ` WHERE workflow_id = NEW.workflow_id) THEN
					SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'cleat4167 test refusal'; END IF; END`,
		}
		drop = []string{`DROP TRIGGER IF EXISTS ` + trg, `DROP TABLE IF EXISTS ` + e.ctl}
	default:
		create = []string{
			`CREATE TABLE ` + e.ctl + ` (workflow_id NVARCHAR(255) PRIMARY KEY)`,
			// SET NOCOUNT ON, so the trigger's row-count messages do not change what the driver reports for the statement that fired it.
			`CREATE TRIGGER ` + trg + ` ON event_history AFTER INSERT AS BEGIN SET NOCOUNT ON;
				IF EXISTS (SELECT 1 FROM inserted i JOIN ` + e.ctl + ` c ON c.workflow_id = i.workflow_id) THROW 50000, 'cleat4167 test refusal', 1; END`,
		}
		drop = []string{`DROP TRIGGER IF EXISTS ` + trg, `DROP TABLE IF EXISTS ` + e.ctl}
	}
	// Registered BEFORE the statements run, so a failure half-way through creating them still drops what exists.
	t.Cleanup(func() {
		for _, q := range drop {
			if _, err := e.db.Exec(q); err != nil {
				t.Logf("cleanup: %s: %v", q, err)
			}
		}
	})
	for _, q := range create {
		if _, err := e.db.Exec(q); err != nil {
			t.Fatalf("installing the refusal trigger on %s: %v\n%s", e.dialect, err, q)
		}
	}
}

func (e *eventWriteBoundEnv) refuse(t *testing.T, id string) {
	t.Helper()
	if _, err := e.db.Exec(e.sqlFor(`INSERT INTO `+e.ctl+` (workflow_id) VALUES (?)`), id); err != nil {
		t.Fatalf("refusing %s: %v", id, err)
	}
}

func (e *eventWriteBoundEnv) unrefuse(id string) {
	_, _ = e.db.Exec(e.sqlFor(`DELETE FROM `+e.ctl+` WHERE workflow_id = ?`), id)
}

// sqlFor rewrites `?` placeholders for the dialect (one only).
func (e *eventWriteBoundEnv) sqlFor(q string) string {
	switch e.dialect {
	case testutil.DialectPostgres:
		return strings.Replace(q, "?", "$1", 1)
	case testutil.DialectMSSQL:
		return strings.Replace(q, "?", "@p1", 1)
	}
	return q
}

func (e *eventWriteBoundEnv) makeDue(t *testing.T, id string) {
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

// readState reads the columns the scenarios assert on, straight from the table (the pool of the dialect that sees every row).
func (e *eventWriteBoundEnv) readState(t *testing.T, id string) (count int64, pending string) {
	t.Helper()
	var q string
	switch e.dialect {
	case testutil.DialectPostgres:
		q = `SELECT write_failure_suspends, COALESCE(pending_terminal_status, '') FROM workflow_leases WHERE id = $1`
	case testutil.DialectMySQL:
		q = `SELECT write_failure_suspends, COALESCE(pending_terminal_status, '') FROM workflow_instances WHERE id = ?`
	default:
		q = `SELECT write_failure_suspends, COALESCE(pending_terminal_status, '') FROM workflow_instances WHERE id = @p1`
	}
	if err := e.admin.QueryRow(q, id).Scan(&count, &pending); err != nil {
		t.Fatalf("reading the counter of %s: %v", id, err)
	}
	return count, pending
}

// sideEffectTimes returns the persisted TimestampMs of every side effect in the run's history, in history order. It fails if the history is not in
// step order, because "consecutive side effects" in wantSideEffects relies on it.
func (e *eventWriteBoundEnv) sideEffectTimes(t *testing.T, id string) []int64 {
	t.Helper()
	history, err := e.store.LoadEventHistory(context.Background(), id)
	if err != nil {
		t.Fatalf("LoadEventHistory: %v", err)
	}
	var times []int64
	for i, ev := range history {
		if i > 0 && ev.Step <= history[i-1].Step {
			t.Fatalf("LoadEventHistory is not in step order: step %d follows step %d", ev.Step, history[i-1].Step)
		}
		if ev.EventType == engine.EventTypeSideEffect {
			times = append(times, ev.TimestampMs)
		}
	}
	return times
}

// worker builds a worker of its own, so its metrics registry starts at zero, with the egress floor lowered for the httptest service.
func (e *eventWriteBoundEnv) worker(t *testing.T, name string) (*Worker, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	w := newRealDeferPhaseWorker(t, e.db, e.store, logs)
	w.id = "ewb-" + name + "-" + e.suffix
	w.egress = &engine.EgressGuard{AllowLoopback: true, TenantOptional: func(context.Context) bool { return true }}
	// Residency off, so every sleep suspends. And a one-nanosecond flush window, so a refused per-step write is attempted once and not for 750 ms.
	w.flushRetryWindow = time.Nanosecond
	return w, logs
}

func (e *eventWriteBoundEnv) start(t *testing.T, name string, n int) string {
	t.Helper()
	id := fmt.Sprintf("ewb-%s-%s", name, e.suffix)
	in := json.RawMessage(fmt.Sprintf(`{"__entry_point":"event_write_loop","n":%d}`, n))
	if _, _, err := e.store.StartNewRun(context.Background(), id, e.defName, e.meta.WorkflowVersion, in, "", engine.DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun: %v", err)
	}
	return id
}

// ---- the cycle driver ----------------------------------------------------------------------------------------------------------------------

type cycleResult struct {
	k               int
	status          string
	count           int64
	pending         string
	nextWake        time.Time
	before, after   time.Time
	sideEffects     int     // len(seTimes)
	prevSideEffects int     // the previous cycle's sideEffects; 0 for cycle 0
	seTimes         []int64 // TimestampMs of every side effect in history order
	refusedByTest   bool
	claimedCounter  *int64
}

// runCycles drives the run one segment at a time until it is terminal, `terminating` (the bound fired), or maxCycles. refused(k) says whether
// cycle k's per-step write is refused. onCycle sees each cycle's outcome. Cycle 0 is the fresh start (never refused: it writes the defer
// registration and the first side effect).
func (e *eventWriteBoundEnv) runCycles(t *testing.T, w *Worker, id string, n, maxCycles int, refused func(k int) bool, onCycle func(r cycleResult)) cycleResult {
	t.Helper()
	ctx := context.Background()
	e.liftNow = func() { e.unrefuse(id) }
	t.Cleanup(func() { e.liftNow = func() {} })

	var last cycleResult
	var prevAfter time.Time
	for k := 0; k <= maxCycles; k++ {
		// A refusal is only made while the guest has an iteration left: with none left a refused cycle would replay to completion, and the
		// refusal would land on the cleanup call's event instead of a side effect. refused(k) is only consulted for a cycle that can be refused.
		r := cycleResult{k: k, prevSideEffects: last.sideEffects}
		r.refusedByTest = k > 0 && last.sideEffects < n && refused(k)
		if r.refusedByTest {
			e.refuse(t, id)
		} else {
			e.unrefuse(id)
		}
		if k > 0 {
			e.makeDue(t, id)
			// The replayed sleep's deadline is at most its anchor event's timestamp + 300 ms. That event was recorded before the previous
			// cycle ended, so real time past that end + 350 ms is past the deadline: the replayed sleep has elapsed, which is all this cycle
			// needs. (The first side effect's stamp can carry the database clock's offset, because the run row's created_at seeds the clock
			// before any event; for it alone the guarantee rests on that offset being small.)
			//
			// A fresh sleep usually suspends, because it starts within milliseconds of its own side effect. A segment that stalls 300 ms or
			// more after recording a side effect finds that sleep due as well and runs on into the next iteration. That schedule is legal,
			// and wantSideEffects admits it instead of betting against it (cleat#4917).
			time.Sleep(time.Until(prevAfter.Add(350 * time.Millisecond)))
		}
		// This worker has no heartbeat loop, so nothing advances lastHeartbeatOK, which is seeded at the worker's start. A run that outlasts
		// reclaimAfter() would then be presumed lost, and the cleanup defer's DurableCall (a fresh call) would be refused and record nothing
		// (callRecordsNothingHeartbeat): the finished run's total would read 1 short, by wall time and not by anything this test measures
		// (MEASURED 2026-12-11 under CPU load: interleaved read 81 where an unloaded run read 82; with this line, see the PR body). The
		// real heartbeat loop does this on every tick.
		w.lastHeartbeatOK.Store(time.Now().UnixNano())
		wf := claimOne(t, ctx, e.store, w.id, id)
		if wf.WriteFailureSuspends == nil {
			t.Fatalf("cycle %d: the claim did not read the counter", k)
		}
		c := *wf.WriteFailureSuspends
		r.claimedCounter = &c
		r.before = time.Now()
		runExecuteWorkflow(w, wf)
		r.after = time.Now()
		prevAfter = r.after

		got, err := e.store.GetWorkflowByID(ctx, id)
		if err != nil || got == nil {
			t.Fatalf("cycle %d: GetWorkflowByID = (%v, %v)", k, got, err)
		}
		r.status, r.nextWake = got.Status, got.NextWakeAt
		r.count, r.pending = e.readState(t, id)
		r.seTimes = e.sideEffectTimes(t, id)
		r.sideEffects = len(r.seTimes)
		onCycle(r)
		last = r
		if r.status == "done" || r.status == "failed" || r.status == "terminating" || r.status == "terminated" {
			return last
		}
	}
	return last
}

// maxGap is the largest gap between consecutive side-effect stamps in ms, 0 with fewer than two.
func maxGap(times []int64) int64 {
	var m int64
	for i := 1; i < len(times); i++ {
		if g := times[i] - times[i-1]; g > m {
			m = g
		}
	}
	return m
}

// cycleLog is the per-cycle line every scenario logs: it is the evidence of what a loaded run did.
func cycleLog(t *testing.T, r cycleResult) {
	t.Helper()
	var last int64
	if len(r.seTimes) > 0 {
		last = r.seTimes[len(r.seTimes)-1]
	}
	t.Logf("cycle %d: status=%s refused=%v counter=%d (claimed %d) side_effects=%d->%d (d%d) max_gap=%dms last_se_ms=%d after_ms=%d",
		r.k, r.status, r.refusedByTest, r.count, *r.claimedCounter, r.prevSideEffects, r.sideEffects, r.sideEffects-r.prevSideEffects, maxGap(r.seTimes), last, r.after.UnixMilli())
}

// wantSideEffects is the loop invariant, and every clause of it holds on every legal schedule (cleat#4917). A segment may be slow enough that its
// own sleep has also elapsed, and then it runs on and records the next side effect too, so a clean cycle's count is NOT exactly one more. What a
// schedule cannot change:
//
//  1. A refused cycle adds exactly one side effect: the refusal stops the guest at its next host call, so time cannot add a second.
//  2. A clean cycle that ends ready adds at least one.
//  3. The count never falls and never exceeds n.
//  4. Consecutive side effects are stamped at least 300 ms apart (integer arithmetic on the persisted values: the sleep sets the clock to its
//     anchor + 300, and the next event's stamp is clamped up to it).
//  5. No side effect after the first is stamped later than the end of the cycle that observed it (a sleep only completes once real time has passed
//     its deadline, so the stamp is at most real time at the recording, which is before the cycle ended). The first is exempt: before any event the
//     clock is seeded from the run row's created_at, which is the DATABASE's clock.
//
// A cycle that ends the run (status done) is not read HERE: `done` deletes the run's event_history (MEASURED 2026-12-11, both dialects: every done
// cycle read 0 side effects). What that cycle recorded is covered by the scenario's exact total, wantRunTotal, which reads workflow_instances.event_count
// (done does not clear it). The clauses on the cycles before it, plus that total, bound every cycle.
func wantSideEffects(t *testing.T, r cycleResult, n int) {
	t.Helper()
	if r.status == "done" {
		return
	}
	d := r.sideEffects - r.prevSideEffects
	switch {
	case r.sideEffects > n:
		t.Fatalf("cycle %d recorded %d side effects, more than the guest's %d iterations: a side effect served from history was recorded again", r.k, r.sideEffects, n)
	case d < 0:
		t.Fatalf("cycle %d: side effects fell from %d to %d: history lost an event", r.k, r.prevSideEffects, r.sideEffects)
	case r.refusedByTest && d != 1:
		t.Fatalf("cycle %d (refused): %d new side effects (%d->%d), want exactly 1: the refusal stops the guest at its next host call, so time cannot add a second", r.k, d, r.prevSideEffects, r.sideEffects)
	case !r.refusedByTest && r.status == "ready" && d < 1:
		t.Fatalf("cycle %d (clean, ready): no new side effect (%d->%d): the segment made no progress", r.k, r.prevSideEffects, r.sideEffects)
	}
	for i := 1; i < len(r.seTimes); i++ {
		if g := r.seTimes[i] - r.seTimes[i-1]; g < 300 {
			t.Fatalf("cycle %d: side effects %d and %d are %d ms apart, want >= 300: the sleep between them did not advance the clock by its duration", r.k, i-1, i, g)
		}
	}
	// Every stamp, not only the last: they are increasing while clause 4 holds, and this stays true of each one when it does not.
	for i := 1; i < len(r.seTimes); i++ {
		if r.seTimes[i] > r.after.UnixMilli() {
			t.Fatalf("cycle %d: side effect %d is stamped %d, after the cycle ended at %d: a sleep completed before its deadline", r.k, i, r.seTimes[i], r.after.UnixMilli())
		}
	}
}

// wantRunTotal asserts the exact number of events a run that finished `done` recorded. `done` deletes the run's event_history (finalize_workflow_status's
// terminal branch: migrations/postgres/016_the_change_feed_is_written_by_triggers.sql:258, migrations/mysql/014_query_state_carries_a_version.sql:102, migrations/mssql/022_query_state_carries_a_version.sql:127), so the done cycle's
// own side effects cannot be listed. workflow_instances.event_count is not touched by done, and every append sets it to the highest step plus one
// (eventCountAfter), which is the run's total because steps are dense from 0. The total is the defer registration, one side effect per iteration, and the
// cleanup defer's DurableCall: 2+n (MEASURED 2026-12-11, postgres and mysql, transient n=20 -> 22 and interleaved n=80 -> 82, unloaded; the guest's
// entry point runs its defer bodies before the result is reported, so the cleanup call's event lands in the done finalize). It is n iterations
// whatever the schedule: a stalled segment runs more iterations per cycle, never more in all, and replay records nothing twice.
func (e *eventWriteBoundEnv) wantRunTotal(t *testing.T, id string, n int, logs *syncBuffer) {
	t.Helper()
	got, err := e.store.GetEventCount(context.Background(), id)
	if err != nil {
		t.Fatalf("GetEventCount(%s): %v", id, err)
	}
	if want := 2 + n; got != want {
		t.Fatalf("the finished run recorded %d events, want exactly %d (the defer registration, %d side effects and the cleanup call): a step was lost or an extra one recorded (logs:\n%s)", got, want, n, logs.String())
	}
}

func backoffBracket(t *testing.T, r cycleResult) {
	t.Helper()
	want := engine.EventWriteBackoff(r.count)
	// 1 ms is the storage precision (MySQL timestamp(6), SQL Server datetimeoffset(7), PostgreSQL microseconds), not a timing allowance.
	lo, hi := r.before.Add(want-time.Millisecond), r.after.Add(want+time.Millisecond)
	if r.nextWake.Before(lo) || r.nextWake.After(hi) {
		t.Fatalf("cycle %d (count %d): next_wake_at %s is outside [%s, %s]: the wake is not now + %s", r.k, r.count, r.nextWake.UTC().Format(time.RFC3339Nano), lo.UTC().Format(time.RFC3339Nano), hi.UTC().Format(time.RFC3339Nano), want)
	}
}

// ---- scenarios -----------------------------------------------------------------------------------------------------------------------------

func (e *eventWriteBoundEnv) persistent(t *testing.T) {
	ctx := context.Background()
	// n only enters through the input: the run is refused from cycle 1 and fails at cycle 20, however many iterations a stalled segment used.
	const n = 1000
	id := e.start(t, "persistent", n)
	w, logs := e.worker(t, "persistent")

	intervals := []time.Duration{}
	c0 := 0 // cycle 0's side effects: 1, or more if cycle 0 itself stalled; the refused cycles then add exactly one each
	end := e.runCycles(t, w, id, n, 30, func(k int) bool { return k <= 20 }, func(r cycleResult) {
		cycleLog(t, r)
		wantSideEffects(t, r, n)
		if r.k == 0 {
			c0 = r.sideEffects
			if r.status != "ready" || r.count != 0 {
				t.Fatalf("cycle 0 (clean) ended %s with counter %d, want ready/0 (logs:\n%s)", r.status, r.count, logs.String())
			}
			return
		}
		if r.k == 1 && r.status != "ready" {
			// PRECONDITION, asserted: the first refused cycle must end ready with counter 1. `failed` with the finalize's error would mean the
			// wrapper is not on the execution path (storeFor -> scopeToTenant returns an unknown type unchanged) and the refusal was never lifted.
			t.Fatalf("PRECONDITION: cycle 1 ended %q, want ready with the counter at 1; the wrapper is probably not on the execution path (logs:\n%s)", r.status, logs.String())
		}
		if r.k <= 19 {
			if r.status != "ready" || r.count != int64(r.k) {
				t.Fatalf("cycle %d: status=%q counter=%d, want ready/%d (logs:\n%s)", r.k, r.status, r.count, r.k, logs.String())
			}
			backoffBracket(t, r)
			intervals = append(intervals, engine.EventWriteBackoff(r.count))
		}
	})

	if end.status == "done" {
		t.Fatalf("UNMEASURED: the run finished at cycle %d (cycle 0 recorded %d of %d) before 20 refusals", end.k, c0, n)
	}
	// Cycle 20: the 20th consecutive failed segment ends the run.
	if end.k != 20 || end.status != "terminating" || end.pending != "failed" || end.count != 20 {
		t.Fatalf("after cycle %d: status=%q pending=%q counter=%d, want cycle 20 / terminating / failed / 20 (logs:\n%s)", end.k, end.status, end.pending, end.count, logs.String())
	}
	if end.sideEffects != c0+20 {
		t.Fatalf("the bound's mark persisted %d side effects, want %d (cycle 0's %d plus one per refused cycle): the refused event must land with the failure", end.sideEffects, c0+20, c0)
	}
	want := []time.Duration{5, 10, 20, 40, 80, 160, 300, 300}
	for i, d := range want {
		if intervals[i] != d*time.Second {
			t.Fatalf("interval %d = %s, want %s: the backoff is not 5, 10, 20, 40, 80, 160 s and then the 300 s ceiling", i+1, intervals[i], d*time.Second)
		}
	}
	if len(intervals) != 19 || intervals[18] != 300*time.Second {
		t.Fatalf("%d intervals, last %s, want 19 ending at the 300 s ceiling", len(intervals), intervals[len(intervals)-1])
	}

	// Then the defer segment: the control row is gone, the run's registered defer runs, and the recorded failure is applied.
	claimed := claimOne(t, ctx, e.store, w.id, id)
	if claimed.PendingTerminalStatus != "failed" {
		t.Fatalf("the defer claim carried PendingTerminalStatus %q, want failed", claimed.PendingTerminalStatus)
	}
	runExecuteWorkflow(w, claimed)
	got, err := e.store.GetWorkflowByID(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("GetWorkflowByID = (%v, %v)", got, err)
	}
	if got.Status != "failed" {
		t.Fatalf("final status %q, want failed (logs:\n%s)", got.Status, logs.String())
	}
	for _, sub := range []string{"event_write_failures_exhausted", "write_failure_suspends reached 20 (limit 20)", "cleat4167 test refusal"} {
		if !strings.Contains(got.Error, sub) {
			t.Errorf("error_msg %q does not contain %q", got.Error, sub)
		}
	}
	if got.ErrorCode != engine.ErrPermanent.String() || got.ErrorOp != "event_write" {
		t.Errorf("error_code=%q error_op=%q, want %q / event_write", got.ErrorCode, got.ErrorOp, engine.ErrPermanent.String())
	}
	if !e.calls.has("cleanup/bound") {
		t.Errorf("the run's registered defer did not run (the service saw %v): the bound must fail the run through its defer segment", e.calls.all())
	}
	if again, err := e.store.ClaimWorkflows(ctx, w.id, 50); err != nil {
		t.Fatalf("ClaimWorkflows: %v", err)
	} else {
		for _, c := range again {
			if c.ID == id {
				t.Errorf("a failed run was claimed again")
			}
			_ = e.store.ReleaseWorkflow(ctx, c.ID, w.id, c.Generation, c.NextWakeAt)
		}
	}
	retrying, exhausted := suspendSamples(t, w)
	if retrying != 19 || exhausted != 1 {
		t.Errorf("cleat_event_write_suspends_total: retrying=%v exhausted=%v, want 19 and 1", retrying, exhausted)
	}
}

func (e *eventWriteBoundEnv) transient(t *testing.T) {
	// n leaves room for stalled segments that consume more than one iteration each: the run must still be alive at cycle 4.
	const n = 20
	id := e.start(t, "transient", n)
	w, logs := e.worker(t, "transient")
	end := e.runCycles(t, w, id, n, n+2, func(k int) bool { return k <= 3 }, func(r cycleResult) {
		cycleLog(t, r)
		wantSideEffects(t, r, n)
		switch {
		case r.k == 0:
			if r.count != 0 {
				t.Fatalf("cycle 0: counter %d, want 0 (logs:\n%s)", r.count, logs.String())
			}
		case r.k <= 3 && r.refusedByTest:
			if r.count != int64(r.k) {
				t.Fatalf("cycle %d (refused): counter %d, want %d (logs:\n%s)", r.k, r.count, r.k, logs.String())
			}
			backoffBracket(t, r)
		case r.k <= 3:
			// runCycles refuses a cycle only while the guest has an iteration left. A stalled cycle 0 that records n-1 side effects leaves cycle 1's
			// refusal to write the n-th, and cycle 2 then legally replays to done unrefused: not a failure of the counter, but a schedule on which the
			// refused-counter protocol was never exercised (cleat#4917).
			t.Fatalf("UNMEASURED: cycle %d was not refused (side effects already at %d), so the refused-counter protocol cannot be checked (logs:\n%s)", r.k, r.prevSideEffects, logs.String())
		case r.k == 4:
			if r.status != "ready" {
				t.Fatalf("UNMEASURED: cycle 4 ended %q; the clear is only made by a clean segment that ends ready (clearEventWriteFailures)", r.status)
			}
			if *r.claimedCounter != 3 {
				t.Fatalf("cycle 4 claimed counter %d, want 3 (logs:\n%s)", *r.claimedCounter, logs.String())
			}
			if r.count != 0 {
				t.Fatalf("counter after cycle 4 = %d, want 0: the claim read 3 at cycle 4, so the first clean segment must clear it (logs:\n%s)", r.count, logs.String())
			}
		default:
			if r.status == "ready" && r.count != 0 {
				t.Fatalf("cycle %d (clean): counter %d, want 0 (logs:\n%s)", r.k, r.count, logs.String())
			}
		}
	})
	if end.k < 4 {
		t.Fatalf("UNMEASURED: the run ended at cycle %d, before the clean cycle 4 that clears the counter (logs:\n%s)", end.k, logs.String())
	}
	if end.status != "done" {
		t.Fatalf("the run ended %q, want done (logs:\n%s)", end.status, logs.String())
	}
	e.wantRunTotal(t, id, n, logs)
	if !e.calls.has("cleanup/bound") {
		t.Errorf("the run's cleanup defer did not run on completion (the service saw %v)", e.calls.all())
	}
}

func (e *eventWriteBoundEnv) interleaved(t *testing.T) {
	// 25 alternating refusals need at least 50 iterations: 25 refused plus 25 clean cycles. A segment that stalls past its sleep consumes an extra
	// iteration. Under a sustained stall the schedule phase-locks and EVERY clean cycle can spend one: up to 25 of the 30 spare, leaving about 5
	// (#4945 MEASURED 2026-12-11: all 26 clean interleaved cycles of a run recorded two side effects). n = 80 still covers that; if a heavier stall
	// exhausts it, the UNMEASURED fatal on `refusals != 25` below reports it instead of a false red (cleat#4917).
	const n = 80
	id := e.start(t, "interleaved", n)
	w, logs := e.worker(t, "interleaved")
	refusals := 0
	end := e.runCycles(t, w, id, n, n+1, func(k int) bool { return k%2 == 1 && refusals < 25 }, func(r cycleResult) {
		cycleLog(t, r)
		wantSideEffects(t, r, n)
		if r.refusedByTest {
			refusals++
			if r.count != 1 {
				t.Fatalf("cycle %d (refused): counter %d, want 1: the clean cycle before it must have reset it (logs:\n%s)", r.k, r.count, logs.String())
			}
			backoffBracket(t, r)
		} else if r.k > 0 && r.status != "done" && r.count != 0 {
			t.Fatalf("cycle %d (clean): counter %d, want 0 (logs:\n%s)", r.k, r.count, logs.String())
		}
		if r.status == "terminating" || r.status == "failed" {
			t.Fatalf("cycle %d: a run whose failures are never consecutive was %s after %d refusals (logs:\n%s)", r.k, r.status, refusals, logs.String())
		}
	})
	if refusals != 25 {
		t.Fatalf("UNMEASURED: the run finished at cycle %d with %d of %d side effects after only %d refusals, want 25 (more than the bound of 20): in-segment stalls consumed the iterations the window needed", end.k, end.prevSideEffects, n, refusals)
	}
	if end.status != "done" {
		t.Fatalf("the run ended %q, want done (logs:\n%s)", end.status, logs.String())
	}
	e.wantRunTotal(t, id, n, logs)
}

// stopped calls countEventWriteFailure directly, because a guest-driven cycle cannot reach it: execute's own shutdown release comes first. A stopped
// worker counts nothing and writes nothing; the same call from a worker that is not stopped does fire the bound (the positive control).
func (e *eventWriteBoundEnv) stopped(t *testing.T) {
	ctx := context.Background()
	id := e.start(t, "stopped", 3)
	w, _ := e.worker(t, "stopped")
	counter := e.base.(engine.EventWriteFailureCounter)

	wf := claimOne(t, ctx, e.base, w.id, id)
	for i := int64(1); i <= 19; i++ {
		if n, err := counter.NoteEventWriteFailure(ctx, id, w.id, wf.Generation); err != nil || n != i {
			t.Fatalf("Note %d = (%d, %v)", i, n, err)
		}
	}
	suspended := &engine.SuspendResult{EventWriteFailure: "x", SuspendUntil: time.Now()}

	// A cancelled worker context: the worker is shutting down.
	w.cancel()
	if _, stop := w.countEventWriteFailure(wf, e.base, suspended, nil, time.Now(), nil); !stop {
		t.Fatalf("a stopped worker did not report stop=true")
	}
	if count, pending := e.readState(t, id); count != 19 || pending != "" {
		t.Fatalf("a stopped worker counted: counter %d (want 19), pending_terminal_status %q (want none): the bound must not fire because of a shutdown", count, pending)
	}
	if got, err := e.base.GetWorkflowByID(ctx, id); err != nil || got == nil || got.Status != "ready" {
		t.Fatalf("after the stopped call the run is %v (err %v), want released to ready", got, err)
	}
	if s := samplesOf(t, w.Metrics, "cleat_event_write_suspends_total"); len(s) != 0 {
		t.Fatalf("a stopped worker recorded cleat_event_write_suspends_total samples %v, want none", s)
	}

	// The positive control: a worker that is not stopped, the same call, fires the bound.
	w2, _ := e.worker(t, "stopped2")
	e.makeDue(t, id)
	wf2 := claimOne(t, ctx, e.base, w2.id, id)
	if _, stop := w2.countEventWriteFailure(wf2, e.base, suspended, nil, time.Now(), nil); !stop {
		t.Fatalf("the bound did not report stop=true")
	}
	if count, pending := e.readState(t, id); count != 20 || pending != "failed" {
		t.Fatalf("a worker that is not stopped: counter %d (want 20), pending_terminal_status %q (want failed)", count, pending)
	}
	if got, err := e.base.GetWorkflowByID(ctx, id); err != nil || got == nil || got.Status != "terminating" {
		t.Fatalf("after the bound the run is %v (err %v), want terminating", got, err)
	}

	// Leave nothing behind: the package refuses to finish with a run ready or terminating in its databases. The defer segment's own finalize
	// applies the recorded failure.
	w2.finishDeferPhase(claimOne(t, ctx, e.base, w2.id, id), e.base, nil, nil, time.Now())
	if got, err := e.base.GetWorkflowByID(ctx, id); err != nil || got == nil || got.Status != "failed" {
		t.Fatalf("after its defer phase the run is %v (err %v), want failed", got, err)
	}
}

func suspendSamples(t *testing.T, w *Worker) (retrying, exhausted float64) {
	t.Helper()
	for _, s := range samplesOf(t, w.Metrics, "cleat_event_write_suspends_total") {
		switch s.labels["state"] {
		case "retrying":
			retrying += s.value
		case "exhausted":
			exhausted += s.value
		default:
			t.Errorf("an unexpected state %q in cleat_event_write_suspends_total", s.labels["state"])
		}
	}
	return retrying, exhausted
}

// buildEventWriteBoundFixture builds testdata/eventwritebound the way the other worker tests build theirs.
func buildEventWriteBoundFixture(t *testing.T) []byte {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	root := filepath.Dir(filepath.Dir(cwd)) // cmd/cleat-worker -> repo root
	out := t.TempDir()
	cmd := exec.Command("go", "run", filepath.Join(root, "cmd", "cleat"), "build", "--target", "go", "-o", out, filepath.Join(root, "testdata", "eventwritebound"))
	cmd.Dir = root
	cmd.Env = os.Environ()
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cleat build failed:\n%s\n%v", string(b), err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("reading build output: %v", err)
	}
	for _, en := range entries {
		if strings.HasSuffix(en.Name(), ".wasm") {
			b, err := os.ReadFile(filepath.Join(out, en.Name()))
			if err != nil {
				t.Fatalf("reading %s: %v", en.Name(), err)
			}
			return b
		}
	}
	t.Fatalf("no .wasm in the build output")
	return nil
}

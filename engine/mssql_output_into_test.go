package engine

// cleat#4553 slice 0, SQL Server. The change feed's SQL Server producers are
// AFTER INSERT/UPDATE/DELETE triggers on workflow_instances. SQL Server refuses,
// per DML type, any statement of that type carrying an OUTPUT clause WITHOUT an
// INTO clause when the target table has an enabled trigger of that type
// (Msg 334). Four statements in this package are in that shape, so installing
// the trigger as-is would stop SQL Server workers claiming work.
//
// This file holds the two pieces that keep them rewritten:
//
//  1. TestMSSQLAnAfterUpdateTriggerDoesNotRefuseTheFourWorkflowInstanceStatements
//     -- the known-positive. It installs a trivial AFTER UPDATE trigger in a
//     database of its own and drives the four statements through the real
//     store methods. On the pre-rewrite code it fails four times with Msg 334;
//     on the rewritten code it passes and asserts the positive effects.
//  2. TestEveryOutputOnWorkflowInstancesHasAnInto -- the guard. It scans every
//     SQL-shaped Go string literal and every migrations/mssql/*.sql file for an
//     OUTPUT INSERTED|DELETED with no INTO on a statement whose DML target is
//     workflow_instances. TestTheOutputIntoGuardFlagsItsOwnKnownPositives is its
//     in-test known-positive table, in both directions.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"

	"github.com/cleat-team/cleat/engine/testutil"
)

// ---------------------------------------------------------------------------
// 1. The known-positive
// ---------------------------------------------------------------------------

// TestMSSQLAnAfterUpdateTriggerDoesNotRefuseTheFourWorkflowInstanceStatements
// installs an AFTER UPDATE trigger on dbo.workflow_instances and asserts that
// each of the four store paths still works.
//
// It is a known-positive, not a wish: on the tree before the rewrite it fails
// with Msg 334 for each of the four statements. The trigger is in a database of
// this test's own, because it would refuse every other test in this binary that
// shares CI's database.
//
// The trigger body is only `INSERT INTO <scratch> SELECT id FROM inserted` -- no
// result set, as the design says a trigger body must not return one. It
// deliberately does NOT carry `SET NOCOUNT ON`: the task prescribes that body,
// and go-mssqldb skips DONE tokens (see goStringLiterals' neighbour,
// processQueryResponse), so a rowcount from the trigger is not a result set to
// this driver. Whether a trigger body perturbs RowsAffected on a statement that
// DECIDES anything is UNMEASURED here; no statement in this test's paths reads
// RowsAffected off workflow_instances (the claim path reads it off
// concurrency_keys and queue_holders, which carry no trigger).
//
// ARM ORDER IS LOAD-BEARING. The finalize and expire seeds leave rows in
// 'terminating' whose next_wake_at is now (TerminateWorkflow sets it), and
// claimWorkflowsOnce's step 1 admits w.status IN ('ready','terminating') with
// next_wake_at <= SYSUTCDATETIME(). The claim arm therefore runs FIRST, before
// any other arm seeds a row, which is what lets it assert exactly its own four
// ids.
func TestMSSQLAnAfterUpdateTriggerDoesNotRefuseTheFourWorkflowInstanceStatements(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	raw := testutil.MSSQLTestDB(t)
	ctx := context.Background()

	db, dsn := mssqlPrivateDB4553(t, raw, "trigger")
	store := mssqlPrivateStore4553(t, dsn)

	const defName = "output-into-trigger"
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{
		Name: defName, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d},
		ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		t.Fatalf("DeployWorkflowDef: %v", err)
	}

	// The trigger is installed BEFORE any arm seeds a row, so that every write
	// its rows receive afterwards is attributable. It is created here rather
	// than in the subtests because the absence of the trigger is what would
	// make the whole test vacuous.
	for _, stmt := range []string{
		`CREATE TABLE dbo.cleat_4553_s0_trigger_writes (
			id nvarchar(255) NOT NULL,
			at datetimeoffset(7) NOT NULL DEFAULT SYSUTCDATETIME()
		)`,
		`CREATE TRIGGER dbo.trg_4553_s0_probe ON dbo.workflow_instances AFTER UPDATE AS
		BEGIN
			INSERT INTO dbo.cleat_4553_s0_trigger_writes (id) SELECT id FROM inserted
		END`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("install the probe trigger (%s): %v", firstLine(stmt), err)
		}
	}

	// Control 1: the trigger is really there and really enabled. Without this,
	// a trigger that failed to install and a rewrite that works are the same
	// green.
	var triggers int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sys.triggers
		WHERE name = 'trg_4553_s0_probe' AND is_disabled = 0
	`).Scan(&triggers); err != nil {
		t.Fatalf("count the probe trigger: %v", err)
	}
	if triggers != 1 {
		t.Fatalf("the probe trigger is not installed and enabled (%d rows in sys.triggers) -- "+
			"every arm below would pass without proving anything", triggers)
	}

	// Each arm is its own subtest so one Msg 334 does not hide the other three:
	// the point of this test is four error lines, not one.

	// --- arm 1: claimWorkflowsOnce step 4 -------------------------------
	t.Run("claim", func(t *testing.T) {
		ids := seedReadyRuns4553(t, ctx, store, defName, "claim", 4)
		before := triggerWritesFor4553(t, db, ids)

		claimed, err := store.ClaimWorkflows(ctx, "w-claim", 10)
		if err != nil {
			assertNotMsg334(t, err, "ClaimWorkflows")
			t.Fatalf("ClaimWorkflows: %v", err)
		}
		got := map[string]bool{}
		for _, wf := range claimed {
			got[wf.ID] = true
			if wf.Status != "running" {
				t.Errorf("%s: status %q after claim, want running", wf.ID, wf.Status)
			}
			if wf.AssignedTo != "w-claim" {
				t.Errorf("%s: assigned_to %q after claim, want w-claim", wf.ID, wf.AssignedTo)
			}
		}
		if len(claimed) != len(ids) {
			t.Fatalf("claimed %d runs, want exactly the %d seeded: got %v want %v",
				len(claimed), len(ids), got, ids)
		}
		for _, id := range ids {
			if !got[id] {
				t.Errorf("seeded run %s was not claimed", id)
			}
		}
		// Control 2, scoped to this arm's own ids: the rewritten statement
		// reached the trigger. A snapshot taken before the arm (rather than at
		// the start of the test) is what makes the growth attributable to this
		// statement rather than to the seed.
		if after := triggerWritesFor4553(t, db, ids); after <= before {
			t.Fatalf("the probe trigger recorded %d write(s) for this arm's ids, was %d before the claim -- "+
				"the UPDATE did not reach the trigger, so this arm proves nothing", after, before)
		}
	})

	// --- arm 2: claimStickyWorkflowsOnce --------------------------------
	t.Run("sticky", func(t *testing.T) {
		ids := seedReadyRuns4553(t, ctx, store, defName, "sticky", 1)
		id := ids[0]
		if err := store.UpdateStickyWorker(ctx, id, "w-sticky"); err != nil {
			assertNotMsg334(t, err, "UpdateStickyWorker")
			t.Fatalf("UpdateStickyWorker: %v", err)
		}
		before := triggerWritesFor4553(t, db, ids)

		claimed, err := store.ClaimStickyWorkflows(ctx, "w-sticky", 10)
		if err != nil {
			assertNotMsg334(t, err, "ClaimStickyWorkflows")
			t.Fatalf("ClaimStickyWorkflows: %v", err)
		}
		if len(claimed) != 1 || claimed[0].ID != id {
			t.Fatalf("ClaimStickyWorkflows returned %d run(s) (%v), want exactly %s",
				len(claimed), claimedIDs4553(claimed), id)
		}
		if claimed[0].AssignedTo != "w-sticky" {
			t.Errorf("%s: assigned_to %q after the sticky claim, want w-sticky", id, claimed[0].AssignedTo)
		}
		if after := triggerWritesFor4553(t, db, ids); after <= before {
			t.Fatalf("the probe trigger recorded %d write(s) for %s, was %d before the sticky claim -- "+
				"the UPDATE did not reach the trigger", after, id, before)
		}
	})

	// --- arm 3: finalizeDeferPhaseOnce ----------------------------------
	t.Run("finalize", func(t *testing.T) {
		id, generation := seedDeferPhaseRun4553(t, ctx, store, defName, "finalize", false)
		before := triggerWritesFor4553(t, db, []string{id})

		if err := store.FinalizeDeferPhase(ctx, id, "w-fin", generation, nil); err != nil {
			assertNotMsg334(t, err, "FinalizeDeferPhase")
			t.Fatalf("FinalizeDeferPhase: %v", err)
		}
		status, pending, assigned := readRunState4553(t, ctx, store, id)
		if status != statusTerminated {
			t.Errorf("%s: status %q after finalize, want %q", id, status, statusTerminated)
		}
		if pending.Valid {
			t.Errorf("%s: pending_terminal_status is %q after finalize, want NULL", id, pending.String)
		}
		if assigned.Valid {
			t.Errorf("%s: assigned_to is %q after finalize, want NULL", id, assigned.String)
		}
		if after := triggerWritesFor4553(t, db, []string{id}); after <= before {
			t.Fatalf("the probe trigger recorded %d write(s) for %s, was %d before the finalize -- "+
				"the UPDATE did not reach the trigger", after, id, before)
		}
	})

	// --- arm 4: expireDeferPhasesOnce -----------------------------------
	t.Run("expire", func(t *testing.T) {
		id, _ := seedDeferPhaseRun4553(t, ctx, store, defName, "expire", true)
		before := triggerWritesFor4553(t, db, []string{id})

		expired, err := store.ExpireDeferPhases(ctx)
		if err != nil {
			assertNotMsg334(t, err, "ExpireDeferPhases")
			t.Fatalf("ExpireDeferPhases: %v", err)
		}
		// The id, not the count, is the claim: a row left behind by a failing
		// finalize arm would inflate a count.
		if expired < 1 {
			t.Fatalf("ExpireDeferPhases expired %d run(s), want at least %s", expired, id)
		}
		status, pending, _ := readRunState4553(t, ctx, store, id)
		if pending.Valid {
			t.Errorf("%s: pending_terminal_status is %q after the expire sweep, want NULL", id, pending.String)
		}
		if status != statusTerminated {
			t.Errorf("%s: status %q after the expire sweep, want %q", id, status, statusTerminated)
		}
		if after := triggerWritesFor4553(t, db, []string{id}); after <= before {
			t.Fatalf("the probe trigger recorded %d write(s) for %s, was %d before the expire sweep -- "+
				"the UPDATE did not reach the trigger", after, id, before)
		}
	})
}

// assertNotMsg334 turns the known-positive's expected failure into a message
// that names the statement under test and the server's own words.
//
// Errors are matched by NUMBER, not by text: go-mssqldb's Error() prints
// "mssql: <message>" and does not carry the number, and errors.As survives the
// fmt.Errorf("... : %w", err) wrapping each store method applies.
func assertNotMsg334(t *testing.T, err error, what string) {
	t.Helper()
	var mssqlErr mssql.Error
	if errors.As(err, &mssqlErr) {
		t.Logf("%s failed with SQL Server error %d: %s", what, mssqlErr.Number, mssqlErr.Message)
	}
}

// seedReadyRuns4553 starts n ready runs and returns their ids.
//
// A plain StartNewRun leaves status='ready' and next_wake_at at its schema
// default (SYSUTCDATETIME()), which is what claimWorkflowsOnce's step 1 wants.
func seedReadyRuns4553(t *testing.T, ctx context.Context, store *MSSQLStore, defName, arm string, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("cleat-4553-s0-%s-%d", arm, i)
		if _, _, err := store.StartNewRun(ctx, id, defName, 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
			t.Fatalf("StartNewRun %s: %v", id, err)
		}
		ids = append(ids, id)
	}
	return ids
}

// seedDeferPhaseRun4553 creates a run that owes a defer phase and leaves it in
// 'terminating' with an assigned worker, returning the id and the generation the
// row actually holds.
//
// Every step here uses a path that does NOT touch one of the four rewritten
// statements: StartNewRun is an INSERT, AppendEventHistoryBatch writes
// event_history, and TerminateWorkflow's defer-phase branch is a plain UPDATE
// with no OUTPUT. The one raw UPDATE below sets the worker and (for the expire
// arm) moves the deadline into the past; it is issued inside a
// beginTxWithContext transaction so SESSION_CONTEXT is set and the RLS policy
// admits the row.
//
// generation is read back rather than computed: TerminateWorkflow already
// bumped it (generation = generation + 1), and the finalize fences on the value
// the row holds.
func seedDeferPhaseRun4553(t *testing.T, ctx context.Context, store *MSSQLStore, defName, arm string, pastDeadline bool) (string, int64) {
	t.Helper()
	id := "cleat-4553-s0-" + arm + "-0"
	if _, _, err := store.StartNewRun(ctx, id, defName, 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("StartNewRun %s: %v", id, err)
	}
	if err := store.AppendEventHistoryBatch(ctx, id, []EventRecord{
		{Step: 0, EventType: EventTypeDefer, DeferID: "defer-0", DeferDescription: "release the lock"},
	}); err != nil {
		t.Fatalf("AppendEventHistoryBatch (defer): %v", err)
	}
	if err := store.TerminateWorkflow(ctx, id, "cleat#4553 s0 seed"); err != nil {
		t.Fatalf("TerminateWorkflow %s: %v", id, err)
	}

	tx, err := store.beginTxWithContext(ctx)
	if err != nil {
		t.Fatalf("seed %s: begin: %v", id, err)
	}
	defer tx.Rollback()
	deadline := ""
	if pastDeadline {
		deadline = ", defer_phase_deadline = DATEADD(SECOND, -300, SYSUTCDATETIME())"
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances SET assigned_to = @p1`+deadline+`
		WHERE id = @p2 AND tenant_id = @p3
	`, sql.Named("p1", "w-fin"), sql.Named("p2", id), sql.Named("p3", DefaultTenantUUID)); err != nil {
		t.Fatalf("seed %s: set the worker/deadline: %v", id, err)
	}
	var status string
	var generation int64
	if err := tx.QueryRowContext(ctx, `
		SELECT status, generation FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2
	`, sql.Named("p1", id), sql.Named("p2", DefaultTenantUUID)).Scan(&status, &generation); err != nil {
		t.Fatalf("seed %s: read the seeded state: %v", id, err)
	}
	if status != statusTerminating {
		t.Fatalf("seed %s: status %q, want %q -- the defer phase was not entered, so this arm would "+
			"prove nothing about the statement it names", id, status, statusTerminating)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("seed %s: commit: %v", id, err)
	}
	return id, generation
}

// readRunState4553 reads status, pending_terminal_status and assigned_to
// through a transaction opened by the store, NOT through the plain pool: the
// table carries an RLS policy, and a connection with no SESSION_CONTEXT sees no
// rows at all -- which reads as "the row vanished" rather than "the reader is
// unscoped".
func readRunState4553(t *testing.T, ctx context.Context, store *MSSQLStore, id string) (string, sql.NullString, sql.NullString) {
	t.Helper()
	tx, err := store.beginTxWithContext(ctx)
	if err != nil {
		t.Fatalf("re-read %s: begin: %v", id, err)
	}
	defer tx.Rollback()
	var status string
	var pending, assigned sql.NullString
	if err := tx.QueryRowContext(ctx, `
		SELECT status, pending_terminal_status, assigned_to
		FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2
	`, sql.Named("p1", id), sql.Named("p2", DefaultTenantUUID)).Scan(&status, &pending, &assigned); err != nil {
		t.Fatalf("re-read %s: %v", id, err)
	}
	return status, pending, assigned
}

// triggerWritesFor4553 counts the probe trigger's rows for the given ids.
func triggerWritesFor4553(t *testing.T, db *sql.DB, ids []string) int {
	t.Helper()
	if len(ids) == 0 {
		return 0
	}
	args := make([]any, 0, len(ids))
	placeholders := make([]string, 0, len(ids))
	for i, id := range ids {
		name := fmt.Sprintf("id%d", i)
		placeholders = append(placeholders, "@"+name)
		args = append(args, sql.Named(name, id))
	}
	var n int
	q := `SELECT COUNT(*) FROM dbo.cleat_4553_s0_trigger_writes WHERE id IN (` +
		strings.Join(placeholders, ", ") + `)`
	if err := db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("count probe trigger writes: %v", err)
	}
	return n
}

func claimedIDs4553(wfs []*WorkflowInstance) []string {
	out := make([]string, 0, len(wfs))
	for _, wf := range wfs {
		out = append(out, wf.ID)
	}
	return out
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// mssqlPrivateDB4553 creates a database named cleat_test_4553_s0_<suffix> on the
// server CLEAT_TEST_MSSQL points at, applies the shipped migrations, and
// registers a t.Cleanup that drops it.
//
// A database of its own is mandatory here rather than tidy: the trigger this
// test installs would refuse all four statements for every other test in this
// binary that shares CI's database.
//
// The drop is registered BEFORE the pool is opened, so LIFO runs db.Close first
// and the drop second -- the ordering cmd/cleat-worker/tenant_isolation_mssql_test.go
// records the failure of.
func mssqlPrivateDB4553(t *testing.T, raw *sql.DB, suffix string) (*sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	dbName := "cleat_test_4553_s0_" + suffix

	drop := fmt.Sprintf(
		"IF DB_ID('%s') IS NOT NULL BEGIN ALTER DATABASE [%s] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [%s]; END",
		dbName, dbName, dbName)
	if _, err := raw.ExecContext(ctx, drop); err != nil {
		t.Fatalf("drop any %s left by a prior interrupted run: %v", dbName, err)
	}
	if _, err := raw.ExecContext(ctx, "CREATE DATABASE ["+dbName+"]"); err != nil {
		t.Fatalf("create %s: %v", dbName, err)
	}
	t.Cleanup(func() {
		if _, err := raw.ExecContext(context.Background(), drop); err != nil {
			t.Logf("cleanup: drop %s: %v", dbName, err)
		}
	})

	base := os.Getenv("CLEAT_TEST_MSSQL")
	if base == "" {
		base = "sqlserver://sa:CleatTest123!@localhost:1433?database=cleat"
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse CLEAT_TEST_MSSQL: %v", err)
	}
	q := u.Query()
	q.Set("database", dbName)
	u.RawQuery = q.Encode()
	dsn := u.String()

	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dbName, err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("ping %s: %v", dbName, err)
	}

	testutil.SetupMSSQLFullSchema(t, db)
	return db, dsn
}

// mssqlPrivateStore4553 opens a tenant-scoped store on the private database,
// through the same factory production uses (so SESSION_CONTEXT is set).
func mssqlPrivateStore4553(t *testing.T, dsn string) *MSSQLStore {
	t.Helper()
	ws, closer, err := NewMSSQLStoreFactory(dsn).OpenStore(context.Background(), DefaultTenantUUID, "default")
	if err != nil {
		t.Fatalf("OpenStore on the private database: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	store, ok := ws.(*MSSQLStore)
	if !ok {
		t.Fatalf("OpenStore returned %T, want *MSSQLStore", ws)
	}
	return store
}

// ---------------------------------------------------------------------------
// 2. The guard
// ---------------------------------------------------------------------------

// bareOutput is one OUTPUT clause found on a statement whose DML target is
// workflow_instances, with no INTO.
type bareOutput struct {
	target string // the DML target table, lowercased
	clause string // the OUTPUT clause, for the failure message
	offset int    // byte offset of the OUTPUT keyword within the scanned SQL
}

// dmlTargetRe extracts the table a statement modifies. It is anchored at the
// start of the statement and requires the table name IMMEDIATELY after the verb
// (allowing TOP (n), FROM, INTO and a schema qualifier), which is what keeps
// `INSERT INTO event_history ... SELECT ... FROM workflow_instances` out: the
// SELECT reads workflow_instances but the statement does not modify it.
//
// OUT OF SCOPE, deliberately and visibly: the T-SQL alias-FROM update
// (`UPDATE w SET ... FROM workflow_instances w ... OUTPUT ...`) and a
// CTE-prefixed DML statement (`;WITH cte AS (...) UPDATE workflow_instances`).
// Neither has the table token immediately after the verb, so both are invisible
// to this pattern. Nothing in the tree uses either form today (measured
// 2026-12-04: `git grep -nE 'UPDATE +[A-Za-z_]+ +SET .* FROM +workflow_instances'`
// returns nothing), but a future one carrying an OUTPUT without INTO would read
// green forever. The known-positive table below carries both as "must pass (out
// of scope)" rows so the blind spot is a recorded decision rather than a
// silence; widening the pattern is the next author's call, not a defect this
// guard hides.
var dmlTargetRe = regexp.MustCompile(
	`(?is)^\s*(?:UPDATE|DELETE|INSERT|MERGE)\b\s*(?:TOP\s*\(\s*\d+\s*\)\s*)?(?:FROM\s+)?(?:INTO\s+)?(?:\[?\w+\]?\s*\.\s*)?\[?(\w+)\]?`)

// outputClauseEnd ends the OUTPUT clause: the OUTPUT list runs until the next
// clause that can follow it.
var outputClauseEnd = regexp.MustCompile(`(?is)\b(?:WHERE|FROM|SET|OPTION|WHEN|VALUES)\b`)

var (
	outputKeywordRe     = regexp.MustCompile(`(?i)\bOUTPUT\b`)
	insertedOrDeletedRe = regexp.MustCompile(`(?i)\b(?:INSERTED|DELETED)\b`)
	intoKeywordRe       = regexp.MustCompile(`(?i)\bINTO\b`)
)

// findBareOutputs reports every OUTPUT INSERTED|DELETED without an INTO on a
// statement whose DML target is workflow_instances.
//
// sql is the RAW text (Go's blankGoComments has already run on the Go source;
// this function strips SQL comments itself, first, because the claim queries
// carry a long -- comment about UUID conversion that contains the word "into"
// and would otherwise satisfy this guard for a statement with no INTO at all).
//
// Statements are split on ';', which would mis-split one carrying a semicolon
// inside a string literal. The repo's SQL Server literals carry none, and the
// failure direction is safe: a mis-split leaves the trailing fragment with no
// DML verb at its start, so the target anchor drops it rather than passing it.
func findBareOutputs(sql string) []bareOutput {
	clean := stripSQLComments(sql)
	var out []bareOutput
	base := 0
	for _, stmt := range strings.Split(clean, ";") {
		stmtStart := base
		base += len(stmt) + 1 // + the ';' itself
		m := dmlTargetRe.FindStringSubmatchIndex(stmt)
		if m == nil {
			continue
		}
		if !strings.EqualFold(stmt[m[2]:m[3]], "workflow_instances") {
			continue
		}
		// Only the first OUTPUT of a statement is examined: a second one
		// cannot occur in valid DML, and scanning past it would only duplicate
		// findings.
		idx := outputKeywordRe.FindStringIndex(stmt)
		if idx == nil {
			continue
		}
		rest := stmt[idx[1]:]
		end := len(rest)
		if e := outputClauseEnd.FindStringIndex(rest); e != nil {
			end = e[0]
		}
		clause := rest[:end]
		if insertedOrDeletedRe.MatchString(clause) && !intoKeywordRe.MatchString(clause) {
			out = append(out, bareOutput{
				target: strings.ToLower(stmt[m[2]:m[3]]),
				clause: strings.Join(strings.Fields(clause), " "),
				offset: stmtStart + idx[0],
			})
		}
	}
	return out
}

// TestEveryOutputOnWorkflowInstancesHasAnInto is the guard.
//
// The file set is the design's (engine, auth, plugins, cmd/cleatctl, internal)
// plus the two roots goFilesCarryingSQL already walks (plugin, tests), plus
// migrations/mssql/*.sql. Test files are excluded on purpose: a _test.go
// fixture may legitimately write OUTPUT INSERTED against a trigger-free table,
// and this file's own known-positive table contains exactly such literals.
//
// The roots that are NOT scanned were derived, not assumed:
//
//	git grep -l 'workflow_instances' -- '*.go' | grep -v '_test\.go$' | cut -d/ -f1 | sort | uniq -c
//
// The non-scanned roots carry prose or descriptions (examples/,
// monitoring/prometheus) or SELECTs only (internal/tenantdrop, plugins/* are
// scanned anyway); migration/catalogdiff, scripts/upgrade-from-v040/sqlq and
// testdata/ carry no DML against workflow_instances, and wasm/, wasmrw/,
// cleat/, benchmarks/ and rust-sdk do not appear in that list at all. The tree
// is not walked wholesale: .claude/worktrees/ holds a second copy of the repo.
func TestEveryOutputOnWorkflowInstancesHasAnInto(t *testing.T) {
	goFiles, sqlFiles := outputIntoScanSet4553(t)

	// Anti-vacuity anchors. Predicates and set membership, never a census: a
	// count of a growing population is guaranteed to be wrong.
	seen := map[string]bool{}
	for _, p := range goFiles {
		seen[filepath.Base(p)] = true
	}
	for _, want := range []string{"mssql_lifecycle.go", "mssql_defer_phase.go"} {
		if !seen[want] {
			t.Fatalf("the scan set does not contain %s -- the file set is wrong, so a clean result means nothing", want)
		}
	}

	var findings []string
	sawSubject := false
	for _, path := range goFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src = blankGoComments(t, src, path)
		for _, lit := range goStringLiterals(src) {
			if strings.Contains(strings.ToLower(lit.text), "workflow_instances") {
				sawSubject = true
			}
			for _, f := range findBareOutputs(lit.text) {
				line := strings.Count(string(src[:lit.offset]), "\n") + 1
				if lit.raw {
					// Raw literals carry their own newlines verbatim, so the
					// clause's offset within the literal maps to a source line.
					line += strings.Count(lit.text[:f.offset], "\n")
				}
				// An interpreted literal's escapes can change its length, so
				// its offset within the decoded text is not its offset in the
				// source; report the literal's own start line and say so.
				findings = append(findings, fmt.Sprintf(
					"%s:%d (%s): OUTPUT %s on %s has no INTO", path, line,
					enclosingFunc(string(src), lit.offset), f.clause, f.target))
			}
		}
	}
	if !sawSubject {
		t.Fatalf("no scanned Go literal mentions workflow_instances -- a scan that sees no subject is this repo's most expensive green")
	}

	sawSchema := false
	for _, path := range sqlFiles {
		if filepath.Base(path) == "001_schema.sql" {
			sawSchema = true
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		text := string(b)
		if regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:\[?dbo\]?\.)?\[?workflow_instances\]?`).MatchString(text) {
			sawSchema = true
		}
		for _, f := range findBareOutputs(text) {
			line := strings.Count(text[:f.offset], "\n") + 1
			findings = append(findings, fmt.Sprintf("%s:%d: OUTPUT %s on %s has no INTO", path, line, f.clause, f.target))
		}
	}
	if !sawSchema {
		t.Fatalf("no scanned .sql file declares CREATE TABLE workflow_instances -- the migration set is wrong, so a clean result means nothing")
	}

	if len(findings) > 0 {
		sort.Strings(findings)
		t.Fatalf("a statement targeting workflow_instances has an OUTPUT without INTO.\n"+
			"SQL Server refuses such a statement once an AFTER trigger of that DML type exists on the table (Msg 334),\n"+
			"so installing the change feed's trigger as-is would stop SQL Server workers claiming work (cleat#4553).\n"+
			"Add `INTO @t` and read the rows back with `SELECT ... FROM @t`:\n  %s",
			strings.Join(findings, "\n  "))
	}
}

// outputIntoScanSet4553 returns the Go and .sql files the guard scans.
func outputIntoScanSet4553(t *testing.T) (goFiles, sqlFiles []string) {
	t.Helper()
	goFiles = append(goFiles, goFilesCarryingSQL(t)...)
	for _, root := range []string{filepath.Join("..", "plugins"), filepath.Join("..", "internal")} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil // a root that does not exist is not a failure
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "testdata" || d.Name() == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
				goFiles = append(goFiles, path)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	err := filepath.WalkDir(filepath.Join("..", "migrations", "mssql"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".sql") {
			sqlFiles = append(sqlFiles, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk migrations/mssql: %v", err)
	}
	sort.Strings(goFiles)
	sort.Strings(sqlFiles)
	if len(sqlFiles) == 0 {
		t.Fatalf("no .sql file under migrations/mssql -- the migration scan set is wrong")
	}
	return goFiles, sqlFiles
}

// TestTheOutputIntoGuardFlagsItsOwnKnownPositives is the guard's own known
// positive, in both directions.
//
// Both halves are necessary: a matcher that flags nothing passes every "must
// pass" row, and a matcher that flags everything passes every "must flag" row.
// The comment row is the one that matters most -- it is the shipped claim
// query's own wording, where a comment-blind guard reads "into" and passes a
// statement that has none.
func TestTheOutputIntoGuardFlagsItsOwnKnownPositives(t *testing.T) {
	mustFlag := []struct{ name, sql string }{
		{"upper case", `UPDATE workflow_instances SET x = 1 OUTPUT INSERTED.id WHERE id = 1`},
		{"lower case", `update workflow_instances set x = 1 output inserted.id where id = 1`},
		{"a comment between the words, whose text contains the token into",
			"UPDATE workflow_instances SET x = 1 OUTPUT -- CONVERT, not the raw column: the driver scans it into Go as raw bytes\n INSERTED.id WHERE id = 1"},
		{"DELETE TOP (n) FROM with DELETED", `DELETE TOP (1) FROM workflow_instances OUTPUT DELETED.id`},
		{"brackets, dbo. and a table hint", `UPDATE [dbo].[workflow_instances] WITH (READPAST) SET x = 1 OUTPUT INSERTED.id WHERE id = 1`},
	}
	for _, tc := range mustFlag {
		if got := findBareOutputs(tc.sql); len(got) != 1 {
			t.Errorf("%s: findBareOutputs returned %d finding(s), want 1: %q", tc.name, len(got), tc.sql)
		}
	}

	mustPass := []struct{ name, sql string }{
		{"the fix", `UPDATE workflow_instances SET x = 1 OUTPUT INSERTED.id INTO @t WHERE id = 1; SELECT id FROM @t`},
		{"another table", `DELETE FROM event_history OUTPUT DELETED.id WHERE workflow_id = @p1`},
		{"per-statement split",
			`INSERT INTO event_history (workflow_id) SELECT id FROM workflow_instances; DELETE FROM event_history OUTPUT DELETED.id`},
		{"DELETED-style columns with an INTO", `UPDATE dbo.workflow_instances WITH (READPAST) SET x = 1 OUTPUT DELETED.id INTO @t`},
		{"out of scope: the alias-FROM update", `UPDATE w SET status = 'running' FROM workflow_instances w WHERE w.id = 1 OUTPUT INSERTED.id`},
		{"out of scope: a CTE-prefixed update", `;WITH cte AS (SELECT id FROM workflow_instances) UPDATE workflow_instances SET x = 1 OUTPUT INSERTED.id`},
	}
	for _, tc := range mustPass {
		if got := findBareOutputs(tc.sql); len(got) != 0 {
			t.Errorf("%s: findBareOutputs returned %d finding(s), want 0: %q", tc.name, len(got), tc.sql)
		}
	}
}

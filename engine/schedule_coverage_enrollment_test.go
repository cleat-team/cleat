package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/google/uuid"
)

// The reference admission controller against real engine databases, on both dialects,
// through the real restricted logins: the runtime role (SELECT only), the mark-writer
// role (EXECUTE on the mark routine only) and the publisher. Never the owner, which is
// only used to arrange a grant or a missing table.

type enrollDialect struct {
	name, appRole string
	dialect       testutil.Dialect
	scDialect     string
}

var enrollDialects = []enrollDialect{
	{"postgresql", "cleat_app", testutil.DialectPostgres, sc.DialectPostgres},
	{"sqlserver", "cleat_app_role", testutil.DialectMSSQL, sc.DialectSQLServer},
}

func forEachEnrollDialect(t *testing.T, fn func(t *testing.T, d enrollDialect)) {
	t.Helper()
	for _, d := range enrollDialects {
		t.Run(d.name, func(t *testing.T) {
			if d.dialect == testutil.DialectPostgres && os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
				t.Skip("set CLEAT_TEST_POSTGRES or CLEAT_TEST_DB for the PostgreSQL schedule coverage enrollment test")
			}
			fn(t, d)
		})
	}
}

// enrollDB is one engine database with its three restricted logins.
type enrollDB struct {
	d       enrollDialect
	f       coverageEvidenceFixture
	lineage uuid.UUID
	dest    uuid.UUID
	alias   string
}

func newEnrollDB(t *testing.T, d enrollDialect, alias string) *enrollDB {
	t.Helper()
	e := &enrollDB{d: d, lineage: uuid.New(), dest: uuid.New(), alias: alias}
	e.f = coverageEvidenceFixture{mssql: d.dialect == testutil.DialectMSSQL}
	e.f.owner = testutil.ScratchDatabase(t, d.dialect, "coverage_enroll")
	e.f.runtime = e.f.login(t, d.appRole)
	e.f.publisher = e.f.login(t, "cleat_coverage_publisher")
	e.f.writer = e.f.login(t, "cleat_coverage_mark_writer")
	return e
}

func (e *enrollDB) setWriterExecute(t *testing.T, allowed bool) {
	t.Helper()
	switch {
	case !e.f.mssql && allowed:
		coverageExec(t, e.f.owner, "GRANT EXECUTE ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) TO cleat_coverage_mark_writer")
	case !e.f.mssql:
		coverageExec(t, e.f.owner, "REVOKE EXECUTE ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) FROM cleat_coverage_mark_writer")
	case allowed:
		coverageExec(t, e.f.owner, "REVOKE EXECUTE ON [admin].[record_schedule_coverage_mark] FROM [cleat_coverage_mark_writer]")
		coverageExec(t, e.f.owner, "GRANT EXECUTE ON [admin].[record_schedule_coverage_mark] TO [cleat_coverage_mark_writer]")
	default:
		coverageExec(t, e.f.owner, "DENY EXECUTE ON [admin].[record_schedule_coverage_mark] TO [cleat_coverage_mark_writer]")
	}
}

// markRows is how many rows the RUNTIME login sees for (lineage, event).
func (e *enrollDB) markRows(t *testing.T, eventID string) int {
	t.Helper()
	var n int
	if err := e.f.runtime.QueryRow(e.f.query(`SELECT COUNT(*) FROM admin.schedule_coverage_marks
		WHERE engine_lineage_id = $1 AND event_id = $2`), e.lineage.String(), eventID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *enrollDB) allMarkRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := e.f.runtime.QueryRow("SELECT COUNT(*) FROM admin.schedule_coverage_marks").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

type enrollHarness struct {
	dbs      []*enrollDB
	ctl      *sc.Controller
	ledger   *sc.FileLedger
	calls    atomic.Int32
	handler  http.Handler
	plugin   uuid.UUID
	sched    uuid.UUID
	ledgerOK bool
}

// countingWriter counts RecordMark calls before delegating to the real SQL writer.
type countingWriter struct {
	n    *atomic.Int32
	real sc.MarkWriter
}

func (w countingWriter) RecordMark(ctx context.Context, l, e uuid.UUID, ev sc.Evidence) error {
	w.n.Add(1)
	return w.real.RecordMark(ctx, l, e, ev)
}

type breakableLedger struct {
	sc.Ledger
	fail atomic.Bool
}

func (l *breakableLedger) Append(e sc.Event) error {
	if l.fail.Load() {
		return errors.New("disk full")
	}
	return l.Ledger.Append(e)
}

// newEnrollHarness builds a controller whose registry maps alias "shard-N" (and, for N=0,
// the extra alias "db-main") to database N, with a plugin target "plug".
func newEnrollHarness(t *testing.T, d enrollDialect, n int) (*enrollHarness, *breakableLedger) {
	t.Helper()
	h := &enrollHarness{plugin: uuid.New(), sched: uuid.New()}
	var engines []string
	for i := 0; i < n; i++ {
		e := newEnrollDB(t, d, fmt.Sprintf("shard-%d", i))
		h.dbs = append(h.dbs, e)
		aliases := fmt.Sprintf(`"shard-%d"`, i)
		engines = append(engines, fmt.Sprintf(`{"aliases": [%s], "lineage_id": %q, "destination_id": %q, "dialect": %q, "mark_writer_dsn_env": "UNUSED"}`,
			aliases, e.lineage, e.dest, d.scDialect))
	}
	regPath := filepath.Join(t.TempDir(), "registry.json")
	if err := os.WriteFile(regPath, []byte(fmt.Sprintf(`{"engine_targets": [%s], "plugin_targets": [{"alias": "plug", "destination_id": %q, "scheduler_destination_id": %q}]}`,
		strings.Join(engines, ","), h.plugin, h.sched)), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := sc.LoadRegistry(regPath)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := sc.OpenFileLedger(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	h.ledger = ledger
	bl := &breakableLedger{Ledger: ledger}
	writers := map[uuid.UUID]sc.MarkWriter{}
	for _, e := range h.dbs {
		writers[e.lineage] = countingWriter{n: &h.calls, real: sc.SQLMarkWriter{DB: e.f.writer, Dialect: d.scDialect}}
	}
	h.ctl = sc.NewController(reg, bl, writers)
	h.handler = sc.NewHandler(h.ctl, "tok")
	return h, bl
}

func (h *enrollHarness) shardsReq(id string, aliases ...string) sc.EnrollRequest {
	return sc.EnrollRequest{EnrollmentID: id, Kind: sc.KindShards, WorkerID: "w", Hostname: "h", EngineAliases: aliases, Sharded: true}
}

func TestCoverageMarkerRetryBeforeServing(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, _ := newEnrollHarness(t, d, 2)
		db1, db2 := h.dbs[0], h.dbs[1]
		db2.setWriterExecute(t, false) // a real denial by the database, not an injected error
		req := h.shardsReq(uuid.NewString(), "shard-0", "shard-1")

		first, err := h.ctl.Enroll(t.Context(), req)
		if err != nil || first.Status != sc.StatusIncomplete {
			t.Fatalf("attempt 1: %+v %v", first, err)
		}
		if !first.Marks[0].Committed || first.Marks[1].Committed {
			t.Fatalf("attempt 1 marks: %+v", first.Marks)
		}
		if strings.Contains(first.Marks[1].Error, "password") {
			t.Fatalf("error text: %s", first.Marks[1].Error)
		}
		if db1.markRows(t, first.EventID) != 1 || db2.markRows(t, first.EventID) != 0 {
			t.Fatal("after attempt 1 DB1 must show the mark and DB2 must not")
		}
		var recorded1 any
		if err := db1.f.runtime.QueryRow("SELECT recorded_at FROM admin.schedule_coverage_marks WHERE event_id = "+db1.f.query("$1"), first.EventID).Scan(&recorded1); err != nil {
			t.Fatal(err)
		}

		db2.setWriterExecute(t, true)
		second, err := h.ctl.Enroll(t.Context(), req)
		if err != nil || second.Status != sc.StatusCommitted || second.EventID != first.EventID {
			t.Fatalf("attempt 2: %+v %v", second, err)
		}
		if db1.markRows(t, first.EventID) != 1 || db2.markRows(t, first.EventID) != 1 {
			t.Fatal("after attempt 2 each database must hold exactly one row for the event")
		}
		var recorded2 any
		if err := db1.f.runtime.QueryRow("SELECT recorded_at FROM admin.schedule_coverage_marks WHERE event_id = "+db1.f.query("$1"), first.EventID).Scan(&recorded2); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(recorded1) != fmt.Sprint(recorded2) {
			t.Fatalf("the replay rewrote DB1's mark: %v then %v", recorded1, recorded2)
		}
	})
}

func TestExternalSchedulerMarksAssociatedEngines(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, _ := newEnrollHarness(t, d, 2)
		id := uuid.NewString()
		resp, err := h.ctl.Enroll(t.Context(), sc.EnrollRequest{EnrollmentID: id, Kind: sc.KindPlugin, WorkerID: "w", Hostname: "h",
			EngineAliases: []string{"shard-0", "shard-1"}, PluginAlias: "plug", Sharded: true})
		if err != nil || resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v %v", resp, err)
		}
		castType := "text"
		if d.dialect == testutil.DialectMSSQL {
			castType = "varchar(36)"
		}
		for _, e := range h.dbs {
			var split, sharded bool
			var affected, dests string
			var sched sql.NullString
			err := e.f.runtime.QueryRow(e.f.query(`SELECT is_split, is_sharded, affected_engine_lineage_ids, destination_ids,
				CAST(scheduler_destination_id AS `+castType+`) FROM admin.schedule_coverage_marks
				WHERE engine_lineage_id = $1 AND event_id = $2`), e.lineage.String(), resp.EventID).Scan(&split, &sharded, &affected, &dests, &sched)
			if err != nil {
				t.Fatalf("%s: %v", e.alias, err)
			}
			if !split || !sharded || !strings.EqualFold(sched.String, h.sched.String()) {
				t.Fatalf("%s: split=%v sharded=%v scheduler=%v", e.alias, split, sharded, sched)
			}
			for _, want := range []string{h.dbs[0].lineage.String(), h.dbs[1].lineage.String()} {
				if !strings.Contains(strings.ToLower(affected), want) {
					t.Fatalf("%s: affected lineages %s lack %s", e.alias, affected, want)
				}
			}
			if !strings.Contains(strings.ToLower(dests), h.plugin.String()) || !strings.Contains(strings.ToLower(dests), e.dest.String()) {
				t.Fatalf("%s: destinations %s lack the plugin or engine destination", e.alias, dests)
			}
		}
	})
}

func TestFormerShardStaysUnguarded(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, _ := newEnrollHarness(t, d, 1)
		e := h.dbs[0]
		resp, err := h.ctl.Enroll(t.Context(), h.shardsReq(uuid.NewString(), "shard-0"))
		if err != nil || resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v %v", resp, err)
		}
		// No principal this repository gives a login can clear or rewrite a mark.
		denied := func(who string, db *sql.DB, stmt string, args ...any) {
			t.Helper()
			_, err := db.Exec(e.f.query(stmt), args...)
			e.f.expectError(t, err, "42501", 229)
			if n := e.allMarkRows(t); n != 1 {
				t.Fatalf("after %s %q the database holds %d marks", who, stmt, n)
			}
		}
		denied("runtime", e.f.runtime, "DELETE FROM admin.schedule_coverage_marks")
		denied("runtime", e.f.runtime, "UPDATE admin.schedule_coverage_marks SET is_sharded = is_sharded")
		denied("writer", e.f.writer, "DELETE FROM admin.schedule_coverage_marks")
		denied("publisher", e.f.publisher, "DELETE FROM admin.schedule_coverage_marks")
		_, err = e.f.runtime.Exec(e.f.markStatement(), e.lineage.String(), uuid.NewString(), true, false,
			fmt.Sprintf(`["%s"]`, e.lineage), fmt.Sprintf(`["%s"]`, e.dest), nil)
		e.f.expectError(t, err, "42501", 229)

		// The controller offers no route that would.
		for _, c := range []struct {
			method, path string
			want         int
		}{{"DELETE", sc.EnrollPath, 405}, {"PUT", sc.EnrollPath, 405}, {"DELETE", "/v1/marks/" + e.lineage.String(), 404}} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(c.method, c.path, nil)
			req.Header.Set("Authorization", "Bearer tok")
			h.handler.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
			}
		}

		// Opened again unsharded and registry-aware, the database is probed, not enrolled,
		// and its lineage stays vetoed: a permit published for it is still ineligible.
		if err := sc.ProbeEvidenceReadable(t.Context(), e.f.runtime, d.scDialect); err != nil {
			t.Fatal(err)
		}
		permit := []any{uuid.NewString(), e.lineage.String(), uuid.NewString(), uuid.NewString()}
		coverageExec(t, e.f.publisher, e.f.query(coverageStateInsert), permit...)
		e.f.eligible(t, false, permit)
		if present, err := sc.MarkPresent(t.Context(), e.f.runtime, d.scDialect, e.lineage, uuid.MustParse(resp.EventID)); err != nil || !present {
			t.Fatalf("mark present=%v err=%v", present, err)
		}
	})
}

func TestCoverageEnrollmentRejectsAnUnresolvedAlias(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, _ := newEnrollHarness(t, d, 2)
		resp, err := h.ctl.Enroll(t.Context(), h.shardsReq(uuid.NewString(), "shard-0", "not-in-the-registry", "shard-1"))
		if err != nil || resp.Status != sc.StatusRejected || !strings.Contains(resp.Reason, "not-in-the-registry") {
			t.Fatalf("%+v %v", resp, err)
		}
		if h.calls.Load() != 0 {
			t.Fatalf("%d marks attempted for a rejected enrollment", h.calls.Load())
		}
		for _, e := range h.dbs {
			if n := e.allMarkRows(t); n != 0 {
				t.Fatalf("%s holds %d marks after a rejected enrollment", e.alias, n)
			}
		}
	})
}

func TestCoverageLedgerFailureAttemptsNoMarks(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, ledger := newEnrollHarness(t, d, 2)
		ledger.fail.Store(true)
		rec := httptest.NewRecorder()
		body := fmt.Sprintf(`{"enrollment_id":%q,"kind":"shards","engine_aliases":["shard-0","shard-1"],"sharded":true}`, uuid.NewString())
		req := httptest.NewRequest("POST", sc.EnrollPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		h.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if h.calls.Load() != 0 {
			t.Fatalf("%d marks attempted after the ledger write failed", h.calls.Load())
		}
		for _, e := range h.dbs {
			if n := e.allMarkRows(t); n != 0 {
				t.Fatalf("%s holds %d marks after a ledger failure", e.alias, n)
			}
		}
	})
}

func TestCoverageEvidenceProbeRefusesAbsentOrDeniedSchema(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		e := newEnrollDB(t, d, "probe")
		if err := sc.ProbeEvidenceReadable(t.Context(), e.f.runtime, d.scDialect); err != nil {
			t.Fatalf("readable schema: %v", err)
		}
		check := func(label, table string, err error, wantCode string) {
			t.Helper()
			if err == nil || !strings.Contains(err.Error(), "admin."+table) || !strings.Contains(err.Error(), wantCode) {
				t.Fatalf("%s: want an error naming admin.%s and %q, got %v", label, table, wantCode, err)
			}
			// The probe reduces a driver error to its code. Both drivers' own text for
			// these two failures carries one of these phrases, so none may be passed on.
			for _, driverText := range []string{"permission", "does not exist", "Invalid object", "@"} {
				if strings.Contains(err.Error(), driverText) {
					t.Fatalf("%s: the error carries driver text %q: %v", label, driverText, err)
				}
			}
		}
		deniedCode, absentCode := "SQLSTATE 42501", "SQLSTATE 42P01"
		deny := func(table string) string {
			return "REVOKE SELECT ON admin." + table + " FROM cleat_app"
		}
		if e.f.mssql {
			deniedCode, absentCode = "SQL Server error 229", "SQL Server error 208"
			deny = func(table string) string {
				return "DENY SELECT ON [admin].[" + table + "] TO [cleat_app_role]"
			}
		}
		// SELECT denied on the table the probe reads first, on a database of its own so the
		// second table stays readable there.
		st := newEnrollDB(t, d, "probe-state")
		coverageExec(t, st.f.owner, deny("schedule_coverage_state"))
		check("state denied", "schedule_coverage_state", sc.ProbeEvidenceReadable(t.Context(), st.f.runtime, d.scDialect), deniedCode)
		// SELECT denied to the runtime role on the marks table.
		coverageExec(t, e.f.owner, deny("schedule_coverage_marks"))
		check("marks denied", "schedule_coverage_marks", sc.ProbeEvidenceReadable(t.Context(), e.f.runtime, d.scDialect), deniedCode)
		// The table absent altogether. It is renamed away rather than dropped, and the restore is
		// registered BEFORE the rename: nothing recreates a migrated table, so a test that ended
		// with it gone would break the next run on a persistent database
		// (TestATestThatDropsAMigratedObjectRestoresIt). The error the probe sees is the same --
		// the name the probe reads does not resolve.
		const parked = "schedule_coverage_marks_parked"
		rename := func(from, to string) string {
			if e.f.mssql {
				return "EXEC sp_rename 'admin." + from + "', '" + to + "'"
			}
			return "ALTER TABLE admin." + from + " RENAME TO " + to
		}
		t.Cleanup(func() {
			if _, err := e.f.owner.Exec(rename(parked, "schedule_coverage_marks")); err != nil {
				t.Errorf("restoring admin.schedule_coverage_marks: %v", err)
			}
		})
		coverageExec(t, e.f.owner, rename("schedule_coverage_marks", parked))
		check("marks absent", "schedule_coverage_marks", sc.ProbeEvidenceReadable(t.Context(), e.f.runtime, d.scDialect), absentCode)
	})
}

func TestACoverageMarkOnAnotherDatabaseIsNotReadBack(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h, _ := newEnrollHarness(t, d, 2)
		// The registry maps shard-0 to database 0, so database 1 never receives its mark.
		resp, err := h.ctl.Enroll(t.Context(), h.shardsReq(uuid.NewString(), "shard-0"))
		if err != nil || resp.Status != sc.StatusCommitted {
			t.Fatalf("%+v %v", resp, err)
		}
		eventID, lineage := uuid.MustParse(resp.EventID), h.dbs[0].lineage
		onOwn, err := sc.MarkPresent(t.Context(), h.dbs[0].f.runtime, d.scDialect, lineage, eventID)
		if err != nil || !onOwn {
			t.Fatalf("the database the alias names: present=%v err=%v", onOwn, err)
		}
		onOther, err := sc.MarkPresent(t.Context(), h.dbs[1].f.runtime, d.scDialect, lineage, eventID)
		if err != nil || onOther {
			t.Fatalf("a different database: present=%v err=%v", onOther, err)
		}
	})
}

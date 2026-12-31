package tenantquota

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/plugintest"
)

// historyFixture is one backend with the core schema, this plugin's tables, and
// a cross-tenant connection for seeding core tables directly.
type historyFixture struct {
	t       *testing.T
	be      testutil.PluginTestBackend
	dialect plugin.Dialect
	fixture *sql.Conn
	p       *Plugin
	runs    []string
	tenants []uuid.UUID
	defs    []string
}

func newHistoryFixture(t *testing.T, be testutil.PluginTestBackend) *historyFixture {
	t.Helper()
	ctx := context.Background()
	dialect := plugin.Dialect(string(be.Dialect))
	f := &historyFixture{t: t, be: be, dialect: dialect}

	testutil.SetupMinimalSchema(t, be.DB, be.Dialect)
	f.p = &Plugin{dialect: dialect, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := plugin.RunMigrations(ctx, be.DB, dialect, nil,
		[]*plugin.LoadedPlugin{{Plugin: f.p, Healthy: true}}); err != nil {
		t.Fatalf("tenant-quota migrations on %s: %v", be.Name, err)
	}
	f.fixture = be.CrossTenantConn(t, ctx,
		"tenant-quota history fixture: seeds event_history, workflow rows and tenant_quota rows for tenants it invents")
	f.p.db = &engine.SQLDBAdapter{DB: be.DB, Dialect: dialect}
	t.Cleanup(f.cleanup)
	return f
}

func (f *historyFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := plugintest.ExecRebound(f.t, context.Background(), f.fixture, f.dialect, q, args...); err != nil {
		f.t.Fatalf("%s: %q: %v", f.be.Name, strings.Join(strings.Fields(q), " "), err)
	}
}

// tenant creates a tenant. MySQL is single-tenant by a guard on admin.tenants
// (migrations/mysql/001_schema.sql), but its core tables carry no foreign key to it, so a
// tenant id that has no admin.tenants row still seeds there.
func (f *historyFixture) tenant() uuid.UUID {
	tid := uuid.New()
	if f.be.Dialect != testutil.DialectMySQL {
		f.exec(`INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)`, tid, "tq-history-"+tid.String())
	}
	f.tenants = append(f.tenants, tid)
	f.exec(`INSERT INTO workflow_defs (name, version, wasm_bytes, tenant_id) VALUES ($1, $2, $3, $4)`,
		"tq-history-def-"+tid.String(), 1, []byte{0}, tid)
	f.defs = append(f.defs, "tq-history-def-"+tid.String())
	return tid
}

// run inserts one workflow instance for the tenant, with compaction_state (a JSON
// array) where the dialect keeps it on the row's own table.
func (f *historyFixture) run(tid uuid.UUID, compaction string) string {
	id := "tq-history-run-" + uuid.NewString()
	def := "tq-history-def-" + tid.String()
	f.runs = append(f.runs, id)
	if f.be.Dialect == testutil.DialectPostgres {
		testutil.SeedRun(f.t, f.fixture, testutil.RunSeed{ID: id, DefName: def, TenantID: tid.String(), Status: "running"})
		f.exec(`UPDATE workflow_payloads SET compaction_state = $1::jsonb WHERE id = $2`, compaction, id)
		return id
	}
	f.exec(`INSERT INTO workflow_instances (id, def_name, def_version, tenant_id, status, compaction_state)
		VALUES ($1, $2, $3, $4, 'running', $5)`, id, def, 1, tid, compaction)
	return id
}

// eventCols are the twelve counted columns, in historyColumns order, with the
// payload as JSON.
type eventRow struct {
	step int
	text [11]string // every counted column except payload, in historyColumns order
	json string     // payload
}

// filled builds a row whose columns have distinct, known ASCII lengths.
func filled(step int, scale int) eventRow {
	r := eventRow{step: step, json: `["` + strings.Repeat("p", 3*scale) + `"]`}
	for i := range r.text {
		r.text[i] = strings.Repeat(string(rune('a'+i)), (i+1)*scale)
	}
	return r
}

// bytes is the row's counted size in characters: the 11 text columns plus the
// payload's canonical text. All ASCII, so characters equal bytes (x2 on SQL Server).
func (r eventRow) chars() int64 {
	n := int64(len(r.json))
	for _, s := range r.text {
		n += int64(len(s))
	}
	return n
}

func (f *historyFixture) event(tid uuid.UUID, run string, r eventRow) {
	f.exec(`INSERT INTO event_history (workflow_id, step, tenant_id, service, checksum,
			request, response, error, signal_payload, child_input, new_input,
			plugin_input, plugin_output, plugin_error, promise_result, promise_error, payload)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		run, r.step, tid,
		// Columns that are NOT counted, and large, so counting one fails the sum.
		strings.Repeat("S", 200), strings.Repeat("C", 200),
		r.text[0], r.text[1], r.text[2], r.text[3], r.text[4], r.text[5],
		r.text[6], r.text[7], r.text[8], r.text[9], r.text[10], r.json)
}

func (f *historyFixture) cleanup() {
	ctx := context.Background()
	for _, id := range f.runs {
		_, _ = plugintest.ExecRebound(f.t, ctx, f.fixture, f.dialect, `DELETE FROM event_history WHERE workflow_id = $1`, id)
		_, _ = plugintest.ExecRebound(f.t, ctx, f.fixture, f.dialect, `DELETE FROM workflow_instances WHERE id = $1`, id)
	}
	for _, d := range f.defs {
		_, _ = plugintest.ExecRebound(f.t, ctx, f.fixture, f.dialect, `DELETE FROM workflow_defs WHERE name = $1`, d)
	}
	for _, tid := range f.tenants {
		_, _ = plugintest.ExecRebound(f.t, ctx, f.fixture, f.dialect, `DELETE FROM tenant_quota WHERE tenant_id = $1`, tid)
		if f.be.Dialect != testutil.DialectMySQL {
			_, _ = plugintest.ExecRebound(f.t, ctx, f.fixture, f.dialect, `DELETE FROM admin.tenants WHERE tenant_id = $1`, tid)
		}
	}
}

// seed gives tenant A a known total and tenant B large rows that must not be
// counted, and returns A's expected counted size in the dialect's unit.
func (f *historyFixture) seed() (a, b uuid.UUID, want int64) {
	a, b = f.tenant(), f.tenant()
	const compA1, compA2 = `["compacted-state-one-xxxxxxxx"]`, `["compacted-state-two"]`
	w1, w2 := f.run(a, compA1), f.run(a, compA2)
	rows := []eventRow{filled(1, 1), filled(2, 2)}
	f.event(a, w1, rows[0])
	f.event(a, w1, rows[1])
	last := filled(1, 3)
	f.event(a, w2, last)
	chars := rows[0].chars() + rows[1].chars() + last.chars() + int64(len(compA1)+len(compA2))

	// Tenant B: far larger, in every counted column. Known-positive for the
	// tenant_id predicate: a count that forgot it would add all of this.
	wb := f.run(b, `["`+strings.Repeat("b", 5000)+`"]`)
	f.event(b, wb, filled(1, 50))

	if f.be.Dialect == testutil.DialectMSSQL {
		chars *= 2 // DATALENGTH is UTF-16 bytes
	}
	return a, b, chars
}

func tenantCtx(tid uuid.UUID) context.Context { return auth.WithTenantID(context.Background(), tid) }

func TestATenantsHistoryBytesCountPayloadAndCompactionColumns(t *testing.T) {
	for _, be := range configuredBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			f := newHistoryFixture(t, be)
			a, b, want := f.seed()

			got, err := f.p.historyBytes(tenantCtx(a), a)
			if err != nil {
				t.Fatalf("historyBytes: %v", err)
			}
			if got != want {
				t.Errorf("tenant A counts %d bytes on %s, want %d", got, be.Name, want)
			}

			// A tenant that has nothing is 0, not an error: SUM over no rows is NULL.
			empty := f.tenant()
			if got, err := f.p.historyBytes(tenantCtx(empty), empty); err != nil || got != 0 {
				t.Errorf("a tenant with no history = (%d, %v), want (0, nil)", got, err)
			}

			// Known-positive for the other tenant: B's own count is far from A's.
			gotB, err := f.p.historyBytes(tenantCtx(b), b)
			if err != nil || gotB <= want {
				t.Errorf("tenant B = (%d, %v), want its own, larger total", gotB, err)
			}
		})
	}
}

// TestAStartOverTheHistoryCeilingIsRefusedOnEveryDialect drives the middleware
// over real rows: a history_bytes row just below the seeded total refuses, one just
// above serves.
func TestAStartOverTheHistoryCeilingIsRefusedOnEveryDialect(t *testing.T) {
	for _, be := range configuredBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			f := newHistoryFixture(t, be)
			a, _, total := f.seed()

			// The DEFAULT key first: Init probes the real event_history table on this
			// dialect (probeHistoryTable skips the probe at key 0), and an existing
			// table must leave the ceiling on and Init clean.
			probeEnv := &plugin.Environment{DB: f.p.db, Dialect: f.dialect, Logger: f.p.logger}
			if err := f.p.Init(context.Background(), probeEnv); err != nil {
				t.Fatalf("Init with the default key: %v", err)
			}
			if f.p.history.ceiling != defaultHistoryBytesCeiling {
				t.Fatalf("the probe against the existing event_history turned the default ceiling off: %d", f.p.history.ceiling)
			}

			// Key 0: only a tenant_quota row can refuse.
			env := &plugin.Environment{DB: f.p.db, Dialect: f.dialect,
				Logger: f.p.logger, Config: []byte(`{"tenant_history_bytes_ceiling":0}`)}
			if err := f.p.Init(context.Background(), env); err != nil {
				t.Fatalf("Init: %v", err)
			}
			serve := func() int {
				next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
				req := httptest.NewRequest(http.MethodPost, "/api/workflows/my-wf/start", nil).WithContext(tenantCtx(a))
				rec := httptest.NewRecorder()
				f.p.Middleware(next).ServeHTTP(rec, req)
				return rec.Code
			}
			if c := serve(); c != http.StatusOK {
				t.Fatalf("no row, key 0: got %d, want 200", c)
			}

			f.exec(`INSERT INTO tenant_quota (tenant_id, resource, limit_count, window_seconds, enforce)
				VALUES ($1, $2, $3, $4, $5)`, a, ResourceHistoryBytes, total, 1, true)
			// The sample is cached per process; a fresh state sees the row's effect.
			f.p.history.init()
			if c := serve(); c != http.StatusTooManyRequests {
				t.Errorf("a ceiling of %d against %d used: got %d, want 429", total, total, c)
			}

			f.exec(`UPDATE tenant_quota SET limit_count = $1 WHERE tenant_id = $2 AND resource = $3`,
				total+1, a, ResourceHistoryBytes)
			f.p.history.init()
			if c := serve(); c != http.StatusOK {
				t.Errorf("a ceiling of %d against %d used: got %d, want 200", total+1, total, c)
			}
		})
	}
}

// TestAMissingTableIsClassifiedByCodeOnEveryDialect runs the probe's statement
// against a table that does not exist on each real driver and checks the error
// is recognised by CODE (42P01, 1146, 208). A fake error type cannot show that
// the real driver exposes the code the classifier reads.
func TestAMissingTableIsClassifiedByCodeOnEveryDialect(t *testing.T) {
	for _, be := range configuredBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			defer be.Cleanup()
			db := &engine.SQLDBAdapter{DB: be.DB, Dialect: plugin.Dialect(string(be.Dialect))}
			var n int64
			err := plugin.ScanRow(db.QueryRow(context.Background(),
				`SELECT COUNT(*) FROM cleat5299_no_such_table WHERE 1 = 0`), &n)
			if err == nil {
				t.Fatal("selecting from a missing table succeeded")
			}
			if !isMissingRelation(err) {
				t.Errorf("the %s error for a missing table is not recognised by code: %T %v", be.Name, err, err)
			}
			// Known-negative: a syntax error is not a missing table.
			err = plugin.ScanRow(db.QueryRow(context.Background(), `SELEC 1`), &n)
			if err == nil || isMissingRelation(err) {
				t.Errorf("a syntax error classified as a missing table: %v", err)
			}
		})
	}
}

// configuredBackends is testutil.NewPluginTestBackends without its "PostgreSQL is
// always attempted" rule, so a run with only the MySQL (or only the SQL Server)
// DSN set runs that dialect instead of skipping the whole test. Each dialect
// whose DSN is set must connect (the helpers Fatal on failure). With NO dialect
// configured it attempts PostgreSQL, exactly as NewPluginTestBackends does, so
// the one skip site stays inside testutil.TestDB and this adds none.
func configuredBackends(t *testing.T) []testutil.PluginTestBackend {
	t.Helper()
	pgSet := os.Getenv("CLEAT_TEST_POSTGRES") != "" || os.Getenv("CLEAT_TEST_DB") != ""
	mySet := os.Getenv("CLEAT_TEST_MYSQL") != ""
	msSet := os.Getenv("CLEAT_TEST_MSSQL") != ""
	var out []testutil.PluginTestBackend
	if pgSet || (!mySet && !msSet) {
		db := testutil.TestDB(t, testutil.DialectPostgres)
		out = append(out, testutil.PluginTestBackend{Name: "postgres", Dialect: testutil.DialectPostgres, DB: db, Cleanup: func() { db.Close() }})
	}
	if mySet {
		db := testutil.MySQLTestDB(t)
		out = append(out, testutil.PluginTestBackend{Name: "mysql", Dialect: testutil.DialectMySQL, DB: db, Cleanup: func() { db.Close() }})
	}
	if msSet {
		db := testutil.MSSQLTestDB(t)
		out = append(out, testutil.PluginTestBackend{Name: "mssql", Dialect: testutil.DialectMSSQL, DB: db, Cleanup: func() { db.Close() }})
	}
	return out
}

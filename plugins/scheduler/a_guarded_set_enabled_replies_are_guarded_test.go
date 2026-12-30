package scheduler

// cleat#3552 S5e-2, the plugin's `POST /schedules/{id}/set-enabled-guarded`, with no database. Every status the
// route can write, the DB-free ones in particular, carries `"guarded": true` and the `detail` it names: the
// plugin's own helpers (writeError: {"error"} alone; plugin.ReadJSONBody: accepts unknown fields and writes a 400
// with no `guarded`) would not, and S5's helper classifies a reply by exactly those two keys.
//
// The statuses that need a database (the lock, the locked compare, the existence read, the write, the commit)
// are exercised against a scripted transaction here, for what happens to it (rolled back on every early return,
// committed once on success) and for how a lock error is classified (by code, never text); the real databases
// are the worker's a_guarded_schedule_* tests.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

const guardedTestHeader = "X-Cleat-Tenant-Incarnation"

// guardedScriptDB is a PluginDB whose one transaction answers from a script.
type guardedScriptDB struct {
	begins, commits, rollbacks int
	stmts                      []string
	lockVal                    sql.NullInt64
	lockErr                    error
	existErr                   error
	updated                    int64
	execErr                    error
}

type guardedScriptRow struct {
	scan func(dest ...any) error
}

func (r guardedScriptRow) Scan(dest ...any) error { return r.scan(dest...) }

type guardedScriptTx struct{ db *guardedScriptDB }

func (d *guardedScriptDB) Begin(context.Context) (plugin.PluginTx, error) {
	d.begins++
	return &guardedScriptTx{d}, nil
}
func (d *guardedScriptDB) Exec(context.Context, string, ...any) (int64, error) {
	return 0, errors.New("no autocommit statement is expected")
}
func (d *guardedScriptDB) Query(context.Context, string, ...any) (plugin.Rows, error) {
	return nil, errors.New("no query is expected")
}
func (d *guardedScriptDB) QueryRow(_ context.Context, q string, _ ...any) plugin.RowScanner {
	if strings.Contains(q, "VERSION()") { // Init's MySQL version check: the one statement outside the route
		return guardedScriptRow{func(dest ...any) error { *(dest[0].(*string)) = "8.4.0"; return nil }}
	}
	return guardedScriptRow{func(...any) error { return errors.New("no autocommit statement is expected") }}
}
func (d *guardedScriptDB) Ping(context.Context) error { return nil }

func (x *guardedScriptTx) Exec(_ context.Context, q string, _ ...any) (int64, error) {
	x.db.stmts = append(x.db.stmts, q)
	return x.db.updated, x.db.execErr
}
func (x *guardedScriptTx) Query(context.Context, string, ...any) (plugin.Rows, error) {
	return nil, errors.New("no query is expected")
}
func (x *guardedScriptTx) QueryRow(_ context.Context, q string, _ ...any) plugin.RowScanner {
	x.db.stmts = append(x.db.stmts, q)
	switch {
	case strings.Contains(q, "lock_tenant_incarnation"):
		return guardedScriptRow{func(dest ...any) error {
			if x.db.lockErr != nil {
				return x.db.lockErr
			}
			*(dest[0].(*sql.NullInt64)) = x.db.lockVal
			return nil
		}}
	case strings.Contains(q, "FROM schedules"):
		return guardedScriptRow{func(dest ...any) error {
			if x.db.existErr != nil {
				return x.db.existErr
			}
			*(dest[0].(*string)) = "0 3 * * *"
			*(dest[1].(*bool)) = false
			return nil
		}}
	}
	return guardedScriptRow{func(...any) error { return errors.New("unexpected statement: " + q) }}
}
func (x *guardedScriptTx) Commit() error   { x.db.commits++; return nil }
func (x *guardedScriptTx) Rollback() error { x.db.rollbacks++; return nil }

// codedError is a driver error that carries only a code, as lib/pq's and go-mssqldb's do.
type codedError struct {
	state string
	num   int32
}

func (e codedError) Error() string         { return "driver text that must never be matched on" }
func (e codedError) SQLState() string      { return e.state }
func (e codedError) SQLErrorNumber() int32 { return e.num }

type pgOnlyError struct{ state string }

func (e pgOnlyError) Error() string    { return "driver text that must never be matched on" }
func (e pgOnlyError) SQLState() string { return e.state }

type msOnlyError struct{ num int32 }

func (e msOnlyError) Error() string         { return "driver text that must never be matched on" }
func (e msOnlyError) SQLErrorNumber() int32 { return e.num }

type guardedHarness struct {
	p   *Plugin
	mux *http.ServeMux
	db  *guardedScriptDB
}

func newGuardedHarness(t *testing.T, dialect plugin.Dialect, verdict bool, db *guardedScriptDB) *guardedHarness {
	t.Helper()
	p := &Plugin{}
	env := &plugin.Environment{Dialect: dialect, DB: db, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), GuardedWriteLockColocated: verdict}
	if err := p.Init(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatal(err)
	}
	return &guardedHarness{p: p, mux: mux, db: db}
}

type guardedCall struct {
	tenant   *uuid.UUID
	ia       int64
	hasIa    bool
	id       string
	body     string
	maxBytes int64
}

type guardedWire struct {
	Code    int
	Header  http.Header
	Error   string
	Detail  string
	Status  string
	Guarded bool
	Raw     string
}

func (h *guardedHarness) do(c guardedCall) guardedWire {
	id := c.id
	if id == "" {
		id = uuid.NewString()
	}
	req := httptest.NewRequest(http.MethodPost, "/schedules/"+id+"/set-enabled-guarded", strings.NewReader(c.body))
	ctx := req.Context()
	if c.tenant != nil {
		ctx = auth.WithTenantID(ctx, *c.tenant)
	}
	if c.hasIa {
		ctx = auth.WithTenantIncarnation(ctx, c.ia)
	}
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	if c.maxBytes > 0 {
		req.Body = http.MaxBytesReader(rec, req.Body, c.maxBytes)
	}
	h.mux.ServeHTTP(rec, req)
	var b struct {
		Error   string `json:"error"`
		Detail  string `json:"detail"`
		Status  string `json:"status"`
		Guarded bool   `json:"guarded"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	return guardedWire{rec.Code, rec.Header(), b.Error, b.Detail, b.Status, b.Guarded, rec.Body.String()}
}

func (w guardedWire) want(t *testing.T, code int, detail string) {
	t.Helper()
	if w.Code != code || w.Detail != detail || !w.Guarded || w.Error == "" && code >= 400 {
		t.Errorf("reply = %d detail=%q guarded=%t error=%q (%s), want %d detail=%q guarded=true and an error text", w.Code, w.Detail, w.Guarded, w.Error, w.Raw, code, detail)
	}
}

func okBody(inc int64) string {
	return `{"enabled":true,"incarnation":` + strconv.FormatInt(inc, 10) + `}`
}

// Every status that needs no database is guarded and carries its detail, and opens no transaction.
func TestEveryDatabaseFreeReplyOfTheGuardedScheduleRouteIsGuarded(t *testing.T) {
	tenant := uuid.New()
	for _, tc := range []struct {
		name    string
		dialect plugin.Dialect
		verdict bool
		call    guardedCall
		code    int
		detail  string
		header  string // the X-Cleat-Tenant-Incarnation expected ("" none)
	}{
		{"MySQL: no tenant row to lock, no detail", plugin.DialectMySQL, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7)}, 501, "", "7"},
		{"the host proved no co-location", plugin.DialectPostgres, false, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7)}, 501, "incarnation_lock_unavailable", "7"},
		{"no tenant on the request", plugin.DialectPostgres, true, guardedCall{ia: 7, hasIa: true, body: okBody(7)}, 401, "", "7"},
		{"a bad schedule id", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, id: "not-a-uuid", ia: 7, hasIa: true, body: okBody(7)}, 400, "", "7"},
		{"an unknown field", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: `{"enabled":true,"incarnation":7,"x":1}`}, 400, "", "7"},
		{"enabled absent", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: `{"incarnation":7}`}, 400, "", "7"},
		{"incarnation absent", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: `{"enabled":true}`}, 400, "", "7"},
		{"enabled null", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: `{"enabled":null,"incarnation":7}`}, 400, "", "7"},
		{"incarnation null", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: `{"enabled":true,"incarnation":null}`}, 400, "", "7"},
		{"incarnation zero", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(0)}, 400, "", "7"},
		{"data after the object", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7) + ` {}`}, 400, "", "7"},
		{"an empty body", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: ``}, 400, "", "7"},
		{"a body over the bound is plugin.ReadBody's 413, and it is marked too", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7), maxBytes: 8}, 413, "", "7"},
		{"no authenticated incarnation", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, body: okBody(7)}, 403, "incarnation_unauthenticated", ""},
		{"the key and the body disagree", plugin.DialectPostgres, true, guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(8)}, 409, "incarnation_moved", "7"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := &guardedScriptDB{}
			h := newGuardedHarness(t, tc.dialect, tc.verdict, db)
			w := h.do(tc.call)
			w.want(t, tc.code, tc.detail)
			if got := w.Header.Get(guardedTestHeader); got != tc.header {
				t.Errorf("%s = %q, want %q", guardedTestHeader, got, tc.header)
			}
			if db.begins != 0 || len(db.stmts) != 0 {
				t.Errorf("%d transaction(s) and %d statement(s) for a request answered before the database", db.begins, len(db.stmts))
			}
		})
	}
}

// A host that never set the Environment field serves no guarded write: its zero value is the safe answer.
func TestAnEnvironmentThatNeverSetTheColocationFieldRefusesTheGuardedRoute(t *testing.T) {
	tenant := uuid.New()
	db := &guardedScriptDB{}
	p := &Plugin{}
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: plugin.DialectPostgres, DB: db}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(mux); err != nil {
		t.Fatal(err)
	}
	h := &guardedHarness{p: p, mux: mux, db: db}
	h.do(guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7)}).want(t, 501, "incarnation_lock_unavailable")
	if db.begins != 0 {
		t.Errorf("%d transaction(s) opened", db.begins)
	}
}

// What the route does with its transaction, and how it reads a lock error.
func TestTheGuardedScheduleRouteSettlesItsTransactionAndClassifiesLockErrorsByCode(t *testing.T) {
	tenant := uuid.New()
	for _, tc := range []struct {
		name      string
		dialect   plugin.Dialect
		db        guardedScriptDB
		code      int
		detail    string
		commits   int
		wantWrite bool
	}{
		{"matching incarnation writes and commits", plugin.DialectPostgres, guardedScriptDB{lockVal: sql.NullInt64{Int64: 7, Valid: true}, updated: 1}, 200, "", 1, true},
		{"the locked row has another incarnation", plugin.DialectPostgres, guardedScriptDB{lockVal: sql.NullInt64{Int64: 9, Valid: true}, updated: 1}, 409, "incarnation_moved", 0, false},
		{"no tenant row (NULL)", plugin.DialectPostgres, guardedScriptDB{updated: 1}, 409, "incarnation_moved", 0, false},
		{"no such schedule", plugin.DialectPostgres, guardedScriptDB{lockVal: sql.NullInt64{Int64: 7, Valid: true}, existErr: sql.ErrNoRows, updated: 1}, 404, "", 0, false},
		{"the schedule vanished before the write", plugin.DialectPostgres, guardedScriptDB{lockVal: sql.NullInt64{Int64: 7, Valid: true}, updated: 0}, 404, "", 0, true},
		{"PostgreSQL 42883 is unavailable, not moved", plugin.DialectPostgres, guardedScriptDB{lockErr: pgOnlyError{"42883"}}, 501, "incarnation_lock_unavailable", 0, false},
		{"PostgreSQL 42P01 is unavailable", plugin.DialectPostgres, guardedScriptDB{lockErr: codedError{state: "42P01"}}, 501, "incarnation_lock_unavailable", 0, false},
		{"SQL Server 2812 is unavailable", plugin.DialectMSSQL, guardedScriptDB{lockErr: msOnlyError{2812}}, 501, "incarnation_lock_unavailable", 0, false},
		{"SQL Server 208 is unavailable", plugin.DialectMSSQL, guardedScriptDB{lockErr: msOnlyError{208}}, 501, "incarnation_lock_unavailable", 0, false},
		{"SQL Server write commits", plugin.DialectMSSQL, guardedScriptDB{lockVal: sql.NullInt64{Int64: 7, Valid: true}, updated: 1}, 200, "", 1, true},
		{"another code is a 500, not an unavailable function", plugin.DialectPostgres, guardedScriptDB{lockErr: pgOnlyError{"40001"}}, 500, "", 0, false},
		{"a driver error with no code and text that says 'does not exist'", plugin.DialectPostgres, guardedScriptDB{lockErr: errors.New("function admin.lock_tenant_incarnation() does not exist")}, 500, "", 0, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			db := tc.db
			h := newGuardedHarness(t, tc.dialect, true, &db)
			w := h.do(guardedCall{tenant: &tenant, ia: 7, hasIa: true, body: okBody(7)})
			if tc.code == 500 {
				if w.Code != 500 || !w.Guarded || w.Error == "" || strings.Contains(w.Raw, "driver text") || strings.Contains(w.Raw, "does not exist") {
					t.Errorf("reply = %s, want a guarded 500 that carries no driver text", w.Raw)
				}
			} else {
				w.want(t, tc.code, tc.detail)
			}
			if db.begins != 1 {
				t.Errorf("%d transactions, want 1", db.begins)
			}
			if db.commits != tc.commits || (tc.commits == 0 && db.rollbacks < 1) {
				t.Errorf("commits=%d rollbacks=%d, want commits=%d and, when not committed, a rollback", db.commits, db.rollbacks, tc.commits)
			}
			wrote := false
			for _, q := range db.stmts {
				if strings.HasPrefix(strings.TrimSpace(q), "UPDATE") {
					wrote = true
				}
			}
			if wrote != tc.wantWrite {
				t.Errorf("an UPDATE ran = %t, want %t (statements %q)", wrote, tc.wantWrite, db.stmts)
			}
			// The incarnation compared is the KEY's, 7, on every path that reached the lock.
			if got := w.Header.Get(guardedTestHeader); got != "7" {
				t.Errorf("%s = %q, want 7", guardedTestHeader, got)
			}
		})
	}
}

// A mux that predates the route has no such pattern, so the request is the mux's own 404 with no `guarded`.
func TestAFilteredMuxAnswersTheGuardedPathWithAnUnguarded404(t *testing.T) {
	p := &Plugin{}
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: plugin.DialectPostgres, DB: &guardedScriptDB{}, GuardedWriteLockColocated: true}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	if err := p.RegisterRoutes(guardedFilter{mux}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/schedules/"+uuid.NewString()+"/set-enabled-guarded", strings.NewReader(okBody(7))))
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "guarded") {
		t.Errorf("an older mux answered %d %s, want an unguarded 404", rec.Code, rec.Body.String())
	}
}

type guardedFilter struct{ *http.ServeMux }

func (f guardedFilter) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	if !strings.HasSuffix(pattern, "set-enabled-guarded") {
		f.ServeMux.HandleFunc(pattern, h)
	}
}

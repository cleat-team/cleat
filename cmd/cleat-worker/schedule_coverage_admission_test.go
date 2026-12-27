package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine/testutil"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/google/uuid"
)

// The worker's runtime coverage predicate and admission gate (cleat#5142 D-I task 5) against
// the reference controller, on both dialects, through real restricted logins: the runtime
// role reads (the same pool the listing routes read through), a real cleat_coverage_publisher
// login publishes permits. The owner only arranges what a restore or a revoked grant would
// leave behind. No listing handler is wired to the gate yet (S5e), so every listing here
// stays a complete, unmarked 200.

type okFencer struct{}

func (okFencer) Fence(context.Context, sc.Binding, string) error { return nil }

// admissionRecorder wraps the controller's handler and records the status of every
// admission-route request, so "no admission route answered 200" is read from the wire.
type admissionRecorder struct {
	next http.Handler
	mu   sync.Mutex
	seen []int
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(c int) { w.status = c; w.ResponseWriter.WriteHeader(c) }

func (r *admissionRecorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	r.next.ServeHTTP(sw, req)
	if strings.HasPrefix(req.URL.Path, sc.AdmissionsPath) {
		r.mu.Lock()
		r.seen = append(r.seen, sw.status)
		r.mu.Unlock()
	}
}

func (r *admissionRecorder) requests() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int(nil), r.seen...)
}

func (r *admissionRecorder) count200(t *testing.T) int {
	t.Helper()
	n := 0
	for _, s := range r.requests() {
		if s == http.StatusOK {
			n++
		}
	}
	return n
}

// coverageRoleLogin gives role a login of its own on the fixture's scratch database and
// returns a pool as that login. The owner is used only to create and drop it.
func coverageRoleLogin(t *testing.T, owner *sql.DB, dialect testutil.Dialect, role string) *sql.DB {
	t.Helper()
	name := "cov5142_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := "C1!" + uuid.NewString()
	if dialect == testutil.DialectPostgres {
		var dbName string
		if err := owner.QueryRow("SELECT current_database()").Scan(&dbName); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(testutil.PostgresTestDSN())
		if err != nil {
			t.Fatal("could not parse the test DSN")
		}
		u.Path, u.RawPath = "/"+dbName, ""
		u.User = url.UserPassword(name, password)
		if _, err := owner.Exec("CREATE ROLE " + name + " LOGIN PASSWORD '" + password + "'"); err != nil {
			t.Fatal("could not create the restricted login")
		}
		t.Cleanup(func() { _, _ = owner.Exec("DROP ROLE IF EXISTS " + name) })
		if _, err := owner.Exec("GRANT " + role + " TO " + name); err != nil {
			t.Fatalf("grant %s: %v", role, err)
		}
		db, err := sql.Open("postgres", u.String())
		if err != nil {
			t.Fatal("could not open the restricted connection")
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	u := mssqlDatabaseURL(t, owner)
	for _, q := range []string{
		"CREATE LOGIN " + name + " WITH PASSWORD = N'" + password + "', CHECK_POLICY = OFF",
		"CREATE USER " + name + " FOR LOGIN " + name,
		"ALTER ROLE " + role + " ADD MEMBER " + name,
	} {
		if _, err := owner.Exec(q); err != nil {
			t.Fatalf("could not create the restricted login: %v", strings.ReplaceAll(err.Error(), password, "***"))
		}
	}
	t.Cleanup(func() {
		deadline := time.Now().Add(30 * time.Second)
		for {
			_, _ = owner.Exec(`DECLARE @k nvarchar(max) = N'';
SELECT @k += N'KILL ' + CONVERT(nvarchar(10), session_id) + N';'
FROM sys.dm_exec_sessions WHERE login_name = N'` + name + `' AND session_id <> @@SPID;
IF LEN(@k) > 0 EXEC (@k);`)
			_, _ = owner.Exec("ALTER ROLE " + role + " DROP MEMBER " + name)
			_, _ = owner.Exec("DROP USER " + name)
			if _, err := owner.Exec("DROP LOGIN " + name); err == nil || time.Now().After(deadline) {
				return
			}
			time.Sleep(250 * time.Millisecond)
		}
	})
	u.User = url.UserPassword(name, password)
	db, err := sql.Open("sqlserver", u.String())
	if err != nil {
		t.Fatal("could not open the restricted connection")
	}
	t.Cleanup(func() { db.Close() })
	return db
}

type admissionHarness struct {
	t          *testing.T
	f          scheduleListingFixture
	dialect    string // the schedulecoverage package's name
	lineage    uuid.UUID
	other      uuid.UUID // a registered lineage no database stands behind
	deployment uuid.UUID
	alias      string
	token      string
	otherToken string
	// workerToken and operatorToken are the controller's other two credentials.
	workerToken, operatorToken string
	ctl                        *sc.Controller
	rec                        *admissionRecorder
	ts                         *httptest.Server
	gate                       *sc.Gate
}

const harnessAlias = "w1"

// newCoverageAdmissionHarness is a controller over the fixture's database. A lineage that is
// not activated is reconciled but holds no permit: its Admit refuses as stale.
func newCoverageAdmissionHarness(t *testing.T, f scheduleListingFixture, activate bool) *admissionHarness {
	t.Helper()
	h := &admissionHarness{t: t, f: f, lineage: uuid.New(), other: uuid.New(), deployment: uuid.New(), alias: harnessAlias,
		token: "admission-" + uuid.NewString(), otherToken: "admission-" + uuid.NewString()}
	h.dialect = sc.DialectPostgres
	if f.dialect == testutil.DialectMSSQL {
		h.dialect = sc.DialectSQLServer
	}
	publisher := coverageRoleLogin(t, f.owner, f.dialect, "cleat_coverage_publisher")
	writer := coverageRoleLogin(t, f.owner, f.dialect, "cleat_coverage_mark_writer")
	reg := filepathRegistry(t, fmt.Sprintf(`{"deployment_id": %q, "engine_targets": [
		{"aliases": [%q], "lineage_id": %q, "destination_id": %q, "dialect": %q, "mark_writer_dsn_env": "UNUSED"},
		{"aliases": ["other"], "lineage_id": %q, "destination_id": %q, "dialect": %q, "mark_writer_dsn_env": "UNUSED"}]}`,
		h.deployment, h.alias, h.lineage, uuid.New(), h.dialect, h.other, uuid.New(), h.dialect))
	ledger, err := sc.OpenFileLedger(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	h.ctl = sc.NewController(reg, ledger, map[uuid.UUID]sc.MarkWriter{h.lineage: sc.SQLMarkWriter{DB: writer, Dialect: h.dialect}})
	h.ctl.MarkTimeout = 20 * time.Second // SQL Server runs emulated on arm64 hosts
	if err := h.ctl.EnableLifecycle(sc.LifecycleConfig{Deployment: h.deployment, Fencer: okFencer{},
		Publishers: map[uuid.UUID]sc.PermitPublisher{h.lineage: sc.SQLPermitPublisher{DB: publisher, Dialect: h.dialect}},
		Readers:    map[uuid.UUID]sc.EvidenceReader{h.lineage: sc.SQLEvidenceReader{DB: f.app, Dialect: h.dialect}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	if err := h.ctl.Recover(ctx, h.lineage, sc.RecoveryController); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if activate {
		if _, err := h.ctl.Activate(ctx, h.lineage); err != nil {
			t.Fatalf("Activate: %v", err)
		}
	}
	h.workerToken, h.operatorToken = "worker-"+uuid.NewString(), "operator-"+uuid.NewString()
	srv := sc.NewServer(h.ctl, h.workerToken, h.operatorToken)
	sctx, scancel := context.WithCancel(context.Background())
	t.Cleanup(scancel)
	if err := srv.EnableAdmissions(sctx, map[uuid.UUID]string{h.lineage: h.token, h.other: h.otherToken}); err != nil {
		t.Fatal(err)
	}
	h.rec = &admissionRecorder{next: srv}
	h.ts = httptest.NewServer(h.rec)
	t.Cleanup(h.ts.Close)
	if h.gate, err = newScheduleCoverageGate(h.ts.URL, h.token, h.alias, f.app, h.dialect); err != nil {
		t.Fatal(err)
	}
	return h
}

func filepathRegistry(t *testing.T, body string) *sc.Registry {
	t.Helper()
	path := t.TempDir() + "/registry.json"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := sc.LoadRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// gateOn is a gate with this harness's controller and alias but another pool to read.
func (h *admissionHarness) gateOn(token, alias string, db *sql.DB) *sc.Gate {
	h.t.Helper()
	g, err := newScheduleCoverageGate(h.ts.URL, token, alias, db, h.dialect)
	if err != nil {
		h.t.Fatal(err)
	}
	return g
}

func (h *admissionHarness) ctx() context.Context {
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	h.t.Cleanup(cancel)
	return c
}

// requireEligible is the positive control: both layers agree and the request holds. A
// helper that cannot report eligible would make every withhold below meaningless.
func requireEligible(t *testing.T, g *sc.Gate, what string) *sc.Eligibility {
	t.Helper()
	e := g.Acquire(t.Context())
	if !e.Eligible() || !e.Recheck(t.Context()) {
		t.Fatalf("%s: not eligible: %s", what, e.Reason())
	}
	return e
}

func requireWithheld(t *testing.T, g *sc.Gate, what string) *sc.Eligibility {
	t.Helper()
	e := g.Acquire(t.Context())
	if e.Eligible() || e.Recheck(t.Context()) {
		t.Fatalf("%s: eligible, want withheld", what)
	}
	if e.Reason() == "" {
		t.Fatalf("%s: withheld with no reason", what)
	}
	return e
}

func requestScheduleMethod(handler http.Handler, tenant uuid.UUID, method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	ctx, cancel := context.WithCancel(auth.WithTenantID(req.Context(), tenant))
	defer cancel()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// forEachListingDialect runs fn once per dialect as a subtest; a dialect whose DSN is absent
// skips inside the fixture.
func forEachListingDialect(t *testing.T, fn func(t *testing.T, d testutil.Dialect, tenant uuid.UUID)) {
	t.Helper()
	for _, d := range []struct {
		name string
		d    testutil.Dialect
	}{{"postgresql", testutil.DialectPostgres}, {"sqlserver", testutil.DialectMSSQL}} {
		t.Run(d.name, func(t *testing.T) { fn(t, d.d, uuid.New()) })
	}
}

func TestCoLocatedCoveragePredicateHoldsWhileListingsStayUnmarked(t *testing.T) {
	forEachListingDialect(t, func(t *testing.T, d testutil.Dialect, tenant uuid.UUID) {
		f := newScheduleListingFixture(t, d, tenant)
		h := newCoverageAdmissionHarness(t, f, true)

		e := requireEligible(t, h.gate, "a co-located worker under a live generation")
		p, ok := e.Permit()
		if !ok || p.Lineage != h.lineage || p.Deployment != h.deployment {
			t.Fatalf("the eligibility carries %+v (ok=%v), want lineage %s deployment %s", p, ok, h.lineage, h.deployment)
		}
		// The predicate is true and the admission is held, and the listings are still a
		// complete 200 with no header: the header is S5e's, and a listing never consults the gate.
		st, err := h.ctl.Status(h.lineage)
		if err != nil || st.InFlight != 1 {
			t.Fatalf("the admission is not held: %+v %v", st, err)
		}
		assertScheduleListingsNeverMark(t, f.mux, tenant)
		e.Release(t.Context())
		if st, _ := h.ctl.Status(h.lineage); st.InFlight != 0 {
			t.Fatalf("Release left %d admissions", st.InFlight)
		}

		// An always-failing read cannot report eligible, so the positive helper above can go red.
		failing := sc.NewGate(mustAdmissionClient(t, h), h.alias, func(context.Context, sc.Permit) error { return context.DeadlineExceeded })
		if failing.Acquire(t.Context()).Eligible() {
			t.Fatal("an always-failing read produced an eligible request")
		}
		if st, _ := h.ctl.Status(h.lineage); st.InFlight != 0 {
			t.Fatalf("the failed read left %d admissions in flight", st.InFlight)
		}
	})
}

func mustAdmissionClient(t *testing.T, h *admissionHarness) *sc.AdmissionClient {
	t.Helper()
	c, err := sc.NewAdmissionClient(h.ts.URL, h.token)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// guardedMutations are the schedule routes S5e will guard. None is admitted through the
// predicate here: each answers what it answers today, with no marker and no admission-route
// request. The statuses are the ones measured on the tree before this change (cancel and
// suspend are not routes; disable and delete are, and they find no schedule "s-1").
var guardedMutations = []struct {
	method, path string
	want         int
}{
	{http.MethodPost, "/api/schedules/s-1/cancel", http.StatusNotFound},
	{http.MethodPost, "/api/schedules/s-1/suspend", http.StatusNotFound},
	{http.MethodPost, "/api/schedules/s-1/disable", http.StatusNotFound},
	{http.MethodDelete, "/api/schedules/s-1", http.StatusNotFound},
}

func assertGuardedMutationsUnchanged(t *testing.T, mux http.Handler, tenant uuid.UUID, rec *admissionRecorder) {
	t.Helper()
	before := len(rec.requests())
	for _, m := range guardedMutations {
		resp := requestScheduleMethod(mux, tenant, m.method, m.path)
		if resp.Code != m.want {
			t.Errorf("%s %s answered %d, want today's %d", m.method, m.path, resp.Code, m.want)
		}
		if _, present := resp.Result().Header[http.CanonicalHeaderKey(schedulesGuardedHeader)]; present {
			t.Errorf("%s %s carries the guarded header", m.method, m.path)
		}
	}
	if after := len(rec.requests()); after != before {
		t.Errorf("the guarded mutations made %d admission-route requests", after-before)
	}
}

func TestEmptyCoverageRegistryDoesNotAdmitLegacyShard(t *testing.T) {
	// Legacy [B, A] sharded worker, on PostgreSQL, in every legacy lifecycle state. The
	// controller serves a DIFFERENT database; A's database is in no registry. The positive
	// control comes first on the same harness, so a withhold below is attributable.
	t.Run("postgresql/legacy", func(t *testing.T) {
		tenant := uuid.New()
		cf := newScheduleListingFixture(t, testutil.DialectPostgres, tenant)
		h := newCoverageAdmissionHarness(t, cf, true)
		requireEligible(t, h.gate, "the registered database, activated").Release(t.Context())
		served := h.rec.count200(t)
		if served == 0 {
			t.Fatal("the positive control answered no admission route 200")
		}
		legacyShardedStates(t, func(t *testing.T, state string, a, b scheduleListingFixture, tenant uuid.UUID) {
			// A legacy process has no gate at all: a nil gate admits nothing.
			var legacy *sc.Gate
			if e := legacy.Acquire(t.Context()); e.Eligible() || e.Reason() != sc.ReasonNotRegistryAware {
				t.Fatalf("a legacy worker: eligible=%v %q", e.Eligible(), e.Reason())
			}
			// A registry-aware worker on A's database whose alias the controller does not
			// hold is refused at the door.
			requireWithheld(t, h.gateOn(h.token, "legacy-a", a.app), "an alias the registry does not hold")
			// ... and so is one holding a credential the controller has never heard of.
			requireWithheld(t, h.gateOn("unknown-"+uuid.NewString(), h.alias, a.app), "an unknown credential")
			if got := h.rec.count200(t); got != served {
				t.Fatalf("an admission route answered 200 for the legacy shard (%d beyond the control)", got-served)
			}
			assertScheduleListingsNeverMark(t, a.mux, tenant)
			assertGuardedMutationsUnchanged(t, a.mux, tenant, h.rec)
		})
	})
	forEachListingDialect(t, func(t *testing.T, d testutil.Dialect, tenant uuid.UUID) {
		// Inactive proof: the target is registered and reconciled, and no generation was ever
		// activated. Nothing is admitted, and the listing is a plain unmarked 200.
		f := newScheduleListingFixture(t, d, tenant)
		h := newCoverageAdmissionHarness(t, f, false)
		e := requireWithheld(t, h.gate, "a registered, never-activated lineage")
		if !strings.Contains(e.Reason(), "no admission") {
			t.Fatalf("reason: %q", e.Reason())
		}
		if h.rec.count200(t) != 0 {
			t.Fatal("an admission route answered 200 with no live generation")
		}
		assertScheduleListingsNeverMark(t, f.mux, tenant)
		// The same harness admits once the generation is active: the refusal was the proof's.
		if _, err := h.ctl.Activate(h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		requireEligible(t, h.gate, "after activation").Release(t.Context())
	})
}

func TestUnverifiedPeerCannotUseCoveredEndpoints(t *testing.T) {
	forEachListingDialect(t, func(t *testing.T, d testutil.Dialect, tenant uuid.UUID) {
		scheduleID := uuid.New()
		w1 := newScheduleListingFixture(t, d, tenant)
		d2 := newScheduleListingFixture(t, d, tenant)
		// D2 holds an enabled schedule P that W1's database does not: read first, so the
		// premise of the test is established rather than assumed.
		if d == testutil.DialectPostgres {
			if _, err := d2.owner.Exec(`INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, enabled)
				VALUES ($1, $2, 'peer', '* * * * *', 'fixture', true)`, tenant, scheduleID); err != nil {
				t.Fatal(err)
			}
		} else {
			seedSQLServerPeerSchedule(t, d2.owner, tenant, scheduleID)
		}
		if rec := requestScheduleListing(d2.mux, tenant, "/schedules"); rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(scheduleID.String())) {
			t.Fatalf("D2's runtime list must contain the enabled schedule %s, got %d %s", scheduleID, rec.Code, rec.Body)
		}
		h := newCoverageAdmissionHarness(t, w1, true)
		requireEligible(t, h.gate, "the verified worker W1").Release(t.Context())

		// Every credential a peer can hold other than W1's own: none, the enrollment (worker)
		// token, the operator token, the credential of another lineage, a made-up one.
		for name, token := range map[string]string{
			"another lineage's token": h.otherToken,
			"the enrollment token":    h.workerToken,
			"the operator token":      h.operatorToken,
			"an unknown token":        "nope-" + uuid.NewString(),
		} {
			requireWithheld(t, h.gateOn(token, h.alias, w1.app), name)
		}
		// A peer holding W1's alias and credential but reading D2's pool: the permit row is
		// not in D2's database, so the predicate withholds.
		requireWithheld(t, h.gateOn(h.token, h.alias, d2.app), "W1's lineage read through D2's pool")
		// A legacy process with a retained token has no gate at all.
		var legacy *sc.Gate
		requireWithheld(t, legacy, "a legacy worker")

		// A G1 handle retained across a revoke and a reactivation is refused: the lineage is
		// active again, under G2, and the old request is not.
		retained := requireEligible(t, h.gate, "a G1 request")
		if err := h.ctl.BeginRevoke(h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		drain, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		if err := h.ctl.FinishRevoke(drain, h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		if _, err := h.ctl.Activate(h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		if retained.Recheck(t.Context()) {
			t.Fatal("a G1 handle retained across a revoke and a reactivation rechecked true under G2")
		}
		requireEligible(t, h.gate, "a fresh request under G2").Release(t.Context())

		assertScheduleListingsNeverMark(t, w1.mux, tenant)
	})
}

func TestCoverageReadErrorWithholdsBothHeaders(t *testing.T) {
	forEachListingDialect(t, func(t *testing.T, d testutil.Dialect, tenant uuid.UUID) {
		f := newScheduleListingFixture(t, d, tenant)
		other := newScheduleListingFixture(t, d, tenant)
		h := newCoverageAdmissionHarness(t, f, true)
		requireEligible(t, h.gate, "before any fault").Release(t.Context())

		// A fault is arranged by the owner, the gate is asked, both listings must stay a
		// complete unmarked 200, and the repair makes the same role eligible again.
		check := func(name string, arrange func(), repair func(), gate *sc.Gate) {
			t.Helper()
			arrange()
			requireWithheld(t, gate, name)
			assertScheduleListingsNeverMark(t, f.mux, tenant)
			repair()
			requireEligible(t, h.gate, "after the repair of "+name).Release(t.Context())
			assertScheduleListingsNeverMark(t, f.mux, tenant)
		}
		deny := func(table string) (func(), func()) {
			off, on := "REVOKE SELECT ON admin."+table+" FROM cleat_app", "GRANT SELECT ON admin."+table+" TO cleat_app"
			if d == testutil.DialectMSSQL {
				off, on = "DENY SELECT ON [admin].["+table+"] TO [cleat_app_role]", "REVOKE SELECT ON [admin].["+table+"] FROM [cleat_app_role]"
			}
			t.Cleanup(func() { _, _ = f.owner.Exec(on) })
			return func() { mustExec(t, f.owner, off) }, func() { mustExec(t, f.owner, on) }
		}
		for _, table := range []string{"schedule_coverage_state", "schedule_coverage_marks"} {
			off, on := deny(table)
			check("a denied read of "+table, off, on, h.gate)
		}
		rename := func(from, to string) string {
			if d == testutil.DialectMSSQL {
				return "EXEC sp_rename 'admin." + from + "', '" + to + "'"
			}
			return "ALTER TABLE admin." + from + " RENAME TO " + to
		}
		t.Cleanup(func() { _, _ = f.owner.Exec(rename("schedule_coverage_marks_parked", "schedule_coverage_marks")) })
		check("an absent schema", func() { mustExec(t, f.owner, rename("schedule_coverage_marks", "schedule_coverage_marks_parked")) },
			func() { mustExec(t, f.owner, rename("schedule_coverage_marks_parked", "schedule_coverage_marks")) }, h.gate)
		// A wrong pool: the valid admission, read through another database.
		check("a wrong pool", func() {}, func() {}, h.gateOn(h.token, h.alias, other.app))

		// A missing proof: the generation is revoked, so the controller refuses to admit and
		// the row is withdrawn. After repair (a new generation) the same role is eligible.
		if err := h.ctl.BeginRevoke(h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		if err := h.ctl.FinishRevoke(h.ctx(), h.ctx(), h.lineage); err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, h.gate, "a revoked proof")
		assertScheduleListingsNeverMark(t, f.mux, tenant)
		g2, err := h.ctl.Activate(h.ctx(), h.lineage)
		if err != nil {
			t.Fatal(err)
		}
		requireEligible(t, h.gate, "a valid generation after repair").Release(t.Context())

		// A stale proof: the database shows G1's row while G2 is live, so the controller's
		// admission carries ids the database does not hold.
		g1 := sc.Permit{Deployment: h.deployment, Lineage: h.lineage, Incarnation: uuid.New(), Generation: uuid.New()}
		del, ins := "DELETE FROM admin.schedule_coverage_state WHERE engine_lineage_id = $1", "INSERT INTO admin.schedule_coverage_state (deployment_id, engine_lineage_id, destination_incarnation_id, generation_id) VALUES ($1, $2, $3, $4)"
		if d == testutil.DialectMSSQL {
			del, ins = strings.NewReplacer("$1", "@p1", "$2", "@p2", "$3", "@p3", "$4", "@p4").Replace(del), strings.NewReplacer("$1", "@p1", "$2", "@p2", "$3", "@p3", "$4", "@p4").Replace(ins)
		}
		mustExec(t, f.owner, del, h.lineage.String())
		mustExec(t, f.owner, ins, g1.Deployment.String(), g1.Lineage.String(), g1.Incarnation.String(), g1.Generation.String())
		requireWithheld(t, h.gate, "a stale proof")
		assertScheduleListingsNeverMark(t, f.mux, tenant)
		mustExec(t, f.owner, del, h.lineage.String())
		mustExec(t, f.owner, ins, g2.Deployment.String(), g2.Lineage.String(), g2.Incarnation.String(), g2.Generation.String())
		e := requireEligible(t, h.gate, "after the stale proof is repaired")
		// Eligible, and the listing is still unmarked: the header is S5e's. "The same role marks
		// on a valid generation" is read as ELIGIBLE here, because nothing writes the header yet.
		assertScheduleListingsNeverMark(t, f.mux, tenant)
		e.Release(t.Context())
	})
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestIncompleteOrUnwiredListingCannotMark(t *testing.T) {
	forEachListingDialect(t, func(t *testing.T, d testutil.Dialect, tenant uuid.UUID) {
		f := newScheduleListingFixture(t, d, tenant)
		h := newCoverageAdmissionHarness(t, f, true)
		e := requireEligible(t, h.gate, "a request under a live generation")
		defer e.Release(t.Context())

		// The routes are not wired to the gate: an eligible request carries no marker.
		assertScheduleListingsNeverMark(t, f.mux, tenant)

		// An incomplete enumeration is still an error, and still unmarked: the runtime role
		// loses SELECT on the schedule tables, and each listing answers what it answers
		// today. (The status is the one measured on the tree before this change.)
		tables := []string{"workflow_schedules", "schedules"}
		for _, table := range tables {
			off, on := "REVOKE SELECT ON "+table+" FROM cleat_app", "GRANT SELECT ON "+table+" TO cleat_app"
			if d == testutil.DialectMSSQL {
				off, on = "DENY SELECT ON [dbo].["+table+"] TO [cleat_app_role]", "REVOKE SELECT ON [dbo].["+table+"] FROM [cleat_app_role]"
			}
			mustExec(t, f.owner, off)
			t.Cleanup(func() { _, _ = f.owner.Exec(on) })
		}
		for _, route := range []struct {
			path string
			want int
		}{{"/api/schedules", http.StatusInternalServerError}, {"/schedules", http.StatusInternalServerError}} {
			rec := requestScheduleListing(f.mux, tenant, route.path)
			if rec.Code != route.want {
				t.Errorf("%s with the schedule tables denied: %d %s, want today's %d", route.path, rec.Code, rec.Body, route.want)
			}
			if _, present := rec.Result().Header[http.CanonicalHeaderKey(schedulesGuardedHeader)]; present {
				t.Errorf("%s: the failed enumeration carries the guarded header", route.path)
			}
		}
		// The gate is independent of the enumeration: it is still eligible, and still not a listing.
		if !e.Recheck(t.Context()) {
			t.Fatalf("the gate lost eligibility because a listing failed: %s", e.Reason())
		}
	})
}

func TestTheCoverageReadoutNeverBlocksStartup(t *testing.T) {
	type logLine struct {
		msg  string
		args []any
	}
	var mu sync.Mutex
	var lines []logLine
	info := func(msg string, args ...any) { mu.Lock(); lines = append(lines, logLine{msg, args}); mu.Unlock() }
	text := func() string {
		mu.Lock()
		defer mu.Unlock()
		var b strings.Builder
		for _, l := range lines {
			fmt.Fprintln(&b, l.msg, l.args)
		}
		return b.String()
	}
	reset := func() { mu.Lock(); lines = nil; mu.Unlock() }
	const secret = "readout-admission-secret"

	// An unreachable controller: the readout logs "withheld" and returns inside its bound.
	ts := httptest.NewServer(http.NotFoundHandler())
	dead := ts.URL
	ts.Close()
	g, err := newScheduleCoverageGate(dead, secret, "w1", nil, sc.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	logScheduleCoverageEligibility(context.Background(), g, info)
	if took := time.Since(start); took > coverageReadoutBound {
		t.Fatalf("the readout took %v, past its %v bound", took, coverageReadoutBound)
	}
	if !strings.Contains(text(), "schedule coverage withheld") || strings.Contains(text(), "eligible") {
		t.Fatalf("an unreachable controller: %q", text())
	}

	// A sharded or split worker: the topology reason, and no controller is involved at all.
	reset()
	logScheduleCoverageEligibility(context.Background(), sc.WithheldGate(coverageTopologyReason), info)
	if !strings.Contains(text(), "withheld") || !strings.Contains(text(), "r4") {
		t.Fatalf("a sharded or split worker: %q", text())
	}

	// No gate: no log line at all.
	reset()
	logScheduleCoverageEligibility(context.Background(), nil, info)
	if text() != "" {
		t.Fatalf("no gate logged %q", text())
	}

	// A cancelled context still returns, and no credential reaches any line.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	logScheduleCoverageEligibility(ctx, g, info)
	if strings.Contains(text(), secret) || strings.Contains(text(), dead) {
		t.Fatalf("a credential or the controller URL reached the log: %q", text())
	}
}

// TestACoLocatedWorkerLogsItsCoverageReadoutAndStartsNormally boots the real worker (PostgreSQL
// only: shards and --plugin-db are, and a boot needs this binary's own database) as a
// co-located registry-aware worker. The readout is the gate's only production caller until S5e,
// so this is what shows main wires it: the alias and credential are accepted, nothing is
// enrolled, the worker starts and listens, the readout names the generation, and the
// credential never reaches the log.
func TestACoLocatedWorkerLogsItsCoverageReadoutAndStartsNormally(t *testing.T) {
	requireCoverageDB(t)
	engine := newCoverageBootDB(t, "cleat_5142_c_", true)
	f := scheduleListingFixture{owner: engine.owner, dialect: testutil.DialectPostgres}
	app, err := sql.Open("postgres", engine.appDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	f.app = app

	// A controller that knows the lineage and has activated a generation, served over HTTP
	// with its admission and enrollment routes recorded.
	lineage, deployment := engine.lineage, uuid.New()
	reg := filepathRegistry(t, fmt.Sprintf(`{"deployment_id": %q, "engine_targets": [{"aliases": ["w1"], "lineage_id": %q, "destination_id": %q, "dialect": "postgres", "mark_writer_dsn_env": "UNUSED"}]}`,
		deployment, lineage, engine.dest))
	ledger, err := sc.OpenFileLedger(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ledger.Close() })
	publisher := coverageRoleLogin(t, engine.owner, testutil.DialectPostgres, "cleat_coverage_publisher")
	ctl := sc.NewController(reg, ledger, map[uuid.UUID]sc.MarkWriter{lineage: sc.SQLMarkWriter{DB: engine.writer, Dialect: sc.DialectPostgres}})
	if err := ctl.EnableLifecycle(sc.LifecycleConfig{Deployment: deployment, Fencer: okFencer{},
		Publishers: map[uuid.UUID]sc.PermitPublisher{lineage: sc.SQLPermitPublisher{DB: publisher, Dialect: sc.DialectPostgres}},
		Readers:    map[uuid.UUID]sc.EvidenceReader{lineage: sc.SQLEvidenceReader{DB: app, Dialect: sc.DialectPostgres}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	if err := ctl.Recover(ctx, lineage, sc.RecoveryController); err != nil {
		t.Fatal(err)
	}
	permit, err := ctl.Activate(ctx, lineage)
	if err != nil {
		t.Fatal(err)
	}
	const admissionToken = "boot-admission-token-sentinel"
	srv := sc.NewServer(ctl, coverageTestToken, "")
	if err := srv.EnableAdmissions(ctx, map[uuid.UUID]string{lineage: admissionToken}); err != nil {
		t.Fatal(err)
	}
	rec := &admissionRecorder{next: srv}
	var enrollments atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == sc.EnrollPath {
			enrollments.Add(1)
		}
		rec.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	b := startLiveBoot(t, []string{"--db=" + engine.appDSN, "--api-addr=127.0.0.1:0", "--coverage-controller-url=" + ts.URL, "--coverage-engine-alias=w1"},
		coverageAdmissionTokenEnv+"="+admissionToken)
	b.waitFor(t, "the worker to listen", b.listening)
	b.waitFor(t, "the coverage readout", func() bool { return strings.Contains(b.output(), "schedule coverage eligible") })
	out := b.output()
	if !strings.Contains(out, permit.Generation.String()) || !strings.Contains(out, permit.Lineage.String()) {
		t.Fatalf("the readout does not name the live generation %s:\n%s", permit.Generation, tailLines(out, 12))
	}
	if strings.Contains(out, admissionToken) || strings.Contains(out, coverageTestToken) {
		t.Fatalf("a credential reached the log:\n%s", tailLines(out, 12))
	}
	if enrollments.Load() != 0 {
		t.Fatalf("a co-located worker made %d enrollment requests, want none", enrollments.Load())
	}
	if n := engine.markCount(t); n != 0 {
		t.Fatalf("the engine database has %d marks, want none", n)
	}
	// The readout released its admission: nothing is held on the controller.
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := ctl.Status(lineage)
		if err == nil && st.InFlight == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the readout left its admission held: %+v %v", st, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if rec.count200(t) < 3 { // admit, redeem, release
		t.Fatalf("the readout made %v admission calls, want admit, redeem and release", rec.requests())
	}
}

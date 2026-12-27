package engine_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	sc "github.com/cleat-team/cleat/internal/schedulecoverage"
	"github.com/google/uuid"
)

// The runtime coverage predicate (cleat#5142 D-I task 5, r2) against real engine databases on
// both dialects, read as the runtime role (cleat_app / cleat_app_role) and nothing wider. The
// owner only arranges what a restore or a revoked grant would leave behind. Permits are
// written by a real cleat_coverage_publisher login and marks by a real mark-writer login.

func binding(p sc.Permit) engine.ScheduleCoverageBinding {
	return engine.ScheduleCoverageBinding{Deployment: p.Deployment, Lineage: p.Lineage, Incarnation: p.Incarnation, Generation: p.Generation}
}

// predicateRead is the predicate as the runtime role, with the bound the caller's
// request would carry.
func predicateRead(e *enrollDB, p sc.Permit) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return engine.ReadScheduleCoverage(ctx, e.f.runtime, e.d.scDialect, binding(p))
}

func mustBeEligible(t *testing.T, e *enrollDB, p sc.Permit, what string) {
	t.Helper()
	if err := predicateRead(e, p); err != nil {
		t.Fatalf("%s: want eligible, got %v", what, err)
	}
}

func mustWithhold(t *testing.T, e *enrollDB, p sc.Permit, want, what string) {
	t.Helper()
	err := predicateRead(e, p)
	if !errors.Is(err, engine.ErrScheduleCoverageWithheld) || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: want a withheld error containing %q, got %v", what, want, err)
	}
}

func publishPermit(t *testing.T, e *enrollDB, p sc.Permit) {
	t.Helper()
	if err := (sc.SQLPermitPublisher{DB: e.f.publisher, Dialect: e.d.scDialect}).Publish(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

func TestTheCoveragePredicateMatchesAllFourIdsAsTheRuntimeRole(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		e := newEnrollDB(t, d, "predicate")
		p := sc.Permit{Deployment: uuid.New(), Lineage: e.lineage, Incarnation: uuid.New(), Generation: uuid.New()}

		// An empty table evaluates no row predicate, so it proves nothing about the match: it
		// withholds, and the rows below are what make the later "eligible" mean something.
		mustWithhold(t, e, p, "no live permit", "no row")

		// Rows the predicate must EXCLUDE, seeded before the one it must admit: another
		// lineage's permit, another deployment's permit for THIS lineage, and another
		// lineage's mark. A match that held only because the table held nothing else, or that
		// let any mark veto, would pass without them.
		other := sc.Permit{Deployment: p.Deployment, Lineage: uuid.New(), Incarnation: uuid.New(), Generation: uuid.New()}
		publishPermit(t, e, other)
		publishPermit(t, e, sc.Permit{Deployment: uuid.New(), Lineage: p.Lineage, Incarnation: uuid.New(), Generation: uuid.New()})
		stageMark(t, e, d, other.Lineage, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{other.Lineage}, []uuid.UUID{uuid.New()}, nil))
		mustWithhold(t, e, p, "no live permit", "only other rows")

		publishPermit(t, e, p)
		mustBeEligible(t, e, p, "the exact match, another lineage marked")

		for _, tc := range []struct {
			name string
			mut  func(sc.Permit) sc.Permit
		}{
			{"deployment", func(q sc.Permit) sc.Permit { q.Deployment = uuid.New(); return q }},
			{"lineage", func(q sc.Permit) sc.Permit { q.Lineage = uuid.New(); return q }},
			{"incarnation", func(q sc.Permit) sc.Permit { q.Incarnation = uuid.New(); return q }},
			{"generation", func(q sc.Permit) sc.Permit { q.Generation = uuid.New(); return q }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				mustWithhold(t, e, tc.mut(p), "no live permit", tc.name+" differs")
			})
		}
		// Another deployment's row for this lineage is a row, not a match.
		anotherDeployment := p
		anotherDeployment.Deployment = uuid.New()
		mustWithhold(t, e, anotherDeployment, "no live permit", "another deployment")

		// A mark for THIS lineage, beside the live permit: the mark routine leaves the permit row
		// in place (two rows remain for the lineage, this deployment's and the other's), so the
		// mark alone is what differs from the eligible state above, and it always vetoes.
		stageMark(t, e, d, p.Lineage, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{p.Lineage}, []uuid.UUID{uuid.New()}, nil))
		if n := stateRows(t, e, p.Lineage); n != 2 {
			t.Fatalf("%d permit rows for the lineage after the mark, want the 2 it was staged with: the veto would not be the mark's", n)
		}
		mustWithhold(t, e, p, "carries a mark", "a mark beside a live permit")
	})
}

func TestCoveragePredicateReadErrorsWithhold(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		e := newEnrollDB(t, d, "predicate-errors")
		p := sc.Permit{Deployment: uuid.New(), Lineage: e.lineage, Incarnation: uuid.New(), Generation: uuid.New()}
		publishPermit(t, e, p)
		mustBeEligible(t, e, p, "before any fault")

		var login string
		identity := "SELECT current_user"
		if e.f.mssql {
			identity = "SELECT USER_NAME()"
		}
		if err := e.f.runtime.QueryRow(identity).Scan(&login); err != nil {
			t.Fatal(err)
		}
		// withheld asserts the refusal carries a code and no login, host or driver phrase.
		withheld := func(label string, err error, want string) {
			t.Helper()
			if !errors.Is(err, engine.ErrScheduleCoverageWithheld) || !strings.Contains(err.Error(), want) {
				t.Fatalf("%s: want a withheld error containing %q, got %v", label, want, err)
			}
			for _, leak := range []string{login, "127.0.0.1", "password", "permission", "does not exist", "Invalid object", "@"} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("%s: the error carries %q: %v", label, leak, err)
				}
			}
		}
		read := func(ctx context.Context) error {
			return engine.ReadScheduleCoverage(ctx, e.f.runtime, d.scDialect, binding(p))
		}

		// SELECT denied on each table, then repaired.
		deniedCode, absentCode := "SQLSTATE 42501", "SQLSTATE 42P01"
		deny := func(table string) (string, string) {
			return "REVOKE SELECT ON admin." + table + " FROM cleat_app", "GRANT SELECT ON admin." + table + " TO cleat_app"
		}
		if e.f.mssql {
			deniedCode, absentCode = "SQL Server error 229", "SQL Server error 208"
			deny = func(table string) (string, string) {
				return "DENY SELECT ON [admin].[" + table + "] TO [cleat_app_role]", "REVOKE SELECT ON [admin].[" + table + "] FROM [cleat_app_role]"
			}
		}
		for _, table := range []string{"schedule_coverage_state", "schedule_coverage_marks"} {
			off, on := deny(table)
			coverageExec(t, e.f.owner, off)
			t.Cleanup(func() { _, _ = e.f.owner.Exec(on) })
			withheld("denied "+table, read(t.Context()), deniedCode)
			coverageExec(t, e.f.owner, on)
			mustBeEligible(t, e, p, "after the repair of "+table)
		}

		// The marks table absent. Renamed, never dropped, and the restore is registered
		// BEFORE the rename: nothing recreates a migrated table.
		rename := func(from, to string) string {
			if e.f.mssql {
				return "EXEC sp_rename 'admin." + from + "', '" + to + "'"
			}
			return "ALTER TABLE admin." + from + " RENAME TO " + to
		}
		const parked = "schedule_coverage_marks_parked"
		// The cleanup is a no-op once the test has renamed it back itself.
		t.Cleanup(func() { _, _ = e.f.owner.Exec(rename(parked, "schedule_coverage_marks")) })
		coverageExec(t, e.f.owner, rename("schedule_coverage_marks", parked))
		withheld("schema absent", read(t.Context()), absentCode)
		coverageExec(t, e.f.owner, rename(parked, "schedule_coverage_marks"))
		mustBeEligible(t, e, p, "after the table is restored")

		// A lock the read cannot get past: an ACCESS EXCLUSIVE lock on PostgreSQL (a plain
		// SELECT is blocked by nothing weaker), a held TABLOCKX on SQL Server. The caller's
		// bound ends the wait; the predicate has no clock of its own.
		holder, err := e.f.owner.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		lock := "LOCK TABLE admin.schedule_coverage_marks IN ACCESS EXCLUSIVE MODE"
		if e.f.mssql {
			lock = "SELECT 1 FROM admin.schedule_coverage_marks WITH (TABLOCKX, HOLDLOCK)"
		}
		if _, err := holder.Exec(lock); err != nil {
			_ = holder.Rollback()
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		err = read(short)
		cancel()
		_ = holder.Rollback()
		withheld("a lock the read cannot get past", err, "timed out")
		mustBeEligible(t, e, p, "after the lock is released")

		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		withheld("a cancelled context", read(cancelled), "cancelled")

		zero := p
		zero.Incarnation = uuid.Nil
		if err := engine.ReadScheduleCoverage(t.Context(), e.f.runtime, d.scDialect, binding(zero)); !errors.Is(err, engine.ErrScheduleCoverageWithheld) {
			t.Fatalf("a zero id: %v", err)
		}
		if err := engine.ReadScheduleCoverage(t.Context(), e.f.runtime, "mysql", binding(p)); !errors.Is(err, engine.ErrScheduleCoverageWithheld) {
			t.Fatalf("an unknown dialect: %v", err)
		}
		if err := engine.ReadScheduleCoverage(t.Context(), nil, d.scDialect, binding(p)); !errors.Is(err, engine.ErrScheduleCoverageWithheld) {
			t.Fatalf("no pool: %v", err)
		}
		mustBeEligible(t, e, p, "after every fault is repaired")
	})
}

// coverageServer is the reference controller's admission surface over HTTP, in front of the
// lifecycle harness.
type coverageServer struct {
	ts     *httptest.Server
	client *sc.AdmissionClient
	token  string
}

func newCoverageServer(t *testing.T, h *lcEngine) *coverageServer {
	t.Helper()
	srv := sc.NewServer(h.ctl, "worker-token", "operator-token")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	tokens := map[uuid.UUID]string{}
	for _, l := range h.lineages {
		tokens[l] = "admission-token-" + l.String()
	}
	if err := srv.EnableAdmissions(ctx, tokens); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	cs := &coverageServer{ts: ts, token: tokens[h.lineages[0]]}
	var err error
	if cs.client, err = sc.NewAdmissionClient(ts.URL, cs.token); err != nil {
		t.Fatal(err)
	}
	return cs
}

// gate binds the gate to the database the lineage's runtime login reads, as the worker does.
func (cs *coverageServer) gate(e *enrollDB, alias string) *sc.Gate {
	read := func(ctx context.Context, p sc.Permit) error {
		return engine.ReadScheduleCoverage(ctx, e.f.runtime, e.d.scDialect, binding(p))
	}
	return sc.NewGate(cs.client, alias, read)
}

func wantRefusal(t *testing.T, err error, status int, what string) {
	t.Helper()
	var ref *sc.AdmissionRefusedError
	if !errors.As(err, &ref) || ref.Status != status {
		t.Fatalf("%s: want a refusal with HTTP %d, got %v", what, status, err)
	}
}

func TestAGenerationChangeInvalidatesAnInFlightCoverageRequest(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e, l := h.dbs[0], h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		cs := newCoverageServer(t, h)
		gate := cs.gate(e, "l0")
		inflight := func() int {
			t.Helper()
			st, err := h.ctl.Status(l)
			h.must(err, "Status")
			return st.InFlight
		}

		// Two requests admitted under G1.
		a, b := gate.Acquire(t.Context()), gate.Acquire(t.Context())
		for i, r := range []*sc.Eligibility{a, b} {
			if !r.Eligible() || !r.Recheck(t.Context()) {
				t.Fatalf("request %d under G1 is not eligible: %s", i, r.Reason())
			}
			if p, _ := r.Permit(); p != g1 {
				t.Fatalf("request %d carries %+v, want G1 %+v", i, p, g1)
			}
		}
		if inflight() != 2 {
			t.Fatalf("in flight %d, want 2", inflight())
		}

		// The revoke closes admission. A request that rechecks now is refused, and its
		// admission leaves the controller with its handle, so the revoke is not held by it.
		h.must(h.ctl.BeginRevoke(h.ctx(), l), "BeginRevoke")
		if a.Recheck(t.Context()) {
			t.Fatal("a request admitted under G1 rechecked true while G1 was revoking")
		}
		if n := inflight(); n != 1 {
			t.Fatalf("a refused recheck left %d admissions in flight, want 1 (only the other request)", n)
		}
		// The other request never rechecks: the drain deadline aborts its admission.
		drain, cancelDrain := context.WithTimeout(t.Context(), 300*time.Millisecond)
		h.must(h.ctl.FinishRevoke(drain, h.ctx(), l), "FinishRevoke")
		cancelDrain()

		g2 := h.activate(l)
		if g2.Generation == g1.Generation || g2.Incarnation == g1.Incarnation {
			t.Fatalf("G2 reuses G1's ids: %+v %+v", g1, g2)
		}

		// G2 is live, and the late G1 request is still refused: by the controller, and not
		// because the database says otherwise.
		(func() {
			// Layer isolation (i): the database is made to show G1's row under G2, so the
			// predicate alone would pass the G1 binding. Only the controller refuses.
			coverageExec(t, e.f.owner, e.f.query(`DELETE FROM admin.schedule_coverage_state WHERE engine_lineage_id = $1`), l.String())
			stage(t, e, g1)
			mustBeEligible(t, e, g1, "the database shows G1's row")
			if b.Recheck(t.Context()) {
				t.Fatal("a G1 request rechecked true under G2: the controller did not refuse it")
			}
			coverageExec(t, e.f.owner, e.f.query(`DELETE FROM admin.schedule_coverage_state WHERE engine_lineage_id = $1`), l.String())
			stage(t, e, g2)
		})()
		if b.Eligible() || b.Reason() == "" {
			t.Fatalf("a refused request still reports eligible=%v reason=%q", b.Eligible(), b.Reason())
		}
		if inflight() != 0 {
			t.Fatalf("%d admissions are still in flight after both G1 requests failed", inflight())
		}

		// A fresh request under G2 is eligible, and a retained G1 grant still is not.
		c := gate.Acquire(t.Context())
		if !c.Eligible() || !c.Recheck(t.Context()) {
			t.Fatalf("a fresh request under G2 is not eligible: %s", c.Reason())
		}
		if p, _ := c.Permit(); p != g2 {
			t.Fatalf("a fresh request carries %+v, want G2 %+v", p, g2)
		}

		// Layer isolation (ii): a mark the controller's journal lacks lands in the database
		// after the request was admitted. The controller still redeems; only the predicate
		// refuses.
		grant, err := cs.client.Admit(t.Context(), "l0")
		h.must(err, "Admit")
		stageMark(t, e, d, l, uuid.NewString(), sc.NewEvidence(true, false, []uuid.UUID{l}, []uuid.UUID{uuid.New()}, nil))
		if stateRows(t, e, l) != 1 {
			t.Fatal("the permit row is gone: the predicate's veto would not be the mark's")
		}
		h.must(cs.client.Redeem(t.Context(), grant), "the controller's Redeem of an admission whose database now carries a mark")
		mustWithhold(t, e, grant.Permit, "carries a mark", "the predicate after the mark")
		if c.Recheck(t.Context()) {
			t.Fatal("a request rechecked true although its database carries a mark")
		}
		h.must(cs.client.Release(t.Context(), grant), "Release")
	})
}

func TestAStaleOrSupersededCoverageTupleIsRefused(t *testing.T) {
	forEachEnrollDialect(t, func(t *testing.T, d enrollDialect) {
		h := newLCEngine(t, d, 1)
		e, l := h.dbs[0], h.lineages[0]
		h.start()
		h.recoverController(l)
		g1 := h.activate(l)
		cs := newCoverageServer(t, h)

		old, err := cs.client.Admit(t.Context(), "l0")
		h.must(err, "Admit under G1")
		if old.Permit != g1 {
			t.Fatalf("the grant carries %+v, want %+v", old.Permit, g1)
		}
		h.must(cs.client.Release(t.Context(), old), "Release")
		h.revoke(l)
		g2 := h.activate(l)

		wantRefusal(t, cs.client.Redeem(t.Context(), old), 409, "an old grant after G2 is live")
		fresh, err := cs.client.Admit(t.Context(), "l0")
		h.must(err, "Admit under G2")
		h.must(cs.client.Redeem(t.Context(), fresh), "Redeem of a G2 grant")

		// A tuple that is not the handle's own: G2's handle with G1's generation, then with
		// G1's incarnation. The handle survives both, and still redeems with its own tuple.
		for name, tuple := range map[string]sc.Permit{
			"a stale generation":       {Deployment: g2.Deployment, Lineage: l, Incarnation: g2.Incarnation, Generation: g1.Generation},
			"a superseded incarnation": {Deployment: g2.Deployment, Lineage: l, Incarnation: g1.Incarnation, Generation: g2.Generation},
		} {
			wantRefusal(t, cs.client.Redeem(t.Context(), sc.AdmissionGrant{ID: fresh.ID, Permit: tuple}), 409, name)
			mustWithhold(t, e, tuple, "no live permit", "the predicate with "+name)
		}
		h.must(cs.client.Redeem(t.Context(), fresh), "Redeem of the handle with its own tuple after the refusals")
		mustBeEligible(t, e, g2, "G2's own tuple")
	})
}

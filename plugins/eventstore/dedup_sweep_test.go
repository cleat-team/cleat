package eventstore

// The append dedup token's 30-day sweep (design row 8a): the statement on
// every dialect, the cross-tenant marking, and a real Run tick.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
)

// TestTheDedupSweepDeletesOnlyExpiredTokens runs the real sweep on each
// configured backend: a token 31 days old is gone, a token 29 days old
// survives. The day of margin either side absorbs a session-zone
// reinterpretation of the seeded timestamp.
//
// The mutant is to drop the age predicate: the young token goes too and the
// second assertion is red.
func TestTheDedupSweepDeletesOnlyExpiredTokens(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			tidOld, tidYoung := uuid.New(), uuid.New()
			oldToken := "sweep-old-" + uuid.NewString()
			youngToken := "sweep-young-" + uuid.NewString()
			t.Cleanup(func() {
				cleanupESTenant(t, p, tidOld)
				cleanupESTenant(t, p, tidYoung)
			})
			seedESDedupRow(t, p, tidOld, oldToken, time.Now().UTC().Add(-(dedupRetention + 24*time.Hour)))
			seedESDedupRow(t, p, tidYoung, youngToken, time.Now().UTC().Add(-(dedupRetention - 24*time.Hour)))

			if _, err := p.sweepDedupTokens(context.Background()); err != nil {
				t.Fatalf("sweep on %s: %v", be.Name, err)
			}

			if n := countESDedupToken(t, p, tidOld, oldToken); n != 0 {
				t.Errorf("on %s a token one day past the %v retention survived (%d row(s))", be.Name, dedupRetention, n)
			}
			if n := countESDedupToken(t, p, tidYoung, youngToken); n != 1 {
				t.Errorf("on %s a token one day inside the %v retention was swept (%d row(s))", be.Name, dedupRetention, n)
			}
		})
	}
}

// newPostgresRLSTestPlugin wires an eventstore Plugin to PostgreSQL through the
// non-superuser RLS role. The ordinary test connection is a superuser, which
// PostgreSQL exempts from row-level security unconditionally, so an unmarked
// sweep there deletes the row and succeeds -- a green that measured nothing.
func newPostgresRLSTestPlugin(t *testing.T) *Plugin {
	t.Helper()
	pg := postgresPluginBackend(t)
	t.Cleanup(pg.Cleanup)

	if err := plugin.RunMigrations(context.Background(), pg.DB, plugin.DialectPostgres, nil,
		[]*plugin.LoadedPlugin{{Plugin: &Plugin{}, Healthy: true}}); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	// After the migrations, so the GRANT covers the table they created.
	rlsDB := testutil.OpenPostgresRLSTestDB(t, pg.DB)
	t.Cleanup(func() { _ = rlsDB.Close() })

	// PRECONDITION, CHECKED NOT ASSUMED: on a superuser or rolbypassrls role
	// every assertion below would pass against a table with no policy at all.
	var isSuper, canBypass bool
	if err := rlsDB.QueryRow(
		`SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`,
	).Scan(&isSuper, &canBypass); err != nil {
		t.Fatalf("reading the connecting role's RLS exemptions: %v", err)
	}
	if isSuper || canBypass {
		t.Fatalf("UNMEASURED: connected as a role with rolsuper=%v rolbypassrls=%v, which PostgreSQL exempts from row-level security",
			isSuper, canBypass)
	}

	return &Plugin{
		db:      &engine.SQLDBAdapter{DB: rlsDB, Dialect: plugin.DialectPostgres},
		dialect: plugin.DialectPostgres,
		logger:  slog.Default(),
	}
}

// TestTheDedupSweepNamesItselfCrossTenant calls the sweep DIRECTLY with an
// unmarked context. That is legal only because the sweep marks its own context.
//
// The mutant is to remove the AcrossAllTenants call from sweepDedupTokens: the
// policy refuses the DELETE and the old token survives.
func TestTheDedupSweepNamesItselfCrossTenant(t *testing.T) {
	p := newPostgresRLSTestPlugin(t)

	tid := uuid.New()
	token := "sweep-xt-" + uuid.NewString()
	t.Cleanup(func() { cleanupESTenant(t, p, tid) })
	seedESDedupRow(t, p, tid, token, time.Now().UTC().Add(-(dedupRetention + 24*time.Hour)))

	if _, err := p.sweepDedupTokens(context.Background()); err != nil {
		t.Fatalf("sweepDedupTokens with an unmarked context: %v", err)
	}
	if n := countESDedupToken(t, p, tid, token); n != 0 {
		t.Fatalf("a 31-day-old token survived a direct sweep (%d row(s)); the sweep did not mark its context", n)
	}
}

// TestARunTickSweepsExpiredTokens drives the REAL Run loop. It is the guard
// against the "mechanism present and wired to nothing" class: every other test
// here would pass with Run never calling the sweep.
//
// The mutant is to remove the sweepDedupTokens call from Run's tick: the token
// survives until the deadline and this fails naming what it waited for.
func TestARunTickSweepsExpiredTokens(t *testing.T) {
	p := newPostgresRLSTestPlugin(t)

	oldInterval := cleanupInterval
	cleanupInterval = 5 * time.Millisecond
	t.Cleanup(func() { cleanupInterval = oldInterval })

	tid := uuid.New()
	token := "sweep-run-" + uuid.NewString()
	t.Cleanup(func() { cleanupESTenant(t, p, tid) })
	seedESDedupRow(t, p, tid, token, time.Now().UTC().Add(-(dedupRetention + 24*time.Hour)))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run returned %v, want nil on ctx.Done()", err)
		}
	}
	t.Cleanup(stop)

	deadline := time.Now().Add(15 * time.Second)
	for countESDedupToken(t, p, tid, token) != 0 {
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("a %v tick did not sweep a 31-day-old token within 15s; Run is not reaching the dedup sweep",
				cleanupInterval)
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
}

// TestTwoSweepTicksRacingAreSafe runs two concurrent sweeps: neither errors,
// both aged rows go, and the young one stays. Deleting a row another sweep
// already deleted is not an error on any dialect.
func TestTwoSweepTicksRacingAreSafe(t *testing.T) {
	for _, be := range testutil.NewPluginTestBackends(t) {
		be := be
		t.Run(be.Name, func(t *testing.T) {
			t.Cleanup(be.Cleanup)
			p := newTestPlugin(t, be)
			tid := uuid.New()
			oldToken := "race-old-" + uuid.NewString()
			youngToken := "race-young-" + uuid.NewString()
			t.Cleanup(func() { cleanupESTenant(t, p, tid) })
			seedESDedupRow(t, p, tid, oldToken, time.Now().UTC().Add(-(dedupRetention + 24*time.Hour)))
			seedESDedupRow(t, p, tid, youngToken, time.Now().UTC().Add(-(dedupRetention - 24*time.Hour)))

			type result struct {
				n   int64
				err error
			}
			results := make(chan result, 2)
			start := make(chan struct{})
			for i := 0; i < 2; i++ {
				go func() {
					<-start
					n, err := p.sweepDedupTokens(context.Background())
					results <- result{n, err}
				}()
			}
			close(start)
			for i := 0; i < 2; i++ {
				if r := <-results; r.err != nil {
					t.Fatalf("a concurrent sweep errored: %v", r.err)
				}
			}
			if n := countESDedupToken(t, p, tid, oldToken); n != 0 {
				t.Errorf("the aged token survived two concurrent sweeps (%d row(s))", n)
			}
			if n := countESDedupToken(t, p, tid, youngToken); n != 1 {
				t.Errorf("the young token was swept by a concurrent sweep (%d row(s))", n)
			}
		})
	}
}

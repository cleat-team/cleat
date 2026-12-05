package kvstore

// Task item 7: the dedup sweep deletes rows older than 30 days and keeps the
// rest. Both tests run on the RLS connection, and that is the point -- see
// newPostgresRLSTestPlugin.

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// newPostgresRLSTestPlugin wires a kvstore Plugin to PostgreSQL through the
// non-superuser RLS role.
//
// WHY THE ORDINARY TEST CONNECTION WOULD MAKE THESE TESTS PASS WHILE MEASURING
// NOTHING: CLEAT_TEST_DB is a postgres://postgres:... DSN, and PostgreSQL lets
// a superuser bypass row-level security unconditionally. FORCE ROW LEVEL
// SECURITY binds the table's OWNER, not a superuser, so an unmarked sweep on
// the ordinary connection runs unscoped, deletes the row and succeeds. Only
// against testutil.OpenPostgresRLSTestDB does a missing AcrossAllTenants raise
// "cleat.tenant_id is not set". a_sweep_can_name_itself_cross_tenant_test.go
// builds kv_store the same way, for the same reason.
func newPostgresRLSTestPlugin(t *testing.T) *Plugin {
	t.Helper()
	pg := postgresBackend(t)
	t.Cleanup(pg.Cleanup)

	ctx := context.Background()
	if err := plugin.RunMigrations(ctx, pg.DB, plugin.DialectPostgres, nil,
		[]*plugin.LoadedPlugin{{Plugin: &Plugin{}, Healthy: true}}); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	rlsDB := testutil.OpenPostgresRLSTestDB(t, pg.DB)
	t.Cleanup(func() { _ = rlsDB.Close() })

	return &Plugin{
		db:      &engine.SQLDBAdapter{DB: rlsDB, Dialect: plugin.DialectPostgres},
		dialect: plugin.DialectPostgres,
		logger:  slog.Default(),
	}
}

func seedDedupRow(t *testing.T, p *Plugin, tid uuid.UUID, token string, created time.Time) {
	t.Helper()
	if _, err := p.db.Exec(plugin.ForTenant(context.Background(), tid),
		`INSERT INTO kv_dedup (tenant_id, token, result, created_at) VALUES ($1, $2, $3, $4)`,
		tid, token, plugin.JSONColumn{Raw: []byte(`{"seeded":true}`)}, created); err != nil {
		t.Fatalf("seeding dedup row %s for %s: %v", token, tid, err)
	}
}

// TestARunTickSweepsExpiredTokens drives a REAL tick: it is what proves Run
// reaches a marked sweep, not merely that sweep works when called.
func TestARunTickSweepsExpiredTokens(t *testing.T) {
	p := newPostgresRLSTestPlugin(t)

	oldInterval := dedupSweepInterval
	dedupSweepInterval = 5 * time.Millisecond
	t.Cleanup(func() { dedupSweepInterval = oldInterval })

	tid := uuid.New()
	token := "sweep-run-" + uuid.NewString()
	t.Cleanup(func() { cleanupDedupTenant(t, p, tid) })
	seedDedupRow(t, p, tid, token, time.Now().UTC().Add(-31*24*time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	// stop cancels Run and waits for it, exactly once. Registered as a cleanup
	// as well as called on the success path: if countDedupTokenRows Fatals
	// inside the loop below, the polling goroutine would otherwise keep a 5ms
	// ticker sweeping for the rest of the run. The receive from done is why this
	// is guarded -- a second receive would block forever.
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
	for countDedupTokenRows(t, p, tid, token) != 0 {
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("a %v tick did not sweep a 31-day-old token within 15s; Run is not "+
				"reaching a sweep that names itself cross-tenant", dedupSweepInterval)
		}
		time.Sleep(10 * time.Millisecond)
	}

	stop()
}

// TestTheSweepKeepsATokenYoungerThanTheRetention calls sweep DIRECTLY with an
// unmarked context. That is legal only because sweep marks its own context --
// the cleat#2340 lesson -- and on the RLS role a sweep that did not mark would
// fail with "cleat.tenant_id is not set" rather than quietly deleting.
func TestTheSweepKeepsATokenYoungerThanTheRetention(t *testing.T) {
	p := newPostgresRLSTestPlugin(t)

	tidOld, tidYoung := uuid.New(), uuid.New()
	oldToken := "sweep-old-" + uuid.NewString()
	youngToken := "sweep-young-" + uuid.NewString()
	t.Cleanup(func() {
		cleanupDedupTenant(t, p, tidOld)
		cleanupDedupTenant(t, p, tidYoung)
	})
	seedDedupRow(t, p, tidOld, oldToken, time.Now().UTC().Add(-31*24*time.Hour))
	seedDedupRow(t, p, tidYoung, youngToken, time.Now().UTC().Add(-29*24*time.Hour))

	if _, err := p.sweep(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}

	if n := countDedupTokenRows(t, p, tidOld, oldToken); n != 0 {
		t.Fatalf("a 31-day-old token survived the sweep (%d row(s))", n)
	}
	if n := countDedupTokenRows(t, p, tidYoung, youngToken); n != 1 {
		t.Fatalf("a 29-day-old token was swept (%d row(s)); the retention is 30 days", n)
	}
}

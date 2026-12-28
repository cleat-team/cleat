package engine_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

// cleat#3552 S5e-2, the store half of `set-enabled-guarded`. SetScheduleEnabledGuarded takes the tenant's
// admin.tenants row lock (admin.lock_tenant_incarnation, which takes no tenant argument), compares the
// locked row's incarnation with the one the CALLER authenticated as, and only then does SetScheduleEnabled's
// own existence read and UPDATE. PostgreSQL and SQL Server only: MySQL has no tenant row, and does not
// implement engine.GuardedScheduleStore.
//
// Every call is the runtime login (cleat_app / a cleat_app_role member), through the fixture of the guarded
// cancel tests. The schedule is seeded by the owner and READ BACK before any call, so "unchanged" after a
// refusal is a comparison of two real readings.

// scheduleDisabled reads whether tenant's schedule `name` is disabled, as the owner. ok=false is no such row.
func (f *guardedFixture) scheduleDisabled(tenant, name string) (disabled, ok bool) {
	f.t.Helper()
	c, done := f.conn(tenant)
	defer done()
	q := `SELECT disabled_at IS NOT NULL FROM workflow_schedules WHERE name = $1 AND tenant_id = $2`
	if f.dialect == testutil.DialectMSSQL {
		q = `SELECT CAST(CASE WHEN disabled_at IS NOT NULL THEN 1 ELSE 0 END AS bit) FROM workflow_schedules WHERE name = @p1 AND tenant_id = @p2`
	}
	err := c.QueryRowContext(context.Background(), q, name, tenant).Scan(&disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false
	}
	must(f.t, err)
	return disabled, true
}

// seedSchedule creates a live schedule for tenant as the owner and fails the test as UNMEASURED unless it
// reads back live.
func (f *guardedFixture) seedSchedule(tenant, name string) {
	f.t.Helper()
	f.deployDefinition(tenant)
	err := f.ownerStore(tenant).CreateSchedule(context.Background(), engine.Schedule{
		Name: name, DefName: "guarded-cancel", CronExpression: "0 3 * * *", Input: json.RawMessage(`{}`), NextRunAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		f.t.Fatalf("UNMEASURED: seed schedule %s: %v", name, err)
	}
	if disabled, ok := f.scheduleDisabled(tenant, name); !ok || disabled {
		f.t.Fatalf("UNMEASURED: seed schedule %s reads back disabled=%t found=%t, want live", name, disabled, ok)
	}
}

// tenantIncarnation reads the incarnation the tenant row holds, as the owner.
func (f *guardedFixture) tenantIncarnation(tenant string) int64 {
	f.t.Helper()
	q := `SELECT incarnation FROM admin.tenants WHERE tenant_id = $1`
	if f.dialect == testutil.DialectMSSQL {
		q = `SELECT incarnation FROM admin.tenants WHERE tenant_id = @p1`
	}
	var n int64
	must(f.t, f.owner.QueryRow(q, tenant).Scan(&n))
	if n <= 0 {
		f.t.Fatalf("UNMEASURED: tenant %s has incarnation %d, want at least 1", tenant, n)
	}
	return n
}

// lockRoutineRestorer returns a func that re-applies the migration that creates admin.lock_tenant_incarnation, as
// the owner. The database is a scratch one and is dropped with the test, so nothing outlives it; the caller
// registers the restore with t.Cleanup BEFORE the drop anyway, in the test's own body, because
// TestATestThatDropsAMigratedObjectRestoresIt looks for that call there and a test later pointed at a persistent
// database must not poison it.
func lockRoutineRestorer(t *testing.T, owner *sql.DB, dialect testutil.Dialect) func() {
	t.Helper()
	dir := map[testutil.Dialect]string{testutil.DialectPostgres: "postgres", testutil.DialectMSSQL: "mssql"}[dialect]
	files, err := filepath.Glob(filepath.Join("..", "migrations", dir, "*_a_lock_tenant_incarnation.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("UNMEASURED: found %d migration file(s) that create admin.lock_tenant_incarnation (%v)", len(files), err)
	}
	src, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return func() {
		// SQL Server batches are separated by a line holding only GO, which the server does not understand.
		for _, batch := range regexp.MustCompile(`(?m)^GO[ \t]*$`).Split(string(src), -1) {
			if strings.TrimSpace(batch) == "" {
				continue
			}
			if _, err := owner.Exec(batch); err != nil {
				t.Errorf("restoring admin.lock_tenant_incarnation: %v", err)
				return
			}
		}
	}
}

func guardedScheduleStore(t *testing.T, s guardedStore) engine.GuardedScheduleStore {
	t.Helper()
	gs, ok := s.(engine.GuardedScheduleStore)
	if !ok {
		t.Fatalf("%T does not implement engine.GuardedScheduleStore", s)
	}
	return gs
}

func TestGuardedScheduleWriteLocksTheTenantRow(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			gs := guardedScheduleStore(t, f.runtimeStore(f.tenant))
			inc := f.tenantIncarnation(f.tenant)

			f.seedSchedule(f.tenant, "s5e2-match")
			// The incarnation the caller authenticated as matches the locked row: disable, then enable.
			if err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-match", false, inc); err != nil {
				t.Fatalf("a matching incarnation: disable = %v", err)
			}
			if disabled, _ := f.scheduleDisabled(f.tenant, "s5e2-match"); !disabled {
				t.Fatal("a matching incarnation: the schedule is not disabled")
			}
			if err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-match", true, inc); err != nil {
				t.Fatalf("a matching incarnation: enable = %v", err)
			}
			if disabled, _ := f.scheduleDisabled(f.tenant, "s5e2-match"); disabled {
				t.Fatal("a matching incarnation: the schedule is not enabled")
			}

			// Another incarnation: refused, and the schedule is as it was. The control above is what makes the
			// "unchanged" a statement about the guard and not about a write that cannot land.
			err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-match", false, inc+1)
			if !errors.Is(err, engine.ErrIncarnationMoved) {
				t.Fatalf("another incarnation = %v, want ErrIncarnationMoved", err)
			}
			if disabled, _ := f.scheduleDisabled(f.tenant, "s5e2-match"); disabled {
				t.Error("the refusal changed the schedule")
			}

			// A tenant id that was never provisioned has no admin.tenants row: the lock returns NULL, which is
			// "moved", not "unavailable" and not a pass.
			ghost := uuid.NewString()
			ghostStore := guardedScheduleStore(t, f.runtimeStore(ghost))
			if err := ghostStore.SetScheduleEnabledGuarded(ctx, "s5e2-match", false, inc); !errors.Is(err, engine.ErrIncarnationMoved) {
				t.Fatalf("a tenant with no row = %v, want ErrIncarnationMoved", err)
			}
			if disabled, _ := f.scheduleDisabled(f.tenant, "s5e2-match"); disabled {
				t.Error("a write for a tenant with no row changed this tenant's schedule")
			}

			// A schedule that does not exist is the existence read's answer, after the lock agreed.
			if err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-missing", false, inc); !errors.Is(err, engine.ErrScheduleNotFound) {
				t.Fatalf("a missing schedule = %v, want ErrScheduleNotFound", err)
			}
		})
	}
}

// With the function absent from the database the store writes to, the guarded write is REFUSED
// (ErrIncarnationLockUnavailable) and nothing is written: it never falls back to SetScheduleEnabled.
func TestGuardedScheduleWriteIsRefusedWhenTheLockFunctionIsAbsent(t *testing.T) {
	for _, d := range tenantLockDialects {
		d := d
		t.Run(d.name, func(t *testing.T) {
			requireGuardedDialect(t, d)
			f := newGuardedFixture(t, d)
			ctx := context.Background()
			gs := guardedScheduleStore(t, f.runtimeStore(f.tenant))
			inc := f.tenantIncarnation(f.tenant)
			f.seedSchedule(f.tenant, "s5e2-absent")
			// CONTROL: with the function present the same call disables the schedule, so the refusal below is
			// not a call that could never have written.
			if err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-absent", false, inc); err != nil {
				t.Fatalf("CONTROL: with the function present the write = %v", err)
			}
			if err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-absent", true, inc); err != nil {
				t.Fatalf("CONTROL: with the function present the re-enable = %v", err)
			}

			t.Cleanup(lockRoutineRestorer(t, f.owner, d.dialect))
			drop := `DROP FUNCTION admin.lock_tenant_incarnation()`
			if d.dialect == testutil.DialectMSSQL {
				drop = `DROP PROCEDURE admin.lock_tenant_incarnation`
			}
			if _, err := f.owner.Exec(drop); err != nil {
				t.Fatalf("UNMEASURED: drop the lock routine as the owner: %v", err)
			}
			err := gs.SetScheduleEnabledGuarded(ctx, "s5e2-absent", false, inc)
			if !errors.Is(err, engine.ErrIncarnationLockUnavailable) {
				t.Fatalf("the function absent = %v, want ErrIncarnationLockUnavailable", err)
			}
			if errors.Is(err, engine.ErrIncarnationMoved) {
				t.Error("an absent function is read as a moved incarnation")
			}
			if disabled, _ := f.scheduleDisabled(f.tenant, "s5e2-absent"); disabled {
				t.Error("the refused write changed the schedule")
			}
		})
	}
}

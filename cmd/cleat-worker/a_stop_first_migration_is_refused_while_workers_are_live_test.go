package main

// cleat#3760: `cleat-worker --migrate-only` refuses a STOP-FIRST migration while a worker has
// heartbeated recently, and refuses BEFORE it changes anything. This runs the real binary on
// each dialect, because the properties are about what the process does -- its exit status, its
// output, and what it leaves in the database -- and a unit test of the preflight would pass
// with the call site deleted.
//
// The shipped migration tree marks no file stop-first, so the fixture trees extend a copy of it
// with files numbered above every shipped version: 900 is additive, 901-903 are marked. Each
// tree is a prefix of the next, so no version is ever re-used with a different checksum.
//
// Time is never slept on. Every run passes --live-worker-window=1h; a live row is heartbeated
// immediately before the run that needs it (an hour of margin), and a stale row is set 24 hours
// back (23 hours past the window).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/migration"
	"github.com/cleat-team/cleat/migrations"
)

const (
	stopFirstAdditiveFile = "900_cleat3760_additive.sql"
	stopFirstFileA        = "901_cleat3760_stop_first_a.sql"
	stopFirstFileB        = "902_cleat3760_stop_first_b.sql"
	stopFirstFileC        = "903_cleat3760_stop_first_c.sql"
)

// stopFirstTree writes a copy of the shipped migrations plus the fixture files up to and
// including the one named (in order additive, a, b, c), on every dialect, and returns its root.
func stopFirstTree(t *testing.T, through string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, migrations.FS); err != nil {
		t.Fatal(err)
	}
	files := []struct{ name, body string }{
		{stopFirstAdditiveFile, "-- additive: a table nothing reads (cleat#3760 fixture).\nCREATE TABLE cleat3760_additive (id INT NOT NULL);\n"},
		{stopFirstFileA, "-- cleat-stop-first: cleat#3760 fixture, the previous release reads cleat3760_a\nCREATE TABLE cleat3760_a (id INT NOT NULL);\n"},
		{stopFirstFileB, "-- cleat-stop-first: cleat#3760 fixture, the previous release reads cleat3760_b\nCREATE TABLE cleat3760_b (id INT NOT NULL);\n"},
		{stopFirstFileC, "-- cleat-stop-first: cleat#3760 fixture, the previous release reads cleat3760_c\nCREATE TABLE cleat3760_c (id INT NOT NULL);\n"},
	}
	for _, f := range files {
		for _, d := range []string{"postgres", "mysql", "mssql"} {
			if err := os.WriteFile(filepath.Join(dir, d, f.name), []byte(f.body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if f.name == through {
			return dir
		}
	}
	t.Fatalf("no fixture file %q", through)
	return ""
}

// makeWorkerStale moves a worker's heartbeat 24 hours back, in the dialect's own spelling of
// "now minus an interval" (engine/query_builder.go intervalExpr).
func makeWorkerStale(t *testing.T, db *sql.DB, dialect, workerID string) {
	t.Helper()
	var q string
	switch dialect {
	case "mysql":
		q = "UPDATE workers SET last_heartbeat_at = NOW(6) - INTERVAL 24 HOUR WHERE worker_id = ?"
	case "mssql":
		q = "UPDATE admin.workers SET last_heartbeat_at = DATEADD(HOUR, -24, SYSUTCDATETIME()) WHERE worker_id = @p1"
	default:
		q = "UPDATE admin.workers SET last_heartbeat_at = now() - interval '24 hours' WHERE worker_id = $1"
	}
	res, err := db.Exec(q, workerID)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("made %d worker rows stale, want 1 (%s)", n, workerID)
	}
}

// mysqlTenantDatabaseOf is the MySQL tenant database the worker migrates beside the base, named
// from the default tenant id. It is keyed by the TENANT, not by the scratch database, so every
// scratch database on one MySQL server shares it.
func mysqlTenantDatabaseOf(dsn string) (*mysql.Config, string, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, "", err
	}
	return cfg, engine.MySQLTenantDatabaseName("00000000-0000-0000-0000-000000000000"), nil
}

// cleanMySQLTenantFixtures removes what these tests leave in the SHARED tenant database: the
// fixture tables and the fixture versions in its schema_migrations. Without it a later test
// that reads the tenant database (or this one on a re-run) finds versions 900-903 applied that
// its binary does not ship, and a table it did not make. Registered BEFORE anything runs, and
// tolerant of the database or table not existing yet, so a run that died early still cleans.
func cleanMySQLTenantFixtures(t *testing.T, dsn string) {
	t.Helper()
	clean := func() {
		cfg, tenant, err := mysqlTenantDatabaseOf(dsn)
		if err != nil {
			t.Errorf("clean the tenant database: %v", err)
			return
		}
		cfg.DBName = ""
		db, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			t.Errorf("clean the tenant database: %v", err)
			return
		}
		defer db.Close()
		for _, q := range []string{
			"DROP TABLE IF EXISTS `" + tenant + "`.cleat3760_additive, `" + tenant + "`.cleat3760_a, `" + tenant + "`.cleat3760_b, `" + tenant + "`.cleat3760_c",
			"DELETE FROM `" + tenant + "`.schema_migrations WHERE version IN ('900','901','902','903')",
		} {
			if _, err := db.Exec(q); err != nil {
				// 1049 unknown database, 1146 no such table: the tenant database was never created.
				var me *mysql.MySQLError
				if errors.As(err, &me) && (me.Number == 1049 || me.Number == 1146) {
					continue
				}
				t.Errorf("clean the tenant database: %s: %v", q, err)
			}
		}
	}
	t.Cleanup(clean)
}

func TestAStopFirstMigrationIsRefusedWhileWorkersAreLive(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the worker binary")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "cleat-worker")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cleat-worker")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/cleat-worker: %v\n%s", err, out)
	}
	t0, t1, t2, t3 := stopFirstTree(t, stopFirstAdditiveFile), stopFirstTree(t, stopFirstFileA),
		stopFirstTree(t, stopFirstFileB), stopFirstTree(t, stopFirstFileC)

	for _, c := range []deployDialect{
		{"postgres", "CLEAT_TEST_POSTGRES", "postgres"},
		{"mysql", "CLEAT_TEST_MYSQL", "mysql"},
		{"mssql", "CLEAT_TEST_MSSQL", "sqlserver"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.admin() == "" {
				t.Skipf("%s not set, skipping %s", c.env, c.name)
			}
			ctx := context.Background()
			dsn, db := deployScratchNamed(t, c, "cleat3760_")
			if c.name == "mysql" {
				cleanMySQLTenantFixtures(t, dsn)
			}
			reg := &engine.WorkerRegistry{DB: db, Dialect: engine.Dialect(c.name)}
			base := []string{"--driver=" + c.name, "--db=" + dsn, "--live-worker-window=1h"}
			migrate := func(dir string, extra ...string) (int, string) {
				args := append(append([]string{}, base...), "--migrate-only", "--migrations-dir="+dir)
				return runWorker(t, bin, nil, append(args, extra...)...)
			}
			register := func(id string) {
				t.Helper()
				if err := reg.Register(ctx, engine.WorkerRegistration{WorkerID: id, Hostname: "host-" + id, PID: 1}); err != nil {
					t.Fatalf("register %s: %v", id, err)
				}
			}
			heartbeat := func(id string) {
				t.Helper()
				if err := reg.Heartbeat(ctx, id); err != nil {
					t.Fatalf("heartbeat %s: %v", id, err)
				}
			}
			mustContain := func(step, out string, wants ...string) {
				t.Helper()
				for _, w := range wants {
					if !strings.Contains(out, w) {
						t.Errorf("%s: output lacks %q:\n%s", step, w, out)
					}
				}
			}
			tables := func(step string, want map[string]int) {
				t.Helper()
				for tbl, n := range want {
					if got := tableCount(t, db, c.name, tbl); got != n {
						t.Errorf("%s: tableCount(%s) = %d, want %d", step, tbl, got, n)
					}
				}
			}
			suffix := fmt.Sprint(time.Now().UnixNano() % 1_000_000_000)
			w1, w2 := "w1-3760-"+suffix, "w2-3760-"+suffix

			// 0. An empty database migrates with the embedded tree; the registry table exists now.
			if code, out := runWorker(t, bin, nil, append(append([]string{}, base...), "--migrate-only")...); code != 0 {
				t.Fatalf("step 0: --migrate-only on an empty database exited %d:\n%s", code, out)
			}

			// 1. (c) ADDITIVE: a live worker does not stop a release with no marked migration.
			register(w1)
			code, out := migrate(t0)
			if code != 0 {
				t.Fatalf("step 1: an additive release was refused with a live worker (exit %d):\n%s", code, out)
			}
			if strings.Contains(out, "stop-first") {
				t.Errorf("step 1: the preflight spoke on an additive release:\n%s", out)
			}
			tables("step 1", map[string]int{"cleat3760_additive": 1})

			// 2. (a) NEGATIVE CONTROL: a stop-first migration and a live worker. Refused, and the
			//    database is exactly as it was.
			heartbeat(w1)
			before := wholeDatabaseFingerprint(t, db, c.name)
			code, out = migrate(t1)
			if code == 0 {
				t.Fatalf("step 2: a stop-first migration ran with a live worker (exit 0):\n%s", out)
			}
			mustContain("step 2", out, w1, stopFirstFileA, "cleat3760_a", "--allow-live-workers", "--live-worker-window=1h0m0s",
				"refusing to migrate (stop-first)")
			if after := wholeDatabaseFingerprint(t, db, c.name); after != before {
				t.Fatalf("step 2: the refusal changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			tables("step 2", map[string]int{"cleat3760_a": 0})

			// 3. (b) STALE ONLY: a crashed worker's old row does not block.
			makeWorkerStale(t, db, c.name, w1)
			code, out = migrate(t1)
			if code != 0 {
				t.Fatalf("step 3: a stale-only registry blocked the migration (exit %d):\n%s", code, out)
			}
			mustContain("step 3", out, "no worker has heartbeated within --live-worker-window=1h0m0s")
			tables("step 3", map[string]int{"cleat3760_a": 1})

			// 4. (b) NO ROWS: a cleanly stopped fleet.
			if err := reg.Deregister(ctx, w1); err != nil {
				t.Fatal(err)
			}
			code, out = migrate(t2)
			if code != 0 {
				t.Fatalf("step 4: an empty registry blocked the migration (exit %d):\n%s", code, out)
			}
			mustContain("step 4", out, "no worker has heartbeated within --live-worker-window=1h0m0s")
			tables("step 4", map[string]int{"cleat3760_b": 1})

			// 5. (b) OVERRIDE: a live worker and --allow-live-workers.
			register(w2)
			heartbeat(w2)
			code, out = migrate(t3, "--allow-live-workers")
			if code != 0 {
				t.Fatalf("step 5: --allow-live-workers did not override (exit %d):\n%s", code, out)
			}
			mustContain("step 5", out, "--allow-live-workers: not checking for live workers")
			tables("step 5", map[string]int{"cleat3760_c": 1})

			// 6. ALREADY APPLIED: nothing is pending, so a live worker is not consulted.
			heartbeat(w2)
			code, out = migrate(t3)
			if code != 0 {
				t.Fatalf("step 6: a re-run on a migrated database was refused (exit %d):\n%s", code, out)
			}
			if strings.Contains(out, "refusing") {
				t.Errorf("step 6: a migrated database was refused:\n%s", out)
			}
		})
	}
}

// TestAStopFirstMigrationPendingOnlyInTheTenantDatabaseIsRefused is the MySQL half that the
// steps above cannot reach. There the base and the tenant database are always migrated
// together, so the base's own pending marker already causes the refusal and the tenant's
// contribution is invisible. The state this builds is the one a failed run leaves --
// migrator.Run (base) precedes tenantMigrator.Run -- with the base at T1 and the tenant
// database behind, and it is the only test that goes red if the tenant runner is dropped
// from the preflight's list.
func TestAStopFirstMigrationPendingOnlyInTheTenantDatabaseIsRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and runs the worker binary")
	}
	c := deployDialect{"mysql", "CLEAT_TEST_MYSQL", "mysql"}
	if c.admin() == "" {
		t.Skipf("%s not set, skipping %s", c.env, c.name)
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "cleat-worker")
	build := exec.Command("go", "build", "-o", bin, "./cmd/cleat-worker")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/cleat-worker: %v\n%s", err, out)
	}
	t1 := stopFirstTree(t, stopFirstFileA)

	ctx := context.Background()
	dsn, db := deployScratchNamed(t, c, "cleat3760t_")
	cleanMySQLTenantFixtures(t, dsn)
	base := []string{"--driver=mysql", "--db=" + dsn, "--live-worker-window=1h"}
	if code, out := runWorker(t, bin, nil, append(append([]string{}, base...), "--migrate-only")...); code != 0 {
		t.Fatalf("--migrate-only on an empty database exited %d:\n%s", code, out)
	}

	// A handle on the tenant database, which the worker created and migrated above.
	cfg, tenantName, err := mysqlTenantDatabaseOf(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = tenantName
	tenant, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tenant.Close() })
	if n := tableCount(t, tenant, "mysql", "schema_migrations"); n != 1 {
		t.Fatalf("precondition: the tenant database %s has no schema_migrations (count %d); the worker did not migrate it", cfg.DBName, n)
	}

	// The failed-run state: T1 applied to the base ONLY.
	if err := migration.NewRunner(db, migration.DialectMySQL, t1).WithLockTimeout(30 * time.Second).Run(ctx); err != nil {
		t.Fatalf("apply T1 to the base database: %v", err)
	}
	if n := tableCount(t, db, "mysql", "cleat3760_a"); n != 1 {
		t.Fatalf("precondition: the base database has cleat3760_a %d time(s), want 1", n)
	}
	if n := tableCount(t, tenant, "mysql", "cleat3760_a"); n != 0 {
		t.Fatalf("precondition: the tenant database has cleat3760_a %d time(s), want 0", n)
	}

	w := "w-tenant-3760-" + fmt.Sprint(time.Now().UnixNano()%1_000_000_000)
	reg := &engine.WorkerRegistry{DB: db, Dialect: engine.DialectMySQL}
	if err := reg.Register(ctx, engine.WorkerRegistration{WorkerID: w, Hostname: "host", PID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Heartbeat(ctx, w); err != nil {
		t.Fatal(err)
	}
	code, out := runWorker(t, bin, nil, append(append([]string{}, base...), "--migrate-only", "--migrations-dir="+t1)...)
	if code == 0 {
		t.Fatalf("a stop-first migration pending only in the tenant database ran with a live worker:\n%s", out)
	}
	for _, want := range []string{"tenant database", stopFirstFileA, w} {
		if !strings.Contains(out, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, out)
		}
	}
	if n := tableCount(t, tenant, "mysql", "cleat3760_a"); n != 0 {
		t.Errorf("the refusal left cleat3760_a in the tenant database (%d): it migrated before refusing", n)
	}
}

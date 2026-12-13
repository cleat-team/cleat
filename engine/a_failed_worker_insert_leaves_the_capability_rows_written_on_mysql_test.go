package engine

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4946 slice 3a, the direction TestAFailedCapabilityWriteLeavesNoPublishedWorker does not
// cover: when the WORKER INSERT fails, the capability rows may already be written. On MySQL the
// registration span is a named lock rather than a transaction, so the capability write commits
// and the failing INSERT afterwards leaves it; on PostgreSQL and SQL Server the transaction rolls
// the whole span back. The capability write must precede the worker INSERT for exactly this
// reason (engine/worker_registry.go), and this test is what discriminates that order on MySQL.
//
// The worker INSERT is made to fail on its own, NOT by renaming admin.workers: RegisterUnderKeyGate's
// span runs `DELETE FROM admin.workers ...` as its first statement, so a renamed table would stop
// the span before registerOn and the capability write would never run on any dialect. The failure
// is synthetic and narrow -- a CHECK constraint that rejects exactly this test's worker_id, added
// before the call and dropped in cleanup -- so the DELETE's worker_id predicate stays valid, the
// production path is exercised end to end, and only the final INSERT is forced to fail. (A
// just-past-int32 pid would fail only the INSERT too, but an int that cannot hold it does not
// compile on a 32-bit build, so the constraint is the portable version of the same idea.)
func TestAFailedWorkerInsertLeavesTheCapabilityRowsWrittenOnMySQL(t *testing.T) {
	for _, tc := range []struct {
		name           string
		tdialect       testutil.Dialect
		edialect       Dialect
		capRowSurvives bool
		poisonWorker   func(t *testing.T, db *sql.DB, badID string) func()
	}{
		{
			name: "postgres", tdialect: testutil.DialectPostgres, edialect: DialectPostgres,
			capRowSurvives: false,
			poisonWorker: func(t *testing.T, db *sql.DB, badID string) func() {
				return poisonWorkerTable(t, db,
					`ALTER TABLE admin.workers DROP CONSTRAINT IF EXISTS ck_workers_test_poison`,
					`ALTER TABLE admin.workers ADD CONSTRAINT ck_workers_test_poison CHECK (worker_id <> '`+badID+`')`)
			},
		},
		{
			name: "mysql", tdialect: testutil.DialectMySQL, edialect: DialectMySQL,
			capRowSurvives: true,
			poisonWorker: func(t *testing.T, db *sql.DB, badID string) func() {
				return poisonWorkerTable(t, db,
					`ALTER TABLE workers DROP CHECK ck_workers_test_poison`,
					`ALTER TABLE workers ADD CONSTRAINT ck_workers_test_poison CHECK (worker_id <> '`+badID+`')`)
			},
		},
		{
			name: "mssql", tdialect: testutil.DialectMSSQL, edialect: DialectMSSQL,
			capRowSurvives: false,
			poisonWorker: func(t *testing.T, db *sql.DB, badID string) func() {
				return poisonWorkerTable(t, db,
					`ALTER TABLE admin.workers DROP CONSTRAINT IF EXISTS ck_workers_test_poison`,
					`ALTER TABLE admin.workers ADD CONSTRAINT ck_workers_test_poison CHECK (worker_id <> N'`+badID+`')`)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.tdialect)
			t.Cleanup(func() { db.Close() })
			testutil.SetupFullSchema(t, db, tc.tdialect)
			ctx := context.Background()
			workers := &WorkerRegistry{DB: db, Dialect: tc.edialect}
			rec := &CapabilityRecord{DB: db, Dialect: tc.edialect}

			stamp := time.Now().UnixNano()
			okID := fmt.Sprintf("ok-worker-%d-%s", stamp, tc.name)
			okCap := fmt.Sprintf("call.test_ok_worker_%d_%s", stamp, tc.name)
			badID := fmt.Sprintf("bad-worker-%d-%s", stamp, tc.name)
			poisonCap := fmt.Sprintf("call.test_failed_worker_insert_%d_%s", stamp, tc.name)

			restore := tc.poisonWorker(t, db, badID)
			t.Cleanup(restore)

			// Control: the same path with a different worker id succeeds while the
			// constraint is in place, so the failure below is this test's badID and nothing
			// else. Its capability row uses its own id, so it cannot be mistaken for the
			// poisoned one.
			if err := workers.RegisterUnderKeyGate(ctx, WorkerRegistration{
				WorkerID: okID, Hostname: "h", PID: 1,
				Capabilities: []CapabilityRow{{ID: okCap, State: CapabilityServed}},
			}, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("control registration was refused while the constraint was in place: %v", err)
			}
			t.Cleanup(func() { _ = workers.Deregister(context.Background(), okID) })
			var okWorkers int
			if err := db.QueryRow(`SELECT count(*) FROM `+workers.table()+` WHERE worker_id = `+tc.edialect.placeholder(1), okID).Scan(&okWorkers); err != nil {
				t.Fatalf("count the control worker row: %v", err)
			}
			if okWorkers != 1 {
				t.Fatalf("control registration published %d worker rows, want 1", okWorkers)
			}

			err := workers.RegisterUnderKeyGate(ctx, WorkerRegistration{
				WorkerID: badID, Hostname: "h", PID: 1,
				Capabilities: []CapabilityRow{{ID: poisonCap, State: CapabilityServed}},
			}, func(context.Context) error { return nil })
			if err == nil {
				t.Fatal("a registration whose worker INSERT the constraint rejects reported success")
			}
			t.Cleanup(func() { _ = workers.Deregister(context.Background(), badID) })

			var badWorkers int
			if qerr := db.QueryRow(`SELECT count(*) FROM `+workers.table()+` WHERE worker_id = `+tc.edialect.placeholder(1), badID).Scan(&badWorkers); qerr != nil {
				t.Fatalf("count the failed worker row: %v", qerr)
			}
			if badWorkers != 0 {
				t.Errorf("%d worker row(s) published for a registration whose INSERT failed, want 0", badWorkers)
			}

			want := 0
			if tc.capRowSurvives {
				want = 1
			}
			var capRows int
			if err := db.QueryRow(`SELECT count(*) FROM `+tc.edialect.registeredCapabilitiesTable()+
				` WHERE capability_id = `+tc.edialect.placeholder(1), poisonCap).Scan(&capRows); err != nil {
				t.Fatalf("count the poisoned capability row: %v", err)
			}
			if capRows != want {
				t.Errorf("%d capability row(s) for the failed registration, want %d "+
					"(MySQL's span is a named lock, so the write that precedes the failing INSERT commits; "+
					"PostgreSQL and SQL Server roll the whole span back)", capRows, want)
			}
			// The control's row is readable on every dialect, which is what makes the poisoned
			// count above meaningful rather than a table that cannot be read at all.
			got, err := rec.ServedCapabilities(ctx, []string{okCap})
			if err != nil {
				t.Fatalf("read the control capability row: %v", err)
			}
			if !got[okCap].Served {
				t.Errorf("the control registration's capability row is not served: %+v", got[okCap])
			}

			// The failure really was the constraint: drop it and the same registration
			// succeeds. Without this the poisoned case above would also be satisfied by an
			// INSERT that failed for some unrelated reason. Run AFTER the capability-row count,
			// because this one writes the row everywhere.
			restore()
			if err := workers.RegisterUnderKeyGate(ctx, WorkerRegistration{
				WorkerID: badID, Hostname: "h", PID: 1,
				Capabilities: []CapabilityRow{{ID: poisonCap, State: CapabilityServed}},
			}, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("the same registration was still refused after the constraint was dropped: %v", err)
			}
			var nowWorkers int
			if qerr := db.QueryRow(`SELECT count(*) FROM `+workers.table()+` WHERE worker_id = `+tc.edialect.placeholder(1), badID).Scan(&nowWorkers); qerr != nil {
				t.Fatalf("count the re-registered worker row: %v", qerr)
			}
			if nowWorkers != 1 {
				t.Errorf("after the constraint was dropped the registration published %d worker rows, want 1", nowWorkers)
			}
		})
	}
}

// poisonWorkerTable drops any leftover constraint of the same name, adds the rejecting one, and
// returns a restore that drops it. Add is fatal because without it the test would pass for the
// wrong reason: the INSERT would succeed and the capability rows would be present on every
// dialect.
func poisonWorkerTable(t *testing.T, db *sql.DB, drop, add string) func() {
	t.Helper()
	_, _ = db.Exec(drop) // best effort: absence is the normal case, and MySQL has no IF EXISTS here
	if _, err := db.Exec(add); err != nil {
		t.Fatalf("add the poison CHECK constraint (%s): %v", add, err)
	}
	return func() { _, _ = db.Exec(drop) }
}

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

// The package's tests share one database per suite name within a run
// (testutil.SuiteTestDB), so a run a test leaves `ready` is claimable by the
// next test that reads "the next ready run" (cleat#3603, cleat#3614). A full run
// left 19, from 11 tests in 8 files. Those databases used to persist between
// runs under a fixed name, so the leftovers also reached every later
// invocation; since cleat#4462 each run has its own, and runGuarded drops them
// at the end of a clean run.
//
// Two halves, because the first alone does not hold: settleRunsLeftBehind is
// what a test that deliberately leaves a run behind (a worker shut down
// mid-run hands its run back to `ready`; a start that is only accepted) calls
// to clean up after itself, and runGuarded below fails the package when any run
// was left, so the next leaker is named by its ids rather than found by the
// test it breaks.

// suiteDatabasePattern matches every database SuiteTestDB hands this package:
// the shared "cleat_worker" one and the per-test "cleat_worker_<what>" ones.
const suiteDatabasePattern = `cleat\_test\_cleat\_worker%`

// leftoverStatuses are the states of a run no worker has finished with. A run
// in either is one a later claim can take.
var leftoverStatuses = []string{"ready", "terminating"}

// settleRunsLeftBehind registers a cleanup that terminates every run db holds
// in a leftover state that was not there when it was called. Call it right
// after SuiteTestDB, in a test that cannot avoid leaving a run behind.
//
// It names runs by what appeared during the test, not by the ids the test
// knows, because the runs worth settling include ones the code under test
// made in another tenant.
func settleRunsLeftBehind(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	before, err := leftoverRunIDs(ctx, db)
	if err != nil {
		t.Fatalf("listing the runs already ready: %v", err)
	}
	t.Cleanup(func() {
		ids := newer(before, mustLeftover(t, db))
		if len(ids) == 0 {
			return
		}
		if _, err := db.ExecContext(ctx, `
			UPDATE workflow_leases SET status = 'terminated'
			WHERE id = ANY($1) AND status = ANY($2)`, pq.Array(ids), pq.Array(leftoverStatuses)); err != nil {
			t.Errorf("settling %d run(s) the test left behind (%s): %v", len(ids), strings.Join(ids, ", "), err)
		}
	})
}

func mustLeftover(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	got, err := leftoverRunIDs(context.Background(), db)
	if err != nil {
		t.Errorf("listing the runs left behind: %v", err)
	}
	return got
}

// leftoverRunIDs is every run in a leftover state, in any tenant: the suite
// connection owns the tables, so row-level security does not hide a tenant's.
func leftoverRunIDs(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT id FROM workflow_leases WHERE status = ANY($1)`, pq.Array(leftoverStatuses))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// newer is the ids in now that are not in before, sorted.
func newer(before, now map[string]bool) []string {
	var ids []string
	for id := range now {
		if !before[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// leftoverRunsByDatabase lists, for every suite database, the runs in a
// leftover state, as "<database>/<run id>". It reports an error rather than an
// empty list when it cannot look.
func leftoverRunsByDatabase(ctx context.Context, base string) (map[string]bool, error) {
	admin, err := sql.Open("postgres", base)
	if err != nil {
		return nil, err
	}
	defer admin.Close()
	rows, err := admin.QueryContext(ctx, `SELECT datname FROM pg_database WHERE datname LIKE $1 ORDER BY 1`, suiteDatabasePattern)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := map[string]bool{}
	for _, name := range names {
		ids, err := leftoverRunsIn(ctx, base, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for id := range ids {
			out[name+"/"+id] = true
		}
	}
	return out, nil
}

// leftoverRunsIn returns the runs in a leftover state in one suite database. A
// database that no longer exists (3D000) has none: since cleat#4462 another
// process's sweep can drop a listed database before this connects to it. Every
// other error is returned.
//
// Residual: a database dropped while this is querying it ends the session with
// 57P01, which is still returned. That needs another cmd/cleat-worker process's
// end drop running at that moment, which the note on runGuarded already says
// not to do. A sweep never causes it, because a sweep never terminates a session.
func leftoverRunsIn(ctx context.Context, base, name string) (map[string]bool, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	u.Path = "/" + name
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var has sql.NullString
	err = db.QueryRowContext(ctx, `SELECT to_regclass('workflow_leases')::text`).Scan(&has)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "3D000" {
			return map[string]bool{}, nil
		}
		return nil, err
	}
	if !has.Valid {
		return map[string]bool{}, nil
	}
	return leftoverRunIDs(ctx, db)
}

// databaseConfigured is whether a PostgreSQL was asked for, by the same
// variables SuiteTestDB reads.
func databaseConfigured() bool {
	return os.Getenv("CLEAT_TEST_POSTGRES") != "" || os.Getenv("CLEAT_TEST_DB") != ""
}

// suiteDatabaseFate is what runGuarded does with the suite databases this
// process handed out. The zero value is a keep: nothing is dropped by default.
type suiteDatabaseFate int

const (
	keepBecauseUnmeasured suiteDatabaseFate = iota // a scan could not look: do not destroy what it could not look at
	keepBecauseExitCode                            // the run failed: the databases are evidence
	dropSuiteDatabases
)

// suiteDatabaseFateFor is runGuarded's keep verdict. A run's databases are
// dropped only when the final exit code is 0 and both scans looked; kept ones
// are reclaimed by testutil's sweep.
func suiteDatabaseFateFor(code int, unmeasured bool) suiteDatabaseFate {
	switch {
	case unmeasured:
		return keepBecauseUnmeasured
	case code != 0:
		return keepBecauseExitCode
	default:
		return dropSuiteDatabases
	}
}

// finishGuarded applies the verdict: it calls drop only when the verdict is
// dropSuiteDatabases, reports a drop error on stderr, and returns code
// unchanged whatever drop returns.
func finishGuarded(code int, unmeasured bool, drop func() error) int {
	if suiteDatabaseFateFor(code, unmeasured) == dropSuiteDatabases {
		if err := drop(); err != nil {
			fmt.Fprintf(os.Stderr, "suite database cleanup: %v\n", err)
		}
	}
	return code
}

// runGuarded is m.Run with the ready-run guard around it, for the package's
// TestMain (a_stale_route_signature_refuses_to_boot_test.go, which owns it
// because it must run before test flag parsing in its subprocess mode). It
// fails the package when it leaves a run ready. It compares the leftover runs
// before and after, so a run another process or an earlier failed run left
// (the LIKE below also matches legacy fixed-name databases and the kept
// databases of a failed run) is not charged to this one.
//
// At the end of a run whose final exit code is 0 it drops the suite databases
// this process handed out. Otherwise it keeps them as evidence; the next
// SuiteTestDB on that server drops them once they are six hours old and idle
// (see CONTRIBUTING.md to keep one longer). Every early return keeps them too,
// on purpose: a scan that could not look must not destroy what it could not
// look at. The decision is suiteDatabaseFateFor.
//
// When it cannot look it says UNMEASURED on stderr, and what that does to the
// exit status depends on whether a database was asked for. With none
// configured every database test skips itself, there is nothing to measure,
// and a guard that failed there would fail a machine for having no server.
// With one configured (CLEAT_TEST_POSTGRES or CLEAT_TEST_DB, the same test
// SuiteTestDB uses to turn an unreachable server from a skip into a failure) a
// guard that could not look is a failure of the check, not a finding about the
// tree, and it must not read as a pass: the run exits non-zero.
//
// Two go test processes against one PostgreSQL are charged to each other: a
// run the other process added during this one's m.Run looks like this one's
// leak. CI runs the package once per database; locally, run one at a time.
func runGuarded(m *testing.M) int {
	flag.Parse()
	if f := flag.Lookup("test.list"); testing.Short() || (f != nil && f.Value.String() != "") {
		return m.Run()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	base := testutil.PostgresTestDSN()
	before, err := leftoverRunsByDatabase(ctx, base)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ready-run guard: UNMEASURED, could not look before the run (%v)\n", err)
		code := m.Run()
		if databaseConfigured() {
			fmt.Fprintln(os.Stderr, "ready-run guard: a database is configured, so this is a failure of the check, not a finding about the tree")
			if code == 0 {
				code = 1
			}
		}
		return finishGuarded(code, true, testutil.DropThisRunsSuiteDatabases)
	}

	code := m.Run()

	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	after, err := leftoverRunsByDatabase(ctx, base)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ready-run guard: UNMEASURED, could not look after the run (%v)\n", err)
		if databaseConfigured() {
			fmt.Fprintln(os.Stderr, "ready-run guard: a database is configured, so this is a failure of the check, not a finding about the tree")
			if code == 0 {
				code = 1
			}
		}
		return finishGuarded(code, true, testutil.DropThisRunsSuiteDatabases)
	}
	left := newer(before, after)
	if len(left) > 0 {
		fmt.Fprintf(os.Stderr, "FAIL: this package left %d run(s) ready or terminating in the shared suite databases:\n  %s\n"+
			"A run left there is claimable by the next test that reads \"the next ready run\" (cleat#3614).\n"+
			"A test that cannot avoid leaving one calls settleRunsLeftBehind(t, db) right after SuiteTestDB.\n",
			len(left), strings.Join(left, "\n  "))
		if code == 0 {
			code = 1
		}
	}
	// After the verdict: dropping first would destroy the databases it names.
	return finishGuarded(code, false, testutil.DropThisRunsSuiteDatabases)
}

package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4611. Recording an update's outcome on its request row and settling the caller's promise are ONE transaction on every dialect, so a settle that fails leaves neither
// written (the row stays pending, to be failed with a reason) and a settle that works leaves both. Run against the real stores: a fake cannot say whether a transaction rolled back.
//
// The injected failure is a promise id that does not exist: the row UPDATE succeeds first (the request is real) and the promise UPDATE then reaches no row, which is the shape of
// "the row write worked and the settle did not". If the two were separate writes the row would be `completed` afterwards; the assertion is that it is still `pending`.
func TestACombinedUpdateOutcomeIsAtomicOnEveryDialect(t *testing.T) {
	for _, d := range []struct {
		name    string
		dialect testutil.Dialect
		setup   func(*testing.T, *sql.DB)
	}{
		{"postgres", testutil.DialectPostgres, func(t *testing.T, db *sql.DB) { testutil.SetupFullSchema(t, db, testutil.DialectPostgres) }},
		{"mysql", testutil.DialectMySQL, testutil.SetupMySQLFullSchema},
		{"mssql", testutil.DialectMSSQL, testutil.SetupMSSQLFullSchema},
	} {
		t.Run(d.name, func(t *testing.T) {
			db := testutil.TestDB(t, d.dialect)
			defer db.Close()
			d.setup(t, db)
			wfID := "atomic-outcome-" + d.name
			seedWorkflowInstance(t, db, d.dialect, wfID)
			ph := map[testutil.Dialect]string{testutil.DialectPostgres: `$1`, testutil.DialectMySQL: `?`, testutil.DialectMSSQL: `@p1`}[d.dialect]
			// Rows from an earlier run against the same database are legal and would collide with the ids below (a duplicate promise key on SQL Server), so clear both tables.
			for _, table := range []string{"workflow_update_requests", "workflow_promises"} {
				if _, err := testutil.AdminDB(t, db, d.dialect).Exec(`DELETE FROM `+table+` WHERE workflow_id = `+ph, wfID); err != nil {
					t.Fatalf("clearing prior rows in %s: %v", table, err)
				}
			}
			store := storeFor(t, d.dialect, db)
			o, ok := store.(UpdateOutcomeStore)
			if !ok {
				t.Fatalf("%T does not implement UpdateOutcomeStore", store)
			}
			ctx := context.Background()

			status := func(requestID string) string {
				t.Helper()
				var st string
				q := `SELECT status FROM workflow_update_requests WHERE workflow_id = ` + ph + ` AND request_id = ` + map[testutil.Dialect]string{testutil.DialectPostgres: `$2`, testutil.DialectMySQL: `?`, testutil.DialectMSSQL: `@p2`}[d.dialect]
				if err := testutil.AdminDB(t, db, d.dialect).QueryRow(q, wfID, requestID).Scan(&st); err != nil {
					t.Fatalf("reading the request's status: %v", err)
				}
				return st
			}
			newRequest := func(name, promiseID string) string {
				t.Helper()
				if err := store.CreatePromise(ctx, wfID, "update:"+name, promiseID); err != nil {
					t.Fatalf("PRECONDITION FAILED: CreatePromise: %v", err)
				}
				if err := store.CreateUpdateRequest(ctx, wfID, name, `{}`, promiseID); err != nil {
					t.Fatalf("PRECONDITION FAILED: CreateUpdateRequest: %v", err)
				}
				pending, err := store.GetPendingUpdateRequests(ctx, wfID)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range pending {
					if p.UpdateName == name {
						return p.RequestID
					}
				}
				t.Fatalf("PRECONDITION FAILED: request %q not pending", name)
				return ""
			}

			// 1. The injected failure: a settle that reaches no promise. NOTHING is written.
			rid := newRequest("a", "prom-atomic-a-"+d.name)
			err := o.SettleUpdateOutcome(ctx, wfID, rid, "no-such-promise-"+d.name, `{"ok":true}`, "")
			if !errors.Is(err, ErrPromiseNotFound) {
				t.Fatalf("settling against a promise that does not exist = %v; want ErrPromiseNotFound", err)
			}
			if got := status(rid); got != "pending" {
				t.Errorf("after a settle that failed on the promise half, the request row is %q on %s; want pending (rolled back): the row write must not survive a failed settle", got, d.name)
			}

			// 2. The control, same request, a real promise: BOTH are written. Without it a store that wrote nothing at all would pass step 1.
			if err := o.SettleUpdateOutcome(ctx, wfID, rid, "prom-atomic-a-"+d.name, `{"ok":true}`, ""); err != nil {
				t.Fatalf("CONTROL: settling against the real promise: %v", err)
			}
			if got := status(rid); got != "completed" {
				t.Errorf("CONTROL: the request row is %q; want completed", got)
			}
			if st, res, _, err := store.GetPromise(ctx, wfID, "prom-atomic-a-"+d.name); err != nil || st != "resolved" || res != `{"ok":true}` {
				t.Errorf("CONTROL: promise = %q %q err=%v; want resolved {\"ok\":true}", st, res, err)
			}

			// 3. A failure outcome rejects the promise, and an empty result resolves with null.
			rid2 := newRequest("b", "prom-atomic-b-"+d.name)
			if err := o.SettleUpdateOutcome(ctx, wfID, rid2, "prom-atomic-b-"+d.name, "", "the update ran but its outcome could not be stored: x"); err != nil {
				t.Fatalf("settling a failure: %v", err)
			}
			if st, _, em, err := store.GetPromise(ctx, wfID, "prom-atomic-b-"+d.name); err != nil || st != "rejected" || em != "the update ran but its outcome could not be stored: x" {
				t.Errorf("failure outcome: promise = %q %q err=%v; want rejected with the message", st, em, err)
			}
			rid3 := newRequest("c", "prom-atomic-c-"+d.name)
			if err := o.SettleUpdateOutcome(ctx, wfID, rid3, "prom-atomic-c-"+d.name, "", ""); err != nil {
				t.Fatalf("settling an empty result: %v", err)
			}
			if st, res, _, err := store.GetPromise(ctx, wfID, "prom-atomic-c-"+d.name); err != nil || st != "resolved" || res != "null" {
				t.Errorf("empty result: promise = %q %q err=%v; want resolved with null", st, res, err)
			}
			if got := status(rid3); got != "completed" {
				t.Errorf("empty result: the request row is %q; want completed", got)
			}
		})
	}
}

// isTransientStoreError is deliberately narrow: each row is a case the retry must (or must not) take. A classifier that returned true for everything would retry a constraint
// violation, which fails identically, and one that returned false for everything would reject an update whose handler had succeeded over a deadlock.
func TestWhichStoreErrorsAreTransient(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"postgres deadlock 40P01", &pq.Error{Code: "40P01"}, true},
		{"postgres serialization failure 40001", &pq.Error{Code: "40001"}, true},
		{"postgres connection exception 08006", &pq.Error{Code: "08006"}, true},
		{"postgres too many clients 53300", &pq.Error{Code: "53300"}, true},
		{"mysql deadlock 1213", &mysql.MySQLError{Number: 1213}, true},
		{"mysql lock wait timeout 1205", &mysql.MySQLError{Number: 1205}, true},
		{"mysql server has gone away 2006", &mysql.MySQLError{Number: 2006}, true},
		{"sql server commit of an aborted transaction", fmt.Errorf("mssql: The transaction was aborted by the server"), true},
		{"sql server deadlock victim", fmt.Errorf("mssql: Transaction (Process ID 55) was deadlocked on lock resources with another process and has been chosen as the deadlock victim"), true},
		{"connection done", sql.ErrConnDone, true},
		{"connection reset", fmt.Errorf("write: %w", syscall.ECONNRESET), true},
		{"wrapped deadlock", fmt.Errorf("settle: %w", &pq.Error{Code: "40P01"}), true},
		{"postgres unique violation 23505", &pq.Error{Code: "23505"}, false},
		{"postgres invalid json 22P02", &pq.Error{Code: "22P02"}, false},
		{"mysql duplicate key 1062", &mysql.MySQLError{Number: 1062}, false},
		{"promise not found", fmt.Errorf("x: %w", ErrPromiseNotFound), false},
		{"promise already settled", fmt.Errorf("x: %w", ErrPromiseAlreadySettled), false},
		{"context cancelled", context.Canceled, false},
		{"context deadline", context.DeadlineExceeded, false},
		{"an unrecognised error", errors.New("something odd"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		if got := isTransientStoreError(c.err); got != c.want {
			t.Errorf("%s: isTransientStoreError = %v, want %v", c.name, got, c.want)
		}
	}
}

// cleat#4611, review round 3. The settle's WAKE statement (the promise_seq bump on workflow_instances) is inside the transaction, and its error used to be discarded. cleat-review2
// measured the consequence on MySQL 8: a wake that loses a deadlock rolls the WHOLE transaction back and Commit returns nil, so the row and promise writes were lost silently.
//
// A deadlock cannot be summoned on demand, so the wake is made to fail with a trigger that raises an error when promise_seq changes: the same statement, the same place in the
// transaction, a deterministic failure. What must hold on every dialect that runs the wake inside the transaction: the call RETURNS an error, and neither the request row nor the
// promise is left written. With the error discarded, the call returns nil (and on MySQL the row and the promise stay committed beside the failed wake).
func TestAFailedWakeInsideTheSettleTransactionIsReturnedAndRollsTheWritesBack(t *testing.T) {
	for _, d := range []struct {
		name    string
		dialect testutil.Dialect
		setup   func(*testing.T, *sql.DB)
		create  string // the trigger that fails a promise_seq bump
		drop    string
	}{
		{"mysql", testutil.DialectMySQL, testutil.SetupMySQLFullSchema,
			`CREATE TRIGGER ws_inject_wake_failure BEFORE UPDATE ON workflow_instances FOR EACH ROW
			 BEGIN IF NEW.promise_seq <> OLD.promise_seq THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'injected wake failure'; END IF; END`,
			`DROP TRIGGER IF EXISTS ws_inject_wake_failure`},
		{"mssql", testutil.DialectMSSQL, testutil.SetupMSSQLFullSchema,
			`CREATE TRIGGER ws_inject_wake_failure ON workflow_instances AFTER UPDATE AS
			 BEGIN IF UPDATE(promise_seq) THROW 51000, 'injected wake failure', 1; END`,
			`DROP TRIGGER IF EXISTS ws_inject_wake_failure`},
	} {
		t.Run(d.name, func(t *testing.T) {
			db := testutil.TestDB(t, d.dialect)
			defer db.Close()
			d.setup(t, db)
			admin := testutil.AdminDB(t, db, d.dialect)
			// DDL (a trigger) is beyond the SQL Server cleat_admin role, which can only read and delete across tenants; use the owner login against this test's own database.
			ddl := admin
			if d.dialect == testutil.DialectMSSQL {
				var dbName string
				if err := db.QueryRow(`SELECT DB_NAME()`).Scan(&dbName); err != nil {
					t.Fatalf("reading the scratch database name: %v", err)
				}
				u, err := url.Parse(os.Getenv("CLEAT_TEST_MSSQL"))
				if err != nil {
					t.Fatalf("parsing CLEAT_TEST_MSSQL: %v", err)
				}
				q := u.Query()
				q.Set("database", dbName)
				u.RawQuery = q.Encode()
				ddl, err = sql.Open("sqlserver", u.String())
				if err != nil {
					t.Fatalf("opening the owner connection: %v", err)
				}
				t.Cleanup(func() { ddl.Close() })
			}
			wfID := "wake-failure-" + d.name
			seedWorkflowInstance(t, db, d.dialect, wfID)
			ph := map[testutil.Dialect]string{testutil.DialectMySQL: `?`, testutil.DialectMSSQL: `@p1`}[d.dialect]
			for _, table := range []string{"workflow_update_requests", "workflow_promises"} {
				if _, err := admin.Exec(`DELETE FROM `+table+` WHERE workflow_id = `+ph, wfID); err != nil {
					t.Fatalf("clearing %s: %v", table, err)
				}
			}
			store := storeFor(t, d.dialect, db)
			ctx := context.Background()
			if err := store.CreatePromise(ctx, wfID, "update:w", "prom-wake-"+d.name); err != nil {
				t.Fatalf("PRECONDITION FAILED: CreatePromise: %v", err)
			}
			if err := store.CreateUpdateRequest(ctx, wfID, "w", `{}`, "prom-wake-"+d.name); err != nil {
				t.Fatalf("PRECONDITION FAILED: CreateUpdateRequest: %v", err)
			}
			pending, _ := store.GetPendingUpdateRequests(ctx, wfID)
			if len(pending) != 1 {
				t.Fatalf("PRECONDITION FAILED: %d pending requests, want 1", len(pending))
			}
			rid := pending[0].RequestID

			if _, err := ddl.Exec(d.drop); err != nil {
				t.Fatalf("dropping a stale trigger: %v", err)
			}
			if _, err := ddl.Exec(d.create); err != nil {
				t.Fatalf("creating the failure trigger: %v", err)
			}
			t.Cleanup(func() { _, _ = ddl.Exec(d.drop) })

			// Each way the wake runs inside a transaction: the combined settle, and the separate ResolvePromise and RejectPromise.
			type call struct {
				name string
				run  func() error
			}
			calls := []call{{"SettleUpdateOutcome", func() error {
				return store.(UpdateOutcomeStore).SettleUpdateOutcome(ctx, wfID, rid, "prom-wake-"+d.name, `{"ok":true}`, "")
			}}}
			// The separate ResolvePromise and RejectPromise run the wake inside a transaction on both dialects (SQL Server's since #4614, MySQL's since cleat#4618, where they were
			// two autocommit statements and a failed wake left a settled promise whose run was not woken: the API answered "resolved" and the run resumed only at its deadline).
			calls = append(calls, call{"ResolvePromise", func() error { return store.ResolvePromise(ctx, "prom-wake-"+d.name, `{"ok":true}`) }},
				call{"RejectPromise", func() error { return store.RejectPromise(ctx, "prom-wake-"+d.name, "x") }})
			for _, c := range calls {
				err := c.run()
				t.Logf("%s on %s with the wake failing returned: %v (transient=%v)", c.name, d.name, err, isTransientStoreError(err))
				if err == nil {
					t.Errorf("%s: returned nil although the wake statement inside its transaction failed; the error was discarded", c.name)
				} else if !strings.Contains(err.Error(), "injected wake failure") {
					// On SQL Server a discarded error does not make the call return nil: Commit then fails with "the transaction was aborted by the server", which carries no error number
					// (measured). The statement's OWN error is what carries 1205 for a deadlock, so it is the one that must reach the retry.
					t.Errorf("%s: returned %q, not the wake statement's own error; the statement's error was discarded and Commit's generic one returned instead", c.name, err)
				}
				pend, _ := store.GetPendingUpdateRequests(ctx, wfID)
				if len(pend) != 1 {
					t.Errorf("%s: %d request(s) pending afterwards, want the 1 request still pending (its write rolled back with the failed wake)", c.name, len(pend))
				}
				if st, _, _, perr := store.GetPromise(ctx, wfID, "prom-wake-"+d.name); perr != nil || st != "pending" {
					t.Errorf("%s: promise is %q (err=%v) after a failed wake; want it still pending (rolled back)", c.name, st, perr)
				}
			}

			// The control: with the trigger gone the same call works, so the failures above were the injected wake and not something else about the call.
			if _, err := ddl.Exec(d.drop); err != nil {
				t.Fatalf("dropping the trigger: %v", err)
			}
			if err := store.(UpdateOutcomeStore).SettleUpdateOutcome(ctx, wfID, rid, "prom-wake-"+d.name, `{"ok":true}`, ""); err != nil {
				t.Fatalf("CONTROL: the settle failed with the trigger removed: %v", err)
			}
			if st, _, _, _ := store.GetPromise(ctx, wfID, "prom-wake-"+d.name); st != "resolved" {
				t.Errorf("CONTROL: promise is %q; want resolved", st)
			}
		})
	}
}

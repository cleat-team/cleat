package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
		{"sql server deadlock victim", fmt.Errorf("mssql: Transaction (Process ID 55) was deadlocked on lock resources with another process and has been chosen as the deadlock victim"), true},
		{"connection done", sql.ErrConnDone, true},
		{"connection reset", fmt.Errorf("write: %w", syscall.ECONNRESET), true},
		{"wrapped deadlock", fmt.Errorf("settle: %w", &pq.Error{Code: "40P01"}), true},
		{"postgres unique violation 23505", &pq.Error{Code: "23505"}, false},
		{"postgres invalid json 22P02", &pq.Error{Code: "22P02"}, false},
		{"mysql duplicate key 1062", &mysql.MySQLError{Number: 1062}, false},
		{"promise not found", fmt.Errorf("x: %w", ErrPromiseNotFound), false},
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

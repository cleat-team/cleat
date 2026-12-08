package engine

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4662. A promise that is settled stays as it was settled: every statement that settles one carries `status = 'pending'`, so a second settle with a DIFFERENT outcome
// changes nothing and says so (ErrPromiseAlreadySettled), a repeat of the SAME outcome succeeds, and an unknown id is still ErrPromiseNotFound (#818).
//
// Run against the real store of each dialect: the guard is a SQL predicate, and a fake cannot say whether it is there. Each case is its own subtest on its own promise, so a
// mutation that removes one predicate turns exactly the cases that reach it red.
func TestAPromiseIsNotRewrittenOnceSettledOnEveryDialect(t *testing.T) {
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
			wfID := "promise-not-rewritten-" + d.name
			seedWorkflowInstance(t, db, d.dialect, wfID)
			ph := map[testutil.Dialect]string{testutil.DialectPostgres: `$1`, testutil.DialectMySQL: `?`, testutil.DialectMSSQL: `@p1`}[d.dialect]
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

			newPromise := func(t *testing.T, id string) string {
				t.Helper()
				id += "-" + d.name
				if err := store.CreatePromise(ctx, wfID, "p:"+id, id); err != nil {
					t.Fatalf("PRECONDITION FAILED: CreatePromise: %v", err)
				}
				return id
			}
			wantPromise := func(t *testing.T, id, status, result, errMsg string) {
				t.Helper()
				st, res, em, err := store.GetPromise(ctx, wfID, id)
				if err != nil {
					t.Fatal(err)
				}
				if st != status || res != result || em != errMsg {
					t.Errorf("promise = %q %q %q; want %q %q %q", st, res, em, status, result, errMsg)
				}
			}
			is := func(t *testing.T, label string, err error, want error) {
				t.Helper()
				if want == nil && err != nil {
					t.Errorf("%s = %v; want nil", label, err)
				}
				if want != nil && !errors.Is(err, want) {
					t.Errorf("%s = %v; want %v", label, err, want)
				}
			}

			t.Run("resolve-then-resolve-other", func(t *testing.T) {
				id := newPromise(t, "a")
				is(t, "first resolve", store.ResolvePromise(ctx, id, `{"v":1}`), nil)
				err := store.ResolvePromise(ctx, id, `{"v":2}`)
				is(t, "second resolve with another value", err, ErrPromiseAlreadySettled)
				if errors.Is(err, ErrPromiseNotFound) {
					t.Errorf("a settled promise was reported as not found: %v", err)
				}
				wantPromise(t, id, "resolved", `{"v":1}`, "")
			})
			t.Run("resolve-repeat-same", func(t *testing.T) {
				id := newPromise(t, "b")
				is(t, "first resolve", store.ResolvePromise(ctx, id, `{"v":1,"w":[1,2]}`), nil)
				// The same value spelled with other key order and whitespace is a repeat, not a different outcome.
				is(t, "repeat of the same value", store.ResolvePromise(ctx, id, `{ "w" : [1, 2], "v" : 1 }`), nil)
				wantPromise(t, id, "resolved", `{"v":1,"w":[1,2]}`, "")
			})
			t.Run("resolved-then-reject", func(t *testing.T) {
				id := newPromise(t, "c")
				is(t, "resolve", store.ResolvePromise(ctx, id, `{"v":1}`), nil)
				is(t, "reject of a resolved promise", store.RejectPromise(ctx, id, "boom"), ErrPromiseAlreadySettled)
				wantPromise(t, id, "resolved", `{"v":1}`, "")
			})
			t.Run("reject-then-reject-other", func(t *testing.T) {
				id := newPromise(t, "d")
				is(t, "first reject", store.RejectPromise(ctx, id, "e1"), nil)
				is(t, "second reject with another message", store.RejectPromise(ctx, id, "e2"), ErrPromiseAlreadySettled)
				wantPromise(t, id, "rejected", "", "e1")
				is(t, "repeat of the same rejection", store.RejectPromise(ctx, id, "e1"), nil)
				wantPromise(t, id, "rejected", "", "e1")
			})
			t.Run("rejected-then-resolve", func(t *testing.T) {
				id := newPromise(t, "e")
				is(t, "reject", store.RejectPromise(ctx, id, "e1"), nil)
				is(t, "resolve of a rejected promise", store.ResolvePromise(ctx, id, `{"v":1}`), ErrPromiseAlreadySettled)
				wantPromise(t, id, "rejected", "", "e1")
			})
			t.Run("unknown-id", func(t *testing.T) {
				err := store.ResolvePromise(ctx, "no-such-promise-"+d.name, `{"v":1}`)
				is(t, "resolve of an unknown id", err, ErrPromiseNotFound)
				if errors.Is(err, ErrPromiseAlreadySettled) {
					t.Errorf("an unknown promise was reported as already settled: %v", err)
				}
				err = store.RejectPromise(ctx, "no-such-promise-"+d.name, "x")
				is(t, "reject of an unknown id", err, ErrPromiseNotFound)
				if errors.Is(err, ErrPromiseAlreadySettled) {
					t.Errorf("an unknown promise was reported as already settled: %v", err)
				}
			})
			t.Run("update-outcome-twice", func(t *testing.T) {
				id := newPromise(t, "g")
				if err := store.CreateUpdateRequest(ctx, wfID, "bump", `{}`, id); err != nil {
					t.Fatalf("PRECONDITION FAILED: CreateUpdateRequest: %v", err)
				}
				pending, err := store.GetPendingUpdateRequests(ctx, wfID)
				if err != nil || len(pending) == 0 {
					t.Fatalf("PRECONDITION FAILED: no pending request (%v)", err)
				}
				rid := ""
				for _, p := range pending {
					if p.PromiseID == id {
						rid = p.RequestID
					}
				}
				if rid == "" {
					t.Fatal("PRECONDITION FAILED: the request is not pending")
				}
				is(t, "first combined settle", o.SettleUpdateOutcome(ctx, wfID, rid, id, `{"v":"first"}`, ""), nil)
				// A second combined settle with another value answers nil (a replay's repeat is not a failure) and changes nothing.
				is(t, "second combined settle with another result", o.SettleUpdateOutcome(ctx, wfID, rid, id, `{"v":"second"}`, ""), nil)
				wantPromise(t, id, "resolved", `{"v":"first"}`, "")
				is(t, "third combined settle, a failure", o.SettleUpdateOutcome(ctx, wfID, rid, id, "", "x"), nil)
				wantPromise(t, id, "resolved", `{"v":"first"}`, "")
				if err := store.(UpdateStore).RejectPromise(ctx, id, "y"); !errors.Is(err, ErrPromiseAlreadySettled) {
					t.Errorf("a separate reject after the combined settles = %v; want ErrPromiseAlreadySettled", err)
				}
			})
		})
	}
}

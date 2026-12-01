package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4662. When an update's `update_completed` event does not reach the history (its write failed), the replay finds `update_received` with no completion and runs
// complete_update as a FRESH step, so the guest's handler runs again and the store is asked to settle the same promise a second time.
//
// A handler that reads something that is not durable (its own clock, a random number) returns a DIFFERENT value on that second execution. Before the fix the second settle
// matched the already-settled promise row and rewrote it, so the caller's promise ended up holding a value the request row, and the first reader, never saw.
//
// The replay history here is session 1's history WITHOUT its update_completed event, which is what a failed flush leaves behind (recordEvent keeps the event in the session's
// history only, and a replay starts from the stored one). The engine has no database in this test, so it cannot refuse a flush itself; building the history directly is the
// same state, stated rather than provoked.
//
// Run against the real store of each dialect, because a fake store that enforced the rule would test the fake.
func TestAReplayedUpdateCompletionDoesNotRewriteItsPromise(t *testing.T) {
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
			wfID := "replayed-completion-" + d.name
			seedWorkflowInstance(t, db, d.dialect, wfID)
			admin := testutil.AdminDB(t, db, d.dialect)
			ph := map[testutil.Dialect]string{testutil.DialectPostgres: `$1`, testutil.DialectMySQL: `?`, testutil.DialectMSSQL: `@p1`}[d.dialect]
			for _, table := range []string{"workflow_update_requests", "workflow_promises"} {
				if _, err := admin.Exec(`DELETE FROM `+table+` WHERE workflow_id = `+ph, wfID); err != nil {
					t.Fatalf("clearing prior rows in %s: %v", table, err)
				}
			}
			store := storeFor(t, d.dialect, db)
			us, ok := store.(UpdateStore)
			if !ok {
				t.Fatalf("%T is not an UpdateStore", store)
			}
			ctx := context.Background()
			promiseID := "prom-replayed-" + d.name
			if err := store.CreatePromise(ctx, wfID, "update:bump", promiseID); err != nil {
				t.Fatalf("PRECONDITION FAILED: CreatePromise: %v", err)
			}
			if err := store.CreateUpdateRequest(ctx, wfID, "bump", `{}`, promiseID); err != nil {
				t.Fatalf("PRECONDITION FAILED: CreateUpdateRequest: %v", err)
			}

			newSession := func(history []EventRecord) *execSession {
				e := NewEngine(nil, &mockCaller{}, WithUpdateStore(us), WithWorkflowID(wfID))
				return &execSession{engine: e, history: history, isReplay: len(history) > 0}
			}
			poll := func(s *execSession) updateDelivery {
				t.Helper()
				buf := make([]byte, 1024)
				pctx := ctxWithMem(ctx, buf)
				dl, found := decodeDelivery(t, pctx, buf, s.DurablePollUpdate(pctx, nil, 0, uint32(len(buf))))
				if !found {
					t.Fatal("PRECONDITION FAILED: the pending update was not delivered")
				}
				return dl
			}

			// Execution 1 runs the handler, which returns "first", and settles.
			s1 := newSession(nil)
			key := poll(s1).RequestID
			if r := s1.DurableCompleteUpdate(ctx, nil, key, `{"v":"first"}`, ""); r != 0 {
				t.Fatalf("PRECONDITION FAILED: the first completion answered %d", r)
			}
			var lost []EventRecord
			var kept []EventRecord
			for _, ev := range s1.history {
				if ev.EventType == EventTypeUpdateCompleted {
					lost = append(lost, ev)
					continue
				}
				kept = append(kept, ev)
			}
			if len(lost) != 1 || len(kept) != 1 || kept[0].EventType != EventTypeUpdateReceived {
				t.Fatalf("PRECONDITION FAILED: want the history to be update_received then update_completed, got %d lost and %d kept", len(lost), len(kept))
			}
			if st, res, _, err := store.GetPromise(ctx, wfID, promiseID); err != nil || st != "resolved" || res != `{"v":"first"}` {
				t.Fatalf("PRECONDITION FAILED: after the first settle the promise is %q %q err=%v", st, res, err)
			}

			// Execution 2 is the replay: update_received comes from history, update_completed is missing, so complete_update is FRESH, and the handler (reading a clock or a
			// random number) now returns something else.
			s2 := newSession(kept)
			poll(s2)
			if r := s2.DurableCompleteUpdate(ctx, nil, key, `{"v":"second"}`, ""); r != 0 {
				t.Errorf("the replayed completion answered %d; a settle that finds the promise already settled is not a failure of the update, want 0", r)
			}
			if len(s2.history) != 2 || s2.history[1].EventType != EventTypeUpdateCompleted {
				t.Fatalf("PRECONDITION FAILED: the replay did not run complete_update as a fresh step (history %d events)", len(s2.history))
			}

			st, res, _, err := store.GetPromise(ctx, wfID, promiseID)
			if err != nil {
				t.Fatal(err)
			}
			if st != "resolved" || res != `{"v":"first"}` {
				t.Errorf("the promise is %q %q after the replay; want resolved {\"v\":\"first\"}, the first outcome", st, res)
			}
			var raw sql.NullString
			sel := map[testutil.Dialect]string{
				testutil.DialectPostgres: `SELECT result::text FROM workflow_update_requests WHERE workflow_id = $1`,
				testutil.DialectMySQL:    `SELECT CAST(result AS CHAR) FROM workflow_update_requests WHERE workflow_id = ?`,
				testutil.DialectMSSQL:    `SELECT result FROM workflow_update_requests WHERE workflow_id = @p1`,
			}[d.dialect]
			if err := admin.QueryRow(sel, wfID).Scan(&raw); err != nil {
				t.Fatalf("reading the request row: %v", err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, []byte(raw.String)); err != nil || compact.String() != `{"v":"first"}` {
				t.Errorf("the request row holds %q; want {\"v\":\"first\"}", raw.String)
			}
			// Together: the promise equals the request row equals the first outcome.
		})
	}
}

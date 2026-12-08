package engine

// cleat#4514: the SQL Server store records the attested caller of an update or a signal at admission, and its readers return it. These are the SQL Server arms of the parent task's
// item 4 and item 5; the PostgreSQL and MySQL arms live in their own children.
//
// Every test here is SQL Server only and loops registeredBackends so the dialect it does not run on is reported as a SKIP named `.../mssql`; the skip budget for that is declared in
// scripts/skip-ledger.d/. BACKEND PARTIAL: there is no SQL Server container on the machine this was written on, so every assertion below is UNMEASURED LOCALLY and measured by the pull
// request's CI (multi-db/mssql and the required Tier 1 Gate job's SQL Server arm).

import (
	"context"
	"database/sql"
	"testing"
)

// mssqlCallerStoreOf asserts at RUN TIME, never by a concrete conversion, that the store implements the shared round-trip slice. A static conversion in a test would turn the poll-sites
// child's rename mutant into a compile error instead of a test failure; this Fatalf is the failure that mutant must produce.
func mssqlCallerStoreOf(t *testing.T, store WorkflowStore) callerRoundTripStore {
	t.Helper()
	rt, ok := store.(callerRoundTripStore)
	if !ok {
		t.Fatalf("%T does not implement callerRoundTripStore (CallerRecordingStore plus the plain writes and readers); a real store must implement CallerRecordingStore (cleat#4514)", store)
	}
	return rt
}

// TestMSSQLCallerRoundTripThroughTheInterface is the shared round trip (assertCallerRoundTrip) on a real SQL Server store: the exact document bytes on update / signal / keyed signal,
// "" from both a "" write and a plain write, the request id the write returned, SignalID equal to the polled id on both paths, and a replay with SignalID 0.
func TestMSSQLCallerRoundTripThroughTheInterface(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		if backend.Name() != "mssql" {
			continue
		}
		t.Run("mssql", func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			rt := mssqlCallerStoreOf(t, store)

			// A running, non-continued run: a signal to a continued run is forwarded, and its row and id are on the successor, not on the run the helper polls.
			run := newIntentWorkflow(t, ctx, store, "mssql-caller-roundtrip")
			assertCallerRoundTrip(t, ctx, rt, run)
		})
	}
}

// mssqlCallerColumnCounts reads, by SQL, how many rows of one request table belong to workflowID and how their caller column is populated. It is the raw read the NULL test and the
// known-positive both need, so the two cannot drift. Each table's statement is a literal (a table name cannot be a placeholder, and a formatted one would be a SQL-construction lint
// finding for no benefit).
func mssqlCallerColumnCounts(t *testing.T, ctx context.Context, adm *sql.DB, table, workflowID, doc string) (total, nulls, empties, docs int) {
	t.Helper()
	var q string
	switch table {
	case "workflow_update_requests":
		q = `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN caller IS NULL THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN caller = N'' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN caller = @p2 THEN 1 ELSE 0 END), 0)
		FROM workflow_update_requests WHERE workflow_id = @p1`
	case "workflow_signals":
		q = `SELECT COUNT(*),
		COALESCE(SUM(CASE WHEN caller IS NULL THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN caller = N'' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN caller = @p2 THEN 1 ELSE 0 END), 0)
		FROM workflow_signals WHERE workflow_id = @p1`
	default:
		t.Fatalf("mssqlCallerColumnCounts: unknown table %q", table)
	}
	if err := adm.QueryRowContext(ctx, q, workflowID, doc).Scan(&total, &nulls, &empties, &docs); err != nil {
		t.Fatalf("read %s caller column for %s: %v", table, workflowID, err)
	}
	return total, nulls, empties, docs
}

// TestMSSQLCallerANoCallerWriteLeavesTheColumnNull pins that "" is written as SQL NULL and never as an empty string: the round trip reads "" back for both a "" write and a plain
// write, which a store that wrote an empty string would satisfy just as well, so the column itself has to be read.
//
// The denominator is stated: both rows must be present and counted, because "0 rows have a caller" and "there are no rows" are the same reading otherwise.
func TestMSSQLCallerANoCallerWriteLeavesTheColumnNull(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		if backend.Name() != "mssql" {
			continue
		}
		t.Run("mssql", func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			rt := mssqlCallerStoreOf(t, store)
			run := newIntentWorkflow(t, ctx, store, "mssql-caller-null")
			adm := adminDBFor(t, backend)

			// One plain write and one "" write per table.
			if err := rt.CreateUpdateRequest(ctx, run, "null-u-plain", `"x"`, ""); err != nil {
				t.Fatalf("CreateUpdateRequest: %v", err)
			}
			if _, err := rt.CreateUpdateRequestWithCaller(ctx, run, "null-u-empty", `"x"`, "", ""); err != nil {
				t.Fatalf("CreateUpdateRequestWithCaller(empty): %v", err)
			}
			if err := rt.DeliverSignal(ctx, run, "null-s-plain", `"x"`); err != nil {
				t.Fatalf("DeliverSignal: %v", err)
			}
			if _, err := rt.DeliverSignalReceiptWithCaller(ctx, run, "null-s-empty", `"x"`, "", ""); err != nil {
				t.Fatalf("DeliverSignalReceiptWithCaller(empty): %v", err)
			}

			// Known-positive: one write WITH a caller per table, so the same query is shown to be able to report a non-NULL caller rather than only ever agreeing with "all NULL".
			if _, err := rt.CreateUpdateRequestWithCaller(ctx, run, "null-u-doc", `"x"`, "", callerStoreDoc); err != nil {
				t.Fatalf("CreateUpdateRequestWithCaller(doc): %v", err)
			}
			if _, err := rt.DeliverSignalReceiptWithCaller(ctx, run, "null-s-doc", `"x"`, "", callerStoreDoc); err != nil {
				t.Fatalf("DeliverSignalReceiptWithCaller(doc): %v", err)
			}

			for _, table := range []string{"workflow_update_requests", "workflow_signals"} {
				total, nulls, empties, docs := mssqlCallerColumnCounts(t, ctx, adm, table, run, callerStoreDoc)
				if total != 3 {
					t.Errorf("%s: %d rows for %s, want 3 -- the denominator this test reports against, so a failed setup cannot read as a clean column", table, total, run)
				}
				if nulls != 2 {
					t.Errorf("%s: %d rows with caller IS NULL, want 2 (the plain write and the \"\" write); \"\" is a NULL column, never N''", table, nulls)
				}
				if empties != 0 {
					t.Errorf("%s: %d rows with caller = N'', want 0; a \"\" caller is SQL NULL, not an empty string", table, empties)
				}
				if docs != 1 {
					t.Errorf("%s: %d rows carry the caller document, want 1 -- the known-positive, without which \"all NULL\" and \"the query sees nothing\" are the same reading", table, docs)
				}
			}
		})
	}
}

// TestMSSQLCallerANullRowReadsAsNoCaller inserts rows with the PRE-MIGRATION column list, so the new column takes its NULL default, and asserts both readers return "" and the payload
// intact. It is named for what it measures: an INSERT that omits the column after the migration is the same NULL a row written before it has, so this is the NULL-row case, not a
// replay of history that predates the migration.
func TestMSSQLCallerANullRowReadsAsNoCaller(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		if backend.Name() != "mssql" {
			continue
		}
		t.Run("mssql", func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			run := newIntentWorkflow(t, ctx, store, "mssql-caller-nullrow")
			adm := adminDBFor(t, backend)

			const (
				updateName = "nullrow-u"
				signalName = "nullrow-s"
				payload    = `{"k":1}`
			)
			// The pre-migration column lists. tenant_id defaults to the zero UUID, which is DefaultTenantUUID, so the tenant-scoped readers see them; the payload satisfies the isjson CHECK.
			if _, err := adm.ExecContext(ctx, `
				INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload)
				VALUES (@p1, @p2, @p3, @p4)`, run, "nullrow-req", updateName, payload); err != nil {
				t.Fatalf("seed an update request without a caller: %v", err)
			}
			if _, err := adm.ExecContext(ctx, `
				INSERT INTO workflow_signals (workflow_id, signal_name, payload)
				VALUES (@p1, @p2, @p3)`, run, signalName, payload); err != nil {
				t.Fatalf("seed a signal without a caller: %v", err)
			}

			check := func(when string) (string, string, string, string) {
				t.Helper()
				reqs, err := store.GetPendingUpdateRequests(ctx, run)
				if err != nil {
					t.Fatalf("GetPendingUpdateRequests(%s): %v", when, err)
				}
				var got *UpdateRequestInfo
				for i := range reqs {
					if reqs[i].UpdateName == updateName {
						got = &reqs[i]
					}
				}
				if got == nil {
					t.Fatalf("GetPendingUpdateRequests(%s): the seeded request is not in the %d rows returned, so nothing below was asserted", when, len(reqs))
				}
				d, ok, err := store.PollSignal(ctx, run, signalName)
				if err != nil {
					t.Fatalf("PollSignal(%s): %v", when, err)
				}
				if !ok {
					t.Fatalf("PollSignal(%s): the seeded signal is not on %s, so nothing below was asserted", when, run)
				}
				return got.Caller, d.Caller, got.Payload, d.Payload
			}

			uc, sc, up, sp := check("NULL row")
			if uc != "" {
				t.Errorf("a NULL caller on an update request read back as %q, want \"\"", uc)
			}
			if sc != "" {
				t.Errorf("a NULL caller on a signal read back as %q, want \"\"", sc)
			}
			if up != payload {
				t.Errorf("update payload = %q, want %q", up, payload)
			}
			if sp != payload {
				t.Errorf("signal payload = %q, want %q", sp, payload)
			}

			// Known-positive: the SAME rows, given a caller by SQL, must read it back. Without it, a reader that always returned "" would pass everything above.
			if _, err := adm.ExecContext(ctx, `UPDATE workflow_update_requests SET caller = @p2 WHERE workflow_id = @p1 AND update_name = @p3`, run, callerStoreDoc, updateName); err != nil {
				t.Fatalf("set an update request's caller: %v", err)
			}
			if _, err := adm.ExecContext(ctx, `UPDATE workflow_signals SET caller = @p2 WHERE workflow_id = @p1 AND signal_name = @p3`, run, callerStoreDoc, signalName); err != nil {
				t.Fatalf("set a signal's caller: %v", err)
			}
			uc, sc, _, _ = check("row given a caller")
			if uc != callerStoreDoc {
				t.Errorf("after SQL set the caller, the update request read back %q, want %q", uc, callerStoreDoc)
			}
			if sc != callerStoreDoc {
				t.Errorf("after SQL set the caller, the signal read back %q, want %q", sc, callerStoreDoc)
			}
		})
	}
}

// TestMSSQLCallerASignalForwardedOrCarriedToTheSuccessorKeepsItsCaller covers the two ways a signal reaches a run other than the one addressed, because the caller must travel with
// the row in both: a delivery FORWARDED to the end of a chain, and one CARRIED across a continue-as-new that happens after it was stored.
func TestMSSQLCallerASignalForwardedOrCarriedToTheSuccessorKeepsItsCaller(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		if backend.Name() != "mssql" {
			continue
		}
		t.Run("mssql", func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			rt := mssqlCallerStoreOf(t, store)

			// (a) FORWARDED: the addressed run had already continued, so the delivery lands on the successor and its receipt names that run and row.
			parent := newIntentWorkflow(t, ctx, store, "mssql-caller-fwd-parent")
			successor := continueChain(t, ctx, store, parent)
			const fwd = "mssql-caller-fwd"
			r, err := rt.DeliverSignalReceiptWithCaller(ctx, parent, fwd, `"x"`, "", callerStoreDoc)
			if err != nil {
				t.Fatalf("DeliverSignalReceiptWithCaller(forwarded): %v", err)
			}
			if !r.Forwarded || r.DeliveredTo != successor {
				t.Fatalf("a signal to a continued run got Forwarded=%v DeliveredTo=%q, want true and %q", r.Forwarded, r.DeliveredTo, successor)
			}
			d, ok, err := store.PollSignal(ctx, successor, fwd)
			if err != nil {
				t.Fatalf("PollSignal(successor): %v", err)
			}
			if !ok {
				t.Fatalf("the forwarded signal is not on the successor %s", successor)
			}
			if d.Caller != callerStoreDoc {
				t.Errorf("a forwarded signal read back caller %q, want %q", d.Caller, callerStoreDoc)
			}
			if d.ID != r.SignalID {
				t.Errorf("the forwarded signal's polled ID is %d but its receipt said SignalID %d; the audit join depends on these being equal", d.ID, r.SignalID)
			}

			// (b) CARRIED: stored on an open run, then that run continues as new. The carry-over is an UPDATE of workflow_id, so the caller travels with the row.
			parent2 := newIntentWorkflow(t, ctx, store, "mssql-caller-carried-parent")
			const carried = "mssql-caller-carried"
			r2, err := rt.DeliverSignalReceiptWithCaller(ctx, parent2, carried, `"x"`, "", callerStoreDoc)
			if err != nil {
				t.Fatalf("DeliverSignalReceiptWithCaller(carried): %v", err)
			}
			if r2.Forwarded || r2.DeliveredTo != parent2 {
				t.Fatalf("a signal to an open run got Forwarded=%v DeliveredTo=%q, want false and %q", r2.Forwarded, r2.DeliveredTo, parent2)
			}
			successor2 := continueChain(t, ctx, store, parent2)
			d2, ok, err := store.PollSignal(ctx, successor2, carried)
			if err != nil {
				t.Fatalf("PollSignal(successor2): %v", err)
			}
			if !ok {
				t.Fatalf("a signal stored before a continue-as-new is not on the successor %s", successor2)
			}
			if d2.Caller != callerStoreDoc {
				t.Errorf("a carried signal read back caller %q, want %q", d2.Caller, callerStoreDoc)
			}
		})
	}
}

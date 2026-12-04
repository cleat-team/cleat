package engine

import (
	"context"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4514. MySQL records the caller of an update request and of a signal at admission, in a nullable `caller` LONGTEXT column added by migration 016, and the pollers return it. The value
// is the caller document's TEXT, written and read back unchanged: nothing decodes or re-marshals it, so a later release can add a field to the same document without a read-side release
// (docs/design/attested-actor.md row 8).
//
// Every assertion in this file is UNMEASURED LOCALLY and is measured by the PR's CI: `multi-db/mysql` (which sets CLEAT_TEST_MYSQL) and the required `Tier 1 Gate`'s `tier1-engine` job (which
// sets all three DSNs). On this machine the mysql arm skips with "CLEAT_TEST_MYSQL not set, skipping MySQL tests" -- one skip, named for this test's /mysql subtest, which the skip-ledger
// fragment declares.
//
// One top-level test so exactly one skip lands per non-MySQL job; the loop shape is TestAMySQLParentClosePolicyThatLosesADeadlockIsRunAgainAndTerminatesEveryChild's.
func TestMySQLCallerIsRecordedAtAdmissionAndReadByThePollers(t *testing.T) {
	for _, backend := range registeredBackends {
		if backend.Name() != "mysql" {
			continue
		}
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ms, ok := store.(*MySQLStore)
			if !ok {
				t.Fatalf("%T is not a *MySQLStore", store)
			}
			t.Run("round trip", func(t *testing.T) { mysqlCallerRoundTrip(t, store) })
			t.Run("a plain write stores NULL", func(t *testing.T) { mysqlCallerPlainWriteStoresNULL(t, ms) })
			t.Run("a NULL column reads as no caller", func(t *testing.T) { mysqlCallerNULLColumnReadsAsNoCaller(t, ms) })
		})
	}
}

// mysqlCallerRoundTrip drives the merged shared helper over a real MySQL store. The interface is obtained by a RUN-TIME assertion, never a static conversion and never a `var _` line, so a
// store that loses the interface fails here as a test failure rather than as a compile error (the poll-sites child's rename mutant depends on that).
func mysqlCallerRoundTrip(t *testing.T, store WorkflowStore) {
	t.Helper()
	ms, ok := store.(*MySQLStore)
	if !ok {
		t.Fatalf("%T is not a *MySQLStore", store)
	}
	rt, ok := store.(callerRoundTripStore)
	if !ok {
		t.Fatalf("%T does not implement callerRoundTripStore (CallerRecordingStore plus the plain writes, GetPendingUpdateRequests and PollSignal)", store)
	}
	wf := "wf-mysqlcaller-roundtrip"
	seedWorkflowInstance(t, ms.db, testutil.DialectMySQL, wf)
	assertCallerRoundTrip(t, context.Background(), rt, wf)
}

// mysqlCallerPlainWriteStoresNULL pins the denominator the review asked for: the plain and `WithCaller("")` paths write the SAME rows as today plus a NULL caller column, and the count is
// asserted, not only "no non-NULL caller" -- a table with no rows would pass that second assertion for the wrong reason.
func mysqlCallerPlainWriteStoresNULL(t *testing.T, ms *MySQLStore) {
	t.Helper()
	ctx := context.Background()
	wf := "wf-mysqlcaller-plain"
	seedWorkflowInstance(t, ms.db, testutil.DialectMySQL, wf)

	// Two update rows: the plain method and WithCaller("").
	if err := ms.CreateUpdateRequest(ctx, wf, "caller-mysql-u-plain", `"x"`, ""); err != nil {
		t.Fatalf("CreateUpdateRequest: %v", err)
	}
	if _, err := ms.CreateUpdateRequestWithCaller(ctx, wf, "caller-mysql-u-empty", `"x"`, "", ""); err != nil {
		t.Fatalf("CreateUpdateRequestWithCaller(empty caller): %v", err)
	}

	// Four signal rows: DeliverSignal (which goes through the plain receipt), an unkeyed and a keyed WithCaller(""), and one plain DeliverSignalReceipt so its SignalID can be checked.
	if err := ms.DeliverSignal(ctx, wf, "caller-mysql-s-plain", `"x"`); err != nil {
		t.Fatalf("DeliverSignal: %v", err)
	}
	if _, err := ms.DeliverSignalReceiptWithCaller(ctx, wf, "caller-mysql-s-unkeyed", `"x"`, "", ""); err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(unkeyed, empty caller): %v", err)
	}
	if _, err := ms.DeliverSignalReceiptWithCaller(ctx, wf, "caller-mysql-s-keyed", `"x"`, "caller-mysql-key-"+wf, ""); err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller(keyed, empty caller): %v", err)
	}
	plain, err := ms.DeliverSignalReceipt(ctx, wf, "caller-mysql-s-receipt", `"x"`, "")
	if err != nil {
		t.Fatalf("DeliverSignalReceipt: %v", err)
	}
	if plain.SignalID != 0 {
		t.Errorf("plain receipt signal id: DeliverSignalReceipt returned SignalID = %d, want 0 (only the WithCaller path fills it)", plain.SignalID)
	}

	// COUNT(*) is the denominator and COUNT(caller) counts non-NULL, so one query reports both and a zero-row table cannot pass.
	var updateRows, updateWithCaller int
	if err := ms.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(caller) FROM workflow_update_requests WHERE workflow_id = ?`, wf).Scan(&updateRows, &updateWithCaller); err != nil {
		t.Fatalf("count update rows: %v", err)
	}
	if updateRows != 2 {
		t.Errorf("plain update rows: %d, want 2", updateRows)
	}
	if updateWithCaller != 0 {
		t.Errorf("plain update caller not NULL: %d of %d update rows have a non-NULL caller, want 0", updateWithCaller, updateRows)
	}

	var signalRows, signalWithCaller int
	if err := ms.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(caller) FROM workflow_signals WHERE workflow_id = ?`, wf).Scan(&signalRows, &signalWithCaller); err != nil {
		t.Fatalf("count signal rows: %v", err)
	}
	if signalRows != 4 {
		t.Errorf("plain signal rows: %d, want 4", signalRows)
	}
	if signalWithCaller != 0 {
		t.Errorf("plain signal caller not NULL: %d of %d signal rows have a non-NULL caller, want 0", signalWithCaller, signalRows)
	}
}

// mysqlCallerNULLColumnReadsAsNoCaller writes rows the way the OLD code wrote them -- omitting the caller column, so it takes its default -- and reads them back through both pollers. A
// table with a row in it is the point: "no caller" must come from a NULL that was read, not from nothing having been written.
func mysqlCallerNULLColumnReadsAsNoCaller(t *testing.T, ms *MySQLStore) {
	t.Helper()
	ctx := context.Background()
	wf := "wf-mysqlcaller-null"
	seedWorkflowInstance(t, ms.db, testutil.DialectMySQL, wf)

	// The update request row needs request_id, which is NOT NULL with no default (001_schema.sql). payload must be JSON-valid for its CHECK.
	if _, err := ms.db.ExecContext(ctx, `
		INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload, tenant_id)
		VALUES (?, ?, ?, '{}', ?)
	`, wf, "ureq-mysqlcaller-null", "caller-mysql-u-null", DefaultTenantUUID); err != nil {
		t.Fatalf("raw update insert: %v", err)
	}

	// The signal row's tenant_id DEFAULTS TO NULL, not to the store's tenant, and PollSignal filters on tenant_id, so a row that omitted it would never be found -- the test would pass
	// for the wrong reason. Set it.
	if _, err := ms.db.ExecContext(ctx, `
		INSERT INTO workflow_signals (workflow_id, signal_name, payload, tenant_id)
		VALUES (?, ?, '{}', ?)
	`, wf, "caller-mysql-s-null", DefaultTenantUUID); err != nil {
		t.Fatalf("raw signal insert: %v", err)
	}

	reqs, err := ms.GetPendingUpdateRequests(ctx, wf)
	if err != nil {
		t.Fatalf("GetPendingUpdateRequests: %v", err)
	}
	var found *UpdateRequestInfo
	for i := range reqs {
		if reqs[i].UpdateName == "caller-mysql-u-null" {
			found = &reqs[i]
		}
	}
	if found == nil {
		t.Fatalf("NULL update found: GetPendingUpdateRequests(%s) returned %d requests and none is caller-mysql-u-null", wf, len(reqs))
	}
	if found.Caller != "" {
		t.Errorf("NULL update caller: read back %q, want \"\"", found.Caller)
	}

	d, ok, err := ms.PollSignal(ctx, wf, "caller-mysql-s-null")
	if err != nil {
		t.Fatalf("PollSignal: %v", err)
	}
	if !ok {
		t.Fatalf("NULL signal found: PollSignal(%s, caller-mysql-s-null) returned ok=false, so the row is missing rather than NULL", wf)
	}
	if d.Caller != "" {
		t.Errorf("NULL signal caller: read back %q, want \"\"", d.Caller)
	}
}

package engine

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// cleat#4514. The PostgreSQL store is the first real store to implement the merged CallerRecordingStore: the caller of
// an update or a signal is written to a nullable TEXT column on workflow_update_requests / workflow_signals at admission,
// sealed like the payload beside it when sensitive-payload encryption is on, and read back by the pollers
// (GetPendingUpdateRequests, PollSignal) so a later task can copy it onto the history event.
//
// Every test here calls db := testDB(t) ONCE in its own top-level body, before any t.Run, so the skip when no PostgreSQL
// DSN is set is attributed to the top-level test name -- testutil.TestDB calls t.Skip on the *testing.T it is handed, and a
// skip recorded inside a subtest would land unattributed in scripts/skip-ledger.d. Each subtest builds its own store and
// run over that db, with its own run id so the arms never see each other's rows.
//
// The interface is obtained by a RUN-TIME assertion, never a static one: `var st any = store; rt, ok :=
// st.(callerRoundTripStore)`. That keeps a later rename a test failure rather than a compile error.

// pgCallerStore obtains the caller round-trip interface from a *PostgresStore at run time.
func pgCallerStore(t *testing.T, store *PostgresStore) callerRoundTripStore {
	t.Helper()
	var st any = store
	rt, ok := st.(callerRoundTripStore)
	if !ok {
		t.Fatalf("*PostgresStore does not implement CallerRecordingStore (plus the plain methods the round trip needs); " +
			"caller recording is the whole of cleat#4514")
	}
	return rt
}

// pgCallerStartRun creates a running (ready, not continued) run of the deployed "test" definition and deletes it when the
// test ends. A signal to a continued run is forwarded, so the helper's own doc requires a non-continued run.
func pgCallerStartRun(t *testing.T, ctx context.Context, store *PostgresStore, db *sql.DB) string {
	t.Helper()
	runID, _, err := store.StartNewRunWithOptions(ctx, "", "test", 1, json.RawMessage(`{}`), "", store.tenantID, 0, StartOptions{})
	if err != nil {
		t.Fatalf("StartNewRunWithOptions: %v", err)
	}
	t.Cleanup(func() { db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, runID) })
	return runID
}

// TestPGCallerRoundTripsThroughTheInterface drives the shared helper against the real store, with encryption off and on.
// It is the same assertion every dialect child runs (assertCallerRoundTrip), so a store that drops the caller, binds it
// to the wrong row, or fails to report the request/signal id goes red here.
func TestPGCallerRoundTripsThroughTheInterface(t *testing.T) {
	db := testDB(t)
	defer db.Close()
	deployFaultTestDef(t, NewPostgresStore(db))
	ctx := context.Background()

	t.Run("encryption-off", func(t *testing.T) {
		store := NewPostgresStore(db)
		rt := pgCallerStore(t, store)
		assertCallerRoundTrip(t, ctx, rt, pgCallerStartRun(t, ctx, store, db))
	})

	t.Run("encryption-on", func(t *testing.T) {
		enc, err := NewPayloadEncryption(validKey(t))
		if err != nil {
			t.Fatalf("NewPayloadEncryption: %v", err)
		}
		store := NewPostgresStore(db).WithEncryption(enc, true)
		rt := pgCallerStore(t, store)
		assertCallerRoundTrip(t, ctx, rt, pgCallerStartRun(t, ctx, store, db))
	})
}

// TestPGCallerThePlainPathWritesNoCaller pins that the pre-caller methods record a NULL caller, never an empty string,
// and that the plain receipt keeps SignalID 0 -- so a caller that never mentions the caller sees exactly the rows and
// receipt it saw before cleat#4514.
func TestPGCallerThePlainPathWritesNoCaller(t *testing.T) {
	db := testDB(t)
	defer db.Close()
	store := NewPostgresStore(db)
	deployFaultTestDef(t, store)
	ctx := context.Background()
	runID := pgCallerStartRun(t, ctx, store, db)

	if err := store.CreateUpdateRequest(ctx, runID, "plain-u", `"x"`, ""); err != nil {
		t.Fatalf("CreateUpdateRequest: %v", err)
	}
	var updCaller sql.NullString
	if err := db.QueryRowContext(ctx,
		`SELECT caller FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'plain-u'`,
		runID).Scan(&updCaller); err != nil {
		t.Fatalf("read raw update caller: %v", err)
	}
	if updCaller.Valid {
		t.Errorf("plain update row stores caller %q (Valid=true), want SQL NULL", updCaller.String)
	}

	rcpt, err := store.DeliverSignalReceipt(ctx, runID, "plain-s", `"x"`, "")
	if err != nil {
		t.Fatalf("DeliverSignalReceipt: %v", err)
	}
	if rcpt.SignalID != 0 {
		t.Errorf("plain receipt SignalID = %d, want 0 (only the WithCaller path fills it)", rcpt.SignalID)
	}
	var sigCaller sql.NullString
	if err := db.QueryRowContext(ctx,
		`SELECT caller FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'plain-s'`,
		runID).Scan(&sigCaller); err != nil {
		t.Fatalf("read raw signal caller: %v", err)
	}
	if sigCaller.Valid {
		t.Errorf("plain signal row stores caller %q (Valid=true), want SQL NULL", sigCaller.String)
	}
}

// TestPGCallerIsSealedLikeThePayload pins design row 16: with sensitive-payload encryption on, the caller column is
// sealed in the same wire shape as event_history's string columns, and the store's readers return the plaintext. raw is
// read on a connection that never decrypts (the test's *sql.DB), the same way the live encryption tests check the payload.
func TestPGCallerIsSealedLikeThePayload(t *testing.T) {
	db := testDB(t)
	defer db.Close()

	enc, err := NewPayloadEncryption(validKey(t))
	if err != nil {
		t.Fatalf("NewPayloadEncryption: %v", err)
	}
	store := NewPostgresStore(db).WithEncryption(enc, true)
	deployFaultTestDef(t, store)
	ctx := context.Background()
	runID := pgCallerStartRun(t, ctx, store, db)
	rt := pgCallerStore(t, store)

	marker := markerFor("pgcaller")
	doc := fmt.Sprintf(`{"sub":%q}`, marker)

	if _, err := rt.CreateUpdateRequestWithCaller(ctx, runID, "seal-u", `"x"`, "", doc); err != nil {
		t.Fatalf("CreateUpdateRequestWithCaller: %v", err)
	}
	var rawUpd string
	if err := db.QueryRowContext(ctx,
		`SELECT caller FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'seal-u'`,
		runID).Scan(&rawUpd); err != nil {
		t.Fatalf("read raw update caller: %v", err)
	}
	assertSealed(t, "workflow_update_requests.caller", rawUpd, marker, doc)
	if _, err := base64.StdEncoding.DecodeString(rawUpd); err != nil {
		t.Errorf("workflow_update_requests.caller is not bare base64: %v (%q)", err, rawUpd)
	}

	if _, err := rt.DeliverSignalReceiptWithCaller(ctx, runID, "seal-s", `"x"`, "", doc); err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller: %v", err)
	}
	var rawSig string
	if err := db.QueryRowContext(ctx,
		`SELECT caller FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'seal-s'`,
		runID).Scan(&rawSig); err != nil {
		t.Fatalf("read raw signal caller: %v", err)
	}
	assertSealed(t, "workflow_signals.caller", rawSig, marker, doc)
	if _, err := base64.StdEncoding.DecodeString(rawSig); err != nil {
		t.Errorf("workflow_signals.caller is not bare base64: %v (%q)", err, rawSig)
	}

	// And the operators' own readers return the plaintext, so the sealing did not simply lose the value.
	reqs, err := store.GetPendingUpdateRequests(ctx, runID)
	if err != nil {
		t.Fatalf("GetPendingUpdateRequests: %v", err)
	}
	foundUpd := false
	for _, r := range reqs {
		if r.UpdateName == "seal-u" {
			foundUpd = true
			if r.Caller != doc {
				t.Errorf("GetPendingUpdateRequests: Caller = %q, want %q", r.Caller, doc)
			}
		}
	}
	if !foundUpd {
		t.Fatalf("GetPendingUpdateRequests did not return the sealed update request")
	}
	sig, ok, err := store.PollSignal(ctx, runID, "seal-s")
	if err != nil || !ok {
		t.Fatalf("PollSignal: ok=%v err=%v", ok, err)
	}
	if sig.Caller != doc {
		t.Errorf("PollSignal: Caller = %q, want %q", sig.Caller, doc)
	}
}

// TestPGCallerARowWrittenBeforeTheColumnReadsAsNoCaller is the backward-compatibility case: a row inserted WITHOUT the
// caller column (an old writer, or a database mid-migration) reads back "" from both readers, with encryption off and on.
// cleat#4514 added the column nullable for exactly this.
func TestPGCallerARowWrittenBeforeTheColumnReadsAsNoCaller(t *testing.T) {
	db := testDB(t)
	defer db.Close()
	deployFaultTestDef(t, NewPostgresStore(db))
	ctx := context.Background()

	for _, encryptionOn := range []bool{false, true} {
		encryptionOn := encryptionOn
		name := "encryption-off"
		if encryptionOn {
			name = "encryption-on"
		}
		t.Run(name, func(t *testing.T) {
			store := NewPostgresStore(db)
			if encryptionOn {
				enc, err := NewPayloadEncryption(validKey(t))
				if err != nil {
					t.Fatalf("NewPayloadEncryption: %v", err)
				}
				store = store.WithEncryption(enc, true)
			}
			runID := pgCallerStartRun(t, ctx, store, db)

			// Raw inserts that name neither the caller column nor a caller: the shape of a row written before 018.
			if _, err := db.ExecContext(ctx,
				`INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload, status, tenant_id)
				 VALUES ($1, 'pre-caller-req', 'pre-caller-u', '{}'::jsonb, 'pending', $2)`,
				runID, store.tenantID); err != nil {
				t.Fatalf("seed pre-caller update request: %v", err)
			}
			if _, err := db.ExecContext(ctx,
				`INSERT INTO workflow_signals (workflow_id, signal_name, tenant_id)
				 VALUES ($1, 'pre-caller-s', $2)`,
				runID, store.tenantID); err != nil {
				t.Fatalf("seed pre-caller signal: %v", err)
			}

			reqs, err := store.GetPendingUpdateRequests(ctx, runID)
			if err != nil {
				t.Fatalf("GetPendingUpdateRequests: %v", err)
			}
			foundUpd := false
			for _, r := range reqs {
				if r.UpdateName == "pre-caller-u" {
					foundUpd = true
					if r.Caller != "" {
						t.Errorf("a row written before the column reads Caller = %q, want \"\"", r.Caller)
					}
				}
			}
			if !foundUpd {
				t.Fatalf("GetPendingUpdateRequests did not return the pre-caller row")
			}
			sig, ok, err := store.PollSignal(ctx, runID, "pre-caller-s")
			if err != nil || !ok {
				t.Fatalf("PollSignal: ok=%v err=%v", ok, err)
			}
			if sig.Caller != "" {
				t.Errorf("a signal written before the column reads Caller = %q, want \"\"", sig.Caller)
			}
		})
	}
}

// TestPGCallerASignalAndUpdateKeepTheirPayloadBytes pins design row 2's invariant: the caller never touches the caller's
// payload bytes. It runs with encryption OFF deliberately -- sealing uses a fresh random nonce per value, so with
// encryption on two writes of the same payload differ whatever the caller does, and the comparison would go red for the
// nonce rather than for the caller. (Mutant: bind payload || sealedCaller at either write site -> the raw byte comparison
// goes red for the stated reason.)
func TestPGCallerASignalAndUpdateKeepTheirPayloadBytes(t *testing.T) {
	db := testDB(t)
	defer db.Close()
	store := NewPostgresStore(db)
	deployFaultTestDef(t, store)
	ctx := context.Background()
	runID := pgCallerStartRun(t, ctx, store, db)
	rt := pgCallerStore(t, store)

	const payload = `{"k":"pgcaller-bytes"}`
	const doc = `{"sub":"pgcaller-bytes-sub"}`

	if _, err := rt.CreateUpdateRequestWithCaller(ctx, runID, "bytes-u-with", payload, "", doc); err != nil {
		t.Fatalf("CreateUpdateRequestWithCaller: %v", err)
	}
	if err := store.CreateUpdateRequest(ctx, runID, "bytes-u-plain", payload, ""); err != nil {
		t.Fatalf("CreateUpdateRequest: %v", err)
	}
	var updWith, updPlain string
	if err := db.QueryRowContext(ctx,
		`SELECT payload::text FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'bytes-u-with'`,
		runID).Scan(&updWith); err != nil {
		t.Fatalf("read raw update payload (with caller): %v", err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT payload::text FROM workflow_update_requests WHERE workflow_id = $1 AND update_name = 'bytes-u-plain'`,
		runID).Scan(&updPlain); err != nil {
		t.Fatalf("read raw update payload (plain): %v", err)
	}
	if updWith != updPlain {
		t.Errorf("the caller changed the update payload's stored bytes: with=%q plain=%q", updWith, updPlain)
	}

	if _, err := rt.DeliverSignalReceiptWithCaller(ctx, runID, "bytes-s-with", payload, "", doc); err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller: %v", err)
	}
	if err := store.DeliverSignal(ctx, runID, "bytes-s-plain", payload); err != nil {
		t.Fatalf("DeliverSignal: %v", err)
	}
	var sigWith, sigPlain string
	if err := db.QueryRowContext(ctx,
		`SELECT payload::text FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'bytes-s-with'`,
		runID).Scan(&sigWith); err != nil {
		t.Fatalf("read raw signal payload (with caller): %v", err)
	}
	if err := db.QueryRowContext(ctx,
		`SELECT payload::text FROM workflow_signals WHERE workflow_id = $1 AND signal_name = 'bytes-s-plain'`,
		runID).Scan(&sigPlain); err != nil {
		t.Fatalf("read raw signal payload (plain): %v", err)
	}
	if sigWith != sigPlain {
		t.Errorf("the caller changed the signal payload's stored bytes: with=%q plain=%q", sigWith, sigPlain)
	}
}

// TestPGCallerAForwardedSignalCarriesItsCallerToTheSuccessor pins that the caller is written on the row the delivery
// ACTUALLY inserts: a signal addressed to a run that continued as new lands on the successor, and so does its caller.
func TestPGCallerAForwardedSignalCarriesItsCallerToTheSuccessor(t *testing.T) {
	db := testDB(t)
	defer db.Close()
	store := NewPostgresStore(db)
	deployFaultTestDef(t, store)
	ctx := context.Background()
	rt := pgCallerStore(t, store)

	first := pgCallerStartRun(t, ctx, store, db)
	wf, err := claimSpecific(t, ctx, store, first, "w-caller")
	if err != nil {
		t.Fatalf("claim %s: %v", first, err)
	}
	second, err := store.ContinueAsNew(ctx, first, "w-caller", wf.Generation, "test", 1, json.RawMessage(`{}`), nil, "", map[string]string{}, 0)
	if err != nil {
		t.Fatalf("ContinueAsNew %s: %v", first, err)
	}
	t.Cleanup(func() { db.Exec(`DELETE FROM workflow_instances WHERE id = $1`, second) })

	const doc = `{"sub":"pgcaller-forwarded"}`
	rcpt, err := rt.DeliverSignalReceiptWithCaller(ctx, first, "fwd-s", `"x"`, "", doc)
	if err != nil {
		t.Fatalf("DeliverSignalReceiptWithCaller to a continued run: %v", err)
	}
	if !rcpt.Forwarded || rcpt.DeliveredTo != second {
		t.Fatalf("receipt = %+v, want Forwarded=true and DeliveredTo=%s", rcpt, second)
	}
	if rcpt.SignalID == 0 {
		t.Fatalf("receipt SignalID = 0, want the successor's row id")
	}
	sig, ok, err := store.PollSignal(ctx, second, "fwd-s")
	if err != nil || !ok {
		t.Fatalf("PollSignal on the successor: ok=%v err=%v", ok, err)
	}
	if sig.Caller != doc {
		t.Errorf("the successor's signal Caller = %q, want %q", sig.Caller, doc)
	}
	if sig.ID != rcpt.SignalID {
		t.Errorf("successor signal ID = %d, receipt SignalID = %d -- the audit join needs them equal", sig.ID, rcpt.SignalID)
	}
	if strings.Contains(sig.Payload, doc) {
		t.Errorf("the caller leaked into the successor's payload: %q", sig.Payload)
	}
}

package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

func (s *MSSQLStore) DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error {
	_, err := s.DeliverSignalReceipt(ctx, workflowID, signalName, payload, "")
	return err
}

// DeliverSignalIdempotent implements SignalIdempotencyStore. See the
// PostgreSQL implementation for why the key insert comes first.
//
// A guarded INSERT ... WHERE NOT EXISTS rather than ON CONFLICT or INSERT
// IGNORE, neither of which T-SQL has. @@ROWCOUNT of zero is the duplicate.
func (s *MSSQLStore) DeliverSignalIdempotent(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (bool, error) {
	r, err := s.DeliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey)
	return r.Replay, err
}

// DeliverSignalReceipt implements SignalReceiptStore: a delivery, keyed when idempotencyKey is not empty, that says where the signal went (cleat#4340). The signal goes to the END of the
// addressed run's chain; see signal_forward.go and PostgresStore.DeliverSignalReceipt.
func (s *MSSQLStore) DeliverSignalReceipt(ctx context.Context, workflowID, signalName, payload, idempotencyKey string) (SignalReceipt, error) {
	r, err := s.deliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey, "")
	// The plain receipt is what it was before the caller path existed: only DeliverSignalReceiptWithCaller fills SignalID (signal_forward.go says so).
	r.SignalID = 0
	return r, err
}

// DeliverSignalReceiptWithCaller implements CallerRecordingStore: DeliverSignalReceipt plus the caller, which is written on the row actually inserted so a forwarded signal carries it
// to the successor.
func (s *MSSQLStore) DeliverSignalReceiptWithCaller(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	return s.deliverSignalReceipt(ctx, workflowID, signalName, payload, idempotencyKey, caller)
}

// deliverSignalReceipt is the one delivery body; caller is "" for the plain path.
func (s *MSSQLStore) deliverSignalReceipt(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	// A delivery is ONE transaction, so a deadlock victim (1205) is retried as a whole: SQL Server has rolled the victim back entirely, the idempotency key claimed inside it with it, so a replay
	// is exactly-once safe (withRollbackGuaranteedRetry retries only errors the server guarantees it undid). It is bounded, mssqlTxRetries retries with a doubling delay, and a delivery that
	// is still a victim after that returns the error as it always would have: the loop ends because the budget does, not because the deadlock stops.
	//
	// This exists because one delivery in 96 was chosen as a victim in CI's race test (cleat#4340) and the cause was never found: it did not reproduce in about 100 local runs, so the locking
	// argument that said it could not happen was wrong in a way nobody has seen the inside of.
	var receipt SignalReceipt
	err := withRollbackGuaranteedRetry(ctx, "deliver signal", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		receipt, err = s.deliverSignalReceiptOnce(ctx, workflowID, signalName, payload, idempotencyKey, caller)
		return err
	})
	if err != nil {
		return SignalReceipt{}, err
	}
	return receipt, nil
}

// deliverSignalReceiptOnce is one attempt: the whole delivery in one transaction.
func (s *MSSQLStore) deliverSignalReceiptOnce(ctx context.Context, workflowID, signalName, payload, idempotencyKey, caller string) (SignalReceipt, error) {
	// An UNLOCKED read of the chain's end, before the transaction so its second connection is not held while this call holds one; lockChainEnd checks it again under the lock.
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return SignalReceipt{}, fmt.Errorf("deliver signal: resolve the chain: %w", err)
	}

	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return SignalReceipt{}, fmt.Errorf("deliver signal: begin: %w", err)
	}
	defer tx.Rollback()

	if idempotencyKey != "" {

		// expires_at from the CONFIGURED TTL, not the column default.
		//
		// idempotency_keys.expires_at defaults to now() + 7 days, and the
		// store's idempotencyKeyTTL defaults to 720 hours. The start path sets
		// it explicitly; this one did not when it was added in cleat#1266, so a
		// SIGNAL token silently stopped working after 7 days while the
		// configured and documented lifetime was 30 -- a retry on day 8 would
		// be delivered a second time, which is the whole thing the token exists
		// to prevent.
		//
		// Same shape as cleat#1261, where cleanup deleted at created_at + 7
		// days against the same 720h default and swept LIVE keys 23 days early:
		// idempotency that stops working long before it says it does, silently,
		// because nothing compares the two numbers.
		res, err := tx.ExecContext(ctx, `
		INSERT INTO idempotency_keys (key_hash, workflow_id, expires_at, tenant_id)
		SELECT @p1, @p2, DATEADD(SECOND, @p4, SYSUTCDATETIME()), @p3
		WHERE NOT EXISTS (
			SELECT 1 FROM idempotency_keys WITH (UPDLOCK, HOLDLOCK)
			WHERE key_hash = @p1 AND tenant_id = @p3
		)
	`, signalIdempotencyHash(idempotencyKey), workflowID, s.tenantID,
			int(s.idempotencyKeyTTL.Seconds()))
		if err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: claim idempotency key: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: rows affected: %w", err)
		}
		if n == 0 {
			return SignalReceipt{Replay: true}, tx.Commit()
		}
	}

	to, id, err := s.deliverForwardedTx(ctx, tx, workflowID, hint, signalName, payload, caller)
	if err != nil {
		// The idempotency key claimed above rolls back with this transaction, so a refused delivery does not spend the token.
		return SignalReceipt{}, err
	}
	// The key is recorded against the run that HOLDS the signal (cleat#4340). It was claimed above against the addressed run, which for a forwarded signal is a completed run the retention sweep
	// deletes, and a sweep deletes the keys of the runs it removes: the key would go while the signal still sits on a live run, and a retry under it would deliver the signal a second time.
	if idempotencyKey != "" && to != workflowID {
		if _, err := tx.ExecContext(ctx, `UPDATE idempotency_keys SET workflow_id = @p1 WHERE key_hash = @p2 AND tenant_id = @p3`, to, signalIdempotencyHash(idempotencyKey), s.tenantID); err != nil {
			return SignalReceipt{}, fmt.Errorf("deliver signal: record the key against the run that holds the signal: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return SignalReceipt{}, err
	}
	// id is the signal row's surrogate key on the run that holds it, which a later PollSignal returns and the audit join uses (design row 7). It is set only here, after the commit, so a
	// rolled-back attempt can never leave its id in the closure's receipt.
	r := receiptFor(workflowID, to)
	r.SignalID = id
	return r, nil
}

// deliverForwardedTx stores a signal on the END of the chain the addressed run belongs to, under the lock that orders it against that run's continue-as-new (cleat#4340). The run's row is taken
// with UPDLOCK, which a transaction holds to its end, so a continue that wants the row waits for this delivery and the carry-over that follows it sees the signal.
func (s *MSSQLStore) deliverForwardedTx(ctx context.Context, tx *sql.Tx, workflowID, hint, signalName, payload, caller string) (string, int64, error) {
	end, err := lockChainEnd(workflowID, hint,
		func(run string) (string, bool, error) {
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WITH (UPDLOCK, ROWLOCK) WHERE id = @p1 AND tenant_id = @p2`, run, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return "", false, nil
			case err != nil:
				return "", false, fmt.Errorf("deliver signal: lock the run: %w", err)
			}
			return status, true, nil
		},
		func(run string) (string, error) {
			return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE continued_from = @p1 AND tenant_id = @p2`, run, s.tenantID))
		})
	if err != nil {
		return "", 0, err
	}
	id, err := s.deliverSignalTx(ctx, tx, end, signalName, payload, caller)
	if err != nil {
		return "", 0, refusalFor(err, workflowID, end)
	}
	return end, id, nil
}

// deliverSignalTx inserts one delivery and returns its surrogate key (workflow_signals.id), which the delivery's receipt carries for the audit join. caller is the row's caller document's
// text, or "" for no caller (a NULL column).
func (s *MSSQLStore) deliverSignalTx(ctx context.Context, tx *sql.Tx, workflowID, signalName, payload, caller string) (int64, error) {

	// A plain INSERT, and it is worth saying what it replaced because the
	// replaced statement was the subtlest tenant bug in this file.
	//
	// This was a MERGE, for upsert semantics, and IMPROVEMENT-PLAN 3.215
	// removed the upsert: a second signal of the same name overwrote the
	// first's payload with no error. With no MATCHED branch there is no
	// UPDATE, so the cross-tenant hazard that made `target.tenant_id = @p4`
	// load-bearing in the ON clause is gone with it -- a caller holding
	// another tenant's workflow id can no longer overwrite that workflow's
	// pending payload, because nothing overwrites anything. tenant_id is still
	// in the column list, scoping the row this call creates, and the wake below
	// is still scoped explicitly.
	//
	// The blind spot that hid the original defect is still worth remembering:
	// an audit asking whether `tenant_id` appears anywhere in the statement
	// answered yes, off the INSERT column list, which says nothing about the
	// row a MERGE MATCHES. That is why the gate 3.86 describes needs a
	// position-aware check rather than a substring one.
	//
	// Gated on EXISTS rather than a plain VALUES INSERT -- cleat#2218.
	// workflow_signals carries fk_signals_workflow, a real FK to
	// workflow_instances(id), so a NONEXISTENT workflowID threw instead of
	// writing an orphan row, while a workflowID that exists under a
	// DIFFERENT tenant satisfied the FK and wrote one silently -- an
	// existence oracle by error-versus-nil, reachable over HTTP through
	// webhookingest's processed flag. "Foreign tenant" and "does not exist"
	// now take the identical path: the EXISTS is false either way, nothing
	// is written.
	//
	// A zero-row insert must be loud, not silent. It used to be detected
	// through RowsAffected()==0, which returned ErrWorkflowNotFound rather
	// than nil -- cleat#2227. It is detected now through sql.ErrNoRows from the
	// OUTPUT INSERTED.id this statement reads back (the SignalID the audit
	// join uses, design row 7), and reports the same error for the same
	// reason. See the identical comment on PostgresStore's deliverSignalTx
	// (engine/store_signals.go): it is loud again without reopening the
	// oracle, because "foreign tenant" and "does not exist" still cannot be
	// told apart here.
	//
	// The EXISTS predicate itself is a plain, non-locking read -- it takes no
	// share lock on the workflow_instances row it checks, under RCSI. So a
	// hard delete of the target, in the caller's own tenant, racing this
	// signal can commit in the gap between the EXISTS check and this INSERT's
	// own FK enforcement: the predicate was true when read, the row is gone
	// by the time fk_signals_workflow is checked, and the INSERT fails with
	// an FK violation instead of sql.ErrNoRows. isMSSQLSignalsWorkflowFKViolation
	// catches that shape and reports it the same way -- see its own doc
	// comment for why the race exists and who depends on the two being
	// indistinguishable.
	//
	// OUTPUT INSERTED.id rather than SCOPE_IDENTITY(): the latter is a second
	// statement and therefore a different scope. A bare OUTPUT is sound here
	// because neither request table carries a trigger. The form is the one
	// engine/mssql_consume_signal_unknown_outcome_test.go:194 already runs
	// against this exact table.
	var id int64
	err := tx.QueryRowContext(ctx, `
		INSERT INTO workflow_signals (workflow_id, signal_name, payload, tenant_id, caller)
		OUTPUT INSERTED.id
		SELECT @p1, @p2, @p3, @p4, @p5
		WHERE EXISTS (SELECT 1 FROM workflow_instances WHERE id = @p1 AND tenant_id = @p4 AND status NOT IN ('done', 'cancelled'))
	`, workflowID, signalName, encodeJSONPayload(payload), s.tenantID, nullStr(caller)).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Nothing was written: no run of this tenant by this id, or a SETTLED one (cleat#4340). See signalRefusal.
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`, workflowID, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return 0, ErrWorkflowNotFound
			case err != nil:
				return 0, fmt.Errorf("deliver signal: classify refusal: %w", err)
			}
			return 0, signalRefusal(workflowID, status, true)
		}
		if isMSSQLSignalsWorkflowFKViolation(err) {
			return 0, ErrWorkflowNotFound
		}
		return 0, err
	}

	// Scoped for the same reason as the INSERT above: without it, delivering
	// a signal to an id belonging to another tenant woke that tenant's
	// workflow.
	//
	// No RowsAffected check here, and that is deliberate, not an oversight:
	// this UPDATE only runs once the INSERT above has already proven the
	// EXISTS predicate true, under this same tenant, in this same
	// transaction, so the explicit "AND tenant_id = @p2" is a second,
	// redundant guard -- the row cannot have gone missing between the two
	// statements
	// (mssql_admin_login_control_plane_tenant_test.go's DeliverSignal,
	// DeliverSignalWake, and DeliverSignalNonexistentID cases;
	// IMPROVEMENT-PLAN 3.86/3.215; cleat#2218, cleat#2227). cleat#2209's
	// actual defect was that SignalWorkflow ran on a store scoped to the
	// WRONG tenant for a REAL, correctly-owned target -- scopeToTenant
	// (cmd/cleat-worker/main.go, signalPluginWorkflow) is what fixes that,
	// by ensuring this UPDATE runs under the target's own tenant, where it
	// matches. Erroring on RowsAffected()==0 HERE, on the UPDATE, was tried
	// and reverted (cleat#2207) after it broke the harmless-orphan-write
	// half of this contract in CI: the INSERT was ungated back then, so a
	// foreign id still wrote an orphan row under the caller's own tenant
	// before this UPDATE ran, and erroring here landed on top of a write
	// that had already happened. That revert is still correct, and is not
	// the case cleat#2227 revisits: cleat#2218 already gates the INSERT
	// above on its own EXISTS predicate, so cleat#2227's zero-row check on
	// THAT statement (RowsAffected()==0 then; sql.ErrNoRows from the OUTPUT
	// today), not this UPDATE, means nothing was written at all -- an
	// all-or-nothing failure, not one layered on a completed write.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET signal_seq = signal_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN SYSUTCDATETIME() ELSE next_wake_at END
		WHERE id = @p1 AND tenant_id = @p2
	`, workflowID, s.tenantID); err != nil {
		return 0, err
	}
	return id, nil
}

// PollSignal returns the oldest unconsumed delivery with this name, without
// consuming it. ConsumeSignal removes it by id once the caller's
// signal_received event is durable.
func (s *MSSQLStore) PollSignal(ctx context.Context, workflowID, signalName string) (SignalDelivery, bool, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return SignalDelivery{}, false, fmt.Errorf("poll signal: begin: %w", err)
	}
	defer tx.Rollback()

	var id int64
	var payload string
	var deliveredAt time.Time
	// ISNULL rather than a NULL scan target: it never returns NULL, so a plain string is sound, and a row with no caller reads "" exactly as the field's contract says.
	var caller string
	err = tx.QueryRowContext(ctx, `
		SELECT TOP 1 id, payload, delivered_at, ISNULL(caller, N'') FROM workflow_signals
		WHERE workflow_id = @p1 AND signal_name = @p2 AND tenant_id = @p3
		ORDER BY id
	`, workflowID, signalName, s.tenantID).Scan(&id, &payload, &deliveredAt, &caller)
	if errors.Is(err, sql.ErrNoRows) {
		return SignalDelivery{}, false, nil
	}
	if err != nil {
		return SignalDelivery{}, false, fmt.Errorf("poll signal: %w", err)
	}
	return SignalDelivery{
		ID:            id,
		Payload:       decodeJSONPayload(payload),
		Caller:        caller,
		DeliveredAtMs: deliveredAt.UnixMilli(),
	}, true, nil
}

func (s *MSSQLStore) PollCancellation(ctx context.Context, workflowID string) (bool, string, error) {
	return s.CheckCancellation(ctx, workflowID)
}

// GetAllowedSignalCallers is a plain s.db query on every other dialect, but
// on MSSQL beginTxWithContext, not s.db.QueryRowContext -- matching
// DeliverSignal, ListVersions and GetWorkflowByID (cleat#2187, cleat#2204).
// This is the --require-signal-auth check (cleat#2209): a plain query here
// would run under the pool's ambient, connect-time SESSION_CONTEXT rather
// than a WithTenant copy's own tenantID, so a re-scoped store's auth check
// would read the WRONG workflow's allowed_signals -- either denying a
// legitimate caller or, if the two tenants' rows happen to differ some
// other way, approving on the wrong evidence.
//
// Returns nil, with no error, when the workflow exists but allowed_signals
// is NULL or empty (deny-all semantics). Returns ErrWorkflowNotFound when no
// workflow with this id is visible to the calling store's tenant -- see that
// error's doc comment (engine/store_signals.go).
func (s *MSSQLStore) GetAllowedSignalCallers(ctx context.Context, workflowID string) ([]string, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get allowed signal callers: begin: %w", err)
	}
	defer tx.Rollback()

	var raw sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT allowed_signals FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`,
		workflowID, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrWorkflowNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get allowed signal callers: %w", err)
	}
	if !raw.Valid || raw.String == "" || raw.String == "null" {
		return nil, nil
	}
	var callers []string
	if err := json.Unmarshal([]byte(raw.String), &callers); err != nil {
		return nil, fmt.Errorf("get allowed signal callers: parse: %w", err)
	}
	return callers, nil
}

// SetAllowedSignalCallers replaces the allowed_signals list for a workflow.
// See PostgresStore.SetAllowedSignalCallers. IMPROVEMENT-PLAN 3.15.
//
// In a transaction with setSessionContext, matching every other MSSQL write
// path (mssql_lifecycle.go, mssql_events.go, and PollAndClaimSignal below).
// SQL Server's RLS predicates read SESSION_CONTEXT, and the connector's
// per-connection setting does not survive the connection being recycled --
// IMPROVEMENT-PLAN 2.71.
//
// Stated as consistency rather than as a proven requirement, because it was
// falsified and it is not one at this suite's granularity: removing this call
// leaves every test in allowed_signals_writer_test.go green. Within a single
// test the connector's setting is still in force, so nothing returns the
// connection to the pool between the setup and the write, which is the only
// moment 2.71 is about. Keeping the call is still right -- production recycles
// connections constantly and the failure mode there is an UPDATE the policy
// filters to zero rows, which this method reports as ErrWorkflowNotFound, a
// missing workflow that is not missing. What would be wrong is claiming a test
// covers it.
func (s *MSSQLStore) SetAllowedSignalCallers(ctx context.Context, workflowID string, callers []string) error {
	return withRollbackGuaranteedRetry(ctx, "set allowed signal callers", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.setAllowedSignalCallersOnce(ctx, workflowID, callers)
	})
}

func (s *MSSQLStore) setAllowedSignalCallersOnce(ctx context.Context, workflowID string, callers []string) error {
	encoded, err := encodeAllowedSignals(callers)
	if err != nil {
		return fmt.Errorf("set allowed signal callers: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set allowed signal callers: begin: %w", err)
	}
	defer tx.Rollback()

	if err := s.setSessionContext(tx); err != nil {
		return fmt.Errorf("set allowed signal callers: session context: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE workflow_instances SET allowed_signals = @p1 WHERE id = @p2 AND tenant_id = @p3`,
		encoded, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("set allowed signal callers: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set allowed signal callers: rows affected: %w", err)
	}
	if n == 0 {
		return ErrWorkflowNotFound
	}
	return tx.Commit()
}

// ConsumeSignal removes one delivery by id and bumps signal_consumed_seq
// (finalize wakes a segment that CONSUMED something and still has rows
// waiting, because a segment that consumed once can consume again --
// progress is what separates a burst worth draining from an unrelated
// pending signal that would spin, cleat#953).
//
// Both statements run in one transaction, retried only on an error SQL
// Server guarantees rolled back (withRollbackGuaranteedRetry). cleat#2758:
// this method used to run the DELETE and the UPDATE as two separate,
// untransacted statements under mssqlRetry, reasoning that the DELETE alone
// is atomic and idempotent so it needed neither. True in isolation, and
// beside the point: mssqlRetry retries the WHOLE closure, including on
// errors whose outcome is unknown (a dropped connection after the DELETE
// committed but before the UPDATE ran), and a retry of that closure reruns
// the now-harmless no-op DELETE alongside a second, real increment of
// signal_consumed_seq -- one physical consumption counted twice. A
// transaction removes the partial-progress state a retry could observe: if
// anything fails, nothing commits, and a retried attempt starts from the row
// still present and the counter unchanged.
func (s *MSSQLStore) ConsumeSignal(ctx context.Context, workflowID string, id int64) error {
	return withRollbackGuaranteedRetry(ctx, "consume signal", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.consumeSignalOnce(ctx, workflowID, id)
	})
}

func (s *MSSQLStore) consumeSignalOnce(ctx context.Context, workflowID string, id int64) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("consume signal: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM workflow_signals
		WHERE id = @p1 AND workflow_id = @p2 AND tenant_id = @p3
	`, id, workflowID, s.tenantID); err != nil {
		return fmt.Errorf("consume signal: delete: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances SET signal_consumed_seq = signal_consumed_seq + 1
		WHERE id = @p1 AND tenant_id = @p2
	`, workflowID, s.tenantID); err != nil {
		return fmt.Errorf("consume signal: bump consumed seq: %w", err)
	}
	return tx.Commit()
}

func (s *MSSQLStore) StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error) {
	runID := uuid.New().String()
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return "", fmt.Errorf("start child workflow: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, priority, tenant_id)
		VALUES (@p1, @p2,
		        CASE WHEN @p5 > 0 THEN @p5 ELSE (SELECT MAX(version) FROM workflow_defs WHERE name = @p2 AND disabled_at IS NULL AND tenant_id = @p8) END,
		        'ready', @p3, @p4,
		        ISNULL(NULLIF(@p6, ''), 'ABANDON'),
		        ISNULL((SELECT task_queue FROM workflow_instances WHERE id = @p4), 'default'), @p7, @p8)
	`, runID, defName, inputJSON, parentID, defVersion, parentClosePolicy, priority, s.tenantID)
	if err != nil {
		return "", fmt.Errorf("start child workflow: %w", err)
	}
	return runID, tx.Commit()
}

func (s *MSSQLStore) StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (string, error) {
	if childID == "" {
		childID = uuid.New().String()
	}

	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: begin tx: %w", err)
	}
	defer tx.Rollback()

	// 1. INSERT child workflow instance.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, parent_workflow_id, parent_close_policy, task_queue, priority, tenant_id)
		VALUES (@p1, @p2,
		        CASE WHEN @p5 > 0 THEN @p5 ELSE (SELECT MAX(version) FROM workflow_defs WHERE name = @p2 AND disabled_at IS NULL AND tenant_id = @p8) END,
		        'ready', @p3, @p4,
		        ISNULL(NULLIF(@p6, ''), 'ABANDON'),
		        ISNULL((SELECT task_queue FROM workflow_instances WHERE id = @p4), 'default'), @p7, @p8)
	`, childID, defName, inputJSON, parentID, defVersion, parentClosePolicy, priority, s.tenantID)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: insert child: %w", err)
	}

	// 2. INSERT child_workflow event into parent's event_history.
	event.RunID = childID
	// previousStoredChecksum, not a hand-rolled read: it runs on tx (so it sees
	// this transaction and carries its RLS/tenant context), qualifies by
	// tenant_id, and distinguishes "no predecessor" from a failed read. The
	// copy that used to be here ran on s.db -- the raw pool, no RLS context --
	// and discarded the error, so under a non-superuser role it silently
	// checksummed against an empty predecessor and broke the chain.
	prevCS, err := s.previousStoredChecksum(ctx, tx, parentID, event.Step)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: previous checksum: %w", err)
	}
	checksum := computeEventChecksum(event, prevCS)

	// The same encoder every other event_history writer calls (cleat#2328;
	// see PostgresStore.StartChildWorkflowAtomic). MSSQL does not support
	// encryption at rest: WithEncryption refuses to enable it (cleat#3906),
	// so s.encryptSensitivePayloads is false here and this is a no-op
	// transform. Routing through it anyway means there is exactly one place
	// that builds the payload column and the payload_encoding column, rather
	// than a second hand-rolled copy that would need to be found again if
	// MSSQL ever gains encryption.
	// The checksum above is computed BEFORE this call, over the plaintext
	// event, for the same reason encodeEventForStorage's doc gives: it must
	// match what VerifyWorkflowEvents recomputes from the decrypted record.
	stored, err := encodeEventForStorage(event, s.encryption, s.encryptSensitivePayloads, tenantForAAD(s.tenantID))
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: encode event: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO event_history (workflow_id, step, event_type, child_name, child_input, run_id, created_at, checksum, tenant_id, payload, payload_encoding)
		SELECT @p1, @p2, @p3, @p4, @p5, @p6, @p7, @p8, @p9, @p10, @p11
		WHERE NOT EXISTS (
			-- tenant_id added -- cleat#2059: event_history's clustered key
			-- realigns to (tenant_id, workflow_id, step), so a predicate
			-- naming only workflow_id/step would lose its seek path. @p9
			-- is s.tenantID, already bound below.
			--
			-- NOT caught by TestMSSQLTenantScopedTablesAreQueriedWithATenantPredicate
			-- if removed, despite comparing directly to a parameter -- that
			-- guard's static scan does not descend into a nested subquery
			-- (this WHERE NOT EXISTS) the way it does a MERGE's own ON
			-- clause (confirmed by cleat-review; cleat#3289 tracks widening
			-- it to recognize this shape). The predicate is here for the
			-- seek-path reason above, not because any guard enforces it.
			SELECT 1 FROM event_history WHERE workflow_id = @p1 AND step = @p2 AND tenant_id = @p9
		)
	`, parentID, event.Step, string(event.EventType),
		nullStr(event.ChildName), nullStr(stored.ChildInput), nullStr(childID),
		time.UnixMilli(event.TimestampMs), checksum, s.tenantID, stored.Payload, stored.Encoding)
	if err != nil {
		return "", fmt.Errorf("start child workflow atomic: insert event: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("start child workflow atomic: commit: %w", err)
	}
	return childID, nil
}

// GetChildResult reports what a child workflow left behind -- see the
// ChildWorkflowStore interface. The returned error is a STORE error; a child
// that ran and failed is a successful call with Failed set (cleat#1115).
func (s *MSSQLStore) GetChildResult(ctx context.Context, runID string) (ChildOutcome, error) {
	// Resolve the chain first -- see PostgresStore.GetChildResult for why: a
	// child that continued as new leaves its first run 'done' with an empty
	// result, and that is the run the parent holds the id of (cleat#955). And
	// ask for a successor again after the row is read (cleat#4069).
	return readChildOutcomeFollowingTheChain(ctx, runID, s.successorOfRun, s.readChildOutcome)
}

// readChildOutcome reads ONE run's row and says what it settled as. It does not follow the chain.
func (s *MSSQLStore) readChildOutcome(ctx context.Context, runID string) (ChildOutcome, error) {
	var result string
	var status string
	var errMsg sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT ISNULL(result, '{}'), status, error_msg FROM workflow_instances WHERE id = @p1
	`, runID).Scan(&result, &status, &errMsg)
	if errors.Is(err, sql.ErrNoRows) {
		return ChildOutcome{}, nil
	}
	if err != nil {
		return ChildOutcome{}, fmt.Errorf("get child result: %w", err)
	}
	// See PostgresStore.GetChildResult (store_children.go) for why this
	// derives from childOutcomeForSettledStatus rather than its own
	// "failed"/"dead_lettered"/"done" literals -- cleat#1213 and cleat#1974
	// are both a hand-written terminal-status list here falling behind the
	// one settledStatusList spells.
	outcome, _ := childOutcomeForSettledStatus(status, result, errMsg)
	return outcome, nil
}

// GetChildCount returns the number of ACTIVE child workflows for the given
// parent -- the number engine/children.go compares against maxQuotaChildren
// before allowing another child to be created.
//
// All four settled statuses are excluded, and 'terminated' was missing from
// that list until cleat#1153 groundwork: a terminated child went on holding its
// parent's quota permanently, so a parent that spawned and disposed of children
// in a loop eventually could not spawn at all. All three dialects had the same
// omission, independently hand-written.
//
// 'terminating' is deliberately NOT excluded. A child mid-shutdown is running
// its defer phase and can still do work, so it should still occupy a quota
// slot; it is released by the terminal write that follows. That is the "settled"
// question rather than the "can no longer run guest code" question -- see
// engine/status_vocabulary.go, which keeps the two apart, and
// engine/one_definition_of_settled_test.go, which fails if this list drifts
// from the canonical set again.
func (s *MSSQLStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("get child count for %s: begin: %w", parentWorkflowID, err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE parent_workflow_id = @p1 AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
	`, parentWorkflowID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get child count for %s: %w", parentWorkflowID, err)
	}
	return count, tx.Commit()
}

// OriginalChildRunIDs implements WorkflowStore. See the interface for why
// continued runs are excluded.
func (s *MSSQLStore) OriginalChildRunIDs(ctx context.Context, parentWorkflowID string) ([]string, error) {
	// BOTH a tenant-scoped transaction AND an explicit tenant predicate, and
	// the predicate is the load-bearing half here.
	//
	// dbo.fn_tenant_filter has no bypass at all by default -- since cleat#1541
	// the shipped predicate checks SESSION_CONTEXT('tenant_id') and nothing
	// else, so even a dbo.cleat_admin connection is filtered unless a
	// deployment has separately applied the optional
	// migrations/mssql/optional/cross_tenant_claim.sql. So on this dialect the
	// WHERE clause is the whole of the isolation, not defence in depth behind
	// it. Written without the predicate first and caught by
	// TestMSSQLTenantScopedTablesAreQueriedWithATenantPredicate.
	//
	// The transaction still matters for the single-tenant deployments where the
	// policy IS on: a filter predicate exempts nobody, so a read with no
	// session context returns zero rows rather than erroring, and an orphan
	// check that silently sees nothing reports every parent as clean.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("original child run ids for %s: begin: %w", parentWorkflowID, err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id FROM workflow_instances
		WHERE parent_workflow_id = @p1 AND continued_from IS NULL AND tenant_id = @p2
	`, parentWorkflowID, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("original child run ids for %s: %w", parentWorkflowID, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("original child run ids for %s: scan: %w", parentWorkflowID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("original child run ids for %s: %w", parentWorkflowID, err)
	}
	return ids, tx.Commit()
}

func (s *MSSQLStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("create promise: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_promises (workflow_id, promise_name, promise_id, tenant_id)
		VALUES (@p1, @p2, @p3, @p4)
	`, workflowID, promiseName, promiseID, s.tenantID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MSSQLStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("resolve promise %s: begin: %w", promiseID, err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_promises
		SET status = 'resolved', result = @p2, resolved_at = SYSUTCDATETIME()
		WHERE promise_id = @p1 AND tenant_id = @p3 AND status = 'pending'
	`, promiseID, result, s.tenantID)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return s.refuseSettle(ctx, tx, "resolve promise", promiseID, "resolved", result)
	}
	// promise_seq bump, the same shape DeliverSignal uses for signal_seq
	// (cleat#953) -- see engine/store_promises.go's ResolvePromise for the
	// full rationale (cleat#3171).
	// The wake's error is RETURNED, as PostgreSQL's is: ignoring it let a wake that lost a deadlock abort the transaction while this method went on to Commit (cleat#4611, found
	// reviewing the same pattern in SettleUpdateOutcome).
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN SYSUTCDATETIME() ELSE next_wake_at END
		WHERE id = (SELECT workflow_id FROM workflow_promises
		            WHERE promise_id = @p1 AND tenant_id = @p2)
	`, promiseID, s.tenantID); err != nil {
		return fmt.Errorf("waking the workflow after settling promise %s: %w", promiseID, err)
	}
	return tx.Commit()
}

func (s *MSSQLStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("reject promise %s: begin: %w", promiseID, err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_promises
		SET status = 'rejected', error_msg = @p2, resolved_at = SYSUTCDATETIME()
		WHERE promise_id = @p1 AND tenant_id = @p3 AND status = 'pending'
	`, promiseID, errMsg, s.tenantID)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return s.refuseSettle(ctx, tx, "reject promise", promiseID, "rejected", errMsg)
	}
	// promise_seq bump: see ResolvePromise's comment above (cleat#3171).
	// The wake's error is RETURNED, as PostgreSQL's is: ignoring it let a wake that lost a deadlock abort the transaction while this method went on to Commit (cleat#4611, found
	// reviewing the same pattern in SettleUpdateOutcome).
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN SYSUTCDATETIME() ELSE next_wake_at END
		WHERE id = (SELECT workflow_id FROM workflow_promises
		            WHERE promise_id = @p1 AND tenant_id = @p2)
	`, promiseID, s.tenantID); err != nil {
		return fmt.Errorf("waking the workflow after settling promise %s: %w", promiseID, err)
	}
	return tx.Commit()
}

// refuseSettle answers a guarded settle that changed no row with ONE read in the same transaction, whose WHERE clause is the UPDATE's own minus the status predicate
// (cleat#4662). `result` holds the caller's text as given, so it is compared as a JSON value, not as bytes.
func (s *MSSQLStore) refuseSettle(ctx context.Context, tx *sql.Tx, what, promiseID, wantStatus, wantValue string) error {
	var status, result, errMsg string
	err := tx.QueryRowContext(ctx, `
		SELECT ISNULL(status, 'pending'), ISNULL(result, ''), ISNULL(error_msg, '')
		FROM workflow_promises
		WHERE promise_id = @p1 AND tenant_id = @p2
	`, promiseID, s.tenantID).Scan(&status, &result, &errMsg)
	if errors.Is(err, sql.ErrNoRows) {
		return settleRefusal(what, promiseID, false, "", "", wantStatus, wantValue)
	}
	if err != nil {
		return fmt.Errorf("%s %s: reading the promise that was not updated: %w", what, promiseID, err)
	}
	stored := result
	if status == "rejected" {
		stored = errMsg
	}
	return settleRefusal(what, promiseID, true, status, stored, wantStatus, wantValue)
}

func (s *MSSQLStore) GetPromise(ctx context.Context, workflowID, promiseID string) (string, string, string, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("get promise: begin: %w", err)
	}
	defer tx.Rollback()

	var status, result, errMsg string
	err = tx.QueryRowContext(ctx, `
		SELECT ISNULL(status, 'pending'), ISNULL(result, ''), ISNULL(error_msg, '')
		FROM workflow_promises
		WHERE workflow_id = @p1 AND promise_id = @p2 AND tenant_id = @p3
	`, workflowID, promiseID, s.tenantID).Scan(&status, &result, &errMsg)
	if errors.Is(err, sql.ErrNoRows) {
		return "pending", "", "", nil
	}
	if err != nil {
		return "", "", "", fmt.Errorf("get promise: %w", err)
	}
	return status, result, errMsg, nil
}

func (s *MSSQLStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list promises: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT promise_id, promise_name, status, ISNULL(result, ''), ISNULL(error_msg, ''), created_at, resolved_at
		FROM workflow_promises
		WHERE workflow_id = @p1 AND tenant_id = @p2
		ORDER BY created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var promises []PromiseInfo
	for rows.Next() {
		var p PromiseInfo
		var resolvedAt sql.NullTime
		if err := rows.Scan(&p.PromiseID, &p.PromiseName, &p.Status, &p.Result, &p.ErrorMsg,
			&p.CreatedAt, &resolvedAt); err != nil {
			return nil, err
		}
		if resolvedAt.Valid {
			p.ResolvedAt = &resolvedAt.Time
		}
		promises = append(promises, p)
	}
	return promises, rows.Err()
}

func (s *MSSQLStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	_, err := s.CreateUpdateRequestWithCaller(ctx, workflowID, updateName, payload, promiseID, "")
	return err
}

// CreateUpdateRequestWithCaller implements CallerRecordingStore: CreateUpdateRequest plus the caller, and it returns the request id the store made (for the audit join, design row 7).
// caller is the row's caller document's text, or "" for no caller (a NULL column).
func (s *MSSQLStore) CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (string, error) {
	requestID, err := newUpdateRequestID()
	if err != nil {
		return "", err
	}

	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return "", fmt.Errorf("create update request: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload, promise_id, status, tenant_id, caller)
		VALUES (@p1, @p2, @p3, @p4, @p5, 'pending', @p6, @p7)
	`, workflowID, requestID, updateName, encodeJSONPayload(payload), promiseID, s.tenantID, nullStr(caller))
	if err != nil {
		return "", err
	}

	// Wake the workflow, exactly as DeliverSignal does, with the same
	// promise_seq bump ResolvePromise/RejectPromise use (cleat#3171).
	//
	// Not optional: an update is delivered at a DISPATCH POINT in the guest,
	// and a suspended workflow reaches no dispatch point. Without this the
	// request sits pending until something else happens to wake the workflow --
	// which for a workflow waiting on a signal or a long sleep may be never.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN SYSUTCDATETIME() ELSE next_wake_at END
		WHERE id = @p1 AND tenant_id = @p2
	`, workflowID, s.tenantID); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return requestID, nil
}

func (s *MSSQLStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("get pending update requests: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT workflow_id, ISNULL(request_id, update_name), update_name, payload, ISNULL(promise_id, ''), status,
		       ISNULL(result, ''), ISNULL(error_msg, ''), created_at, ISNULL(caller, N'')
		FROM workflow_update_requests
		WHERE workflow_id = @p1 AND tenant_id = @p2 AND status = 'pending'
		ORDER BY created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var requests []UpdateRequestInfo
	for rows.Next() {
		var req UpdateRequestInfo
		if err := rows.Scan(&req.WorkflowID, &req.RequestID, &req.UpdateName, &req.Payload, &req.PromiseID,
			&req.Status, &req.Result, &req.ErrorMsg, &req.CreatedAt, &req.Caller); err != nil {
			return nil, err
		}
		req.Payload = decodeJSONPayload(req.Payload)
		// cleat#3929: a result is JSON text, compacted on every dialect; SQL
		// Server was the only reader that handed back the caller's spacing.
		req.Result = compactJSONString(req.Result)
		requests = append(requests, req)
	}
	return requests, rows.Err()
}

func (s *MSSQLStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("complete update request: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = @p3, error_msg = @p4, completed_at = SYSUTCDATETIME()
		WHERE workflow_id = @p1 AND request_id = @p2 AND tenant_id = @p5 AND status = 'pending'
	`, workflowID, requestID, jsonOrNull(result), errMsg, s.tenantID); err != nil {
		return err
	}
	return tx.Commit()
}

// splitTTLForDateAdd splits a TTL into whole days, whole seconds and microseconds, each of which fits the int argument of one DATEADD (cleat#4632).
//
// DATEADD's second argument is an int. The seconds-and-microseconds form this replaced overflowed past 2^31 seconds, about 68 years, with "Arithmetic overflow error
// converting expression to data type int (8115)", and a guest can ask for a lock of up to 100 years (engine/locking.go clamps there, maxGuestWaitMs). Days reach about 5.8 million
// before they overflow, and a time.Duration tops out near 292 years, which is about 106,000 days, so every TTL a caller can hold fits.
//
// Go's / and % truncate toward zero, so days*86400s + seconds + micros reconstructs the TTL exactly for either sign, and DATEADD takes a negative offset in all three calls: the
// same property splitMillisecondOffset relies on.
func splitTTLForDateAdd(ttl time.Duration) (days, seconds, micros int) {
	const day = 24 * time.Hour
	days = int(ttl / day)
	rest := ttl % day
	seconds = int(rest / time.Second)
	micros = int((rest % time.Second).Microseconds())
	return days, seconds, micros
}

func (s *MSSQLStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: begin: %w", err)
	}
	defer tx.Rollback()

	acquired, err := s.acquireConcurrencyKeyInTx(ctx, tx, key, workflowID, ttl)
	if err != nil {
		return false, err
	}
	return acquired, tx.Commit()
}

// acquireConcurrencyKeyInTx is AcquireConcurrencyKey's body on a transaction the caller owns (cleat#1985): delete this key's expired row, then
// insert unless a live one exists. It does not commit.
func (s *MSSQLStore) acquireConcurrencyKeyInTx(ctx context.Context, tx *sql.Tx, key, workflowID string, ttl time.Duration) (bool, error) {
	keyHash := sha256.Sum256([]byte(key))
	ttlDays, ttlSeconds, ttlMicros := splitTTLForDateAdd(ttl)

	// Release expired keys for this tenant during acquisition.
	_, err := tx.ExecContext(ctx, `
		DELETE FROM concurrency_keys WHERE key_hash = @p1 AND expires_at < SYSUTCDATETIME() AND tenant_id = @p2
	`, keyHash[:], s.tenantID)
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: cleanup expired: %w", err)
	}

	// Try to insert with a unique constraint.
	//
	// acquired_at and expires_at are both stamped from the SAME clock read --
	// n.now_val below -- rather than acquired_at falling back to its column
	// DEFAULT SYSUTCDATETIME(). The column default is a separate expression,
	// evaluated in a different context than the SELECT list -- SQL Server
	// does not guarantee the two see the same instant the way Postgres's
	// now() (transaction-constant) or MySQL's NOW() (statement-constant) do.
	// cleat#2119: that gap showed up as expires_at - acquired_at landing
	// ~4ms short of the requested TTL, intermittently, independent of TTL
	// magnitude.
	//
	// n is a derived table computing SYSUTCDATETIME() ONCE, not a preceding
	// DECLARE statement -- a DECLARE ... = assignment sets @@ROWCOUNT to 1
	// (confirmed directly: `DECLARE @x = ...; SELECT @@ROWCOUNT` returns 1),
	// which made go-mssqldb's Result.RowsAffected() below report 1 even when
	// the WHERE NOT EXISTS excluded the row, so a second acquire of an
	// already-held key returned "acquired" -- verified this broke
	// TestAcquireConcurrencyKeyIsNeverReentrant and
	// TestTwoTenantsCanHoldTheSameConcurrencyKey before being caught. A
	// derived table has no such side effect: it is part of the single INSERT
	// statement, so @@ROWCOUNT (and RowsAffected()) reports only the INSERT's
	// own row count, exactly as before this change.
	result, err := tx.ExecContext(ctx, `
		INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, acquired_at, expires_at, tenant_id)
		SELECT @p1, @p2, @p3, n.now_val, DATEADD(MICROSECOND, @p6, DATEADD(SECOND, @p4, DATEADD(DAY, @p7, n.now_val))), @p5
		FROM (SELECT SYSUTCDATETIME() AS now_val) AS n
		WHERE NOT EXISTS (
			SELECT 1 FROM concurrency_keys
			 WHERE key_hash = @p1 AND tenant_id = @p5 AND expires_at > n.now_val
		)
	`, keyHash[:], key, workflowID, ttlSeconds, s.tenantID, ttlMicros, ttlDays)
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: %w", err)
	}
	n, _ := result.RowsAffected()
	return n > 0, nil
}

func (s *MSSQLStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	keyHash := sha256.Sum256([]byte(key))
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return false, fmt.Errorf("release concurrency key: begin: %w", err)
	}
	defer tx.Rollback()

	// workflow_id, not just tenant_id -- see PostgresStore.ReleaseConcurrencyKey
	// and cleat#1188. All three dialects carried the same omission.
	res, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE key_hash = @p1 AND workflow_id = @p2 AND tenant_id = @p3`, keyHash[:], workflowID, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("release concurrency key: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, tx.Commit()
}

// ReapExpiredConcurrencyKeys deletes every concurrency key and queue holder
// whose run is no longer live for the current tenant, plus every expired
// queue rate token. Returns the number of rows deleted (keys plus queue
// holders plus queue rate tokens).
//
// cleat#1965: a row is freed the moment its run goes terminal -- or is
// missing outright, e.g. pruned by retention after a failed release -- not
// on a fixed clock. `expires_at <= SYSUTCDATETIME()` is kept as a backstop
// alongside the run-state check, for whatever that join misses; see
// claimedKeyTTL's own comment for why it no longer decides validity alone.
func (s *MSSQLStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: begin: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		DELETE ck
		FROM concurrency_keys ck
		WHERE ck.tenant_id = @p1
		  AND (
		    ck.expires_at <= SYSUTCDATETIME()
		    OR NOT EXISTS (SELECT 1 FROM workflow_instances wi
		                     WHERE wi.id = ck.workflow_id AND wi.tenant_id = ck.tenant_id
		                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: %w", err)
	}
	n, _ := result.RowsAffected()

	// A worker that dies holding a registered-queue claim, or whose release
	// failed, leaves a queue_holders row behind; the same run-state rule frees
	// it, with the same time-based backstop.
	hresult, err := tx.ExecContext(ctx, `
		DELETE qh
		FROM queue_holders qh
		WHERE qh.tenant_id = @p1
		  AND (
		    qh.expires_at <= SYSUTCDATETIME()
		    OR NOT EXISTS (SELECT 1 FROM workflow_instances wi
		                     WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
		                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: queue holders: %w", err)
	}
	hn, _ := hresult.RowsAffected()

	// cleat#1918. A rate token outlives its own usefulness the moment its
	// window closes; reaped for the same reason concurrency_keys and
	// queue_holders are above.
	rresult, err := tx.ExecContext(ctx, `DELETE FROM queue_rate_tokens WHERE expires_at <= SYSUTCDATETIME() AND tenant_id = @p1`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("reap expired concurrency keys: queue rate tokens: %w", err)
	}
	rn, _ := rresult.RowsAffected()
	return n + hn + rn, tx.Commit()
}

func (s *MSSQLStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("get concurrency key count for %s: begin: %w", workflowID, err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM concurrency_keys
		WHERE workflow_id = @p1 AND expires_at > SYSUTCDATETIME() AND tenant_id = @p2
	`, workflowID, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get concurrency key count for %s: %w", workflowID, err)
	}
	return count, tx.Commit()
}

// GetChildCompletedAtMs returns the child's completion instant in Unix
// milliseconds. See ChildWorkflowStore and engine/children.go's
// pollChildIsDeterministic. This is the DATABASE clock.
//
// completed_at is DATETIMEOFFSET here. Before #863 three write paths used
// GETDATE() (server-local) and the rest SYSUTCDATETIME() (UTC), both landing
// in a column carrying +00:00 -- so local time was labelled UTC and nothing
// downstream could tell. That is fixed tree-wide (no GETDATE() remains in
// migrations/mssql), which is what makes this comparison viable at all.
func (s *MSSQLStore) GetChildCompletedAtMs(ctx context.Context, runID string) (int64, bool, error) {
	var completedAt sql.NullTime
	// Tenant-scoped explicitly, unlike the sibling GetChildResult, which is
	// allowlisted as scopedByCaller. dbo.fn_tenant_filter is OFF for a
	// dbo.cleat_admin connection -- which is what a multi-tenant deployment
	// uses -- so on MSSQL this predicate is the whole of the isolation. The
	// MySQL implementation already scopes the same query; matching it is
	// cheaper than arguing the caller has done it.
	//
	// beginTxWithContext, not bare s.db -- cleat#2210: the explicit predicate
	// above is not defence in depth on every deployment, only the
	// cleat_admin one, so a single-tenant deployment still needs the correct
	// SESSION_CONTEXT for this to return anything under a WithTenant copy.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("get child completed_at: begin: %w", err)
	}
	defer tx.Rollback()

	err = tx.QueryRowContext(ctx, `
		SELECT completed_at FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2
	`, runID, s.tenantID).Scan(&completedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("get child completed_at: %w", err)
	}
	if !completedAt.Valid {
		return 0, false, nil
	}
	return completedAt.Time.UnixMilli(), true, nil
}

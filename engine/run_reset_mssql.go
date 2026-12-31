package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ResetRun is the SQL Server reset (cleat#1985); the rules it applies are in run_reset.go and the reasoning for each step is on
// PostgresStore.resetRunOnce. SQL Server keeps every run column on workflow_instances, stores payloads in the clear (there is no sealing here),
// and is retried as a whole on a deadlock victim, which is safe because SQL Server guarantees it rolled back (withRollbackGuaranteedRetry).
func (s *MSSQLStore) ResetRun(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	err := withRollbackGuaranteedRetry(ctx, "admin "+adminActionReset, mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		res, err = s.resetRunOnce(ctx, req)
		return err
	})
	return res, err
}

// mssqlTTLAdd is the DATEADD expression for "now plus ttl", with the three offsets bound as the placeholders named (days, seconds, micros), so a
// TTL of any length a caller can hold fits DATEADD's int argument (splitTTLForDateAdd).
func mssqlTTLAdd(days, seconds, micros string) string {
	return "DATEADD(MICROSECOND, " + micros + ", DATEADD(SECOND, " + seconds + ", DATEADD(DAY, " + days + ", SYSUTCDATETIME())))"
}

func (s *MSSQLStore) resetRunOnce(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	id, n := req.WorkflowID, req.Step
	action := adminActionReset

	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return res, fmt.Errorf("admin %s: begin: %w", action, err)
	}
	defer tx.Rollback()

	// Lock and read the run in one statement. UPDLOCK/HOLDLOCK is SQL Server's FOR UPDATE, as adminForceResolveOnce takes it.
	var old resetOldRun
	var concKey, parent, compactionState, pending sql.NullString
	var swept sql.NullTime
	var priority int
	err = tx.QueryRowContext(ctx, `
		SELECT w.status, w.generation, w.pending_terminal_status, w.concurrency_key, w.cancellation_requested, w.cancellation_reason, w.parent_workflow_id,
		       w.task_queue, w.priority,
		       w.run_wasm_instance_timeout_ms, w.run_wasm_wall_clock_ceiling_ms, w.run_host_retry_budget_ms, w.run_max_workflow_duration_ms,
		       w.input, w.def_name, w.def_version, w.compaction_state,
		       w.parent_close_policy, w.history_swept_at
		FROM workflow_instances w WITH (UPDLOCK, HOLDLOCK)
		WHERE w.id = @p1 AND w.tenant_id = @p2
	`, id, s.tenantID).Scan(&old.status, &old.generation, &pending, &concKey, &old.cancelReq, &old.cancelReason, &parent,
		&old.taskQueue, &priority,
		&old.runTimeouts[0], &old.runTimeouts[1], &old.runTimeouts[2], &old.runTimeouts[3],
		&old.sealedInput, &old.defName, &old.defVersion, &compactionState,
		&old.closePolicy, &swept)
	if errors.Is(err, sql.ErrNoRows) {
		return res, adminNotFound(action, id)
	}
	if err != nil {
		return res, fmt.Errorf("admin %s: read: %w", action, err)
	}
	old.priority = priority
	old.concKey, old.parent, old.historySwept, old.pendingTerminal = concKey.String, parent.String, swept.Valid, pending.String
	old.compacted = compactionState.Valid
	res.OldStatus, res.Step = old.status, n

	if err := resetStatusRefusal(id, old.status, old.pendingTerminal); err != nil {
		return res, err
	}
	if old.generation != req.Generation {
		return res, adminGenerationMismatch(action, id, old.generation, req.Generation)
	}
	var successor sql.NullString
	switch err := tx.QueryRowContext(ctx, `SELECT TOP 1 id FROM workflow_instances WHERE continued_from = @p1 AND tenant_id = @p2`, id, s.tenantID).Scan(&successor); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return res, fmt.Errorf("admin %s: read successor: %w", action, err)
	}
	if successor.Valid {
		return res, resetClassified(ErrAdminStateConflict, errResetHasSuccessor,
			"reset: workflow %s already has a successor run %s (it continued as new or was reset); reset that run instead", id, successor.String)
	}
	if old.compacted {
		return res, resetCompactedRefusal(id, resetFirstRetained(func(v string) (string, error) { return v, nil }, compactionState.String))
	}

	history, err := s.readEventHistoryTx(ctx, tx, id)
	if err != nil {
		return res, fmt.Errorf("admin %s: read history: %w", action, err)
	}
	if len(history) == 0 {
		if old.historySwept {
			return res, resetHistoryRemovedRefusal(id)
		}
		return res, resetNoHistoryRefusal(id, old.status)
	}
	stored := map[int]string{}
	rows, err := tx.QueryContext(ctx, `SELECT step, ISNULL(checksum, '') FROM event_history WHERE workflow_id = @p1 AND tenant_id = @p2 AND step < @p3`, id, s.tenantID, n)
	if err != nil {
		return res, fmt.Errorf("admin %s: read checksums: %w", action, err)
	}
	for rows.Next() {
		var step int
		var cs string
		if err := rows.Scan(&step, &cs); err != nil {
			rows.Close()
			return res, fmt.Errorf("admin %s: scan checksum: %w", action, err)
		}
		stored[step] = cs
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return res, err
	}
	rows.Close()
	held, err := checkResetPrefix(id, history, stored, n)
	if err != nil {
		return res, err
	}
	prefix := history[:n]
	res.ReexecutesFrom = resetStepRef(history, n)
	res.DroppedSignals = resetDroppedSignalEvents(history, n)

	// Decide the keys BEFORE any write: a refusal here costs nothing.
	if resetIsMultiShard(ctx) && len(held) > 0 {
		return res, resetClassified(ErrAdminStateConflict, errResetMultiShardKey,
			"reset: workflow %s holds a lock or scope at step %d (%q) whose row lives on the shard its key hashes to, so a reset on a sharded store cannot carry it. "+
				"Reset to a step before it", id, held[0].Step, held[0].Key)
	}
	owns := func(key string) (bool, error) {
		h := sha256.Sum256([]byte(key))
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM concurrency_keys WHERE key_hash = @p1 AND workflow_id = @p2 AND tenant_id = @p3`, h[:], id, s.tenantID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	var moves, retakes []resetKey
	for _, k := range held {
		// Ownership is read whatever the run's status: a settled run's rows are normally gone, but a release that failed leaves them, and a lock the old
		// run still owns is moved, not taken (taking it would find the old run holding it and refuse).
		have, oerr := owns(k.Key)
		if oerr != nil {
			return res, fmt.Errorf("admin %s: read key: %w", action, oerr)
		}
		switch {
		case k.Scope && (!have || !old.open()):
			first := k.Step
			for i := range prefix {
				if prefix[i].EventType == EventTypeScopeAcquired {
					first = prefix[i].Step
					break
				}
			}
			return res, resetScopeUnknown(id, k, first)
		case have:
			moves = append(moves, k)
		default:
			retakes = append(retakes, k)
		}
	}

	// Counts, before anything moves.
	if err := tx.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM workflow_signals WHERE workflow_id = @p1 AND tenant_id = @p2),
		       (SELECT COUNT(*) FROM workflow_promises WHERE workflow_id = @p1 AND tenant_id = @p2),
		       (SELECT COUNT(*) FROM workflow_instances WHERE parent_workflow_id = @p1 AND continued_from IS NULL AND tenant_id = @p2)
	`, id, s.tenantID).Scan(&res.PendingSignalsLeft, &res.DroppedPromises, &res.DroppedChildren); err != nil {
		return res, fmt.Errorf("admin %s: count what is dropped: %w", action, err)
	}

	// The new run, as continueAsNewOnce makes one, plus the columns a continuation does not inherit and a reset does.
	newID := uuid.New().String()
	// A NULL hash is a typed nil []byte: an untyped nil is sent as nvarchar, which SQL Server will not convert to varbinary (error 257).
	var ckText any
	ckHash := []byte(nil)
	if old.concKey != "" {
		h := sha256.Sum256([]byte(old.concKey))
		ckText, ckHash = old.concKey, h[:]
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority,
		       concurrency_key, concurrency_key_hash,
		       run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms,
		       continued_from, parent_workflow_id, parent_close_policy)
		VALUES (@p1, @p2, @p3, 'ready', CAST(@p4 AS NVARCHAR(MAX)), @p5, @p6, @p7, @p8, @p9, @p10, @p11, @p12, @p13, @p14, @p15, @p16)
	`, newID, old.defName, old.defVersion, old.sealedInput, old.taskQueue, s.tenantID, old.priority, ckText, ckHash,
		old.runTimeouts[0], old.runTimeouts[1], old.runTimeouts[2], old.runTimeouts[3],
		id, parent, old.closePolicy); err != nil {
		return res, fmt.Errorf("admin %s: start new run: %w", action, err)
	}
	res.NewRunID = newID
	// A cancel requested on an OPEN run belongs to the workflow, as continue-as-new carries it. A settled run's flag is not copied.
	if old.cancelReq {
		if old.open() {
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET cancellation_requested = 1, cancellation_reason = @p3 WHERE id = @p1 AND tenant_id = @p2`,
				newID, s.tenantID, old.cancelReason); err != nil {
				return res, fmt.Errorf("admin %s: carry the cancellation request: %w", action, err)
			}
		} else {
			res.CancelRequestDropped = true
		}
	}

	// The prefix, re-chained from "" under the new run's id.
	if err := s.appendEventsInTx(withRunCreatedInThisTx(ctx, newID), tx, newID, prefix); err != nil {
		return res, fmt.Errorf("admin %s: copy history: %w", action, err)
	}

	if old.open() {
		msg := resetOldRunMessage(n, newID, req.Operator)
		r, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET status = 'terminated', error_msg = @p4, error_code = @p5, error_op = 'reset', completed_at = SYSUTCDATETIME(),
			    completed_by = assigned_to, assigned_to = NULL, generation = generation + 1,
			    pending_terminal_status = NULL, defer_phase_deadline = NULL
			WHERE id = @p1 AND tenant_id = @p2 AND generation = @p3
		`, id, s.tenantID, req.Generation, msg, ErrOperator.String())
		if err != nil {
			return res, fmt.Errorf("admin %s: close the old run: %w", action, err)
		}
		if c, _ := r.RowsAffected(); c == 0 {
			return res, s.adminResolveMiss(ctx, tx, id, req.Generation, action)
		}
		if err := s.adminAppendAudit(ctx, tx, id, adminForce{action: action, operator: req.Operator, errorMsg: msg}); err != nil {
			return res, err
		}
		res.OldClosed = true
	}

	// Keys: every moved or taken hold gets a fresh expiry, whether its row was live, expired but unreaped, or gone.
	move := func(key string, ttl time.Duration) (int64, error) {
		h := sha256.Sum256([]byte(key))
		d, sec, us := splitTTLForDateAdd(ttl)
		r, err := tx.ExecContext(ctx, fmt.Sprintf(`
			UPDATE concurrency_keys SET workflow_id = @p3, expires_at = %s
			WHERE key_hash = @p1 AND workflow_id = @p2 AND tenant_id = @p4
		`, mssqlTTLAdd("@p5", "@p6", "@p7")), h[:], id, newID, s.tenantID, d, sec, us)
		if err != nil {
			return 0, err
		}
		c, _ := r.RowsAffected()
		return c, nil
	}
	resetBeforeKeyMove(ctx)
	for _, k := range moves {
		c, err := move(k.Key, resetLockTTL(prefix, k))
		if err != nil {
			return res, fmt.Errorf("admin %s: move key: %w", action, err)
		}
		// The row may have been released or reaped since the ownership read (see the PostgreSQL reset): take the lock or refuse.
		if c == 0 {
			retakes = append(retakes, k)
		}
	}
	for _, k := range retakes {
		got, err := s.acquireConcurrencyKeyInTx(ctx, tx, k.Key, newID, resetLockTTL(prefix, k))
		if err != nil {
			return res, fmt.Errorf("admin %s: take key: %w", action, err)
		}
		if !got {
			return res, resetKeyHeldElsewhere(id, k)
		}
	}
	// The bare concurrency key, move-only, with a fresh lease: only the claim ever inserts it, and the claim admits a run that already holds it.
	if old.concKey != "" {
		if _, err := move(old.concKey, claimedKeyTTL); err != nil {
			return res, fmt.Errorf("admin %s: move the concurrency key: %w", action, err)
		}
	}
	if old.open() {
		// What is left on the old run was taken at or after the cut: it goes with the run.
		if _, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = @p1 AND tenant_id = @p2`, id, s.tenantID); err != nil {
			return res, fmt.Errorf("admin %s: release the old run's other keys: %w", action, err)
		}
		// The queue slot moves, unowned (worker_id NULL), so the claim's Move branch admits the new run without counting it against the limit.
		d, sec, us := splitTTLForDateAdd(claimedKeyTTL)
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
			UPDATE queue_holders SET workflow_id = @p2, worker_id = NULL, expires_at = %s
			WHERE workflow_id = @p1 AND tenant_id = @p3
		`, mssqlTTLAdd("@p4", "@p5", "@p6")), id, newID, s.tenantID, d, sec, us); err != nil {
			return res, fmt.Errorf("admin %s: move the queue slot: %w", action, err)
		}
	}
	if err := resetFailAfterMove(ctx); err != nil {
		return res, err
	}

	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("admin %s: commit: %w", action, err)
	}
	if res.OldClosed {
		releaseWorkflowResources(s.log(), s, id)
		s.enforceParentClosePolicy(context.Background(), id, fmt.Sprintf("parent reset to step %d as run %s", n, newID))
	}
	return res, nil
}

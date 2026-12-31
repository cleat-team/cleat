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

// ResetRun is the MySQL reset (cleat#1985); the rules it applies are in run_reset.go and the shape is run_reset_postgres.go's. MySQL keeps every run
// column on workflow_instances, so the one row lock is that row's. The transaction is READ COMMITTED so each read after the lock is current, not a
// snapshot taken at the first plain read.
func (s *MySQLStore) ResetRun(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	err := s.retryingLockConflict("reset run", func() error {
		var err error
		res, err = s.resetRunOnce(ctx, req)
		return err
	})
	return res, err
}

func (s *MySQLStore) resetRunOnce(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	id, n := req.WorkflowID, req.Step
	action := adminActionReset

	tx, err := s.beginTxReadCommitted(ctx)
	if err != nil {
		return res, fmt.Errorf("admin %s: begin: %w", action, err)
	}
	defer tx.Rollback()

	var old resetOldRun
	var concKey, parent, pending sql.NullString
	var swept sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT status, generation, pending_terminal_status, concurrency_key, cancellation_requested, cancellation_reason, parent_workflow_id,
		       task_queue, priority,
		       run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms,
		       input, def_name, def_version, (compaction_state IS NOT NULL),
		       parent_close_policy, history_swept_at
		FROM workflow_instances
		WHERE id = ? AND tenant_id = ?
		FOR UPDATE
	`, id, s.tenantID).Scan(&old.status, &old.generation, &pending, &concKey, &old.cancelReq, &old.cancelReason, &parent,
		&old.taskQueue, &old.priority,
		&old.runTimeouts[0], &old.runTimeouts[1], &old.runTimeouts[2], &old.runTimeouts[3],
		&old.sealedInput, &old.defName, &old.defVersion, &old.compacted,
		&old.closePolicy, &swept)
	if errors.Is(err, sql.ErrNoRows) {
		return res, adminNotFound(action, id)
	}
	if err != nil {
		return res, fmt.Errorf("admin %s: read: %w", action, err)
	}
	old.concKey, old.parent, old.historySwept, old.pendingTerminal = concKey.String, parent.String, swept.Valid, pending.String
	res.OldStatus, res.Step = old.status, n

	if err := resetStatusRefusal(id, old.status, old.pendingTerminal); err != nil {
		return res, err
	}
	if old.generation != req.Generation {
		return res, adminGenerationMismatch(action, id, old.generation, req.Generation)
	}
	var successor sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT id FROM workflow_instances WHERE continued_from = ? AND tenant_id = ? LIMIT 1)`, id, s.tenantID).Scan(&successor); err != nil {
		return res, fmt.Errorf("admin %s: read successor: %w", action, err)
	}
	if successor.Valid {
		return res, resetClassified(ErrAdminStateConflict, errResetHasSuccessor,
			"reset: workflow %s already has a successor run %s (it continued as new or was reset); reset that run instead", id, successor.String)
	}
	if old.compacted {
		first := 0
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT compaction_state FROM workflow_instances WHERE id = ? AND tenant_id = ?`, id, s.tenantID).Scan(&raw); err == nil && raw != nil {
			first = resetFirstRetained(func(v string) (string, error) { return v, nil }, string(raw))
		}
		return res, resetCompactedRefusal(id, first)
	}

	history, err := s.readEventHistoryTx(ctx, tx, id)
	if errors.Is(err, ErrPayloadDecryption) {
		return res, adminHistoryUnreadable(action, id)
	}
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
	rows, err := tx.QueryContext(ctx, `SELECT step, COALESCE(checksum, '') FROM event_history WHERE workflow_id = ? AND tenant_id = ? AND step < ?`, id, s.tenantID, n)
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

	if resetIsMultiShard(ctx) && len(held) > 0 {
		return res, resetClassified(ErrAdminStateConflict, errResetMultiShardKey,
			"reset: workflow %s holds a lock or scope at step %d (%q) whose row lives on the shard its key hashes to, so a reset on a sharded store cannot carry it. "+
				"Reset to a step before it", id, held[0].Step, held[0].Key)
	}
	owns := func(key string) (bool, error) {
		h := sha256.Sum256([]byte(key))
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM concurrency_keys WHERE key_hash = ? AND workflow_id = ? AND tenant_id = ?`, h[:], id, s.tenantID).Scan(&one)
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

	if err := tx.QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM workflow_signals WHERE workflow_id = ? AND tenant_id = ?),
		       (SELECT COUNT(*) FROM workflow_promises WHERE workflow_id = ? AND tenant_id = ?),
		       (SELECT COUNT(*) FROM workflow_instances WHERE parent_workflow_id = ? AND continued_from IS NULL AND tenant_id = ?)
	`, id, s.tenantID, id, s.tenantID, id, s.tenantID).Scan(&res.PendingSignalsLeft, &res.DroppedPromises, &res.DroppedChildren); err != nil {
		return res, fmt.Errorf("admin %s: count what is dropped: %w", action, err)
	}

	// The new run, as continueAsNewOnce makes one, plus the columns a continue leaves unset (the key and the run-limit overrides).
	newID := uuid.New().String()
	var ckText, ckHash any
	if old.concKey != "" {
		h := sha256.Sum256([]byte(old.concKey))
		ckText, ckHash = old.concKey, h[:]
	}
	var parentArg any
	if old.parent != "" {
		parentArg = old.parent
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority, continued_from, parent_workflow_id, parent_close_policy,
		                                concurrency_key, concurrency_key_hash,
		                                run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms)
		VALUES (?, ?, ?, 'ready', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, newID, old.defName, old.defVersion, old.sealedInput, old.taskQueue, s.tenantID, old.priority, id, parentArg, old.closePolicy,
		ckText, ckHash,
		old.runTimeouts[0], old.runTimeouts[1], old.runTimeouts[2], old.runTimeouts[3]); err != nil {
		return res, fmt.Errorf("admin %s: start new run: %w", action, err)
	}
	res.NewRunID = newID
	if old.cancelReq {
		if old.open() {
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET cancellation_requested = true, cancellation_reason = ? WHERE id = ? AND tenant_id = ?`,
				old.cancelReason, newID, s.tenantID); err != nil {
				return res, fmt.Errorf("admin %s: carry the cancellation request: %w", action, err)
			}
		} else {
			res.CancelRequestDropped = true
		}
	}

	if err := s.appendEventsInTx(withRunCreatedInThisTx(ctx, newID), tx, newID, prefix); err != nil {
		return res, fmt.Errorf("admin %s: copy history: %w", action, err)
	}

	if old.open() {
		msg := resetOldRunMessage(n, newID, req.Operator)
		r, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET status = 'terminated', error_msg = ?, error_code = ?, error_op = 'reset', completed_at = NOW(6),
			    completed_by = assigned_to, assigned_to = NULL, generation = generation + 1,
			    pending_terminal_status = NULL, defer_phase_deadline = NULL
			WHERE id = ? AND tenant_id = ? AND generation = ?
		`, msg, ErrOperator.String(), id, s.tenantID, req.Generation)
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

	// Keys: every moved or taken hold gets a fresh expiry (the cap is AcquireConcurrencyKey's, for the same reason).
	resetBeforeKeyMove(ctx)
	for _, k := range moves {
		h := sha256.Sum256([]byte(k.Key))
		ttl := resetLockTTL(prefix, k)
		r, err := tx.ExecContext(ctx, `
			UPDATE concurrency_keys
			SET workflow_id = ?, expires_at = LEAST(DATE_ADD(NOW(6), INTERVAL ? MICROSECOND), FROM_UNIXTIME(?))
			WHERE key_hash = ? AND workflow_id = ? AND tenant_id = ?
		`, newID, ttl.Microseconds(), mysqlMaxWakeTime.Unix(), h[:], id, s.tenantID)
		if err != nil {
			return res, fmt.Errorf("admin %s: move key: %w", action, err)
		}
		// The row may have been released or reaped since the ownership read (see the PostgreSQL reset): take the lock or refuse. The move changes
		// workflow_id, so MySQL's changed-row count is the matched-row count here.
		if c, _ := r.RowsAffected(); c == 0 {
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
	if old.concKey != "" {
		h := sha256.Sum256([]byte(old.concKey))
		if _, err := tx.ExecContext(ctx, `
			UPDATE concurrency_keys SET workflow_id = ?, expires_at = DATE_ADD(NOW(6), INTERVAL ? SECOND)
			WHERE key_hash = ? AND workflow_id = ? AND tenant_id = ?
		`, newID, int64(claimedKeyTTL/time.Second), h[:], id, s.tenantID); err != nil {
			return res, fmt.Errorf("admin %s: move the concurrency key: %w", action, err)
		}
	}
	if old.open() {
		if _, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = ? AND tenant_id = ?`, id, s.tenantID); err != nil {
			return res, fmt.Errorf("admin %s: release the old run's other keys: %w", action, err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE queue_holders SET workflow_id = ?, worker_id = NULL, expires_at = DATE_ADD(NOW(6), INTERVAL ? SECOND)
			WHERE workflow_id = ? AND tenant_id = ?
		`, newID, int64(claimedKeyTTL/time.Second), id, s.tenantID); err != nil {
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

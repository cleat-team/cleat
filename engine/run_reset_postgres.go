package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ResetRun is the PostgreSQL reset (cleat#1985); the rules it applies are in run_reset.go. One transaction does all of it, so a refusal or
// a failure leaves the old run, its holds and the instance table exactly as they were.
func (s *PostgresStore) ResetRun(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	err := withPostgresRollbackGuaranteedRetry(ctx, "reset run", postgresTxRetries, postgresTxRetryDelay, func() error {
		var err error
		res, err = s.resetRunOnce(ctx, req)
		return err
	})
	return res, err
}

// resetOldRun is what a reset reads about the run it resets, under the run's locks.
type resetOldRun struct {
	status       string
	generation   int64
	concKey      string
	cancelReq    bool
	cancelReason sql.NullString
	parent       string
	taskQueue    string
	priority     int
	runTimeouts  [4]sql.NullInt64 // wasm instance, wall clock, host retry budget, max workflow duration
	sealedInput  string
	defName      string
	defVersion   int
	compacted    bool
	closePolicy  sql.NullString
	historySwept bool
}

func (o *resetOldRun) open() bool { return resetOpenStatus(o.status) }

// resetOpenStatus: the statuses a reset closes. A closed switch, so a status added later is refused (409) until someone decides what a reset
// does with it.
func resetOpenStatus(status string) bool {
	switch status {
	case "ready", "running", "suspended":
		return true
	}
	return false
}

func int64Ptr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	v := n.Int64
	return &v
}

// resetStatusRefusal decides, from the status alone, whether a reset may go on. It returns nil for an open status and a settled one.
func resetStatusRefusal(workflowID, status string) error {
	switch {
	case resetOpenStatus(status), isSettledStatus(status):
		return nil
	case status == statusTerminating:
		return resetClassified(ErrAdminStateConflict, errResetStatusNotResettable,
			"reset: workflow %s is terminating (its defer phase is running); wait for it to settle, then reset it", workflowID)
	}
	return resetClassified(ErrAdminStateConflict, errResetStatusNotResettable,
		"reset: workflow %s is in status %q, which a reset does not act on", workflowID, status)
}

func (s *PostgresStore) resetRunOnce(ctx context.Context, req ResetRunRequest) (ResetRunResult, error) {
	var res ResetRunResult
	id, n := req.WorkflowID, req.Step
	action := adminActionReset

	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return res, fmt.Errorf("admin %s: begin: %w", action, err)
	}
	defer tx.Rollback()

	// Lock order is adminForceResolve's: the instance row, then the lease row (every writer of both takes them in that order).
	var locked string
	err = tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE id = $1 AND tenant_id = $2 FOR NO KEY UPDATE`, id, s.tenantID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return res, adminNotFound(action, id)
	}
	if err != nil {
		return res, fmt.Errorf("admin %s: lock instance: %w", action, err)
	}
	err = tx.QueryRowContext(ctx, `SELECT id FROM workflow_leases WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, id, s.tenantID).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return res, adminNotFound(action, id)
	}
	if err != nil {
		return res, fmt.Errorf("admin %s: lock: %w", action, err)
	}

	// Read after both locks, in a statement of its own (see pgRunStateUnderLock).
	var old resetOldRun
	var concKey, parent sql.NullString
	var swept sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT l.status, l.generation, l.concurrency_key, l.cancellation_requested, l.cancellation_reason, l.parent_workflow_id,
		       l.task_queue, l.priority,
		       l.run_wasm_instance_timeout_ms, l.run_wasm_wall_clock_ceiling_ms, l.run_host_retry_budget_ms, l.run_max_workflow_duration_ms,
		       p.input::text, p.def_name, p.def_version, (p.compaction_state IS NOT NULL),
		       i.parent_close_policy, i.history_swept_at
		FROM workflow_leases l
		JOIN workflow_payloads p ON p.id = l.id AND p.tenant_id = l.tenant_id
		JOIN workflow_instances i ON i.id = l.id AND i.tenant_id = l.tenant_id
		WHERE l.id = $1 AND l.tenant_id = $2
	`, id, s.tenantID).Scan(&old.status, &old.generation, &concKey, &old.cancelReq, &old.cancelReason, &parent,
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
	old.concKey, old.parent, old.historySwept = concKey.String, parent.String, swept.Valid
	res.OldStatus, res.Step = old.status, n

	if err := resetStatusRefusal(id, old.status); err != nil {
		return res, err
	}
	if old.generation != req.Generation {
		return res, adminGenerationMismatch(action, id, old.generation, req.Generation)
	}
	var successor sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT id FROM workflow_leases WHERE continued_from = $1 AND tenant_id = $2 LIMIT 1)`, id, s.tenantID).Scan(&successor); err != nil {
		return res, fmt.Errorf("admin %s: read successor: %w", action, err)
	}
	if successor.Valid {
		return res, resetClassified(ErrAdminStateConflict, errResetHasSuccessor,
			"reset: workflow %s already has a successor run %s (it continued as new or was reset); reset that run instead", id, successor.String)
	}
	if old.compacted {
		return res, resetCompactedRefusal(id, s.resetCompactedFirstStep(ctx, tx, id))
	}

	history, err := s.readEventHistoryTx(ctx, tx, id)
	if errors.Is(err, ErrPayloadDecryption) {
		return res, adminHistoryUnreadable(action, id)
	}
	if err != nil {
		return res, fmt.Errorf("admin %s: read history: %w", action, err)
	}
	if len(history) == 0 && old.historySwept {
		return res, resetHistoryRemovedRefusal(id)
	}
	stored := map[int]string{}
	rows, err := tx.QueryContext(ctx, `SELECT step, COALESCE(checksum, '') FROM event_history WHERE workflow_id = $1 AND tenant_id = $2 AND step < $3`, id, s.tenantID, n)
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
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM concurrency_keys WHERE key_hash = digest($1, 'sha256') AND workflow_id = $2 AND tenant_id = $3`, key, id, s.tenantID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	moves := make([]resetKey, 0, len(held))   // the old run's own row is moved
	retakes := make([]resetKey, 0, len(held)) // no row of the old run's: taken fresh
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
		SELECT (SELECT count(*) FROM workflow_signals WHERE workflow_id = $1 AND tenant_id = $2),
		       (SELECT count(*) FROM workflow_promises WHERE workflow_id = $1 AND tenant_id = $2),
		       (SELECT count(*) FROM workflow_leases WHERE parent_workflow_id = $1 AND continued_from IS NULL AND tenant_id = $2)
	`, id, s.tenantID).Scan(&res.PendingSignalsLeft, &res.DroppedPromises, &res.DroppedChildren); err != nil {
		return res, fmt.Errorf("admin %s: count what is dropped: %w", action, err)
	}

	// The new run, as continueAsNewOnce makes one: the instance row, then the lease and payload rows.
	plainInput, err := s.decryptPayloadJSON(old.sealedInput)
	if err != nil {
		return res, adminHistoryUnreadable(action, id)
	}
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return res, fmt.Errorf("admin %s: derive tenant key: %w", action, err)
	}
	sealedInput, err := encryptJSONColumnForStorage(plainInput, tc)
	if err != nil {
		return res, fmt.Errorf("admin %s: encrypt input: %w", action, err)
	}
	var newID string
	if err := tx.QueryRowContext(ctx, `INSERT INTO workflow_instances (id, tenant_id, parent_close_policy) VALUES (gen_random_uuid(), $1, $2) RETURNING id`,
		s.tenantID, old.closePolicy).Scan(&newID); err != nil {
		return res, fmt.Errorf("admin %s: start new run: %w", action, err)
	}
	if err := s.insertLeaseAndPayloadRows(ctx, tx, newID, s.tenantID, old.taskQueue, old.priority, sealedInput, leaseAndPayloadCols{
		DefName: old.defName, DefVersion: old.defVersion,
		ConcurrencyKey: old.concKey, ParentWorkflowID: old.parent, ContinuedFrom: id,
		RunWasmInstanceTimeoutMs: int64Ptr(old.runTimeouts[0]), RunWasmWallClockCeilingMs: int64Ptr(old.runTimeouts[1]),
		RunHostRetryBudgetMs: int64Ptr(old.runTimeouts[2]), RunMaxWorkflowDurationMs: int64Ptr(old.runTimeouts[3]),
	}); err != nil {
		return res, fmt.Errorf("admin %s: %w", action, err)
	}
	res.NewRunID = newID
	// A cancel requested on an OPEN run belongs to the workflow, as continue-as-new carries it. A settled run's flag is not copied.
	if old.cancelReq {
		if old.open() {
			if _, err := tx.ExecContext(ctx, `UPDATE workflow_leases SET cancellation_requested = true, cancellation_reason = $3 WHERE id = $1 AND tenant_id = $2`,
				newID, s.tenantID, old.cancelReason); err != nil {
				return res, fmt.Errorf("admin %s: carry the cancellation request: %w", action, err)
			}
		} else {
			res.CancelRequestDropped = true
		}
	}

	// The prefix, re-sealed and re-chained from "" under the new run's id.
	if err := s.appendEventsInTx(withRunCreatedInThisTx(ctx, newID), tx, newID, prefix); err != nil {
		return res, fmt.Errorf("admin %s: copy history: %w", action, err)
	}

	if old.open() {
		msg := resetOldRunMessage(n, newID, req.Operator)
		sealedMsg, err := encryptTextColumnForStorage(msg, tc)
		if err != nil {
			return res, fmt.Errorf("admin %s: encrypt error_msg: %w", action, err)
		}
		sealedCode, err := encryptTextColumnForStorage(ErrOperator.String(), tc)
		if err != nil {
			return res, fmt.Errorf("admin %s: encrypt error_code: %w", action, err)
		}
		r, err := tx.ExecContext(ctx, `
			UPDATE workflow_leases
			SET status = 'terminated', completed_by = assigned_to, assigned_to = NULL, generation = generation + 1,
			    pending_terminal_status = NULL, defer_phase_deadline = NULL
			WHERE id = $1 AND tenant_id = $2 AND generation = $3
		`, id, s.tenantID, req.Generation)
		if err != nil {
			return res, fmt.Errorf("admin %s: close the old run: %w", action, err)
		}
		if c, _ := r.RowsAffected(); c == 0 {
			return res, s.adminResolveMiss(ctx, tx, id, req.Generation, action)
		}
		if err := s.writeErrorPayload(ctx, tx, id, sealedMsg, sealedCode, "reset", nil, nil); err != nil {
			return res, fmt.Errorf("admin %s: %w", action, err)
		}
		if err := s.adminAppendAudit(ctx, tx, id, adminForce{action: action, operator: req.Operator, errorMsg: msg}); err != nil {
			return res, err
		}
		res.OldClosed = true
	}

	// Keys. The ttl rule: every moved or taken hold gets a fresh expiry, whether its row was live, expired but unreaped, or gone.
	for _, k := range moves {
		ttl := resetLockTTL(prefix, k)
		if _, err := tx.ExecContext(ctx, `
			UPDATE concurrency_keys SET workflow_id = $3, expires_at = now() + make_interval(secs => $5)
			WHERE key_hash = digest($1, 'sha256') AND workflow_id = $2 AND tenant_id = $4
		`, k.Key, id, newID, s.tenantID, ttl.Seconds()); err != nil {
			return res, fmt.Errorf("admin %s: move key: %w", action, err)
		}
	}
	for _, k := range retakes {
		got, err := s.acquireConcurrencyKeyInTx(ctx, tx, k.Key, newID, resetLockTTL(prefix, k))
		if err != nil {
			return res, fmt.Errorf("admin %s: take key: %w", action, err)
		}
		if !got {
			return res, resetClassified(ErrAdminStateConflict, errResetKeyHeldElsewhere,
				"reset: workflow %s held lock %q at step %d and another workflow holds it now, so the new run could not take it. Nothing was changed", id, k.Key, k.Step)
		}
	}
	// The bare concurrency key, move-only, with a fresh lease: only the claim ever inserts it, and the claim admits a run that already holds it.
	if old.concKey != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE concurrency_keys SET workflow_id = $3, expires_at = now() + make_interval(secs => $5)
			WHERE key_hash = digest($1, 'sha256') AND workflow_id = $2 AND tenant_id = $4
		`, old.concKey, id, newID, s.tenantID, claimedKeyTTL.Seconds()); err != nil {
			return res, fmt.Errorf("admin %s: move the concurrency key: %w", action, err)
		}
	}
	if old.open() {
		// What is left on the old run was taken at or after the cut (or is nothing the prefix holds): it goes with the run.
		if _, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = $1 AND tenant_id = $2`, id, s.tenantID); err != nil {
			return res, fmt.Errorf("admin %s: release the old run's other keys: %w", action, err)
		}
		// The queue slot moves, unowned (worker_id NULL), so the claim's Move branch admits the new run without counting it against the limit.
		if _, err := tx.ExecContext(ctx, `
			UPDATE queue_holders SET workflow_id = $2, worker_id = NULL, expires_at = now() + make_interval(secs => $4)
			WHERE workflow_id = $1 AND tenant_id = $3
		`, id, newID, s.tenantID, claimedKeyTTL.Seconds()); err != nil {
			return res, fmt.Errorf("admin %s: move the queue slot: %w", action, err)
		}
	}
	if err := resetFailAfterMove(ctx); err != nil {
		return res, err
	}

	pgNotify(ctx, tx, s.notifyChannel)
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("admin %s: commit: %w", action, err)
	}
	if res.OldClosed {
		releaseWorkflowResources(s.log(), s, id)
		s.enforceParentClosePolicy(context.Background(), id, fmt.Sprintf("parent reset to step %d as run %s", n, newID))
	}
	return res, nil
}

// acquireConcurrencyKeyInTx is AcquireConcurrencyKey's body on a transaction the caller owns (cleat#1985): delete this key's expired row, then
// insert. It reports false when another workflow holds the key.
func (s *PostgresStore) acquireConcurrencyKeyInTx(ctx context.Context, tx *sql.Tx, key, workflowID string, ttl time.Duration) (bool, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE key_hash = digest($1, 'sha256') AND expires_at < now() AND tenant_id = $2`, key, s.tenantID); err != nil {
		return false, fmt.Errorf("acquire concurrency key: delete expired: %w", err)
	}
	var got string
	err := tx.QueryRowContext(ctx, `
		INSERT INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at, tenant_id)
		VALUES (digest($1, 'sha256'), $1, $2, now() + make_interval(secs => $3), $4)
		ON CONFLICT (key_hash, tenant_id) DO NOTHING
		RETURNING workflow_id
	`, key, workflowID, ttl.Seconds(), s.tenantID).Scan(&got)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("acquire concurrency key: %w", err)
	}
	return true, nil
}

// resetCompactedFirstStep names the first retained step of a compacted run, or 0 when the state cannot be read (the message then omits it).
func (s *PostgresStore) resetCompactedFirstStep(ctx context.Context, tx *sql.Tx, id string) int {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT compaction_state FROM workflow_payloads WHERE id = $1 AND tenant_id = $2`, id, s.tenantID).Scan(&raw); err != nil || raw == nil {
		return 0
	}
	return resetFirstRetained(s.decryptPayloadJSON, string(raw))
}

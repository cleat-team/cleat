package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// ClaimWorkflow
// ---------------------------------------------------------------------------

// ClaimWorkflow atomically dequeues a runnable workflow instance.
// Uses SELECT ... FOR UPDATE SKIP LOCKED. Delegates to ClaimWorkflows.
func (s *MySQLStore) ClaimWorkflow(ctx context.Context, workerID string) (*WorkflowInstance, error) {
	wfs, err := s.ClaimWorkflows(ctx, workerID, 1)
	if err != nil {
		return nil, err
	}
	if len(wfs) == 0 {
		return nil, nil
	}
	return wfs[0], nil
}

// CountRunnableWorkflows mirrors ClaimWorkflows' candidate predicate exactly,
// minus the lock and the LIMIT.
//
// MySQL carries `AND tenant_id = ?` explicitly, as its claim does -- it has no
// RLS to lean on. The task_queue placeholders are built the same way for the
// same reason: a fixed count would silently truncate a worker serving more
// queues than the literal allows.
func (s *MySQLStore) CountRunnableWorkflows(ctx context.Context) (int, error) {
	if len(s.taskQueues) == 0 {
		return 0, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(s.taskQueues)), ",")
	args := make([]any, 0, len(s.taskQueues)+1)
	for _, q := range s.taskQueues {
		args = append(args, q)
	}
	args = append(args, s.tenantID)

	var n int
	err := s.db.QueryRowContext(ctx, fmt.Sprintf(`
		SELECT count(*) FROM workflow_instances w
		LEFT JOIN queues q ON q.tenant_id = w.tenant_id AND q.name = w.concurrency_key AND q.disabled_at IS NULL
		WHERE w.status IN ('ready', 'terminating')
		  AND w.next_wake_at <= NOW(6)
		  AND w.task_queue IN (%s)
		  AND (
		    (q.name IS NULL AND (
		      w.concurrency_key_hash IS NULL
		      OR NOT EXISTS (SELECT 1 FROM concurrency_keys ck
		                      WHERE (ck.key_hash = w.concurrency_key_hash
		                        AND ck.tenant_id = w.tenant_id
		                        AND ck.workflow_id <> w.id)
		                        AND EXISTS (SELECT 1 FROM workflow_instances wi
		                                     WHERE wi.id = ck.workflow_id AND wi.tenant_id = ck.tenant_id
		                                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')))
		    ))
		    OR
		    (q.name IS NOT NULL AND (
		      (
		        (SELECT count(*) FROM queue_holders qh
		          WHERE qh.tenant_id = w.tenant_id
		            AND qh.queue_name = q.name
		            AND qh.workflow_id <> w.id
		            AND EXISTS (SELECT 1 FROM workflow_instances wi
		                         WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
		                           AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))) < q.concurrency_limit
		      )
		      AND (
		        q.rate_limit IS NULL OR
		        (SELECT count(*) FROM queue_rate_tokens qrt
		          WHERE qrt.tenant_id = w.tenant_id
		            AND qrt.queue_name = q.name
		            AND qrt.expires_at > NOW(6)) < q.rate_limit
		      )
		    ))
		  )
		  AND w.tenant_id = ?
	`, placeholders), args...).Scan(&n)
	return n, err
}

// ClaimWorkflows atomically claims up to limit runnable workflow instances.
// Uses SELECT ... FOR UPDATE SKIP LOCKED to avoid contention.
// MySQL does not support UPDATE ... RETURNING, so we use a three-step
// process inside a transaction: SELECT FOR UPDATE, UPDATE, SELECT.
func (s *MySQLStore) ClaimWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	tx, err := s.beginTxReadCommitted(ctx)
	if err != nil {
		return nil, fmt.Errorf("claim workflows: begin: %w", err)
	}
	defer tx.Rollback()

	tqClause, tqArgs := s.taskQueueClause()

	// Step 1: select candidate rows with SKIP LOCKED and a snapshot predicate.
	// The predicate branches on whether the key names a registered queue; see the
	// same comment on the postgres claim for why this is a snapshot and the
	// acquire below is the guarantee.
	selArgs := make([]any, 0, len(tqArgs)+2)
	selArgs = append(selArgs, tqArgs...)
	selArgs = append(selArgs, s.tenantID, limit)
	//nolint:gosec // G701: tqClause is MySQLStore.taskQueueClause(): one "?" per configured task queue, joined with ", " (mysql_store.go); the queue names
	// are returned separately and bound through selArgs, so the only text interpolated into the query is placeholders. This is the cleat#3247 non-determinism
	// (gosec's capped, map-ordered caller examination): the finding fires on some runs of an unmodified tree and not on others (cleat#4252).
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT w.id, w.tenant_id, w.concurrency_key, w.concurrency_key_hash,
		       (q.name IS NOT NULL) AS registered
		FROM workflow_instances w
		LEFT JOIN queues q ON q.tenant_id = w.tenant_id AND q.name = w.concurrency_key AND q.disabled_at IS NULL
		WHERE w.status IN ('ready', 'terminating')
		  AND w.next_wake_at <= NOW(6)
		  AND w.task_queue IN (%s)
		  AND (
		    (q.name IS NULL AND (
		      w.concurrency_key_hash IS NULL
		      OR NOT EXISTS (SELECT 1 FROM concurrency_keys ck
		                      WHERE (ck.key_hash = w.concurrency_key_hash
		                        AND ck.tenant_id = w.tenant_id
		                        AND ck.workflow_id <> w.id)
		                        AND EXISTS (SELECT 1 FROM workflow_instances wi
		                                     WHERE wi.id = ck.workflow_id AND wi.tenant_id = ck.tenant_id
		                                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')))
		    ))
		    OR
		    (q.name IS NOT NULL AND (
		      (
		        (SELECT count(*) FROM queue_holders qh
		          WHERE qh.tenant_id = w.tenant_id
		            AND qh.queue_name = q.name
		            AND qh.workflow_id <> w.id
		            AND EXISTS (SELECT 1 FROM workflow_instances wi
		                         WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
		                           AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))) < q.concurrency_limit
		      )
		      AND (
		        q.rate_limit IS NULL OR
		        (SELECT count(*) FROM queue_rate_tokens qrt
		          WHERE qrt.tenant_id = w.tenant_id
		            AND qrt.queue_name = q.name
		            AND qrt.expires_at > NOW(6)) < q.rate_limit
		      )
		    ))
		  )
		  AND w.tenant_id = ?
		ORDER BY w.priority ASC, w.created_at
		LIMIT ?
		FOR UPDATE OF w SKIP LOCKED
	`, tqClause), selArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim workflows: select: %w", err)
	}
	var cands []claimCandidate
	for rows.Next() {
		var c claimCandidate
		if err := rows.Scan(&c.id, &c.tenantID, &c.key, &c.hash, &c.registered); err != nil {
			rows.Close()
			return nil, fmt.Errorf("claim workflows: scan id: %w", err)
		}
		cands = append(cands, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("claim workflows: rows: %w", err)
	}
	rows.Close()

	// Step 2: lock the registered queues among the candidate keys, sorted.
	limits, err := s.lockRegisteredQueueLimits(ctx, tx, cands)
	if err != nil {
		return nil, err
	}

	// Step 3: acquire each candidate's key.
	var ids []string
	for _, c := range cands {
		ok, err := s.acquireCandidateConcurrencyKey(ctx, tx, c, limits, workerID)
		if err != nil {
			return nil, err
		}
		logClaimKeyDecision(s.log(), c, ok)
		if ok {
			ids = append(ids, c.id)
		}
	}
	if len(ids) == 0 {
		tx.Rollback()
		return nil, nil
	}

	// Step 4: update the claimed rows.
	idClause := inClausePlaceholders(len(ids))
	idArgs := make([]any, len(ids))
	for i, id := range ids {
		idArgs[i] = id
	}

	// `AND status IN ('ready', 'terminating')` and Step 5's own
	// `AND status = 'running' AND assigned_to = ?` are a claimability
	// RECHECK, defense-in-depth for cleat#1963's SQL Server finding applied
	// here too: InnoDB's row locks ultimately land on the clustered record
	// even when taken via a secondary index (unlike SQL Server, where a
	// nonclustered and the clustered index are independent lock resources),
	// so two concurrent claimWorkflowsOnce transactions should not be able to
	// both select the same row as a Step 1 candidate in the first place --
	// this is reasoned from InnoDB's documented locking model, not measured
	// live the way the SQL Server finding was. The recheck costs nothing and
	// removes the doubt: without it, a row this transaction did not actually
	// win would still be reported to the caller as claimed, sourced from
	// Step 5's unconditional fetch rather than from what Step 4 touched.
	updateArgs := append([]any{workerID}, idArgs...)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`
		UPDATE workflow_instances
		SET status = 'running',
		    signal_seq_at_claim = signal_seq,
		    signal_consumed_at_claim = signal_consumed_seq,
		    promise_seq_at_claim = promise_seq,
		    assigned_to = ?,
		    heartbeat_at = NOW(6),
		    started_at = COALESCE(started_at, NOW(6)),
		    generation = generation + 1
		WHERE id IN (%s)
		  AND status IN ('ready', 'terminating')
	`, idClause), updateArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim workflows: update: %w", err)
	}

	// Step 5: fetch the rows this transaction actually claimed -- not every
	// id Step 3 admitted, in case Step 4's recheck excluded some of them.
	fetchArgs := append(append([]any{}, idArgs...), workerID)
	rows2, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, def_name, def_version, status, input, COALESCE(assigned_to, ''), next_wake_at, tenant_id, created_at, error_code, error_op, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id, COALESCE(pending_terminal_status, '') AS pending_terminal_status, write_failure_suspends, plugin_check_releases, capability_check_releases
		FROM workflow_instances
		WHERE id IN (%s)
		  AND status = 'running' AND assigned_to = ?
	`, idClause), fetchArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim workflows: fetch: %w", err)
	}
	defer rows2.Close()

	var wfs []*WorkflowInstance
	for rows2.Next() {
		var wf WorkflowInstance
		if err := s.dialect.scanWorkflowInstanceExtra(rows2, &wf); err != nil {
			return nil, fmt.Errorf("claim workflows scan: %w", err)
		}
		wfs = append(wfs, &wf)
	}
	if err := rows2.Err(); err != nil {
		return nil, fmt.Errorf("claim workflows rows: %w", err)
	}

	// See mssql_lifecycle.go's claimWorkflowsOnce for why: release the
	// concurrency key (or queue slot) of any id Step 3 admitted but Step 4/5
	// then excluded, atomically with the decision not to claim it.
	if len(wfs) != len(ids) {
		claimedIDs := make(map[string]bool, len(wfs))
		for _, wf := range wfs {
			claimedIDs[wf.ID] = true
		}
		for _, id := range ids {
			if claimedIDs[id] {
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM concurrency_keys WHERE workflow_id = ? AND tenant_id = ?`,
				id, s.tenantID); err != nil {
				return nil, fmt.Errorf("claim workflows: release lost candidate's concurrency key: %w", err)
			}
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM queue_holders WHERE workflow_id = ? AND tenant_id = ?`,
				id, s.tenantID); err != nil {
				return nil, fmt.Errorf("claim workflows: release lost candidate's queue slot: %w", err)
			}
		}
	}

	return s.finishClaim(ctx, tx, workerID, limit, wfs)
}

func (s *MySQLStore) lockRegisteredQueueLimits(ctx context.Context, tx *sql.Tx, cands []claimCandidate) (map[string]registeredQueueLimits, error) {
	limits := map[string]registeredQueueLimits{}
	seen := map[string]bool{}
	var keys []string
	for _, c := range cands {
		if c.registered && !seen[*c.key] {
			seen[*c.key] = true
			keys = append(keys, *c.key)
		}
	}
	if len(keys) == 0 {
		return limits, nil
	}
	phs := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	args := make([]any, 0, len(keys)+1)
	for _, k := range keys {
		args = append(args, k)
	}
	args = append(args, s.tenantID)
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT name, concurrency_limit, rate_limit, rate_period_seconds, worker_concurrency FROM queues
		WHERE name IN (%s) AND tenant_id = ? AND disabled_at IS NULL
		ORDER BY name
		FOR UPDATE
	`, phs), args...)
	if err != nil {
		return nil, fmt.Errorf("claim workflows: lock registered queues: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var ql registeredQueueLimits
		var rateLimit, ratePeriodSeconds, workerConcurrency sql.NullInt64
		if err := rows.Scan(&name, &ql.concurrencyLimit, &rateLimit, &ratePeriodSeconds, &workerConcurrency); err != nil {
			return nil, fmt.Errorf("claim workflows: scan queue limit: %w", err)
		}
		ql.rateLimit, ql.ratePeriodSeconds = nullInt64Pair(rateLimit, ratePeriodSeconds)
		ql.workerConcurrency = nullableIntFromSQL(workerConcurrency)
		limits[name] = ql
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim workflows: queue limits rows: %w", err)
	}
	return limits, nil
}

func (s *MySQLStore) acquireCandidateConcurrencyKey(ctx context.Context, tx *sql.Tx, c claimCandidate, limits map[string]registeredQueueLimits, workerID string) (bool, error) {
	if !c.registered {
		if c.hash == nil {
			return true, nil // no key at all
		}
		// Bare key: mutex via INSERT IGNORE, exactly the old per-candidate acquire.
		res, err := tx.ExecContext(ctx, `
			INSERT IGNORE INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at, tenant_id)
			VALUES (?, ?, ?, DATE_ADD(NOW(6), INTERVAL ? SECOND), ?)
		`, c.hash, c.key, c.id, int64(claimedKeyTTL.Seconds()), c.tenantID)
		if err != nil {
			return false, fmt.Errorf("claim workflows: acquire concurrency key: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return false, fmt.Errorf("claim workflows: acquire concurrency key rows: %w", err)
		}
		if n > 0 {
			return true, nil
		}
		// INSERT IGNORE affected nothing: either this run already holds the key
		// (a re-claim after a lost fence) or another run took it.
		var holder string
		err = tx.QueryRowContext(ctx,
			`SELECT workflow_id FROM concurrency_keys WHERE key_hash = ? AND tenant_id = ?`,
			c.hash, c.tenantID).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil // released between insert and read; not ours
		}
		if err != nil {
			return false, fmt.Errorf("claim workflows: concurrency key holder: %w", err)
		}
		return holder == c.id, nil
	}

	// Registered queue: semaphore under the queues lock.
	ql, ok := limits[*c.key]
	if !ok {
		// The candidate predicate saw it registered, but the lock step did not
		// (disabled or deleted between the two statements). Not claimable.
		return false, nil
	}
	// Does this workflow already hold a live slot on this queue, and whose
	// worker_id does it carry? cleat#1917: same shape as the postgres claim --
	// see its comment for the full reasoning. A holder owned by the CLAIMING
	// worker is the original re-claim shortcut, unchanged; one that exists but
	// belongs to nobody or to a DIFFERENT worker must pass every gate below and
	// MOVES to this worker if admitted, rather than a second row being inserted.
	var existingWorker sql.NullString
	holderExists := true
	err := tx.QueryRowContext(ctx, `
		SELECT worker_id FROM queue_holders
		WHERE tenant_id = ? AND queue_name = ? AND workflow_id = ?
	`, c.tenantID, *c.key, c.id).Scan(&existingWorker)
	if errors.Is(err, sql.ErrNoRows) {
		holderExists = false
	} else if err != nil {
		return false, fmt.Errorf("claim workflows: queue self-hold check: %w", err)
	}
	if holderExists && existingWorker.Valid && existingWorker.String == workerID {
		return true, nil
	}
	var held int
	err = tx.QueryRowContext(ctx, `
		SELECT count(*) FROM queue_holders qh
		WHERE qh.tenant_id = ? AND qh.queue_name = ? AND qh.workflow_id <> ?
		  AND EXISTS (SELECT 1 FROM workflow_instances wi
		               WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
		                 AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
	`, c.tenantID, *c.key, c.id).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("claim workflows: count queue holders: %w", err)
	}
	if held >= ql.concurrencyLimit {
		return false, nil // at capacity
	}
	// cleat#1917: the per-worker cap, if declared, is a second independent gate.
	if ql.workerConcurrency != nil {
		var workerHeld int
		err = tx.QueryRowContext(ctx, `
			SELECT count(*) FROM queue_holders qh
			WHERE qh.tenant_id = ? AND qh.queue_name = ? AND qh.worker_id = ?
			  AND EXISTS (SELECT 1 FROM workflow_instances wi
			               WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
			                 AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		`, c.tenantID, *c.key, workerID).Scan(&workerHeld)
		if err != nil {
			return false, fmt.Errorf("claim workflows: count worker queue holders: %w", err)
		}
		if workerHeld >= *ql.workerConcurrency {
			return false, nil // this worker is at its own cap
		}
	}
	// cleat#1918: the rate limit, if declared, is a third independent gate,
	// applying only to a genuinely fresh admission -- see the postgres claim's
	// comment for why a moved holder takes no new token.
	if !holderExists && ql.rateLimit != nil {
		var rateHeld int
		err = tx.QueryRowContext(ctx, `
			SELECT count(*) FROM queue_rate_tokens qrt
			WHERE qrt.tenant_id = ? AND qrt.queue_name = ? AND qrt.expires_at > NOW(6)
		`, c.tenantID, *c.key).Scan(&rateHeld)
		if err != nil {
			return false, fmt.Errorf("claim workflows: count queue rate tokens: %w", err)
		}
		if rateHeld >= *ql.rateLimit {
			return false, nil // rate-limited
		}
	}
	if holderExists {
		res, err := tx.ExecContext(ctx, `
			UPDATE queue_holders
			SET worker_id = ?, expires_at = DATE_ADD(NOW(6), INTERVAL ? SECOND)
			WHERE tenant_id = ? AND queue_name = ? AND workflow_id = ?
		`, workerID, int64(claimedKeyTTL.Seconds()), c.tenantID, *c.key, c.id)
		if err != nil {
			return false, fmt.Errorf("claim workflows: move queue holder: %w", err)
		}
		n, _ := res.RowsAffected()
		return n > 0, nil
	}
	res, err := tx.ExecContext(ctx, `
		INSERT IGNORE INTO queue_holders (tenant_id, queue_name, workflow_id, expires_at, worker_id)
		VALUES (?, ?, ?, DATE_ADD(NOW(6), INTERVAL ? SECOND), ?)
	`, c.tenantID, *c.key, c.id, int64(claimedKeyTTL.Seconds()), workerID)
	if err != nil {
		return false, fmt.Errorf("claim workflows: acquire queue holder: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	if ql.rateLimit != nil {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO queue_rate_tokens (tenant_id, queue_name, workflow_id, expires_at)
			VALUES (?, ?, ?, LEAST(DATE_ADD(NOW(6), INTERVAL ? SECOND), FROM_UNIXTIME(?)))
		`, c.tenantID, *c.key, c.id, int64(*ql.ratePeriodSeconds), mysqlMaxWakeTime.Unix()); err != nil {
			return false, fmt.Errorf("claim workflows: record rate token: %w", err)
		}
	}
	return true, nil
}

// ClaimStickyWorkflows atomically claims up to limit runnable workflow instances
// that are sticky to this worker. Uses SELECT ... FOR UPDATE SKIP LOCKED with
// sticky_worker_id filtering for low-contention claiming.
func (s *MySQLStore) ClaimStickyWorkflows(ctx context.Context, workerID string, limit int) ([]*WorkflowInstance, error) {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return nil, fmt.Errorf("claim sticky workflows: begin: %w", err)
	}
	defer tx.Rollback()

	tqClause, tqArgs := s.taskQueueClause()

	// Step 1: Select IDs with SKIP LOCKED (sticky filter).
	// Arg order: sticky_worker_id, task_queue values..., tenant_id, limit
	selArgs := make([]any, 0)
	selArgs = append(selArgs, workerID)
	selArgs = append(selArgs, tqArgs...)
	selArgs = append(selArgs, s.tenantID, limit)
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT id FROM workflow_instances
		WHERE status = 'ready'
		  AND next_wake_at <= NOW(6)
		  AND sticky_worker_id = ?
		  AND task_queue IN (%s)
  AND (workflow_instances.concurrency_key_hash IS NULL
       OR NOT EXISTS (SELECT 1 FROM concurrency_keys ck
                       WHERE (ck.key_hash = workflow_instances.concurrency_key_hash
                         AND ck.tenant_id = workflow_instances.tenant_id
                         AND ck.workflow_id <> workflow_instances.id)
                         AND EXISTS (SELECT 1 FROM workflow_instances wi
                                      WHERE wi.id = ck.workflow_id AND wi.tenant_id = ck.tenant_id
                                        AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))))
		  AND tenant_id = ?
		ORDER BY priority ASC, created_at
		LIMIT ?
		FOR UPDATE SKIP LOCKED
	`, tqClause), selArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim sticky workflows: select: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("claim sticky workflows: scan id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim sticky workflows: rows: %w", err)
	}
	rows.Close()

	if len(ids) == 0 {
		tx.Rollback()
		return nil, nil
	}

	// Step 2: Update the claimed rows.
	idClause := inClausePlaceholders(len(ids))
	idArgs := make([]any, len(ids))
	for i, id := range ids {
		idArgs[i] = id
	}

	updateArgs := append([]any{workerID}, idArgs...)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(`
		UPDATE workflow_instances
		SET status = 'running',
		    signal_seq_at_claim = signal_seq,
		    signal_consumed_at_claim = signal_consumed_seq,
		    promise_seq_at_claim = promise_seq,
		    assigned_to = ?,
		    heartbeat_at = NOW(6),
		    started_at = COALESCE(started_at, NOW(6)),
		    generation = generation + 1
		WHERE id IN (%s)
	`, idClause), updateArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim sticky workflows: update: %w", err)
	}

	// Step 3: Fetch the full rows.
	rows2, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, def_name, def_version, status, input, COALESCE(assigned_to, ''), next_wake_at, tenant_id, created_at, error_code, error_op, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id, COALESCE(pending_terminal_status, '') AS pending_terminal_status, write_failure_suspends, plugin_check_releases, capability_check_releases
		FROM workflow_instances
		WHERE id IN (%s)
	`, idClause), idArgs...)
	if err != nil {
		return nil, fmt.Errorf("claim sticky workflows: fetch: %w", err)
	}
	defer rows2.Close()

	var wfs []*WorkflowInstance
	for rows2.Next() {
		var wf WorkflowInstance
		if err := s.dialect.scanWorkflowInstanceExtra(rows2, &wf); err != nil {
			return nil, fmt.Errorf("claim sticky workflows scan: %w", err)
		}
		wfs = append(wfs, &wf)
	}
	if err := rows2.Err(); err != nil {
		return nil, fmt.Errorf("claim sticky workflows rows: %w", err)
	}

	return s.finishClaim(ctx, tx, workerID, limit, wfs)
}

// ---------------------------------------------------------------------------
// CompleteWorkflow, FailWorkflow, ReleaseWorkflow
// ---------------------------------------------------------------------------

// CompleteWorkflow marks a workflow as completed with a result.
func (s *MySQLStore) CompleteWorkflow(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	if err := s.retryingLockConflict("complete workflow", func() error {
		return s.completeWorkflowOnce(ctx, workflowID, workerID, generation, result, queryState)
	}); err != nil {
		return err
	}

	releaseWorkflowResources(s.log(), s, workflowID)

	// Enforce ParentClosePolicy on children.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(statusDone))

	return nil
}

func (s *MySQLStore) completeWorkflowOnce(ctx context.Context, workflowID, workerID string, generation int64, result string, queryState map[string]string) error {
	// Coerce, as FinalizeWorkflowSegment does. The result column is jsonb on
	// PostgreSQL and JSON on MySQL, and the raw string is not guaranteed to be
	// either -- a workflow that continues as new never returned a value, so the
	// result here is "", which is not valid JSON. Writing it raw failed the
	// whole run with
	//
	//	pq: invalid input syntax for type json (22P02)
	//
	// so continue-as-new did not work at all on PostgreSQL. coerceResultJSON
	// existed for exactly this and was called from one path out of three.
	resultJSON := coerceResultJSON(ctx, s.log(), workflowID, result)

	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("complete workflow: begin: %w", err)
	}
	defer tx.Rollback()

	qsJSON := marshalQueryState(queryState)
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'done', result = ?, completed_at = NOW(6), completed_by = assigned_to, assigned_to = NULL,
		    query_state_version = query_state_version + IF(query_state <=> CAST(? AS JSON), 0, 1), query_state = ?
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, resultJSON, qsJSON, qsJSON, workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("complete workflow: rows affected: %w", err)
	}
	if n == 0 {
		// Another worker now owns this workflow. Roll back rather than
		// commit: the post-commit cleanup below is not safe to run on the
		// new owner's behalf.
		return ErrFenceLost
	}

	// No idempotency write on the success path. idempotency_keys.result was
	// written here and read nowhere, so cleat#1049 dropped the column; a
	// completed run now records nothing on that table. The failure path is
	// unchanged -- FailWorkflow and MoveToDeadLetterQueue still write
	// error_msg, still filtered `AND tenant_id`, which is where the Finding
	// S1 tenant-scope guard now lives.

	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// FailWorkflow marks a workflow as failed.
func (s *MySQLStore) FailWorkflow(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error {
	if err := s.retryingLockConflict("fail workflow", func() error {
		return s.failWorkflowOnce(ctx, workflowID, workerID, generation, errorMsg, errorCode, errorOp, queryState)
	}); err != nil {
		return err
	}

	releaseWorkflowResources(s.log(), s, workflowID)

	// Enforce ParentClosePolicy on children.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(statusFailed))

	return nil
}

func (s *MySQLStore) failWorkflowOnce(ctx context.Context, workflowID, workerID string, generation int64, errorMsg, errorCode, errorOp string, queryState map[string]string) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("fail workflow: begin: %w", err)
	}
	defer tx.Rollback()

	qsParam := queryStateUpdateParam(queryState)
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'failed',
		    error_msg = ?,
		    error_code = ?,
		    error_op = ?,
		    completed_at = NOW(6),
		    completed_by = assigned_to, assigned_to = NULL,
		    query_state_version = query_state_version + IF(query_state <=> COALESCE(CAST(? AS JSON), query_state), 0, 1),
		    query_state = COALESCE(?, query_state)
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, errorMsg, errorCode, errorOp, qsParam, qsParam, workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("fail workflow: rows affected: %w", err)
	}
	if n == 0 {
		// Another worker now owns this workflow. Roll back rather than
		// commit: the idempotency-key write and post-commit cleanup below
		// are not safe to run on the new owner's behalf.
		return ErrFenceLost
	}

	// Record idempotency error within the transaction (best-effort).
	if _, err := tx.ExecContext(ctx,
		`UPDATE idempotency_keys SET error_msg = ? WHERE workflow_id = ? AND tenant_id = ?`,
		errorMsg, workflowID, s.tenantID); err != nil {
		if isDeadlockError(err) || isLockWaitTimeout(err) {
			return err
		}
		s.log().WarnContext(ctx, "idempotency update failed", "error", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// mysqlMaxWakeTime is the latest wake time the MySQL store writes (cleat#4621).
//
// workflow_instances.next_wake_at is a timestamp(6) column (migrations/mysql/001_schema.sql), and a TIMESTAMP ends at 2038-01-19 03:14:07 UTC. A wait that lands later, which a
// guest asks for in a hundred ways (AwaitPromise or AwaitSignals with WaitForever, which the engine clamps to 100 years, or a sleep of decades), made the suspension's write fail,
// and the RUN failed with a permanent error: `Error 1292 (22007): Incorrect datetime value: '2126-11-06 ...' for column 'next_wake_at'` (measured on MySQL 8.4). PostgreSQL's
// timestamptz and SQL Server's datetime2 take such a time (measured, see the test), so this is a MySQL-only limit.
//
// The write is capped here instead of migrating the column: 2038-01-01 UTC, which leaves 18 days of margin for the connection's time zone and for the clamp itself. A capped run
// is woken at the cap, which is EARLY with respect to the wait it is in, and the wait handles an early wake as it does any other: it re-reads its store, finds nothing settled and
// not yet past its own recorded deadline, and suspends again, writing the cap again (measured in cmd/cleat-worker/a_wait_past_the_mysql_timestamp_range_parks_test.go). The cap is
// applied to the VALUE WRITTEN and never to what a history records, as clampGuestMs is.
var mysqlMaxWakeTime = time.Date(2038, time.January, 1, 0, 0, 0, 0, time.UTC)

// capMySQLWakeTime bounds a wake time to what the MySQL column can hold. The zero time, which means "no wake time", is returned unchanged.
func capMySQLWakeTime(t time.Time) time.Time {
	if t.After(mysqlMaxWakeTime) {
		return mysqlMaxWakeTime
	}
	return t
}

// ReleaseWorkflow returns a workflow to the ready queue with a next wake time.
// Used when a workflow suspends (sleep/await signals).
func (s *MySQLStore) ReleaseWorkflow(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("release workflow: begin: %w", err)
	}
	defer tx.Rollback()

	// Same CASE as ReapStaleInstances, for the same reason: a workflow whose
	// terminal outcome is already recorded is not runnable work, and a release
	// that called it 'ready' would undo the distinction D6 created the
	// 'terminating' status to make. Either status is claimable, so the phase
	// runs again either way -- this is about the status telling the truth
	// while it waits.
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = ?
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, capMySQLWakeTime(nextWakeAt), workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return err
	}

	// A zero-row update is a lost fence, not a failure and not a success.
	// Reported rather than discarded because the caller branches on it:
	// cmd/cleat-worker's releaseWorkflow treats ErrFenceLost as "the no-op it
	// is" and logs at Debug, while any OTHER error is logged as "release
	// failed, workflow stays claimed until its lease expires" -- untrue of a
	// stale release on both counts. Until cleat#1223 that branch was dead on
	// PostgreSQL and MySQL, and the three sibling fenced writes (Complete,
	// Fail, Finalize) already reported a lost fence this way on all three
	// dialects.
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release workflow: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	return tx.Commit()
}

// ---------------------------------------------------------------------------
// StartNewRun
// ---------------------------------------------------------------------------

// StartNewRun creates a new workflow instance.
// If idempotencyKey is non-empty, provides exactly-once semantics: a subsequent
// call with the same key returns the existing workflow ID without creating a
// duplicate. Returns the workflow ID, whether it already existed, and any error.
// StartNewRun is the entry point without a concurrency key.
func (s *MySQLStore) StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int) (string, bool, error) {
	return s.startNewRun(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority, StartOptions{})
}

// StartNewRunWithConcurrencyKey records the key on the row in the INSERT that
// creates it. See the PostgreSQL implementation for why it is written by the
// insert and why this is not on the interface.
//
// The hash is computed in Go here, matching AcquireConcurrencyKey on this
// store; PostgreSQL hashes in SQL. That split is not tidiness -- it is how the
// existing rows were written, and migration 058 records what happens when the
// two conventions meet.
func (s *MySQLStore) StartNewRunWithConcurrencyKey(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int, concurrencyKey string) (string, bool, error) {
	return s.startNewRun(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority, StartOptions{ConcurrencyKey: concurrencyKey})
}

// StartNewRunWithOptions records every per-run value a start can set, in the
// INSERT that creates the run. See StartOptions.
func (s *MySQLStore) StartNewRunWithOptions(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int, opts StartOptions) (string, bool, error) {
	if err := opts.Validate(); err != nil {
		return "", false, err
	}
	return s.startNewRun(ctx, runID, defName, defVersion, input, idempotencyKey, tenantID, priority, opts)
}

func (s *MySQLStore) startNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int, opts StartOptions) (string, bool, error) {
	concurrencyKey := opts.ConcurrencyKey
	runInstanceMs := msOrNil(opts.RunLimits.WasmInstanceTimeout)
	runWallClockMs := msOrNil(opts.RunLimits.WasmWallClockCeiling)
	runRetryMs := msOrNil(opts.RunLimits.HostRetryBudget)
	runMaxWorkflowMs := msOrNil(opts.RunLimits.MaxWorkflowDuration)
	// TYPED nils, not `any(nil)`. go-mssqldb infers the parameter type from the
	// Go value, and an untyped nil arrives as NVARCHAR NULL -- which SQL Server
	// refuses to put in a VARBINARY(32) column: "Implicit conversion from data
	// type nvarchar to varbinary is not allowed". A *string and a []byte carry
	// their own types, so NULL arrives as the right kind of NULL.
	//
	// It failed on the NO-KEY path, which is every ordinary run, so this is not
	// an edge case -- it is the common one.
	var ckText *string
	var ckHash []byte
	if concurrencyKey != "" {
		h := sha256.Sum256([]byte(concurrencyKey))
		ckText, ckHash = &concurrencyKey, h[:]
	}
	if runID == "" {
		runID = uuid.New().String()
	}
	if idempotencyKey != "" {
		// RETRIED ON A LOCK CONFLICT. cleat#1753.
		//
		// Concurrent starts sharing one key each run DELETE-then-INSERT against
		// the same key_hash. InnoDB takes a next-key lock on the index record the
		// DELETE scans -- under REPEATABLE READ, which is the default and what
		// cleat runs on -- and the racers then need insert-intention locks in each
		// other's locked range. InnoDB picks a victim and returns 1213.
		//
		// The victim's transaction is rolled back WHOLE, so nothing it wrote
		// survives and replaying it is sound -- the same argument the SQL Server
		// paths already make for their deadlock retries. On the retry the winner's
		// row is committed, so the INSERT IGNORE reports 0 and the caller takes the
		// replay path, which is the answer it should have had.
		//
		// POSTGRES DOES NOT NEED THIS and SQL Server already had it, which is why
		// this surfaced on one dialect: Postgres does not gap-lock the range a
		// non-matching DELETE scans, so its racers serialise on the unique index
		// alone and never form a cycle. Measured -- 8 racers, one key:
		//
		//	postgres  answered=8 replays=7 errors=0
		//	mysql     answered=1 replays=0 errors=7   all 1213
		//	mssql     answered=8 replays=7 errors=0
		return s.startNewRunUnderIdempotencyKey(ctx, runID, defName, defVersion,
			input, idempotencyKey, tenantID, priority, ckText, ckHash,
			runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs)
	}

	// No idempotency key -- normal flow.
	tx, err := s.beginTx(ctx)
	if err != nil {
		return "", false, fmt.Errorf("start new run: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority, concurrency_key, concurrency_key_hash, run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms)
		VALUES (?, ?, ?, 'ready', ?,
		        COALESCE((SELECT task_queue FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?), 'default'),
		        ?, ?, ?, ?, ?, ?, ?, ?)
	`, runID, defName, defVersion, input, defName, defVersion, tenantID, tenantID, priority, ckText, ckHash, runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs)
	if err != nil {
		return "", false, fmt.Errorf("start new run: %w", err)
	}
	return runID, false, tx.Commit()
}

// ---------------------------------------------------------------------------
// ContinueAsNew
// ---------------------------------------------------------------------------

// ContinueAsNew atomically creates a new workflow run AND completes the
// current one in a single database transaction. If the transaction fails
// neither operation takes effect. Returns the new run ID on success.
func (s *MySQLStore) ContinueAsNew(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	var newRunID string
	if err := s.retryingLockConflict("continue as new", func() error {
		var err error
		newRunID, err = s.continueAsNewOnce(ctx, currentRunID, workerID, generation, defName, defVersion, newInput, newEvents, result, queryState, priority)
		return err
	}); err != nil {
		return "", err
	}

	releaseWorkflowResources(s.log(), s, currentRunID)
	s.enforceParentClosePolicy(context.Background(), currentRunID,
		fmt.Sprintf("parent continued as new (run %s)", newRunID))

	return newRunID, nil
}

func (s *MySQLStore) continueAsNewOnce(ctx context.Context, currentRunID, workerID string, generation int64, defName string, defVersion int, newInput json.RawMessage, newEvents []EventRecord, result string, queryState map[string]string, priority int) (string, error) {
	seed := continueAsNewSeed(ctx, s.log(), currentRunID, newEvents) // cleat#5050: reads nothing, cannot fail
	// Coerce, as FinalizeWorkflowSegment does. The result column is jsonb on
	// PostgreSQL and JSON on MySQL, and the raw string is not guaranteed to be
	// either -- a workflow that continues as new never returned a value, so the
	// result here is "", which is not valid JSON. Writing it raw failed the
	// whole run with
	//
	//	pq: invalid input syntax for type json (22P02)
	//
	// so continue-as-new did not work at all on PostgreSQL. coerceResultJSON
	// existed for exactly this and was called from one path out of three.
	resultJSON := coerceResultJSON(ctx, s.log(), currentRunID, result)

	tx, err := s.beginTx(ctx)
	if err != nil {
		return "", fmt.Errorf("continue as new: begin: %w", err)
	}
	defer tx.Rollback()

	// Append events within the same transaction.
	if err := s.appendEventsInTx(ctx, tx, currentRunID, newEvents); err != nil {
		return "", fmt.Errorf("continue as new: append events: %w", err)
	}

	// Use the store's tenant scope to preserve tenant isolation.
	// Create the new workflow run.
	// Use the store's tenant scope to preserve tenant isolation.
	newRunID := uuid.New().String()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority, continued_from, parent_workflow_id, parent_close_policy)
		-- parent_workflow_id and parent_close_policy are INHERITED from the run
		-- being continued, not left NULL. A child that continues as new is
		-- still its parent's child: enforceParentClosePolicy selects on
		-- parent_workflow_id and NULL matches nothing, so a TERMINATE parent
		-- left every continued iteration running while reporting that it had
		-- stopped its child (cleat#955). Measured against a plain sibling
		-- child as a control -- that one WAS stopped by the same call, so the
		-- policy was working and only the link was missing.
		SELECT ?, ?, ?, 'ready', ?,
		       COALESCE((SELECT task_queue FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?), 'default'),
		       ?, ?, ?, p.parent_workflow_id, p.parent_close_policy
		FROM workflow_instances p WHERE p.id = ?
	`, newRunID, defName, defVersion, newInput, defName, defVersion, s.tenantID, s.tenantID, priority, currentRunID, currentRunID)
	if err != nil {
		return "", fmt.Errorf("continue as new: start new run: %w", err)
	}

	// Complete the current run.
	qsJSON := marshalQueryState(queryState)
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'done', result = ?, completed_at = NOW(6), completed_by = assigned_to, assigned_to = NULL,
		    query_state_version = query_state_version + IF(query_state <=> CAST(? AS JSON), 0, 1), query_state = ?
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, resultJSON, qsJSON, qsJSON, currentRunID, workerID, s.tenantID, generation)
	if err != nil {
		return "", fmt.Errorf("continue as new: complete old run: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("continue as new: rows affected: %w", err)
	}
	if n == 0 {
		// Another worker now owns this workflow. Roll back rather than
		// commit: this also discards the new run row we just inserted, so
		// a lost fence leaves no orphaned, unreachable continuation run
		// behind.
		return "", ErrFenceLost
	}

	// Carry the signals the old run had not consumed to the run that continues the workflow (cleat#4340). After the old run's row was updated above, so every delivery that held it has committed.
	if _, err := tx.ExecContext(ctx, `UPDATE workflow_signals SET workflow_id = ? WHERE workflow_id = ? AND tenant_id = ?`, newRunID, currentRunID, s.tenantID); err != nil {
		return "", fmt.Errorf("continue as new: carry the pending signals: %w", err)
	}
	// A cooperative cancel requested on the old run and not yet seen belongs to the WORKFLOW too (cleat#4340); see PostgresStore.ContinueAsNew. Read after the old run's row was updated
	// above, which holds it, so a RequestCancellation (which locks that row first) cannot change it before this commits.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances n
		JOIN workflow_instances o ON o.id = ? AND o.tenant_id = ?
		SET n.cancellation_requested = true, n.cancellation_reason = o.cancellation_reason
		WHERE n.id = ? AND n.tenant_id = ? AND o.cancellation_requested
	`, currentRunID, s.tenantID, newRunID, s.tenantID); err != nil {
		return "", fmt.Errorf("continue as new: carry the cancellation request: %w", err)
	}

	// cleat#5050: the successor's seed row, written in the transaction that creates it. newRunID was inserted by THIS transaction, so no event
	// precedes step 0 and the chain starts at "" with no read (withRunCreatedInThisTx). It reads nothing, so it adds no new terminal failure.
	if len(seed) > 0 {
		if err := s.appendEventsInTx(withRunCreatedInThisTx(ctx, newRunID), tx, newRunID, seed); err != nil {
			return "", fmt.Errorf("continue as new: write the successor's carried wait deadlines: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return "", err
	}
	return newRunID, nil
}

// ---------------------------------------------------------------------------
// FinalizeWorkflowSegment
// ---------------------------------------------------------------------------

// FinalizeWorkflowSegment atomically appends new events and updates the
// workflow status in a single database transaction. This eliminates the
// race between AppendEventHistoryBatch and the subsequent CompleteWorkflow /
// FailWorkflow / ReleaseWorkflow call.
//
// finalStatus must be one of:
//   - "done"  — marks the workflow as completed with the given result
//   - "ready" — returns the workflow to the ready queue (suspend)
//
// There is no "failed" here. A real failure goes through FailWorkflow, not
// this method or the finalize_workflow_status procedure it calls -- cleat#1973.
//
// Fields not relevant to the chosen status are ignored.
func (s *MySQLStore) finalizeWorkflowSegmentInner(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	if !validFinalStatus(finalStatus) {
		return fmt.Errorf("finalize workflow: unknown final status: %s", finalStatus)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("finalize workflow: begin tx: %w", err)
	}
	defer tx.Rollback()

	// cleat#3782: a segment that ends `ready` on a child await first share-locks the awaited rows that are this run's children, before anything else in this
	// transaction. A child that committed `done` is seen now, and a child's write in flight is waited for; one that starts after the lock waits for this commit,
	// and its own wake then finds this run `ready`. Reset first: a retried attempt starts from nothing.
	setChildWakeFired(ctx, false)
	var childDue bool
	if finalStatus == "ready" {
		if cw, ok := childWakeFrom(ctx); ok {
			due, err := s.lockAwaitedChildrenTx(ctx, tx, runID, cw)
			if err != nil {
				return fmt.Errorf("finalize workflow: check awaited children: %w", err)
			}
			childDue = due
		}
	}

	// Append new events within the same transaction.
	if err := s.appendEventsInTx(ctx, tx, runID, newEvents); err != nil {
		return fmt.Errorf("finalize workflow: append events: %w", err)
	}

	// Delegate the terminal UPDATEs (status, idempotency, parent wake,
	// await_child population) to a server-side stored procedure.
	// This replaces 5 individual round-trips with 1 procedure call.
	qsJSON := marshalQueryState(queryState)
	resultJSON := coerceResultJSON(ctx, s.log(), runID, result)

	// p_next_wake_at is only meaningful for the "ready" status; callers
	// finalizing as "done"/"failed" routinely pass the zero time.Time{}.
	// The go-sql-driver/mysql driver encodes a Go zero time as MySQL's
	// legacy zero-date sentinel "0000-00-00 00:00:00", which MySQL's
	// default strict sql_mode (NO_ZERO_DATE, on by default since 5.7)
	// rejects with Error 1292 "Incorrect datetime value". Postgres and
	// MSSQL both accept a year-1 timestamp fine, so this is MySQL-only.
	// Pass NULL instead when the caller didn't supply a real time.
	var nextWakeParam interface{}
	if !nextWakeAt.IsZero() {
		nextWakeParam = capMySQLWakeTime(nextWakeAt)
	}

	var fenceHeld bool
	if err := tx.QueryRowContext(ctx, `
		CALL finalize_workflow_status(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, runID, workerID, generation, finalStatus, resultJSON, errorCode, errorOp, string(qsJSON), nextWakeParam, s.notifyChannel).Scan(&fenceHeld); err != nil {
		return fmt.Errorf("finalize workflow: %w", err)
	}

	if !fenceHeld {
		// Another worker now owns this workflow (e.g. this worker stalled,
		// was reaped, and the workflow was reclaimed). Roll back rather
		// than commit: the events we just appended belong to a segment
		// that is no longer valid, and none of the post-commit cleanup
		// below is safe to run on the new owner's behalf.
		return ErrFenceLost
	}

	// cleat#3782: the procedure has written this run `ready` with the caller's wake; an awaited child that was already settled brings it forward to now.
	var childWoke bool
	if childDue {
		woke, err := s.wakeParentNowTx(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("finalize workflow: wake on settled child: %w", err)
		}
		childWoke = woke
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	setChildWakeFired(ctx, childWoke)

	// Best-effort cleanup for terminal statuses (post-commit).
	if finalStatus == "done" || finalStatus == "failed" {
		releaseWorkflowResources(s.log(), s, runID)
		s.enforceParentClosePolicy(context.Background(), runID, parentOutcomeMessage(finalStatus))
	}

	return nil
}

// ---------------------------------------------------------------------------
// Heartbeat / HeartbeatBatchFenced
// ---------------------------------------------------------------------------

// Heartbeat updates the heartbeat timestamp to prevent timeout.
// Returns false if the workflow is no longer assigned to this worker.
func (s *MySQLStore) Heartbeat(ctx context.Context, workflowID, workerID string, generation int64) (bool, error) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances
		SET heartbeat_at = NOW(6)
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return false, fmt.Errorf("heartbeat: %w", err)
	}
	n, _ := result.RowsAffected()
	return n > 0, nil
}

// HeartbeatBatchFenced is PostgresStore.HeartbeatBatchFenced's MySQL twin --
// see that doc comment and the interface's. cleat#2008 replaced
// BatchHeartbeat with this at the worker's one call site rather than running
// both.
func (s *MySQLStore) HeartbeatBatchFenced(ctx context.Context, workerID string, runs []GenerationKey) ([]string, error) {
	if len(runs) == 0 {
		return nil, nil
	}
	byID := make(map[string]int64, len(runs))
	ids := make([]string, 0, len(runs))
	args := make([]any, 0, len(runs)+2)
	for _, r := range runs {
		byID[r.WorkflowID] = r.Generation
		ids = append(ids, r.WorkflowID)
		args = append(args, r.WorkflowID)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: begin: %w", err)
	}
	defer tx.Rollback()

	// FOR UPDATE holds these rows through the UPDATE below, in the same
	// transaction -- a reclaim landing between a check and a separate update
	// statement is exactly the race this exists to close, not reopen.
	idClause := inClausePlaceholders(len(ids))
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`
		SELECT id, generation FROM workflow_instances
		WHERE assigned_to = ? AND status = 'running' AND tenant_id = ? AND id IN (%s)
		FOR UPDATE
	`, idClause), append([]any{workerID, s.tenantID}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: select: %w", err)
	}
	eligible := make([]string, 0, len(runs))
	eligibleSet := make(map[string]bool, len(runs))
	for rows.Next() {
		var id string
		var gen int64
		if err := rows.Scan(&id, &gen); err != nil {
			rows.Close()
			return nil, fmt.Errorf("heartbeat batch fenced: scan: %w", err)
		}
		if wantGen, ok := byID[id]; ok && wantGen == gen {
			eligible = append(eligible, id)
			eligibleSet[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("heartbeat batch fenced: rows: %w", err)
	}
	rows.Close()

	lost := make([]string, 0, len(runs))
	for _, id := range ids {
		if !eligibleSet[id] {
			lost = append(lost, id)
		}
	}

	if len(eligible) > 0 {
		eligibleArgs := make([]any, 0, len(eligible)+1)
		for _, id := range eligible {
			eligibleArgs = append(eligibleArgs, id)
		}
		eligibleArgs = append(eligibleArgs, s.tenantID)
		eligibleClause := inClausePlaceholders(len(eligible))
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
			UPDATE workflow_instances SET heartbeat_at = NOW(6) WHERE id IN (%s) AND tenant_id = ?
		`, eligibleClause), eligibleArgs...); err != nil {
			return nil, fmt.Errorf("heartbeat batch fenced: update: %w", err)
		}
	}
	return lost, tx.Commit()
}

// ---------------------------------------------------------------------------
// MoveToDeadLetterQueue
// ---------------------------------------------------------------------------

// MoveToDeadLetterQueue marks a workflow as dead_lettered because it failed
// after exhausting all retry attempts. This is a terminal status similar to
// 'failed' but indicates the workflow was retried without success.
func (s *MySQLStore) MoveToDeadLetterQueue(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	if err := s.retryingLockConflict("move to dead letter queue", func() error {
		return s.moveToDeadLetterQueueOnce(ctx, workflowID, workerID, generation, errMsg, errorCode, errorOp, queryState)
	}); err != nil {
		return err
	}

	releaseWorkflowResources(s.log(), s, workflowID)

	// Enforce ParentClosePolicy on children.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(statusDeadLettered))

	return nil
}

func (s *MySQLStore) moveToDeadLetterQueueOnce(ctx context.Context, workflowID, workerID string, generation int64, errMsg, errorCode, errorOp string, queryState map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move to dead letter queue: begin: %w", err)
	}
	defer tx.Rollback()

	qsParam := queryStateUpdateParam(queryState)
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'dead_lettered', error_msg = ?, error_code = ?, error_op = ?,
		    completed_at = NOW(6), completed_by = assigned_to, assigned_to = NULL,
		    query_state_version = query_state_version + IF(query_state <=> COALESCE(CAST(? AS JSON), query_state), 0, 1),
		    query_state = COALESCE(?, query_state)
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, errMsg, errorCode, errorOp, qsParam, qsParam, workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("move to dead letter queue: rows affected: %w", err)
	}
	if n == 0 {
		// Another worker now owns this workflow. Roll back rather than
		// commit: the idempotency-key write and post-commit cleanup below
		// are not safe to run on the new owner's behalf.
		return ErrFenceLost
	}

	// Record idempotency error within the transaction (best-effort).
	if _, err := tx.ExecContext(ctx,
		`UPDATE idempotency_keys SET error_msg = ? WHERE workflow_id = ? AND tenant_id = ?`,
		errMsg, workflowID, s.tenantID); err != nil {
		if isDeadlockError(err) || isLockWaitTimeout(err) {
			return err
		}
		s.log().WarnContext(ctx, "idempotency update failed", "error", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	return nil
}

// RetryWorkflow moves a dead_lettered workflow back to a runnable state.
func (s *MySQLStore) RetryWorkflow(ctx context.Context, workflowID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances w
		LEFT JOIN workflow_instances s ON s.continued_from = w.id AND s.tenant_id = w.tenant_id
		SET w.status = 'ready', w.completed_by = w.assigned_to, w.assigned_to = NULL, w.heartbeat_at = NULL,
		    w.error_msg = NULL, w.error_code = NULL, w.error_op = NULL,
		    w.next_wake_at = NOW(6)
		WHERE w.id = ? AND w.status = 'dead_lettered' AND w.tenant_id = ? AND s.id IS NULL
	`, workflowID, s.tenantID)
	return err
}

// ---------------------------------------------------------------------------
// ReapStaleInstances
// ---------------------------------------------------------------------------

// ReapStaleInstances reclaims workflow instances that have been running
// but whose heartbeat has not been updated within the given timeout.
// Returns the number of instances reclaimed.
//
// Runs in an explicit transaction, which this did not always do. A bare
// autocommit ExecContext sends the statement and lets the server run it to
// completion regardless of the caller's context: measured against a real
// MySQL instance under interpolateParams=true (cleat#2005's follow-up
// review), a reap issued right as a database stall began returned "deadline
// exceeded" to the caller and STILL reclaimed the live run once the stall
// cleared, because cancelling the client-side wait does not stop a
// statement the server already has. An explicit transaction gives this the
// same fail-closed property PostgresStore and MSSQLStore already have from
// their own beginTx/rollback shape: a cancelled context means tx.Commit
// itself returns an error and nothing lands, rather than a self-contained
// autocommit statement finishing on its own.
func (s *MySQLStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances: begin: %w", err)
	}
	defer tx.Rollback()

	// See PostgresStore.ReapStaleInstances: a workflow reaped mid-defer-phase
	// goes back to 'terminating', because its terminal outcome is already
	// decided and calling it 'ready' would undo the distinction D6 created the
	// status to make.
	// The derived table is not decoration: MySQL rejects a LIMIT inside an
	// IN subquery ("This version of MySQL doesn't yet support 'LIMIT & IN/ALL/
	// ANY/SOME subquery'"), and wrapping it in SELECT ... FROM (...) t is the
	// documented way round. See the interface doc for why the sweep is bounded.
	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, heartbeat_at = NULL, generation = generation + 1,
		    reclaim_count = reclaim_count + 1
		WHERE id IN (
		    SELECT id FROM (
		        SELECT id FROM workflow_instances
		        WHERE status = 'running'
		          AND heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND
		          AND (heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND OR held_generation = generation)
		          AND tenant_id = ?
		        ORDER BY heartbeat_at
		        LIMIT ?
		    ) t
		)
	`, heldStaleness(ctx, timeout).Microseconds(), timeout.Microseconds(), s.tenantID, reapLimitArg(limit))
	if err != nil {
		return 0, fmt.Errorf("reap stale instances: %w", err)
	}
	n, _ := result.RowsAffected()
	return int(n), tx.Commit()
}

// ListStaleHolders satisfies StaleHolderReaper. Same tenant scoping and
// same status='running'/heartbeat_at predicate as ReapStaleInstances --
// see that method's doc and StaleHolderReaper's doc for why the two are
// allowed to race.
func (s *MySQLStore) ListStaleHolders(ctx context.Context, timeout time.Duration, limit int) ([]StaleHold, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("list stale holders: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id, generation, assigned_to FROM workflow_instances
		WHERE status = 'running'
		  AND heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND
		  AND (heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND OR held_generation = generation)
		  AND tenant_id = ?
		ORDER BY heartbeat_at
		LIMIT ?
	`, heldStaleness(ctx, timeout).Microseconds(), timeout.Microseconds(), s.tenantID, reapLimitArg(limit))
	if err != nil {
		return nil, fmt.Errorf("list stale holders: %w", err)
	}
	defer rows.Close()

	var holders []StaleHold
	for rows.Next() {
		var h StaleHold
		var assignedTo sql.NullString
		if err := rows.Scan(&h.Key.WorkflowID, &h.Key.Generation, &assignedTo); err != nil {
			return nil, fmt.Errorf("list stale holders: scan: %w", err)
		}
		h.AssignedTo = assignedTo.String
		holders = append(holders, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stale holders: rows: %w", err)
	}
	return holders, tx.Commit()
}

// ReapStaleInstancesExcept satisfies StaleHolderReaper. Identical to
// ReapStaleInstances, with one added predicate excluding any (id,
// generation) row-value pair named in exclude. MySQL's row subquery IN
// (documented since 4.1, unlike its table-value-constructor VALUES syntax
// which is 8.0.19+ only) is used rather than an array bind, because the
// driver has no array parameter type to bind a Go slice to -- the
// placeholder list is built to match len(exclude), and an empty exclude
// renders no clause at all rather than an empty, always-false IN().
func (s *MySQLStore) ReapStaleInstancesExcept(ctx context.Context, timeout time.Duration, limit int, exclude []GenerationKey) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances except: begin: %w", err)
	}
	defer tx.Rollback()

	excludeClause := ""
	args := []any{heldStaleness(ctx, timeout).Microseconds(), timeout.Microseconds(), s.tenantID}
	if len(exclude) > 0 {
		pairs := make([]string, len(exclude))
		for i, k := range exclude {
			pairs[i] = "(?, ?)"
			args = append(args, k.WorkflowID, k.Generation)
		}
		excludeClause = "AND (id, generation) NOT IN (" + strings.Join(pairs, ", ") + ")\n\t\t          "
	}
	args = append(args, reapLimitArg(limit))

	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, heartbeat_at = NULL, generation = generation + 1,
		    reclaim_count = reclaim_count + 1
		WHERE id IN (
		    SELECT id FROM (
		        SELECT id FROM workflow_instances
		        WHERE status = 'running'
		          AND heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND
		          AND (heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND OR held_generation = generation)
		          AND tenant_id = ?
		          `+excludeClause+`
		        ORDER BY heartbeat_at
		        LIMIT ?
		    ) t
		)
	`, args...)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances except: %w", err)
	}
	n, _ := result.RowsAffected()
	return int(n), tx.Commit()
}

// PingDB satisfies DBPinger: a bounded round trip with no workflow-specific
// query, so a worker with nothing in flight still has a way to prove it can
// reach the database. See DBPinger's doc comment for why this exists.
func (s *MySQLStore) PingDB(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// StaleSetShape satisfies DBStallDetector. Same tenant scoping and same
// status='running' population as ReapStaleInstances. MySQL has no FILTER
// (WHERE ...) clause, so this uses CASE WHEN in place of Postgres's FILTER
// -- same aggregates, different syntax.
func (s *MySQLStore) StaleSetShape(ctx context.Context, timeout, missedBeatTimeout time.Duration) (StaleSetShape, error) {
	var shape StaleSetShape
	var oldest, newest sql.NullTime
	var noRecentHeartbeat int
	missedBeatMicros := missedBeatTimeout.Microseconds()
	staleMicros := timeout.Microseconds()
	err := s.db.QueryRowContext(ctx, `
		SELECT
		    COUNT(*),
		    COUNT(CASE WHEN heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND THEN 1 END),
		    COUNT(DISTINCT CASE WHEN heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND THEN assigned_to END),
		    MIN(CASE WHEN heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND THEN heartbeat_at END),
		    MAX(CASE WHEN heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND THEN heartbeat_at END),
		    COUNT(CASE WHEN heartbeat_at < NOW(6) - INTERVAL ? MICROSECOND THEN 1 END),
		    CASE WHEN MAX(heartbeat_at) < NOW(6) - INTERVAL ? MICROSECOND THEN 1 ELSE 0 END,
		    COUNT(DISTINCT assigned_to)
		FROM workflow_instances
		WHERE status = 'running' AND tenant_id = ?
	`, missedBeatMicros, missedBeatMicros, missedBeatMicros,
		missedBeatMicros, staleMicros, missedBeatMicros, s.tenantID,
	).Scan(&shape.Running, &shape.MissedBeat, &shape.MissedBeatDistinctAssignedTo,
		&oldest, &newest, &shape.Stale, &noRecentHeartbeat, &shape.DistinctAssignedTo)
	if err != nil {
		return StaleSetShape{}, fmt.Errorf("stale set shape: %w", err)
	}
	shape.NoRecentHeartbeat = noRecentHeartbeat != 0
	if oldest.Valid {
		shape.MissedBeatOldest = oldest.Time
	}
	if newest.Valid {
		shape.MissedBeatNewest = newest.Time
	}
	return shape, nil
}

// ---- ParentClosePolicy ----

// enforceParentClosePolicy applies ParentClosePolicy to all child workflows
// of the given parent workflow. Runs as a best-effort operation.
// enforceParentClosePolicy applies a closing parent's policy to its children.
//
// Two defects, both from IMPROVEMENT-PLAN.md 2.50. It discarded the result of
// both ExecContext calls, so a failure was structurally invisible: the
// children of a closed parent were unaffected by its policy and nothing
// recorded it. And it used no transaction at all, so the two statements could
// apply partially -- TERMINATE children failed while REQUEST_CANCEL children
// were left unflagged, or the reverse, with no way to tell afterwards.
//
// Both are fixed here. The function stays void: the contract with callers has
// not changed, only whether a failure is observable.
//
// outcomeMsg names what happened to the closing parent -- cleat#1978. See
// parentOutcomeMessage (engine/store_lifecycle.go, dialect-independent) and
// PostgresStore.enforceParentClosePolicy's doc comment for the full story.
func (s *MySQLStore) enforceParentClosePolicy(ctx context.Context, parentWorkflowID, outcomeMsg string) {
	s.enforceParentClosePolicyAt(ctx, parentWorkflowID, 0, outcomeMsg)
}

// enforceParentClosePolicyAt is enforceParentClosePolicy with the recursion
// depth carried explicitly. See cascadeIntoClosedChildren.
//
// Retry the whole enforcement transaction on InnoDB deadlocks and lock wait
// timeouts (cleat#4410). The parent has already closed, so dropping a failed
// attempt could leave its children running with no later enforcement.
func (s *MySQLStore) enforceParentClosePolicyAt(ctx context.Context, parentWorkflowID string, depth int, outcomeMsg string) {
	// Collected before the transaction: see releaseTerminatedChildren.
	terminated, err := s.childrenClosedByTerminate(ctx, parentWorkflowID)
	if err != nil {
		s.log().WarnContext(ctx, "enforceParentClosePolicy: could not list TERMINATE children; their concurrency keys and sticky-worker assignments stay held until TTL",
			"parent_workflow_id", parentWorkflowID, "error", err)
	}

	if err := s.retryingLockConflict("enforce parent close policy", func() error {
		return s.enforceParentClosePolicyOnce(ctx, parentWorkflowID, outcomeMsg)
	}); err != nil {
		msg := "enforceParentClosePolicy: failed; children of a closed parent are unaffected by its close policy"
		var step *closePolicyStepError
		if errors.As(err, &step) {
			msg = step.msg
		}
		s.log().WarnContext(ctx, msg, "parent_workflow_id", parentWorkflowID, "error", err)
		return
	}

	releaseTerminatedChildren(s.log(), s, terminated)
	// Every child this cascade closed was just TERMINATEd, so its own
	// children hear "parent workflow was terminated" regardless of what
	// closed the root parent -- see PostgresStore's identical comment.
	childOutcomeMsg := parentOutcomeMessage(statusTerminated)
	cascadeIntoClosedChildren(s.log(), depth, terminated, func(id string, d int) {
		s.enforceParentClosePolicyAt(ctx, id, d, childOutcomeMsg)
	})
}

// closePolicyStepError carries which step of enforceParentClosePolicyOnce failed and the log message that has always named it, so that running the
// transaction again does not cost the diagnostics: the final WARN says the same thing it said before, with the error underneath it.
type closePolicyStepError struct {
	msg string
	err error
}

func (e *closePolicyStepError) Error() string { return e.msg + ": " + e.err.Error() }
func (e *closePolicyStepError) Unwrap() error { return e.err }

// enforceParentClosePolicyOnce is one attempt of the transaction enforceParentClosePolicyAt runs: begin, the three arms, commit. Every failure is a
// *closePolicyStepError so retryingLockConflict can classify the cause through it with errors.As.
func (s *MySQLStore) enforceParentClosePolicyOnce(ctx context.Context, parentWorkflowID, outcomeMsg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return &closePolicyStepError{"enforceParentClosePolicy: begin failed; children of a closed parent are unaffected by its close policy", err}
	}
	defer tx.Rollback()

	// On small tables MySQL can pick a tenant/status index and lock unrelated
	// runs while checking their parent IDs. A concurrent completion already
	// holding a run's primary key can then deadlock while updating that same
	// index. Use the parent/policy index for all three locking scans.
	//
	// Terminate children with TERMINATE policy -- in two arms, split by
	// whether the child owes cleanup. See PostgresStore's for the reasoning;
	// both arms are in this one transaction, so the partition cannot apply
	// by halves. IMPROVEMENT-PLAN 3.114.
	//
	// MySQL binds `?` by TEXT POSITION, not by number -- the args below must
	// appear in the same order the placeholders appear in the query text.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances FORCE INDEX (idx_instances_parent_policy)
		SET status = 'terminated', error_msg = ?, error_op = 'parent_close', error_code = NULL,
		    pending_terminal_status = NULL, defer_phase_deadline = NULL,
		    completed_at = NOW(6),
		    completed_by = assigned_to, assigned_to = NULL, generation = generation + 1
		WHERE parent_workflow_id = ?
		  AND parent_close_policy = 'TERMINATE'
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
		  AND NOT `+deferPhaseOwedSQL+`
	`, outcomeMsg, parentWorkflowID, s.tenantID); err != nil {
		return &closePolicyStepError{"enforceParentClosePolicy: TERMINATE children not failed", err}
	}

	//nolint:gosec // G202: the concatenated fragments are compile-time constants -- statusTerminating and deferPhaseOwedSQL are consts in defer_phase.go, deferPhaseDeadlineMySQL is a Sprintf o
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances FORCE INDEX (idx_instances_parent_policy)
		SET status = '`+statusTerminating+`',
		    pending_terminal_status = 'terminated',
		    defer_phase_deadline = `+deferPhaseDeadlineMySQL+`,
		    error_msg = ?, error_op = 'parent_close', error_code = NULL,
		    next_wake_at = NOW(6),
		    assigned_to = NULL,
		    generation = generation + 1
		WHERE parent_workflow_id = ?
		  AND parent_close_policy = 'TERMINATE'
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
		  AND `+deferPhaseOwedSQL+`
	`, outcomeMsg, parentWorkflowID, s.tenantID); err != nil {
		return &closePolicyStepError{"enforceParentClosePolicy: TERMINATE children with defers not moved to their defer phase", err}
	}

	// Request cancellation for children with REQUEST_CANCEL policy.
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances FORCE INDEX (idx_instances_parent_policy)
		SET cancellation_requested = true
		WHERE parent_workflow_id = ?
		  AND parent_close_policy = 'REQUEST_CANCEL'
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
	`, parentWorkflowID, s.tenantID); err != nil {
		return &closePolicyStepError{"enforceParentClosePolicy: REQUEST_CANCEL children not flagged", err}
	}

	if err := tx.Commit(); err != nil {
		return &closePolicyStepError{"enforceParentClosePolicy: commit failed; children of a closed parent are unaffected by its close policy", err}
	}
	return nil
}

// terminateChildrenQuery selects the children the TERMINATE arm is about to
// fail, so their resources can be released after it commits. Its WHERE must
// stay identical to that UPDATE's, or the two disagree about which children
// were closed.
func (s *MySQLStore) childrenClosedByTerminate(ctx context.Context, parentWorkflowID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM workflow_instances
		WHERE parent_workflow_id = ?
		  AND parent_close_policy = 'TERMINATE'
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
		  AND NOT `+deferPhaseOwedSQL+`
	`, parentWorkflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	return scanWorkflowIDs(rows)
}

// finishClaim commits a claim transaction and enforces the claim-limit
// invariant, releasing any excess rather than truncating it away. See
// enforceClaimLimit in claim_limit.go for why.
func (s *MySQLStore) finishClaim(ctx context.Context, tx *sql.Tx, workerID string, limit int, wfs []*WorkflowInstance) ([]*WorkflowInstance, error) {
	keep, excess := enforceClaimLimit(ctx, s.log(), "mysql", workerID, limit, wfs)
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, wf := range excess {
		if err := s.ReleaseWorkflow(context.Background(), wf.ID, workerID, wf.Generation, wf.NextWakeAt); err != nil {
			s.log().ErrorContext(ctx, "releasing an over-claimed workflow failed; it stays claimed until its lease expires",
				"worker_id", workerID, "workflow_id", wf.ID, "error", err)
		}
	}
	return keep, nil
}

// FinalizeWorkflowSegment wraps finalizeWorkflowSegmentInner so that a backend
// refusing a JSON value it was handed becomes a classified error rather than
// driver text. cleat#1460.
//
// WRAPPED AT THE BOUNDARY, not at each return, and that is the point: this
// function has a dozen error paths and will grow more, and a classification
// applied at one of them is a classification the next one silently lacks.
// wrapRejectedResult returns anything it does not recognise unchanged, so the
// blanket wrap costs nothing and cannot mislabel an unrelated failure.
func (s *MySQLStore) FinalizeWorkflowSegment(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	err := wrapRejectedResult(
		s.finalizeWorkflowSegmentRetrying(ctx, runID, workerID, generation, newEvents,
			finalStatus, result, errorCode, errorOp, queryState, nextWakeAt),
		runID, result)
	return wrapMySQLFinalizeDBError(err, runID)
}

// wrapMySQLFinalizeDBError is wrapPostgresFinalizeDBError's MySQL
// counterpart (cleat#2805) -- see that function's doc comment for the
// shared reasoning (narrow scope, connection errors already intercepted
// upstream, context cancellation treated as transient, default permanent).
//
// isDeadlockError (1213) and isLockWaitTimeout (1205) are the same
// classifiers finalizeWorkflowSegmentRetrying, above, already uses to RETRY
// internally up to 8 times -- reaching this point on either code means
// every retry also lost. That does not change the classification: the
// server still guarantees each losing attempt's transaction was rolled
// back, so the failure is still about contention, not data, and ErrTransient
// still means "an operator/retry-policy may reasonably try this workflow
// again", which remains true after 8 losses to the same kind of contention.
func wrapMySQLFinalizeDBError(err error, workflowID string) error {
	if err == nil || errors.Is(err, ErrFenceLost) {
		return err
	}
	var ce *CleatError
	if errors.As(err, &ce) {
		return err
	}
	code := ErrPermanent
	switch {
	case isDeadlockError(err) || isLockWaitTimeout(err):
		code = ErrTransient
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		code = ErrTransient
	}
	return &CleatError{Code: code, Op: "finalize workflow", WorkflowID: workflowID, Err: err}
}

// finalizeWorkflowSegmentRetrying retries finalizeWorkflowSegmentInner's whole
// transaction when InnoDB refuses it with a lock conflict. cleat#1883.
//
// SAME SHAPE AS startNewRunUnderIdempotencyKey (cleat#1753/#1755), on a
// DIFFERENT call site -- isDeadlockError and isLockWaitTimeout already existed
// and this is the second place they were needed and were not called. The
// argument for safety is the same one that function's comment gives:
// finalizeWorkflowSegmentInner opens exactly one transaction
// (`tx, err := s.db.BeginTx`), does the event append and the terminal update
// inside it, and `defer tx.Rollback()` unwinds ALL of it on any error path.
// InnoDB's deadlock victim is rolled back server-side before it returns 1213,
// so a losing attempt leaves nothing committed and replaying it from the top
// is sound.
//
// FOUND BY A PORTS TEST, NOT BY READING THE START-PATH FIX. cleat#1883's
// samples-go/mysql leg -- TestRepeatsOfOneSignalDoNotReachAQuorum, which
// finalizes a workflow after several concurrent signal deliveries race to
// quorum -- terminated with status=failed and
// `error: "... append events in tx: increment event_count: Error 1213 ..."`,
// the same unretried code straight out of the same two classifiers, at a call
// site #1755 did not touch. Postgres and MSSQL passed the identical test:
// neither serialises concurrent UPDATEs to one row the way InnoDB's gap locks
// do, the same asymmetry #1753's comment measures for the start path.
//
// NO SLEEP BETWEEN ATTEMPTS, for the same reason as the start path: the
// victim's lock is already released by the time this returns, so there is
// nothing to wait for and a backoff would only add latency to the path a
// worker is blocking on to report a workflow's outcome. THAT ARGUMENT
// ANSWERS ONE QUESTION ONLY -- "is there a lock left to wait out" -- and
// the answer is no. It does not answer a SEPARATE question this call site
// actually has: whether N lockstep losers, released together, re-collide
// with EACH OTHER on an immediate retry. A sleep would likely reduce that
// too (cleat-review, reviewing cleat#2033), but raising the budget alone
// already measured clean (see below), so this file does not carry an
// unneeded mechanism on the strength of a plausible argument for it.
//
// 16, NOT 8 -- MEASURED, cleat#2033. Unlike the start path, this call site's
// contenders do not only shrink: with N finalizers racing the SAME fence,
// a losing attempt can deadlock against ANOTHER loser rather than the
// eventual winner, so more than one attempt is the common case here, not
// the exception. Instrumenting every exit (success or a non-retryable
// error) across 1000 rounds of 12 concurrent racers against a real MySQL
// 8.4.11: mean 2.65 attempts, p50=3, p90=5, p99=7, deepest ever reached
// was the 9th attempt (0-indexed 8) -- never beyond it in 12,000 calls.
// At the OLD bound of 8, that tail is exactly where it bites: 52 of 12,000
// racer-calls (0.43%) exhausted all 8 attempts and returned this error to
// the caller -- cleat#2033's CI failure, reproduced locally rather than
// assumed. 16 gives roughly 2x headroom over the observed worst case and
// measured clean (0 of 12,000) at the same sample size. Like the start
// path, the extra headroom costs nothing when unused: a deadlock victim's
// lock is already released, so a 16th attempt is exactly as cheap as a
// 2nd.
func (s *MySQLStore) finalizeWorkflowSegmentRetrying(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord, finalStatus string, result string, errorCode string, errorOp string, queryState map[string]string, nextWakeAt time.Time) error {
	const maxAttempts = 16

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := s.finalizeWorkflowSegmentInner(ctx, runID, workerID, generation, newEvents,
			finalStatus, result, errorCode, errorOp, queryState, nextWakeAt)
		if err == nil {
			return nil
		}
		if !isDeadlockError(err) && !isLockWaitTimeout(err) {
			return err
		}
		lastErr = err
	}
	// Reported as itself rather than as a bare 1213, for the same reason the
	// start path does: a caller seeing this has hit genuine sustained
	// contention on one workflow's finalize, and the attempt count is the
	// thing they can act on.
	return fmt.Errorf(
		"finalize workflow segment: %d attempts all lost a lock conflict: %w",
		maxAttempts, lastErr)
}

// startNewRunUnderIdempotencyKey runs the idempotent start, retrying the whole
// transaction when InnoDB refuses it with a lock conflict.
//
// THE CLASSIFIERS ALREADY EXISTED AND NOTHING CALLED THEM. isDeadlockError and
// isLockWaitTimeout are in mysql_store.go, have unit tests of their own, and had
// ZERO production callers before this -- so the engine could recognise 1213 and
// 1205 and never acted on either. cleat#1753 is what that cost.
//
// BOUNDED, AND THE BOUND IS A MARGIN RATHER THAN A MEASURED REQUIREMENT -- said
// that way round because the measurement does not support a tighter claim.
// Across 15 runs of 8 racers on one key, the DEEPEST retry index reached was 0:
// every racer that lost a lock conflict succeeded on its next attempt. So one
// retry sufficed every time it was observed, and 8 is headroom for a machine
// more contended than the one that measured it.
//
// The reason headroom is cheap here is structural: each attempt either commits
// or finds the winner already committed, so the population of contenders only
// shrinks. The retries exist to outlast a lock cycle, not to wait out a queue,
// and a run that genuinely needed all 8 would mean something other than this.
//
// NO SLEEP BETWEEN ATTEMPTS. The victim is chosen and rolled back immediately,
// so there is nothing to wait for -- the lock it needed is already released.
// A backoff here would add latency to the exact path a caller is blocking on.
func (s *MySQLStore) startNewRunUnderIdempotencyKey(
	ctx context.Context, runID, defName string, defVersion int, input json.RawMessage,
	idempotencyKey string, tenantID string, priority int,
	ckText *string, ckHash []byte,
	runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs any,
) (string, bool, error) {
	const maxAttempts = 8

	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		id, replayed, err := s.tryStartNewRunUnderIdempotencyKey(ctx, runID, defName,
			defVersion, input, idempotencyKey, tenantID, priority, ckText, ckHash,
			runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs)
		if err == nil {
			return id, replayed, nil
		}
		if !isDeadlockError(err) && !isLockWaitTimeout(err) {
			return "", false, err
		}
		lastErr = err
	}
	// Reported as itself rather than as a bare 1213, because a caller that sees
	// this has hit genuine sustained contention on one key and the attempt count
	// is the thing they can act on.
	return "", false, fmt.Errorf(
		"start new run under idempotency key: %d attempts all lost a lock conflict: %w",
		maxAttempts, lastErr)
}

// tryStartNewRunUnderIdempotencyKey is one attempt. Every path through it either
// commits or leaves the transaction rolled back, which is what makes the caller
// above free to run it again.
func (s *MySQLStore) tryStartNewRunUnderIdempotencyKey(
	ctx context.Context, runID, defName string, defVersion int, input json.RawMessage,
	idempotencyKey string, tenantID string, priority int,
	ckText *string, ckHash []byte,
	runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs any,
) (string, bool, error) {
	keyHash := sha256.Sum256([]byte(idempotencyKey))
	inputDigest := IdempotencyInputDigest(input)

	// Check for existing idempotency key, within this tenant.
	//
	// The tenant filter is not defence in depth: idempotency_keys was
	// keyed by key_hash alone, so an Idempotency-Key was global across
	// every tenant in the deployment. Two customers both choosing
	// "order-123" collided, and the second was handed the first's
	// workflow ID with alreadyExisted = true while its own workflow was
	// never started. The key is a client-supplied request header, so that
	// is the expected outcome of ordinary naming rather than an attack.
	// migrations/mysql/010_idempotency_keys_tenant_id.sql,
	// IMPROVEMENT-PLAN 3.10.
	var existingWfID string
	var existingDef sql.NullString
	var existingDigest sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT workflow_id, def_name, input_digest FROM idempotency_keys
		 WHERE key_hash = ? AND tenant_id = ? AND expires_at > NOW(6)`,
		keyHash[:], tenantID).Scan(&existingWfID, &existingDef, &existingDigest)
	if err == nil {
		// A hit must be for the SAME definition. NULL means the row predates
		// cleat#1047's backfill or its workflow has been purged -- unknown
		// rather than mismatched, so it is allowed through, which is exactly
		// today's behaviour for those rows.
		if existingDef.Valid && existingDef.String != defName {
			return "", false, fmt.Errorf("%w: key already started %q, this request names %q",
				ErrIdempotencyKeyDefMismatch, existingDef.String, defName)
		}
		if err := checkIdempotencyInput(existingDigest, inputDigest); err != nil {
			return "", false, err
		}
		return existingWfID, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	// THE EXPIRED-ROW SWEEP RUNS ONLY WHEN THERE IS ONE, AND THAT ORDERING IS
	// THE FIX. cleat#1753, second round.
	//
	// It used to run unconditionally, before the insert. Under REPEATABLE READ
	// -- the default, and what cleat runs on -- an equality DELETE that matches
	// NO row takes a gap lock on the gap where the row would go, and gap locks
	// are mutually COMPATIBLE. So every concurrent starter acquired one, and
	// then every one of them needed an insert-intention lock inside a gap the
	// others held. That is a guaranteed cycle rather than an unlucky one, and
	// InnoDB resolved it by killing starters.
	//
	// RETRYING IT WAS THE FIRST FIX AND IT WAS THE WRONG SHAPE. The deadlock is
	// structural, so more attempts only means more contenders re-entering the
	// same cycle. It held at 8 racers locally and exhausted 8 attempts on a
	// loaded CI runner -- measured on develop, after it merged.
	//
	// Inserting FIRST removes the lock on the common path: with no prior DELETE
	// nobody holds a gap lock, so racers serialise on the key itself and the
	// losers get a duplicate rather than a deadlock. The sweep still happens,
	// below, on the one path that needs it -- and there it MATCHES a row, so it
	// takes a record lock and not a gap lock.
	//
	// cleat#1671 is why the sweep cannot simply be deleted: an expired row
	// blocks the insert and reports 0 rows affected, identical to the
	// concurrent-insert case, and the re-read filters on expiry -- so without a
	// sweep that caller looks for a row it cannot see and gets sql.ErrNoRows
	// instead of a new run.

	// Insert idempotency key record. INSERT IGNORE handles the race where
	// two requests arrive with the same key simultaneously -- and, since
	// the delete above, ONLY that: a row that blocks here is necessarily
	// live.
	ttlSeconds := int(s.idempotencyKeyTTL.Seconds())
	res, err := tx.ExecContext(ctx,
		`INSERT IGNORE INTO idempotency_keys (key_hash, workflow_id, expires_at, tenant_id, def_name, input_digest)
		 VALUES (?, ?, DATE_ADD(NOW(6), INTERVAL ? SECOND), ?, ?, ?)`,
		keyHash[:], runID, ttlSeconds, tenantID, defName, inputDigest)
	if err != nil {
		return "", false, err
	}

	n, _ := res.RowsAffected()
	if n == 0 {
		// A row exists. It is EITHER a live winner to replay OR an expired row
		// to sweep, and the affected count alone cannot tell them apart --
		// which is precisely what cleat#1671 was. Ask which.
		var expired bool
		if err := tx.QueryRowContext(ctx,
			`SELECT expires_at <= NOW(6) FROM idempotency_keys
			 WHERE key_hash = ? AND tenant_id = ?`,
			keyHash[:], tenantID).Scan(&expired); err != nil {
			return "", false, fmt.Errorf("start new run: classify the blocking idempotency key: %w", err)
		}
		if expired {
			// Sweep it and take the key over. This DELETE matches a row, so it
			// takes a record lock rather than the gap lock that made the
			// unconditional sweep deadlock.
			//
			// The expiry predicate is still load bearing: a row refreshed by a
			// concurrent starter is LIVE, and deleting it would let two runs
			// hold one key. If it was refreshed between the SELECT and here this
			// matches nothing, the insert below reports the conflict again, and
			// the live branch answers it.
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM idempotency_keys
				 WHERE key_hash = ? AND tenant_id = ? AND expires_at <= NOW(6)`,
				keyHash[:], tenantID); err != nil {
				return "", false, fmt.Errorf("start new run: clear expired idempotency key: %w", err)
			}
			res, err = tx.ExecContext(ctx,
				`INSERT IGNORE INTO idempotency_keys (key_hash, workflow_id, expires_at, tenant_id, def_name, input_digest)
				 VALUES (?, ?, DATE_ADD(NOW(6), INTERVAL ? SECOND), ?, ?, ?)`,
				keyHash[:], runID, ttlSeconds, tenantID, defName, inputDigest)
			if err != nil {
				return "", false, err
			}
			n, _ = res.RowsAffected()
		}
	}
	if n == 0 {
		// A LIVE row exists, so someone else won the race, and the re-read's own
		// expiry filter will find it (cleat#1671).
		//
		// Rollback and return the existing one.
		tx.Rollback()
		err := s.db.QueryRowContext(ctx,
			`SELECT workflow_id, def_name, input_digest FROM idempotency_keys
			 WHERE key_hash = ? AND tenant_id = ? AND expires_at > NOW(6)`,
			keyHash[:], tenantID).Scan(&existingWfID, &existingDef, &existingDigest)
		if err != nil {
			return "", false, err
		}
		// The concurrent winner must also be for THIS definition. Without
		// this the race path returns the other workflow's id even though
		// the lookup above refuses it -- the same defect, reachable only
		// under contention, which is where it would be hardest to see.
		if existingDef.Valid && existingDef.String != defName {
			return "", false, fmt.Errorf("%w: key already started %q, this request names %q",
				ErrIdempotencyKeyDefMismatch, existingDef.String, defName)
		}
		if err := checkIdempotencyInput(existingDigest, inputDigest); err != nil {
			return "", false, err
		}
		return existingWfID, true, nil
	}

	// Insert the workflow instance.
	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_instances (id, def_name, def_version, status, input, task_queue, tenant_id, priority, concurrency_key, concurrency_key_hash, run_wasm_instance_timeout_ms, run_wasm_wall_clock_ceiling_ms, run_host_retry_budget_ms, run_max_workflow_duration_ms)
		VALUES (?, ?, ?, 'ready', ?,
		        COALESCE((SELECT task_queue FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?), 'default'),
		        ?, ?, ?, ?, ?, ?, ?, ?)
	`, runID, defName, defVersion, input, defName, defVersion, tenantID, tenantID, priority, ckText, ckHash, runInstanceMs, runWallClockMs, runRetryMs, runMaxWorkflowMs)
	if err != nil {
		return "", false, fmt.Errorf("start new run: %w", err)
	}

	return runID, false, tx.Commit()
}

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// compactJSONString removes any extra whitespace (spaces after colons and commas)
// that MySQL adds when casting JSON columns to CHAR/VARCHAR. This ensures
// consistent JSON string comparison in tests and callers.
func compactJSONString(s string) string {
	if s == "" {
		return s
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, []byte(s)); err != nil {
		return s // fallback to original if invalid JSON
	}
	return buf.String()
}

// ---------------------------------------------------------------------------
// Promises
// ---------------------------------------------------------------------------

// CreatePromise creates a new promise for a workflow.
func (s *MySQLStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT IGNORE INTO workflow_promises (workflow_id, promise_id, promise_name, tenant_id, status)
		VALUES (?, ?, ?, ?, 'pending')
	`, workflowID, promiseID, promiseName, s.tenantID)
	return err
}

// ResolvePromise marks a promise as resolved with the given result.
// Also wakes the workflow instance so it can pick up the resolved promise
// on the next poll cycle instead of waiting for the original timeout.
//
// The promise write and the wake are ONE transaction, and the wake's error is returned (cleat#4618). They used to be two autocommit statements with the
// second's error discarded, so a wake that failed left a settled promise whose run was never woken: measured on MySQL 8.4, the API answered
// {"status":"resolved"} and the run resumed only at the await's own deadline (150 s in the measurement), because the claim predicate is
// `next_wake_at <= NOW(6)` and nothing else reads promise state. PostgreSQL and SQL Server already ran both statements in one transaction.
func (s *MySQLStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	return s.settlePromise(ctx, "resolve promise", promiseID, `
		UPDATE workflow_promises SET status = ?, result = ?, resolved_at = NOW(6)
		WHERE promise_id = ? AND tenant_id = ? AND status = 'pending'
	`, "resolved", result)
}

// RejectPromise marks a promise as rejected with the given error message.
// Also wakes the workflow instance so it can pick up the rejected promise
// on the next poll cycle instead of waiting for the original timeout.
// One transaction with the wake, as ResolvePromise (cleat#4618).
func (s *MySQLStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	return s.settlePromise(ctx, "reject promise", promiseID, `
		UPDATE workflow_promises SET status = ?, error_msg = ?, resolved_at = NOW(6)
		WHERE promise_id = ? AND tenant_id = ? AND status = 'pending'
	`, "rejected", errMsg)
}

// settlePromise runs a promise UPDATE (status, value, promise id, tenant) and the promise_seq bump that wakes the run, in one transaction. The bump is the same
// shape DeliverSignal uses for signal_seq (cleat#953) -- see engine/store_promises.go's ResolvePromise for the full rationale (cleat#3171). The status filter stays
// `= 'ready'` rather than `IN ('ready', 'suspended')`: that is this dialect's existing predicate (matches MySQLStore.DeliverSignal, not the wider one PostgreSQL and
// SQL Server use), and no behavioural difference today -- nothing writes 'suspended' here either.
func (s *MySQLStore) settlePromise(ctx context.Context, what, promiseID, updateSQL, status, value string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s %s: begin: %w", what, promiseID, err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, updateSQL, status, value, promiseID, s.tenantID)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		// The affected-row count here is rows CHANGED, and a pending row always changes `status`, so 0 means the promise is absent or no longer pending (cleat#4662).
		return s.refuseSettle(ctx, tx, what, promiseID, status, value)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status = 'ready' THEN NOW(6) ELSE next_wake_at END
		WHERE id = (SELECT workflow_id FROM workflow_promises
		            WHERE promise_id = ? AND tenant_id = ?)
		  AND tenant_id = ?
	`, promiseID, s.tenantID, s.tenantID); err != nil {
		return fmt.Errorf("%s %s: waking the workflow: %w", what, promiseID, err)
	}
	return tx.Commit()
}

// refuseSettle answers a guarded settle that changed no row with ONE read in the same transaction, whose WHERE clause is the UPDATE's own minus the status predicate (cleat#4662).
// `result` is a `longtext` column with a json_valid CHECK, so it holds the caller's text as given and is compared as a JSON value, not as bytes.
func (s *MySQLStore) refuseSettle(ctx context.Context, tx *sql.Tx, what, promiseID, wantStatus, wantValue string) error {
	var status string
	var result, errStr sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT status, CAST(result AS CHAR), error_msg FROM workflow_promises
		WHERE promise_id = ? AND tenant_id = ?
	`, promiseID, s.tenantID).Scan(&status, &result, &errStr)
	if errors.Is(err, sql.ErrNoRows) {
		return settleRefusal(what, promiseID, false, "", "", wantStatus, wantValue)
	}
	if err != nil {
		return fmt.Errorf("%s %s: reading the promise that was not updated: %w", what, promiseID, err)
	}
	stored := result.String
	if status == "rejected" {
		stored = errStr.String
	}
	return settleRefusal(what, promiseID, true, status, stored, wantStatus, wantValue)
}

// GetPromise returns the current status and result of a promise.
func (s *MySQLStore) GetPromise(ctx context.Context, workflowID, promiseID string) (status string, result string, errMsg string, err error) {
	var resultStr, errStr sql.NullString
	err = s.db.QueryRowContext(ctx, `
		SELECT status, CAST(result AS CHAR), error_msg FROM workflow_promises
		WHERE workflow_id = ? AND promise_id = ? AND tenant_id = ?
	`, workflowID, promiseID, s.tenantID).Scan(&status, &resultStr, &errStr)
	if errors.Is(err, sql.ErrNoRows) {
		return "pending", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	return status, compactJSONString(resultStr.String), errStr.String, nil
}

// ListPromises returns all promises for a workflow ordered by creation time.
func (s *MySQLStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT promise_id, promise_name, status,
		       COALESCE(CAST(result AS CHAR), ''),
		       COALESCE(error_msg, ''),
		       created_at, resolved_at
		FROM workflow_promises
		WHERE workflow_id = ? AND tenant_id = ?
		ORDER BY created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var promises []PromiseInfo
	for rows.Next() {
		var pi PromiseInfo
		var resolvedAt sql.NullTime
		if err := rows.Scan(&pi.PromiseID, &pi.PromiseName, &pi.Status,
			&pi.Result, &pi.ErrorMsg, &pi.CreatedAt, &resolvedAt); err != nil {
			return nil, err
		}
		pi.Result = compactJSONString(pi.Result)
		if resolvedAt.Valid {
			pi.ResolvedAt = &resolvedAt.Time
		}
		promises = append(promises, pi)
	}
	return promises, rows.Err()
}

// ---------------------------------------------------------------------------
// Update Requests
// ---------------------------------------------------------------------------

// CreateUpdateRequest registers an incoming update request for a workflow.
func (s *MySQLStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	_, err := s.createUpdateRequest(ctx, workflowID, updateName, payload, promiseID, "")
	return err
}

// CreateUpdateRequestWithCaller implements CallerRecordingStore (cleat#4514): CreateUpdateRequest plus the caller, an opaque JSON document's text (Caller.Document()), and it returns
// the request id the store made so the handler can join the audit row on it. "" records no caller, and the row is then identical to the plain method's -- a NULL caller column.
func (s *MySQLStore) CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (string, error) {
	return s.createUpdateRequest(ctx, workflowID, updateName, payload, promiseID, caller)
}

// createUpdateRequest is the body of both entry points above, so the plain and WithCaller paths cannot drift. It returns the request id it wrote.
func (s *MySQLStore) createUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (string, error) {
	requestID, err := newUpdateRequestID()
	if err != nil {
		return "", err
	}

	// A plain INSERT, not INSERT IGNORE. Under cleat#1416's key there is no
	// uniqueness left for a duplicate name to violate, but IGNORE would still
	// be wrong here for the reason cleat#1330 found it wrong: it swallows a row
	// the caller was told was recorded. IGNORE discarded the row, the result
	// was discarded too, so RowsAffected == 0 was invisible and this returned
	// nil -- the handler then answered 202 with a promise id for a request that
	// did not exist, and the caller held a promise nothing could settle.
	//
	// caller is LAST in both the column and the value list, so the `?` order matches the text order: MySQL binds `?` by APPEARANCE, not by number (CLAUDE.md).
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload, promise_id, status, tenant_id, caller)
		VALUES (?, ?, ?, ?, ?, 'pending', ?, ?)
	`, workflowID, requestID, updateName, encodeJSONPayload(payload), promiseID, s.tenantID, mysqlNullableCaller(caller))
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
	_, err = s.db.ExecContext(ctx, `
		UPDATE workflow_instances
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN NOW(6) ELSE next_wake_at END
		WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID)
	if err != nil {
		return "", err
	}
	return requestID, nil
}

// GetPendingUpdateRequests returns all pending (not yet dispatched) update requests.
func (s *MySQLStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT workflow_id, COALESCE(request_id, update_name), update_name, CAST(payload AS CHAR),
		       COALESCE(promise_id, ''),
		       status,
		       COALESCE(CAST(result AS CHAR), ''),
		       COALESCE(error_msg, ''),
		       created_at,
		       COALESCE(caller, '')
		FROM workflow_update_requests
		WHERE workflow_id = ? AND status = 'pending' AND tenant_id = ?
		ORDER BY created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var requests []UpdateRequestInfo
	for rows.Next() {
		var r UpdateRequestInfo
		if err := rows.Scan(&r.WorkflowID, &r.RequestID, &r.UpdateName, &r.Payload,
			&r.PromiseID, &r.Status, &r.Result, &r.ErrorMsg, &r.CreatedAt, &r.Caller); err != nil {
			return nil, err
		}
		// decodeJSONPayload, not compactJSONString: a payload that was not
		// JSON is stored as a JSON string, and the caller wants back what it
		// passed in. PostgresStore has always done this with `payload #>> '{}'`
		// -- these two readers returned the quoted form instead, so the same
		// call gave different answers per dialect. IMPROVEMENT-PLAN 3.19.
		r.Payload = decodeJSONPayload(r.Payload)
		r.Result = compactJSONString(r.Result)
		requests = append(requests, r)
	}
	return requests, rows.Err()
}

// CompleteUpdateRequest marks an update request as completed with a result or error.
func (s *MySQLStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = ?, error_msg = ?, completed_at = NOW(6)
		WHERE workflow_id = ? AND request_id = ? AND status = 'pending' AND tenant_id = ?
	`, jsonOrNull(result), errMsg, workflowID, requestID, s.tenantID)
	return err
}

// ---------------------------------------------------------------------------
// Concurrency Keys
// ---------------------------------------------------------------------------

// AcquireConcurrencyKey tries to acquire a concurrency key for a workflow.
// Returns true if acquired, false if already held by another workflow.
func (s *MySQLStore) AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (bool, error) {
	return s.acquireConcurrencyKeyOn(ctx, s.db, key, workflowID, ttl)
}

// mysqlExecer is what *sql.DB and *sql.Tx share.
type mysqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// acquireConcurrencyKeyInTx is AcquireConcurrencyKey on a transaction the caller owns (cleat#1985).
func (s *MySQLStore) acquireConcurrencyKeyInTx(ctx context.Context, tx *sql.Tx, key, workflowID string, ttl time.Duration) (bool, error) {
	return s.acquireConcurrencyKeyOn(ctx, tx, key, workflowID, ttl)
}

func (s *MySQLStore) acquireConcurrencyKeyOn(ctx context.Context, db mysqlExecer, key, workflowID string, ttl time.Duration) (bool, error) {
	hash := sha256.Sum256([]byte(key))
	keyHash := hash[:]
	// Microseconds against NOW(6), not time.Now().Add(ttl).
	//
	// The precision was already right here -- MySQL was the one dialect that
	// did not truncate a sub-second TTL -- but the expiry was computed on the
	// application's clock and then compared against the database's in every
	// predicate below. That made this the one backend where host/database
	// clock skew decides whether a lock is held, and it disagreed with the
	// other two about whose clock owns the answer. IMPROVEMENT-PLAN 3.34.
	ttlMicros := ttl.Microseconds()
	// The expiry is capped at the end of the TIMESTAMP range (cleat#4621). A guest picks the TTL (engine/locking.go: any value, clamped to 100 years), and `INSERT IGNORE` turns the
	// out-of-range value into a warning and stores 0000-00-00 00:00:00, an expiry in the past: the key is acquired and is already expired, so the next caller deletes it and acquires it
	// too. Measured on MySQL 8.4. The mutual exclusion silently stops excluding.

	// Step 1: delete any expired key for this hash (tenant-scoped).
	_, err := db.ExecContext(ctx, `
		DELETE FROM concurrency_keys WHERE key_hash = ? AND expires_at <= NOW(6) AND tenant_id = ?
	`, keyHash, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("AcquireConcurrencyKey: cleanup expired: %w", err)
	}

	// Step 2: try to insert. If the key_hash already exists -- held by anyone,
	// including this same workflow -- INSERT IGNORE is a silent no-op.
	res, err := db.ExecContext(ctx, `
		INSERT IGNORE INTO concurrency_keys (key_hash, key_text, workflow_id, expires_at, tenant_id)
		VALUES (?, ?, ?, LEAST(DATE_ADD(NOW(6), INTERVAL ? MICROSECOND), FROM_UNIXTIME(?)), ?)
	`, keyHash, key, workflowID, ttlMicros, mysqlMaxWakeTime.Unix(), s.tenantID)
	if err != nil {
		return false, fmt.Errorf("AcquireConcurrencyKey: %w", err)
	}

	// The answer is "did *this call* take the key", which is exactly what the
	// insert reports. It used to be "who owns the key now", read back with a
	// SELECT and compared to workflowID -- so a workflow re-acquiring a key it
	// already held was told true here and false on PostgreSQL and SQL Server,
	// where the insert is likewise a no-op and nothing is returned.
	//
	// Never re-entrant is the contract, and not merely because two dialects
	// already had it: ReleaseConcurrencyKey takes only the key and deletes the
	// row unconditionally, with no hold count anywhere. Under the old answer,
	// acquire(k); acquire(k); release(k) left the key free while the workflow
	// still believed it held it -- the failure mode a mutual-exclusion
	// primitive exists to prevent. IMPROVEMENT-PLAN 3.39.
	inserted, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("AcquireConcurrencyKey: rows affected: %w", err)
	}
	return inserted == 1, nil
}

// ReleaseConcurrencyKey releases a specific concurrency key.
func (s *MySQLStore) ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (bool, error) {
	hash := sha256.Sum256([]byte(key))
	keyHash := hash[:]
	// workflow_id, not just tenant_id -- see PostgresStore.ReleaseConcurrencyKey
	// and cleat#1188. All three dialects carried the same omission.
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM concurrency_keys WHERE key_hash = ? AND workflow_id = ? AND tenant_id = ?
	`, keyHash, workflowID, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("ReleaseConcurrencyKey: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ReapExpiredConcurrencyKeys deletes every concurrency key and queue holder
// whose run is no longer live for the current tenant, plus every expired
// queue rate token. Returns the number of rows deleted (keys plus queue
// holders plus queue rate tokens).
//
// cleat#1965: a row is freed the moment its run goes terminal -- or is
// missing outright, e.g. pruned by retention after a failed release -- not
// on a fixed clock. `expires_at < NOW(6)` is kept as a backstop alongside the
// run-state check, for whatever that join misses; see claimedKeyTTL's own
// comment for why it no longer decides validity on its own.
func (s *MySQLStore) ReapExpiredConcurrencyKeys(ctx context.Context) (int64, error) {
	result, err := s.db.ExecContext(ctx, `
		DELETE FROM concurrency_keys ck
		WHERE ck.tenant_id = ?
		  AND (
		    ck.expires_at < NOW(6)
		    OR NOT EXISTS (SELECT 1 FROM workflow_instances wi
		                     WHERE wi.id = ck.workflow_id AND wi.tenant_id = ck.tenant_id
		                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("ReapExpiredConcurrencyKeys: %w", err)
	}
	n, _ := result.RowsAffected()

	// A worker that dies holding a registered-queue claim, or whose release
	// failed, leaves a queue_holders row behind; the same run-state rule frees
	// it, with the same time-based backstop.
	hresult, err := s.db.ExecContext(ctx, `
		DELETE FROM queue_holders qh
		WHERE qh.tenant_id = ?
		  AND (
		    qh.expires_at < NOW(6)
		    OR NOT EXISTS (SELECT 1 FROM workflow_instances wi
		                     WHERE wi.id = qh.workflow_id AND wi.tenant_id = qh.tenant_id
		                       AND wi.status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled'))
		  )
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("ReapExpiredConcurrencyKeys: queue holders: %w", err)
	}
	hn, _ := hresult.RowsAffected()

	// cleat#1918. A rate token outlives its own usefulness the moment its
	// window closes; reaped for the same reason concurrency_keys and
	// queue_holders are above.
	rresult, err := s.db.ExecContext(ctx, `
		DELETE FROM queue_rate_tokens WHERE expires_at < NOW(6) AND tenant_id = ?
	`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("ReapExpiredConcurrencyKeys: queue rate tokens: %w", err)
	}
	rn, _ := rresult.RowsAffected()
	return n + hn + rn, nil
}

// ---------------------------------------------------------------------------
// Schedules
// ---------------------------------------------------------------------------

// CreateSchedule inserts a new cron schedule.
func (s *MySQLStore) CreateSchedule(ctx context.Context, sch Schedule) error {
	if err := sch.ValidateForCreate(); err != nil {
		return err
	}
	digest := scheduleRequestDigest(sch)

	// See PostgresStore.CreateSchedule for why the key is looked up before the
	// insert rather than only on the way out of a conflict.
	if sch.IdempotencyKey != "" {
		stored, found, lerr := s.lookupScheduleKey(ctx, sch.IdempotencyKey)
		if lerr != nil {
			return fmt.Errorf("CreateSchedule: read idempotency key: %w", lerr)
		}
		if found {
			return scheduleIdempotencyVerdict(stored, digest)
		}
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workflow_schedules (name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, tenant_id, timezone, misfire_policy, catch_up_limit, overlap_policy, idempotency_key, request_digest)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, sch.Name, sch.DefName, sch.EntryPoint, sch.CronExpression, scheduleInputOrDefault(sch.Input), sch.DisabledAt, sch.NextRunAt, s.tenantID,
		scheduleTimezoneOrDefault(sch.Timezone), MisfirePolicyOrDefault(sch.MisfirePolicy),
		CatchUpLimitOrDefault(sch.CatchUpLimit), OverlapPolicyOrDefault(sch.OverlapPolicy),
		nullableScheduleKey(sch.IdempotencyKey), digest)
	if err != nil {
		// Two unique constraints now: the name is the PRIMARY KEY and the key
		// has its own index. Detected typed, via isDuplicateKeyError, and then
		// told apart by ASKING whether the key is held -- not by reading the
		// index name out of the driver's message, which is dialect-specific
		// text and the one thing a machine-readable error exists to avoid.
		//
		// No savepoint here, unlike PostgreSQL: this path runs outside a
		// transaction, so the failed INSERT leaves the connection usable.
		if isDuplicateKeyError(err) {
			if sch.IdempotencyKey != "" {
				if stored, found, lerr := s.lookupScheduleKey(ctx, sch.IdempotencyKey); lerr == nil && found {
					return scheduleIdempotencyVerdict(stored, digest)
				}
			}
			return fmt.Errorf("%w: %s", ErrScheduleExists, sch.Name)
		}
		return fmt.Errorf("CreateSchedule: %w", err)
	}
	return nil
}

// lookupScheduleKey reports the stored input digest for a key this tenant holds.
func (s *MySQLStore) lookupScheduleKey(ctx context.Context, key string) (sql.NullString, bool, error) {
	var stored sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT request_digest FROM workflow_schedules
		WHERE tenant_id = ? AND idempotency_key = ?
	`, s.tenantID, key).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return stored, false, nil
	}
	return stored, err == nil, err
}

// ListSchedules returns all registered schedules for the current tenant.
func (s *MySQLStore) ListSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, last_run_at, timezone, tenant_id, misfire_policy, catch_up_limit, overlap_policy, COALESCE(last_run_id, '')
		FROM workflow_schedules
		WHERE tenant_id = ?
		ORDER BY name
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("ListSchedules: %w", err)
	}
	defer rows.Close()

	var schedules []Schedule
	for rows.Next() {
		var sch Schedule
		var lastRunAt sql.NullTime
		if err := rows.Scan(&sch.Name, &sch.DefName, &sch.EntryPoint, &sch.CronExpression,
			&sch.Input, &sch.DisabledAt, &sch.NextRunAt, &lastRunAt, &sch.Timezone, &sch.TenantID,
			&sch.MisfirePolicy, &sch.CatchUpLimit, &sch.OverlapPolicy, &sch.LastRunID); err != nil {
			return nil, fmt.Errorf("ListSchedules: scan: %w", err)
		}
		if lastRunAt.Valid {
			sch.LastRunAt = &lastRunAt.Time
		}
		schedules = append(schedules, sch)
	}
	return schedules, rows.Err()
}

// DeleteSchedule removes a schedule by name.
func (s *MySQLStore) DeleteSchedule(ctx context.Context, name string) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM workflow_schedules WHERE name = ? AND tenant_id = ?
	`, name, s.tenantID).Scan(&n); err != nil {
		return fmt.Errorf("DeleteSchedule: %w", err)
	}
	if n == 0 {
		return ErrScheduleNotFound
	}

	_, err := s.db.ExecContext(ctx, `
		DELETE FROM workflow_schedules WHERE name = ? AND tenant_id = ?
	`, name, s.tenantID)
	if err != nil {
		return fmt.Errorf("DeleteSchedule: %w", err)
	}
	return nil
}

// SetScheduleEnabled enables or disables a schedule.
func (s *MySQLStore) SetScheduleEnabled(ctx context.Context, name string, enabled bool) error {
	// NOT RowsAffected: on MySQL an UPDATE setting a column to the value it
	// already holds reports 0 affected rows without CLIENT_FOUND_ROWS, which
	// cleat does not set -- so that reading would 404 an idempotent
	// re-disable on this dialect alone. cleat#1297.
	var n int
	if err := s.db.QueryRowContext(ctx, `
		SELECT count(*) FROM workflow_schedules WHERE name = ? AND tenant_id = ?
	`, name, s.tenantID).Scan(&n); err != nil {
		return fmt.Errorf("SetScheduleEnabled: %w", err)
	}
	if n == 0 {
		return ErrScheduleNotFound
	}

	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_schedules
		   SET disabled_at = CASE WHEN ? THEN NULL ELSE COALESCE(disabled_at, NOW(6)) END
		 WHERE name = ? AND tenant_id = ?
	`, enabled, name, s.tenantID)
	if err != nil {
		return fmt.Errorf("SetScheduleEnabled: %w", err)
	}
	return nil
}

// GetDueSchedules returns live schedules whose next_run_at <= UTC_TIMESTAMP(6). next_run_at is a datetime holding a UTC literal (migrations/mysql/015, cleat#4630), so it is compared with
// the UTC clock, not NOW(6), which is the session's local time.
func (s *MySQLStore) GetDueSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at, last_run_at, timezone, tenant_id, misfire_policy, catch_up_limit, overlap_policy, COALESCE(last_run_id, '')
		FROM workflow_schedules
		WHERE disabled_at IS NULL AND next_run_at <= UTC_TIMESTAMP(6) AND tenant_id = ?
		FOR UPDATE SKIP LOCKED
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("GetDueSchedules: %w", err)
	}
	defer rows.Close()

	var schedules []Schedule
	for rows.Next() {
		var sch Schedule
		var lastRunAt sql.NullTime
		if err := rows.Scan(&sch.Name, &sch.DefName, &sch.EntryPoint, &sch.CronExpression,
			&sch.Input, &sch.DisabledAt, &sch.NextRunAt, &lastRunAt, &sch.Timezone, &sch.TenantID,
			&sch.MisfirePolicy, &sch.CatchUpLimit, &sch.OverlapPolicy, &sch.LastRunID); err != nil {
			return nil, fmt.Errorf("GetDueSchedules: scan: %w", err)
		}
		if lastRunAt.Valid {
			sch.LastRunAt = &lastRunAt.Time
		}
		schedules = append(schedules, sch)
	}
	return schedules, rows.Err()
}

// ---------------------------------------------------------------------------
// Compaction
// ---------------------------------------------------------------------------

// GetCompactionCandidates returns up to limit workflow IDs whose event
// history exceeds the threshold and could benefit from compaction.
func (s *MySQLStore) GetCompactionCandidates(ctx context.Context, threshold int, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT w.id
		FROM workflow_instances w
		JOIN (
			SELECT workflow_id, COUNT(*) AS cnt, MIN(step) AS min_step
			FROM event_history
			GROUP BY workflow_id
		) e ON w.id = e.workflow_id
		-- LEFT, not INNER: see the PostgreSQL half in engine/db.go. A missing
		-- definition row must fall through to the global threshold rather than
		-- removing the workflow from compaction.
		LEFT JOIN workflow_defs d
		       ON d.name = w.def_name AND d.version = w.def_version
		      AND d.tenant_id = w.tenant_id
		WHERE e.cnt > COALESCE(NULLIF(d.max_history_length, 0), ?)
		  -- A run is a candidate if it was never compacted, or if its recorded
		  -- boundary is the first row it still has. compaction_step is the first
		  -- retained STEP, so on a consistent run it equals the smallest step left.
		  -- A run where it does not (the old second compaction wrote an index there
		  -- and deleted by step) is refused by CompactWorkflowHistory every time;
		  -- left in, enough of them fill the batch and no other run is compacted
		  -- (cleat#3838, found by cleat-review).
		  AND (w.compaction_step IS NULL OR w.compaction_step = e.min_step)
		  AND w.tenant_id = ?
		ORDER BY e.cnt DESC
		LIMIT ?
	`, threshold, s.tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("GetCompactionCandidates: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("GetCompactionCandidates: scan: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// LoadCompactionState returns the compaction state for a workflow, or nil
// if the workflow has not been compacted.
//
// The state's own compacted_step is authoritative, as on PostgreSQL and SQL
// Server. The compaction_step column holds the first retained STEP, which the
// candidate query compares with the first row; past DefaultMaxCompactedEvents
// that is CompactedStep + TruncatedCount, not CompactedStep. This loader used
// to put the column over the state's value, which made a truncated run
// unverifiable and uncompactable on MySQL (cleat#4838).
func (s *MySQLStore) LoadCompactionState(ctx context.Context, workflowID string) (*CompactionState, error) {
	var rawJSON []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT compaction_state FROM workflow_instances
		WHERE id = ? AND tenant_id = ?
	`, workflowID, s.tenantID).Scan(&rawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("LoadCompactionState: %w", err)
	}
	if rawJSON == nil {
		return nil, nil
	}
	var cs CompactionState
	if err := json.Unmarshal(rawJSON, &cs); err != nil {
		return nil, fmt.Errorf("LoadCompactionState: unmarshal: %w", err)
	}
	return &cs, nil
}

// CompactHistory deletes old events and persists the compaction checkpoint
// for a workflow. compactionStep records the step up to which events were
// compacted; keepStep controls which events are deleted (step < keepStep).
//
// THE FENCE COMES FIRST, and a lost fence is an error (cleat#3409). It used to
// delete the events and then run an UPDATE ... WHERE generation = ?, committing
// without looking at what the UPDATE matched. Measured on MySQL 8.4 with events
// at steps 0-4 and a 400 ms holder that bumped the generation:
//
//	before   err=nil  events left 2 of 5  compaction_step NULL
//	after    err=ErrFenceLost  events left 5 of 5  compaction_step NULL
//
// Fence-first also fixes the lock order: finalize_workflow_status updates the
// instance row and then deletes the run's events, and this deleted events then
// updated the instance, so the two deadlocked (error 1213, reproduced on every
// run by TestCompactHistoryAndFinalizeTakeTheirLocksInTheSameOrderOnMySQLAndMSSQL).
//
// The fence is a locking read (FOR UPDATE), not the UPDATE's row count: MySQL
// reports rows CHANGED, not rows MATCHED, so a count of 0 could mean either.
func (s *MySQLStore) CompactHistory(ctx context.Context, workflowID string, compactionState []byte, compactionStep int, keepStep int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("CompactHistory: begin: %w", err)
	}
	defer tx.Rollback()

	// Read current generation for optimistic locking.
	var gen int64
	err = tx.QueryRowContext(ctx, `SELECT generation FROM workflow_instances WHERE id = ? AND tenant_id = ?`, workflowID, s.tenantID).Scan(&gen)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return tx.Commit() // Workflow no longer exists.
		}
		return fmt.Errorf("CompactHistory: get generation: %w", err)
	}

	// The fence: a locking read re-evaluates the predicate against the latest
	// committed row after waiting on a concurrent writer, so a generation that
	// moved under us matches nothing. Nothing has been written yet; returning
	// rolls the transaction back.
	var fenced string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM workflow_instances
		WHERE id = ? AND tenant_id = ? AND generation = ?
		FOR UPDATE
	`, workflowID, s.tenantID, gen).Scan(&fenced)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("CompactHistory: %w", ErrFenceLost)
	}
	if err != nil {
		return fmt.Errorf("CompactHistory: fence: %w", err)
	}

	// cleat#3837: the first row this leaves behind chains its checksum from the
	// last one it deletes, so that checksum goes into the state, read in the
	// same transaction and before the delete. Without it nothing can verify the
	// retained history from its first row, and the run fails on resume.
	var boundary sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT checksum FROM event_history
		WHERE workflow_id = ? AND tenant_id = ? AND step < ?
		ORDER BY step DESC LIMIT 1
	`, workflowID, s.tenantID, keepStep).Scan(&boundary)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("CompactHistory: read boundary checksum: %w", err)
	}
	if compactionState, err = withBoundaryChecksum(compactionState, boundary.String); err != nil {
		return fmt.Errorf("CompactHistory: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		DELETE FROM event_history WHERE workflow_id = ? AND step < ? AND tenant_id = ?
	`, workflowID, keepStep, s.tenantID)
	if err != nil {
		return fmt.Errorf("CompactHistory: delete: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET compaction_state = ?, compacted_at = NOW(6), compaction_step = ?
		WHERE id = ? AND tenant_id = ?
	`, compactionState, compactionStep, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("CompactHistory: update: %w", err)
	}

	return tx.Commit()
}

// ---------------------------------------------------------------------------
// List / Search
// ---------------------------------------------------------------------------

// ListWorkflows returns workflow instances filtered by the given filter parameters.
func (s *MySQLStore) ListWorkflows(ctx context.Context, filter WorkflowFilter) ([]WorkflowInstance, error) {
	if err := queryStateFilterError(filter); err != nil {
		return nil, err
	}
	if filter.OrderState != "" {
		return s.stateListing().list(ctx, filter)
	}
	if err := listOrderError(filter); err != nil {
		return nil, err
	}
	d := s.dialect
	qb := NewQueryBuilder(d,
		"SELECT "+d.workflowInstanceColumns()+listedStateColumn(filter.IncludeState, "")+" FROM workflow_instances WHERE tenant_id = ?",
	)
	qb.AddArgs(s.tenantID)

	applyWorkflowFilters(qb, d, filter, "id")
	applyWorkflowListPaging(qb, d, filter, "id")

	query, args := qb.SQL()
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("ListWorkflows: %w", err)
	}
	defer rows.Close()

	var workflows []WorkflowInstance
	budget := listedStateBudget{limit: filter.MaxStateBytes}
	for rows.Next() {
		wf, err := s.scanStateListRow(ctx, rows, filter)
		if err != nil {
			return nil, err
		}
		if err := budget.charge(&wf); err != nil {
			return nil, err
		}

		workflows = append(workflows, wf)
	}
	return workflows, rows.Err()
}

func (s *MySQLStore) scanStateListRow(ctx context.Context, rows *sql.Rows, filter WorkflowFilter) (WorkflowInstance, error) {
	d := s.dialect

	var wf WorkflowInstance
	var stateRaw sql.NullString
	var stateVersion int64
	if filter.IncludeState {
		// scanWorkflowInstance reads the fixed column list; the state column and its version ride behind it.
		if err := d.scanWorkflowInstanceWith(rows, &wf, &stateRaw, &stateVersion); err != nil {
			return WorkflowInstance{}, fmt.Errorf("ListWorkflows: scan: %w", err)
		}
		wf.StateVersion = &stateVersion
		setListedState(&wf, stateRaw, openPlainQueryState, filter.StateKeys)
	} else if err := d.scanWorkflowInstance(rows, &wf); err != nil {
		return WorkflowInstance{}, fmt.Errorf("ListWorkflows: scan: %w", err)
	}
	return wf, nil
}

// GetWorkflowByID returns a single workflow instance by ID.
func (s *MySQLStore) GetWorkflowByID(ctx context.Context, id string) (*WorkflowInstance, error) {
	var wf WorkflowInstance
	var stateVersion int64
	var nextWakeAt, heartbeatAt, completedAt, startedAt sql.NullTime
	var assignedTo, errorMsg sql.NullString
	var result sql.NullString
	var tenantID sql.NullString

	var errorCode, errorOp sql.NullString
	var continuedFrom, parentWorkflowID sql.NullString

	err := s.db.QueryRowContext(ctx, `
		SELECT id, def_name, def_version, status, input,
		       assigned_to, heartbeat_at, next_wake_at, completed_at, started_at,
		       CAST(result AS CHAR), error_msg, error_code, error_op,
		       generation, COALESCE(priority, 0) AS priority,
		       COALESCE(trace_id, ''), tenant_id, continued_from, reclaim_count, parent_workflow_id,
		       created_at, COALESCE(pending_terminal_status, ''),
		       COALESCE(cancellation_requested, false), COALESCE(cancellation_reason, ''),
		       COALESCE(completed_by, ''), query_state_version
		FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, id, s.tenantID).Scan(&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status, &wf.Input,
		&assignedTo, &heartbeatAt, &nextWakeAt, &completedAt, &startedAt, &result, &errorMsg,
		&errorCode, &errorOp, &wf.Generation, &wf.Priority, &wf.TraceID, &tenantID, &continuedFrom, &wf.ReclaimCount, &parentWorkflowID,
		&wf.CreatedAt, &wf.PendingTerminalStatus,
		&wf.CancellationRequested, &wf.CancellationReason, &wf.CompletedBy, &stateVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("GetWorkflowByID: %w", err)
	}
	wf.StateVersion = &stateVersion
	wf.AssignedTo = assignedTo.String
	wf.Input = json.RawMessage(compactJSONString(string(wf.Input)))
	wf.Result = compactJSONString(result.String)
	wf.Error = errorMsg.String
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	wf.TenantID = tenantID.String
	wf.ContinuedFrom = continuedFrom.String
	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if completedAt.Valid {
		wf.CompletedAt = &completedAt.Time
	}
	if startedAt.Valid {
		wf.StartedAt = &startedAt.Time
	}
	if parentWorkflowID.Valid {
		wf.ParentWorkflowID = &parentWorkflowID.String
	}
	return &wf, nil
}

// ---------------------------------------------------------------------------
// Workflow Definitions
// ---------------------------------------------------------------------------

// LoadWASM returns the compiled WASM bytes for a workflow definition.
func (s *MySQLStore) LoadWASM(ctx context.Context, defName string, defVersion int) ([]byte, error) {
	var wasmBytes []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT wasm_bytes FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, defName, defVersion, s.tenantID).Scan(&wasmBytes)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("wasm not found: %s v%d", defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("LoadWASM: %w", err)
	}
	return wasmBytes, nil
}

// GetWASMLength returns the byte length of the stored WASM binary.
func (s *MySQLStore) GetWASMLength(ctx context.Context, defName string, defVersion int) (int64, error) {
	var length int64
	// Scoped by tenant: definition names are chosen by whoever deploys, so
	// two customers both calling something "order-processor" is ordinary, and
	// the size of one's compiled WASM is not the other's to read. MySQL has no
	// row-level security, so this predicate is the whole of the isolation.
	// IMPROVEMENT-PLAN 3.11. (ListVersions, immediately below, has always
	// carried it -- this statement was the odd one out.)
	err := s.db.QueryRowContext(ctx,
		`SELECT LENGTH(wasm_bytes) FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?`,
		defName, defVersion, s.tenantID).Scan(&length)
	return length, err
}

// ListVersions returns all deployed versions of a workflow.
func (s *MySQLStore) ListVersions(ctx context.Context, defName string) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT version FROM workflow_defs WHERE name = ? AND tenant_id = ? ORDER BY version DESC
	`, defName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("ListVersions: %w", err)
	}
	defer rows.Close()

	var versions []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		versions = append(versions, v)
	}
	return versions, rows.Err()
}

// LoadWorkflowMaxMemoryMB implements WorkflowMemoryLimitReader.
func (s *MySQLStore) LoadWorkflowMaxMemoryMB(ctx context.Context, defName string, defVersion int) (int, error) {
	var maxMemoryMB int
	err := s.db.QueryRowContext(ctx, `
		SELECT max_memory_mb FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, defName, defVersion, s.tenantID).Scan(&maxMemoryMB)
	if err == sql.ErrNoRows {
		return 0, err
	}
	if err != nil {
		return 0, fmt.Errorf("load workflow memory limit: %w", err)
	}
	return maxMemoryMB, nil
}

// LoadWorkflowConfig returns the max_history_length for a workflow definition.
func (s *MySQLStore) LoadWorkflowConfig(ctx context.Context, defName string, defVersion int) (int, error) {
	var maxHistoryLength int
	err := s.db.QueryRowContext(ctx, `
		SELECT max_history_length FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, defName, defVersion, s.tenantID).Scan(&maxHistoryLength)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return 0, fmt.Errorf("LoadWorkflowConfig: %w", err)
	}
	return maxHistoryLength, nil
}

// LoadDAGSpec returns the dag_spec JSON for a workflow definition, or nil if none.
func (s *MySQLStore) LoadDAGSpec(ctx context.Context, defName string, defVersion int) (json.RawMessage, error) {
	var raw *[]byte
	err := s.db.QueryRowContext(ctx, `
		SELECT dag_spec FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, defName, defVersion, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %s v%d", ErrWorkflowDefNotFound, defName, defVersion)
	}
	if err != nil {
		return nil, fmt.Errorf("LoadDAGSpec: %w", err)
	}
	if raw == nil {
		return nil, nil
	}
	return json.RawMessage(*raw), nil
}

// TraceWorkflow sets the W3C trace_id on a workflow instance.
func (s *MySQLStore) TraceWorkflow(ctx context.Context, workflowID, traceID string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances SET trace_id = ? WHERE id = ? AND tenant_id = ?
	`, traceID, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("TraceWorkflow: %w", err)
	}
	return nil
}

// DeployWorkflowDef inserts or updates a workflow definition.
func (s *MySQLStore) DeployWorkflowDef(ctx context.Context, def *WorkflowDef) error {
	keys, err := CanonicalSortableStateKeys(def.SortableStateKeys)
	if err != nil {
		return err
	}
	// json.Marshal of a nil map returns the four bytes "null", not nil, so the
	// guard this replaced -- `if pluginDepsJSON == nil` -- could never fire and
	// every workflow that declares no plugin dependencies stored the literal
	// `null`. PostgreSQL JSONB and MySQL JSON both accept a bare JSON scalar, so
	// nothing noticed; SQL Server's ISJSON does not (`ISJSON('null')` = 0),
	// which is how the CHECK constraint in migrations/mssql/036 found it.
	//
	// An error is folded in for the same reason the default exists: the column
	// is NOT NULL DEFAULT '{}' on all three dialects, so "no dependencies" has
	// one spelling and it is not `null`.
	pluginDepsJSON, err := json.Marshal(def.PluginDeps)
	if err != nil || len(pluginDepsJSON) == 0 || string(pluginDepsJSON) == "null" {
		pluginDepsJSON = []byte("{}")
	}

	// entry_point_schemas is nullable with no default (migrations/mysql/005),
	// unlike plugin_deps above -- see engine/store_deployment.go's identical
	// comment on the Postgres path for why nil stays nil rather than folding
	// into a placeholder value.
	var entryPointSchemasJSON []byte
	if len(def.EntryPointSchemas) > 0 {
		entryPointSchemasJSON, err = json.Marshal(def.EntryPointSchemas)
		if err != nil {
			return fmt.Errorf("DeployWorkflowDef: marshal entry point schemas: %w", err)
		}
	}

	// Another tenant's definition of the same name is a different row: the
	// primary key is (tenant_id, name, version) (migrations/mysql/001_schema.sql),
	// so ON DUPLICATE KEY UPDATE below can only collide with this tenant's own
	// row. A comment here once said the key had no tenant in it and that this
	// code was the only thing between a deploy and another tenant's bytes
	// (IMPROVEMENT-PLAN 3.12); IMPROVEMENT-PLAN 3.77 moved the tenant into the key.
	//
	// Read and write in one transaction, with an existing row locked.
	//
	// READ COMMITTED, and not the default REPEATABLE READ, on purpose
	// (cleat#3509). Under REPEATABLE READ a SELECT ... FOR UPDATE on a key that
	// does not exist yet takes a gap lock, two overlapping first deploys of one
	// version both hold it, and each INSERT then waits on the other: one died
	// with error 1213, identical bytes included, so a client retrying a deploy
	// still in flight failed. READ COMMITTED takes no gap lock on an absent key;
	// the second INSERT waits for the first to commit and then updates. An
	// EXISTING row is still locked, which is what serialises two replacements.
	tx, err := s.beginTxReadCommitted(ctx)
	if err != nil {
		return atDeployStage(DeployStageBegin, fmt.Errorf("DeployWorkflowDef: begin: %w", err))
	}
	defer tx.Rollback()

	if keys != nil {
		if err := checkMySQLSortableStateKeysDeploy(ctx, tx); err != nil {
			return atDeployStage(DeployStageReplacementCheck, err)
		}
	}
	// cleat#3497: see engine/workflow_def_replacement.go.
	if err := s.checkWorkflowDefReplacement(ctx, tx, def, keys); err != nil {
		return atDeployStage(DeployStageReplacementCheck, err)
	}

	// No ownership check: under (tenant_id, name, version) another tenant's
	// definition of the same name is a different row. IMPROVEMENT-PLAN 3.77.
	queueInsert, queueUpdate := workflowDefTaskQueueParams(def.TaskQueue)
	args := []any{def.Name, def.Version, def.WASMBytes, def.ABIVersion, def.MinVersion, pluginDepsJSON, def.DisabledAt, def.GCEligible, s.tenantID, def.MaxHistoryLength, entryPointSchemasJSON, def.InputValidationDisabled, def.Exposure.OrDefault(), queueInsert, def.MaxMemoryMB}
	insert := `INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, gc_eligible, tenant_id, max_history_length, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	if keys != nil {
		var declaration any
		if len(keys) > 0 {
			raw, err := json.Marshal(keys)
			if err != nil {
				return atDeployStage(DeployStageInsert, err)
			}
			declaration = string(raw)
		}
		insert = `INSERT INTO workflow_defs (name, version, wasm_bytes, abi_version, min_version, plugin_deps, disabled_at, gc_eligible, tenant_id, max_history_length, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb, sortable_state_keys)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		args = append(args, declaration)
	}
	// Carry flags bind in SET-list order, followed by the queue.
	args = append(args, def.CarryForwardOnConflict, def.CarryForwardOnConflict,
		def.CarryForwardOnConflict, def.CarryForwardOnConflict, queueUpdate)
	_, err = tx.ExecContext(ctx, insert+`
		ON DUPLICATE KEY UPDATE
			wasm_bytes = VALUES(wasm_bytes),
			abi_version = VALUES(abi_version),
			min_version = VALUES(min_version),
			plugin_deps = VALUES(plugin_deps),
			disabled_at = IF(?, disabled_at, VALUES(disabled_at)),
			gc_eligible = IF(?, gc_eligible, VALUES(gc_eligible)),
			max_history_length = VALUES(max_history_length),
			max_memory_mb = VALUES(max_memory_mb),
			entry_point_schemas = VALUES(entry_point_schemas),
			input_validation_disabled = IF(?, input_validation_disabled, VALUES(input_validation_disabled)),
			exposure = IF(?, exposure, VALUES(exposure)),
			task_queue = COALESCE(?, task_queue)
	`, args...)
	if err != nil {
		return atDeployStage(DeployStageInsert, fmt.Errorf("DeployWorkflowDef: %w", err))
	}
	// Another first deploy can win after the replacement read missed. Check
	// the declaration under the upsert's lock before committing any updates.
	if keys != nil {
		if err := s.checkStoredSortableStateKeys(ctx, tx, def, keys); err != nil {
			return atDeployStage(DeployStageReplacementCheck, err)
		}
	}
	// Wrapped so the CLI can name the stage; callers compare with errors.Is/As, never identity.
	if err := tx.Commit(); err != nil {
		return atDeployStage(DeployStageCommit, fmt.Errorf("DeployWorkflowDef: commit: %w", err))
	}
	return nil
}

// ListWorkflowDefs returns all versions of a workflow, ordered by version DESC.
// If name is empty, returns all workflow definitions across all workflows.
func (s *MySQLStore) ListWorkflowDefs(ctx context.Context, name string) ([]WorkflowDef, error) {
	var rows *sql.Rows
	var err error
	if name == "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE tenant_id = ?
			ORDER BY name, version DESC
		`, s.tenantID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT name, version, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
			FROM workflow_defs WHERE name = ? AND tenant_id = ?
			ORDER BY version DESC
		`, name, s.tenantID)
	}
	if err != nil {
		return nil, fmt.Errorf("ListWorkflowDefs: %w", err)
	}
	defer rows.Close()

	var defs []WorkflowDef
	for rows.Next() {
		var def WorkflowDef
		var pluginDepsRaw []byte
		var entryPointSchemasRaw []byte
		var createdAt time.Time
		if err := rows.Scan(&def.Name, &def.Version, &def.ABIVersion, &def.MinVersion,
			&pluginDepsRaw, &createdAt, &def.DisabledAt, &def.GCEligible, &entryPointSchemasRaw, &def.InputValidationDisabled, &def.Exposure, &def.TaskQueue, &def.MaxMemoryMB); err != nil {
			return nil, fmt.Errorf("ListWorkflowDefs: scan: %w", err)
		}
		def.CreatedAt = createdAt
		if len(pluginDepsRaw) > 0 {
			def.PluginDeps = decodePluginDeps(s.log(), pluginDepsRaw, def.Name, def.Version)
		}
		if def.PluginDeps == nil {
			def.PluginDeps = make(map[string]string)
		}
		def.EntryPointSchemas = decodeEntryPointSchemas(s.log(), entryPointSchemasRaw, def.Name, def.Version)
		defs = append(defs, def)
	}
	return defs, rows.Err()
}

// GetWorkflowDef returns a single workflow definition by name and version.
func (s *MySQLStore) GetWorkflowDef(ctx context.Context, name string, version int) (*WorkflowDef, error) {
	var def WorkflowDef
	var pluginDepsRaw []byte
	var entryPointSchemasRaw []byte
	var wasmBytes []byte
	var createdAt time.Time
	err := s.db.QueryRowContext(ctx, `
		SELECT name, version, wasm_bytes, abi_version, min_version, plugin_deps, created_at, disabled_at, gc_eligible, entry_point_schemas, input_validation_disabled, exposure, task_queue, max_memory_mb
		FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, name, version, s.tenantID).Scan(&def.Name, &def.Version, &wasmBytes, &def.ABIVersion,
		&def.MinVersion, &pluginDepsRaw, &createdAt, &def.DisabledAt, &def.GCEligible, &entryPointSchemasRaw, &def.InputValidationDisabled, &def.Exposure, &def.TaskQueue, &def.MaxMemoryMB)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("GetWorkflowDef: %w", err)
	}
	def.WASMBytes = wasmBytes
	def.CreatedAt = createdAt
	if len(pluginDepsRaw) > 0 {
		def.PluginDeps = decodePluginDeps(s.log(), pluginDepsRaw, name, version)
	}
	if def.PluginDeps == nil {
		def.PluginDeps = make(map[string]string)
	}
	def.EntryPointSchemas = decodeEntryPointSchemas(s.log(), entryPointSchemasRaw, name, version)
	return &def, nil
}

// MarkVersionDeprecated retires a workflow version, or restores it.
//
// Writes BOTH columns in one statement -- see the PostgresStore method for why
// a partial write here would leave a version live and collectable, a state
// neither column can express alone (cleat#1702).
//
// `deprecated` is passed TWICE because MySQL binds `?` by APPEARANCE, not by
// number: the CASE and the gc_eligible assignment are two placeholders and each
// needs its own argument in textual order. Getting that wrong binds correctly
// on the other two dialects and silently swaps values here.
func (s *MySQLStore) MarkVersionDeprecated(ctx context.Context, name string, version int, deprecated bool) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE workflow_defs
		   SET disabled_at = CASE WHEN ? THEN COALESCE(disabled_at, NOW(6)) ELSE NULL END,
		       gc_eligible = ?
		 WHERE name = ? AND version = ? AND tenant_id = ?
	`, deprecated, deprecated, name, version, s.tenantID)
	if err != nil {
		return fmt.Errorf("MarkVersionDeprecated: %w", err)
	}
	return nil
}

// PurgeWorkflowDef permanently deletes a workflow definition (WASM bytes and all).
func (s *MySQLStore) PurgeWorkflowDef(ctx context.Context, name string, version int) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM workflow_defs WHERE name = ? AND version = ? AND tenant_id = ?
	`, name, version, s.tenantID)
	if err != nil {
		return fmt.Errorf("PurgeWorkflowDef: %w", err)
	}
	return nil
}

// CountActiveInstances returns the number of instances of a version that are not settled:
// ready, running or terminating (cleat#3506).
func (s *MySQLStore) CountActiveInstances(ctx context.Context, name string, version int) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE def_name = ? AND def_version = ?
		  AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
	`, name, version, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("CountActiveInstances: %w", err)
	}
	return count, nil
}

// ResolveLatestVersion resolves the latest (highest) version for a named definition.
func (s *MySQLStore) ResolveLatestVersion(ctx context.Context, defName string) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(version), 0) FROM workflow_defs
		WHERE name = ? AND disabled_at IS NULL AND tenant_id = ?
	`, defName, s.tenantID).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("ResolveLatestVersion: %w", err)
	}
	return version, nil
}

// ValidateVersion checks whether the given version is valid (exists and not deprecated).
func (s *MySQLStore) ValidateVersion(ctx context.Context, defName string, defVersion int) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_defs
		WHERE name = ? AND version = ? AND disabled_at IS NULL AND tenant_id = ?
	`, defName, defVersion, s.tenantID).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("ValidateVersion: %w", err)
	}
	return count > 0, nil
}

// GetActiveInstanceCountsByVersion returns a map of "name:version" -> count for
// all workflow definitions that have active instances.
func (s *MySQLStore) GetActiveInstanceCountsByVersion(ctx context.Context) (map[string]int, error) {
	if err := s.requireTenant("GetActiveInstanceCountsByVersion"); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT def_name, def_version, COUNT(*) as cnt
		FROM workflow_instances
		WHERE status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled')
		  AND tenant_id = ?
		GROUP BY def_name, def_version
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("GetActiveInstanceCountsByVersion: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var name string
		var version, count int
		if err := rows.Scan(&name, &version, &count); err != nil {
			return nil, fmt.Errorf("GetActiveInstanceCountsByVersion: scan: %w", err)
		}
		key := name + ":" + fmt.Sprintf("%d", version)
		counts[key] = count
	}
	return counts, rows.Err()
}

// ---------------------------------------------------------------------------
// Memory Stats
// ---------------------------------------------------------------------------

// RecordWorkflowMemorySample inserts a new memory sample and updates the EWMA summary.
func (s *MySQLStore) RecordWorkflowMemorySample(ctx context.Context, defName string, sampleBytes int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("RecordWorkflowMemorySample: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`INSERT INTO workflow_memory_samples (def_name, sample_bytes, tenant_id) VALUES (?, ?, ?)`,
		defName, sampleBytes, s.tenantID)
	if err != nil {
		return fmt.Errorf("RecordWorkflowMemorySample: insert: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_memory_stats (def_name, mean_bytes, sample_count, updated_at, tenant_id)
		VALUES (?, ?, 1, NOW(6), ?)
		ON DUPLICATE KEY UPDATE
			mean_bytes   = (alpha * VALUES(mean_bytes) + (1 - alpha) * mean_bytes),
			sample_count = sample_count + 1,
			updated_at   = NOW(6)
	`, defName, float64(sampleBytes), s.tenantID)
	if err != nil {
		return fmt.Errorf("RecordWorkflowMemorySample: upsert: %w", err)
	}

	return tx.Commit()
}

// LoadMemoryEstimates returns EWMA mean bytes for all def_names.
func (s *MySQLStore) LoadMemoryEstimates(ctx context.Context) (map[string]float64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT def_name, mean_bytes FROM workflow_memory_stats WHERE tenant_id = ?`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("LoadMemoryEstimates: %w", err)
	}
	defer rows.Close()

	estimates := make(map[string]float64)
	for rows.Next() {
		var name string
		var mean float64
		if err := rows.Scan(&name, &mean); err != nil {
			return nil, fmt.Errorf("LoadMemoryEstimates: scan: %w", err)
		}
		estimates[name] = mean
	}
	return estimates, rows.Err()
}

// LoadMemoryStats returns full distribution statistics for all def_names.
// Percentiles are computed in Go since MySQL lacks PERCENTILE_CONT.
func (s *MySQLStore) LoadMemoryStats(ctx context.Context) ([]WorkflowMemoryStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT def_name, sample_bytes
		FROM workflow_memory_samples
		WHERE tenant_id = ?
		ORDER BY def_name, sample_bytes
	`, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("LoadMemoryStats: %w", err)
	}
	defer rows.Close()

	// Group samples by def_name.
	type samples struct {
		vals []int64
	}
	grouped := make(map[string]*samples)
	var orderedKeys []string
	for rows.Next() {
		var name string
		var val int64
		if err := rows.Scan(&name, &val); err != nil {
			return nil, fmt.Errorf("LoadMemoryStats: scan: %w", err)
		}
		if _, ok := grouped[name]; !ok {
			grouped[name] = &samples{}
			orderedKeys = append(orderedKeys, name)
		}
		grouped[name].vals = append(grouped[name].vals, val)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var stats []WorkflowMemoryStats
	for _, name := range orderedKeys {
		s := grouped[name]
		sorted := s.vals
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })

		var sum int64
		for _, v := range sorted {
			sum += v
		}
		avg := float64(sum) / float64(len(sorted))

		st := WorkflowMemoryStats{
			DefName:     name,
			MinBytes:    sorted[0],
			AvgBytes:    avg,
			MaxBytes:    sorted[len(sorted)-1],
			P10:         percentile(sorted, 0.10),
			P25:         percentile(sorted, 0.25),
			P50:         percentile(sorted, 0.50),
			P75:         percentile(sorted, 0.75),
			P90:         percentile(sorted, 0.90),
			P99:         percentile(sorted, 0.99),
			SampleCount: len(sorted),
		}
		stats = append(stats, st)
	}
	return stats, nil
}

// percentile returns the p-th percentile (0.0–1.0) of sorted data using
// the nearest-rank method.
func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	k := int(math.Ceil(p * float64(len(sorted))))
	if k < 1 {
		k = 1
	}
	if k > len(sorted) {
		k = len(sorted)
	}
	return sorted[k-1]
}

// ---------------------------------------------------------------------------
// Maintenance
// ---------------------------------------------------------------------------

// QueueDepth returns the count of ready workflows in the store's task queues that are DUE: next_wake_at has
// passed, which is the claim's own predicate. A run suspended on a timer or a signal wait is written as
// status 'ready' with a FUTURE next_wake_at (ReleaseWorkflow), cannot be claimed, and was counted until cleat#4510,
// so a deployment whose runs mostly sleep read as having a backlog. 'terminating' is not counted, as before.
func (s *MySQLStore) QueueDepth(ctx context.Context) (int64, error) {
	clause, args := s.taskQueueClause()
	// QueueDepth drives autoscaling and the dashboard's backlog figure.
	// Unscoped it counted every tenant's ready workflows, so one tenant's
	// burst read as everyone's. IMPROVEMENT-PLAN 3.11.
	query := `SELECT COUNT(*) FROM workflow_instances WHERE status = 'ready' AND next_wake_at <= NOW(6) AND task_queue IN (` +
		clause + `) AND tenant_id = ?`
	args = append(args, s.tenantID)

	var count int64
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("QueueDepth: %w", err)
	}
	return count, nil
}

// CleanupMemorySamples deletes samples beyond maxSamplesPerDef per def_name.
func (s *MySQLStore) CleanupMemorySamples(ctx context.Context, maxSamplesPerDef int) (int64, error) {
	defRows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT def_name FROM workflow_memory_samples WHERE tenant_id = ?`, s.tenantID)
	if err != nil {
		return 0, fmt.Errorf("CleanupMemorySamples: list: %w", err)
	}
	defer defRows.Close()

	var defNames []string
	for defRows.Next() {
		var name string
		if err := defRows.Scan(&name); err != nil {
			return 0, fmt.Errorf("CleanupMemorySamples: scan: %w", err)
		}
		defNames = append(defNames, name)
	}
	if err := defRows.Err(); err != nil {
		return 0, err
	}

	var totalDeleted int64
	for _, defName := range defNames {
		result, err := s.db.ExecContext(ctx, `
			DELETE FROM workflow_memory_samples
			WHERE def_name = ?
			  AND tenant_id = ?
			  AND id NOT IN (
			      SELECT id FROM (
			          SELECT id FROM workflow_memory_samples
			          WHERE def_name = ?
			            AND tenant_id = ?
			          ORDER BY recorded_at DESC
			          LIMIT ?
			      ) AS keep
			  )
		`, defName, s.tenantID, defName, s.tenantID, maxSamplesPerDef)
		if err != nil {
			return totalDeleted, fmt.Errorf("CleanupMemorySamples: delete %s: %w", defName, err)
		}
		n, _ := result.RowsAffected()
		totalDeleted += n
	}
	return totalDeleted, nil
}

// DeleteExpiredEvents deletes event history rows for workflows that are in a
// terminal state (completed/failed) and whose last update is older than the
// cutoff time. It also marks history_swept_at on every workflow it actually
// swept, so ReReplay's pending-intent guard (engine/admin_ops.go) can tell
// "never attempted" from "swept, outcome unknown" -- see
// PostgresStore.DeleteExpiredEvents in engine/db.go for the full cleat#2038
// reasoning; this is the MySQL implementation of the same fix.
// Returns the number of event rows deleted.
//
// MySQL's multi-table DELETE has no RETURNING, so the batch's workflow ids
// are read first, in their own SELECT, rather than derived from the delete
// itself -- unlike engine/db.go's RETURNING-based version, this is two
// statements rather than one, matching this function's pre-existing choice
// (like ClearExpiredCompactionState below) to run un-transacted rather than
// wrap every batch in a BEGIN/COMMIT.
func (s *MySQLStore) DeleteExpiredEvents(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		idRows, err := s.db.QueryContext(ctx, `
			SELECT id`+myExpiredEventsWorkflows+`
			  AND tenant_id = ?
			ORDER BY completed_at
			LIMIT 10000
		`, olderThan, s.tenantID)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete expired events: select batch: %w", err)
		}
		var ids []string
		for idRows.Next() {
			var id string
			if err := idRows.Scan(&id); err != nil {
				idRows.Close()
				return totalDeleted, fmt.Errorf("delete expired events: scan: %w", err)
			}
			ids = append(ids, id)
		}
		if err := idRows.Err(); err != nil {
			idRows.Close()
			return totalDeleted, fmt.Errorf("delete expired events: rows: %w", err)
		}
		idRows.Close()
		if len(ids) == 0 {
			break
		}
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}

		// cleat#2038: which of this batch's workflows actually have a
		// residual event_history row, BEFORE deleting -- history_swept_at
		// marks only those. A workflow the predicate matched but that
		// already has empty history (nothing to sweep, e.g. a 'failed'
		// workflow that never made a call) was never ambiguous, and
		// marking it would refuse a re-replay that has no pending intent
		// to refuse.
		//nolint:gosec // G202: the only concatenated fragment is placeholders, built above from
		// strings.Repeat("?,", len(ids)) -- it emits only "?" and nothing else. The ids
		// themselves are bound as arguments, never interpolated.
		sweptRows, err := s.db.QueryContext(ctx, `
			SELECT DISTINCT workflow_id FROM event_history
			WHERE workflow_id IN (`+placeholders+`)
			AND tenant_id = ?
		`, append(args, s.tenantID)...)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete expired events: select swept: %w", err)
		}
		var swept []string
		for sweptRows.Next() {
			var id string
			if err := sweptRows.Scan(&id); err != nil {
				sweptRows.Close()
				return totalDeleted, fmt.Errorf("delete expired events: scan swept: %w", err)
			}
			swept = append(swept, id)
		}
		if err := sweptRows.Err(); err != nil {
			sweptRows.Close()
			return totalDeleted, fmt.Errorf("delete expired events: swept rows: %w", err)
		}
		sweptRows.Close()

		//nolint:gosec // G202: as above -- placeholders only, ids bound as arguments.
		result, err := s.db.ExecContext(ctx, `
			DELETE FROM event_history
			WHERE workflow_id IN (`+placeholders+`)
			AND tenant_id = ?
		`, append(args, s.tenantID)...)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete expired events: %w", err)
		}
		n, _ := result.RowsAffected()
		totalDeleted += n

		if len(swept) > 0 {
			sweptPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(swept)), ",")
			sweptArgs := make([]any, len(swept))
			for i, id := range swept {
				sweptArgs[i] = id
			}
			//nolint:gosec // G202: the only concatenated fragment is sweptPlaceholders, built
			// above from strings.Repeat("?,", len(swept)) -- "?" only, ids bound as arguments.
			if _, err := s.db.ExecContext(ctx, `
				UPDATE workflow_instances
				SET history_swept_at = NOW(6)
				WHERE id IN (`+sweptPlaceholders+`)
				AND tenant_id = ?
			`, append(sweptArgs, s.tenantID)...); err != nil {
				return totalDeleted, fmt.Errorf("delete expired events: mark swept: %w", err)
			}
		}

		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	return totalDeleted, nil
}

// ClearExpiredCompactionState clears compaction bookkeeping -- compaction_state,
// compaction_step, compacted_at -- on terminal workflows older than the cutoff.
//
// SPLIT OUT OF DeleteExpiredEvents, and the reason is a metric rather than
// tidiness. It used to be a second loop inside that function whose RowsAffected
// was discarded, so the sweep reported "deleted 0 rows" on runs where it had
// done real work.
//
// THIS COMMENT USED TO SAY THE FIRST LOOP "CAN NEVER MATCH" -- that finalize
// already purges those events -- citing cleat#1016. That was wrong about which
// code path a 'failed' workflow takes: finalize_workflow_status purges a
// 'done' workflow's events, not a 'failed' one's, and DeleteExpiredEvents is
// what removes a 'failed' workflow's events, --retention-days days later.
// See engine/db.go's PostgresStore.DeleteExpiredEvents doc comment and
// engine/retention_predicates.go for the full correction, found via cleat#2038
// while grounding cleat#1999's TLA+ model in source.
//
// Summing the two into one return was the obvious fix and the wrong one. They
// are different tables, different operations and different units -- deleted
// event_history rows against updated workflow_instances rows -- under a counter
// documented as "expired event history rows deleted". A counter that silently
// changes meaning is worse than one stuck at zero, because the zero is at least
// honest. cleat#1024.
func (s *MySQLStore) ClearExpiredCompactionState(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalCleared int64
	// Batched, so a large backlog does not hold one transaction open.
	for {
		result, err := s.db.ExecContext(ctx, `
			UPDATE workflow_instances w
			INNER JOIN (
				SELECT id`+myExpiredCompactionState+`
				  AND tenant_id = ?
				ORDER BY completed_at
				LIMIT 10000
			) AS subq ON w.id = subq.id
			SET w.compaction_state = NULL, w.compaction_step = NULL, w.compacted_at = NULL
		`, olderThan, s.tenantID)
		if err != nil {
			break
		}
		n, _ := result.RowsAffected()
		totalCleared += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalCleared, nil
}

// TerminateWorkflow force-terminates a workflow, setting status to 'terminated'.
// A terminate that matched no row does NOT cascade, and returns
// ErrWorkflowNotFound rather than nil (3.92).
//
// This used to exec the UPDATE, ignore how many rows it touched, and run
// enforceParentClosePolicy unconditionally afterwards. Once 3.86 put
// `AND tenant_id` on the UPDATE, a cross-tenant terminate stopped matching the
// parent -- and went on to close that parent's CHILDREN anyway, because the
// close-policy statements key on parent_workflow_id. 3.92 scoped those too;
// this is the root the predicates were the symptom-level twin of, and
// adminForceResolve has always done it this way: check RowsAffected, return
// not-found, never reach the cascade.
//
// ErrWorkflowNotFound deliberately does not distinguish "no such workflow" from
// "another tenant's" -- see its doc comment. That is the same boundary 3.101
// draws at the HTTP layer, and it is why this returns one error rather than two.
//
// SUPERSEDED 2026-09-22 (cleat#1975, D3): this used to say an already-terminated
// workflow "still matches" and terminate "stays idempotent". It no longer does
// -- see PostgresStore.TerminateWorkflow's doc comment.
//
// TERMINATE IS ASYNCHRONOUS WHEN THE WORKFLOW OWES CLEANUP (D6, and
// IMPROVEMENT-PLAN 3.75 step 2) -- see PostgresStore.TerminateWorkflow for the
// whole story. A workflow with registered defers goes to 'terminating' here,
// carrying its outcome in pending_terminal_status, and is finalized by
// FinalizeDeferPhase once its cleanup has run.
// TerminateWorkflow force-terminates a workflow, recording 'terminated'.
func (s *MySQLStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.preemptivelySettle(ctx, workflowID, reason, statusTerminated)
}

// CancelWorkflow stops a workflow pre-emptively and records 'cancelled'.
// cleat#1153. See the PostgresStore method for why this shares a body with
// TerminateWorkflow rather than repeating the two-phase transition.
func (s *MySQLStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return s.preemptivelySettle(ctx, workflowID, reason, statusCancelled)
}

func (s *MySQLStore) preemptivelySettle(ctx context.Context, workflowID, reason, finalStatus string) error {
	return s.preemptivelySettleTo(ctx, workflowID, reason, finalStatus, nil, false)
}

// preemptivelySettleTo is preemptivelySettle that also says which run it acted on, through settled when it is not nil: a cancel or a terminate addressed to a run that has continued
// as new acts on the END of its chain (cleat#4340). See PostgresStore.preemptivelySettleTo. guarded adds the run-row predicate of `cancel-guarded` (cleat#3552 S5c-1) and nothing
// else: MySQL is single-tenant and declares no suspension (NoTenantSuspensionMarker), so there is no tenant row to lock or read. Since cleat#3552 S5e-3 NOTHING PASSES guarded=true:
// the two guarded receipt methods refuse before reaching here. The branch is kept, unreachable, because removing it touches mysql_store.go (requestCancellationTo), which that slice does not.
func (s *MySQLStore) preemptivelySettleTo(ctx context.Context, workflowID, reason, finalStatus string, settled *string, guarded bool) error {
	return s.retryingLockConflict(finalStatus+" workflow", func() error {
		return s.preemptivelySettleOnceTo(ctx, workflowID, reason, finalStatus, settled, guarded)
	})
}

// retryingLockConflict runs one whole transaction again when InnoDB refuses it as a deadlock victim (1213) or a lock wait timeout (1205), up to 8 attempts and with no sleep, as
// startNewRunUnderIdempotencyKey does and for the same reasons (see its doc comment): the server rolled the victim back entirely, so running it again is safe, and the lock it needed is
// already released. A cancel or a terminate addressed to a continued run reads the successor row, which a racing continue-as-new has inserted and not committed, while that continue
// waits for the old run's row this verb holds (cleat#4340): a cycle, and InnoDB picks a victim. Measured: one of four racing cancels was chosen once in six runs of the race test.
func (s *MySQLStore) retryingLockConflict(what string, once func() error) error {
	const maxAttempts = 8
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		err := once()
		if err == nil || (!isDeadlockError(err) && !isLockWaitTimeout(err)) {
			return err
		}
		lastErr = err
		if s.lockConflictRetries != nil {
			s.lockConflictRetries.Add(1)
		}
	}
	return fmt.Errorf("%s: %d attempts all lost a lock conflict: %w", what, maxAttempts, lastErr)
}

func (s *MySQLStore) preemptivelySettleOnceTo(ctx context.Context, workflowID, reason, finalStatus string, settled *string, guarded bool) error {
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return fmt.Errorf("%s workflow: resolve the chain: %w", finalStatus, err)
	}
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("%s workflow: begin: %w", finalStatus, err)
	}
	defer tx.Rollback()
	addressed := workflowID
	workflowID, err = s.lockChainEndTx(ctx, tx, addressed, hint)
	if err != nil {
		return fmt.Errorf("%s workflow: lock: %w", finalStatus, err)
	}
	if settled != nil {
		*settled = workflowID
	}

	// Does this workflow owe a defer phase? See deferPhaseOwed. FOR UPDATE
	// holds the row for the UPDATE that follows, so the status this reads is
	// the status that gets marked.
	var curStatus string
	var hasDefers, compacted bool
	err = tx.QueryRowContext(ctx, `
		SELECT w.status,
		       -- e.tenant_id = w.tenant_id added -- cleat#2059: event_history's
		       -- primary key realigns to (tenant_id, workflow_id, step), so a
		       -- predicate naming only workflow_id would lose its seek path.
		       -- w.tenant_id is already bound by this query's own WHERE below.
		       EXISTS(SELECT 1 FROM event_history e
		              WHERE e.workflow_id = w.id AND e.tenant_id = w.tenant_id
		                AND e.event_type = 'defer'),
		       w.compaction_state IS NOT NULL
		FROM workflow_instances w
		WHERE w.id = ? AND w.tenant_id = ?
		FOR UPDATE
	`, workflowID, s.tenantID).Scan(&curStatus, &hasDefers, &compacted)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrWorkflowNotFound
	}
	if err != nil {
		return fmt.Errorf("%s workflow: read: %w", finalStatus, err)
	}

	// cleat#1975 (D3): settled is final. See PostgresStore's twin for the
	// dead-letter exception.
	if isSettledStatus(curStatus) && !(finalStatus == statusTerminated && curStatus == statusDeadLettered) {
		return settledRefusal(addressed, workflowID, curStatus, finalStatus)
	}
	if guarded {
		if err := mysqlRefuseIfDeferPhase(ctx, tx, workflowID, s.tenantID, finalStatus); err != nil {
			return err
		}
	}

	if deferPhaseOwed(curStatus, hasDefers, compacted) {
		// Phase 1 of the two-phase transition: mark, do not finalize. See
		// PostgresStore.TerminateWorkflow for why next_wake_at moves and why
		// nothing is released here.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET status = ?,
			    pending_terminal_status = ?,
			    defer_phase_deadline = NOW(6) + INTERVAL ? SECOND,
			    error_msg = ?,
			    next_wake_at = NOW(6),
			    assigned_to = NULL,
			    generation = generation + 1
			WHERE id = ? AND tenant_id = ?
		`, statusTerminating, finalStatus, int(deferPhaseTimeout.Seconds()), reason, workflowID, s.tenantID); err != nil {
			return fmt.Errorf("%s workflow: mark defer phase: %w", finalStatus, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
		}
		return nil
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = ?,
		    error_msg = ?,
		    completed_at = NOW(),
		    completed_by = assigned_to, assigned_to = NULL,
		    generation = generation + 1,
		    pending_terminal_status = NULL,
		    defer_phase_deadline = NULL
		WHERE id = ? AND tenant_id = ?
	`, finalStatus, reason, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("%s workflow: %w", finalStatus, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s workflow: rows affected: %w", finalStatus, err)
	}
	if n == 0 {
		return ErrWorkflowNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
	}
	// The other two dialects have always done this and MySQL never did.
	//
	// releaseWorkflowResources' contract names termination explicitly -- "every
	// commit which takes a workflow out of the runnable set: completion,
	// failure, termination, continue-as-new, and the admin actions" -- and
	// PostgresStore.TerminateWorkflow and MSSQLStore's both call it after their
	// commit. This one exec'd the UPDATE and returned.
	//
	// Bounded but real: concurrency_keys.expires_at is NOT NULL and the
	// reaper deletes expired rows, so the slot was not leaked forever. It was
	// held until the key's TTL, with every workflow queued on that key waiting
	// out the window for nothing, on a tier-1 dialect, while postgres and mssql
	// freed it at once.
	releaseWorkflowResources(s.log(), s, workflowID)
	// IMPROVEMENT-PLAN 3.79. Terminate is a terminal transition, and the close
	// policy is what stops a closed parent leaving orphans behind. Every other
	// terminal path enforces it -- FinalizeWorkflowSegment for done/failed, and
	// adminForceResolve, which is an operator verb on an unclaimed workflow
	// exactly like this one. This path did not, so terminating a parent left
	// its TERMINATE children running while force-completing the same parent
	// failed them, with nothing recording why the two differed.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(finalStatus))
	return nil
}

// DeleteDeadLetteredWorkflows permanently deletes dead-lettered workflow instances
// whose completed_at is older than the cutoff. The five FK'd child rows
// (event_history, signals, promises, concurrency_keys, update_requests) are
// automatically deleted via ON DELETE CASCADE. idempotency_keys is not one of
// them and is deleted explicitly below -- see cleat#1324.
func (s *MySQLStore) DeleteDeadLetteredWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		// idempotency_keys has no FK to workflow_instances on any dialect, so
		// nothing removes it when the instance goes. cleat#1255 fixed this in
		// DeleteCompletedWorkflows below and left this method -- the sibling
		// with the same shape -- behind (cleat#1324). The doc comment above was
		// accurate about the five tables it named; idempotency_keys is simply
		// outside the set it listed.
		//
		// The dead-letter case is the worse of the two: a dead-lettered run is
		// precisely the one a caller has reason to retry, and a surviving key
		// answers that retry `already_started` with a workflow_id that 404s.
		//
		// Deleted FIRST and by join, matching DeleteCompletedWorkflows: once the
		// instance row is gone there is nothing left to select the key by.
		if _, err := s.db.ExecContext(ctx, `
			DELETE k FROM idempotency_keys k
			INNER JOIN workflow_instances w ON w.id = k.workflow_id
			WHERE w.status = 'dead_lettered'
			  AND w.completed_at IS NOT NULL
			  AND w.completed_at < ?
			  AND w.tenant_id = ?
			  AND k.tenant_id = ?
		`, olderThan, s.tenantID, s.tenantID); err != nil {
			return totalDeleted, fmt.Errorf("delete dead-lettered workflows: delete idempotency_keys: %w", err)
		}
		result, err := s.db.ExecContext(ctx, `
			DELETE w FROM workflow_instances w
			INNER JOIN (
				SELECT id`+myDeadLetteredWorkflows+`
				  AND tenant_id = ?
				ORDER BY id
				LIMIT 10000
			) d ON w.id = d.id
		`, olderThan, s.tenantID)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete dead-lettered workflows: %w", err)
		}
		n, _ := result.RowsAffected()
		totalDeleted += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalDeleted, nil
}

// DeleteCompletedWorkflows permanently deletes workflow_instances rows in a
// terminal, no-further-action status ('done', 'failed', 'terminated') whose
// completed_at is older than the cutoff. 'dead_lettered' is deliberately
// excluded -- see the interface doc (store_interface.go) and
// DeleteDeadLetteredWorkflows above.
//
// Unlike PostgresStore's DeleteCompletedWorkflows, no explicit event_history
// delete is needed here: migrations/mysql/001_schema.sql declares
// event_history's FK to workflow_instances ON DELETE CASCADE and MySQL never
// dropped it (only PostgreSQL did, deliberately, in
// migrations/postgres/003_procedures.sql), so deleting the workflow_instances
// row below cascades event_history (and workflow_signals, workflow_promises,
// concurrency_keys, workflow_update_requests) automatically.
func (s *MySQLStore) DeleteCompletedWorkflows(ctx context.Context, olderThan time.Time) (int64, error) {
	var totalDeleted int64
	for {
		// idempotency_keys has no FK to workflow_instances on any dialect, so
		// nothing removes it when the instance goes (cleat#1255). It is deleted
		// FIRST: a key that outlives its run still resolves, and answers a
		// retry `already_started` with a workflow_id that 404s on every read
		// path -- telling a client that did not hear the first response that
		// its work is already running, when the run no longer exists.
		//
		// The five FK'd children (event_history, workflow_signals,
		// workflow_promises, concurrency_keys, workflow_update_requests) are
		// ON DELETE CASCADE in mysql/001_schema.sql and need nothing here;
		// verified against a database built fresh from the migrations, because
		// a long-lived one built before those constraints keeps the old shape
		// under CREATE TABLE IF NOT EXISTS.
		if _, err := s.db.ExecContext(ctx, `
			DELETE k FROM idempotency_keys k
			INNER JOIN workflow_instances w ON w.id = k.workflow_id
			WHERE w.status IN ('done', 'failed', 'terminated', 'cancelled')
			  AND w.completed_at IS NOT NULL
			  AND w.completed_at < ?
			  AND w.tenant_id = ?
			  AND k.tenant_id = ?
		`, olderThan, s.tenantID, s.tenantID); err != nil {
			return totalDeleted, fmt.Errorf("delete completed workflows: delete idempotency_keys: %w", err)
		}
		result, err := s.db.ExecContext(ctx, `
			DELETE w FROM workflow_instances w
			INNER JOIN (
				SELECT id`+myCompletedWorkflows+`
				  AND tenant_id = ?
				ORDER BY id
				LIMIT 10000
			) d ON w.id = d.id
		`, olderThan, s.tenantID)
		if err != nil {
			return totalDeleted, fmt.Errorf("delete completed workflows: %w", err)
		}
		n, _ := result.RowsAffected()
		totalDeleted += n
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return totalDeleted, nil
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
func (s *MySQLStore) GetChildCount(ctx context.Context, parentWorkflowID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM workflow_instances
		WHERE parent_workflow_id = ? AND status NOT IN ('done', 'failed', 'dead_lettered', 'terminated', 'cancelled') AND tenant_id = ?
	`, parentWorkflowID, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get child count for %s: %w", parentWorkflowID, err)
	}
	return count, nil
}

// OriginalChildRunIDs implements WorkflowStore. See the interface for why
// continued runs are excluded.
func (s *MySQLStore) OriginalChildRunIDs(ctx context.Context, parentWorkflowID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id FROM workflow_instances
		WHERE parent_workflow_id = ? AND continued_from IS NULL AND tenant_id = ?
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
	return ids, rows.Err()
}

// GetConcurrencyKeyCount returns the number of non-expired concurrency keys
// held by the given workflow.
func (s *MySQLStore) GetConcurrencyKeyCount(ctx context.Context, workflowID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM concurrency_keys
		WHERE workflow_id = ? AND expires_at > NOW(6) AND tenant_id = ?
	`, workflowID, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get concurrency key count for %s: %w", workflowID, err)
	}
	return count, nil
}

// GetEventCount returns the event_count for a workflow instance.
func (s *MySQLStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT event_count FROM workflow_instances WHERE id = ? AND tenant_id = ?`, workflowID, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("get event count for %s: %w", workflowID, err)
	}
	return count, nil
}

// ---------------------------------------------------------------------------
// Tag methods (deployment channels)
// ---------------------------------------------------------------------------

// SetWorkflowTag assigns a tag to a specific version.
// Uses INSERT ... ON DUPLICATE KEY UPDATE so reassigning a tag updates in place.
func (s *MySQLStore) SetWorkflowTag(ctx context.Context, workflowName string, version int, tag string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workflow_tags (workflow_name, version, tag, tenant_id)
		VALUES (?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE version = VALUES(version), created_at = NOW(6)
	`, workflowName, version, tag, s.tenantID)
	if err != nil {
		return fmt.Errorf("SetWorkflowTag: %w", err)
	}
	return nil
}

// RemoveWorkflowTag deletes a tag assignment.
func (s *MySQLStore) RemoveWorkflowTag(ctx context.Context, workflowName string, tag string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM workflow_tags WHERE workflow_name = ? AND tag = ? AND tenant_id = ?
	`, workflowName, tag, s.tenantID)
	if err != nil {
		return fmt.Errorf("RemoveWorkflowTag: %w", err)
	}
	return nil
}

// GetWorkflowTag returns the version for a given tag.
func (s *MySQLStore) GetWorkflowTag(ctx context.Context, workflowName string, tag string) (int, error) {
	var version int
	err := s.db.QueryRowContext(ctx, `
		SELECT version FROM workflow_tags WHERE workflow_name = ? AND tag = ? AND tenant_id = ?
	`, workflowName, tag, s.tenantID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("GetWorkflowTag: tag %q not found for workflow %s", tag, workflowName)
	}
	if err != nil {
		return 0, fmt.Errorf("GetWorkflowTag: %w", err)
	}
	return version, nil
}

// GetWorkflowTags returns all tag -> version mappings for a workflow.
func (s *MySQLStore) GetWorkflowTags(ctx context.Context, workflowName string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tag, version FROM workflow_tags WHERE workflow_name = ? AND tenant_id = ?
	`, workflowName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("GetWorkflowTags: %w", err)
	}
	defer rows.Close()

	tags := make(map[string]int)
	for rows.Next() {
		var tag string
		var version int
		if err := rows.Scan(&tag, &version); err != nil {
			return nil, fmt.Errorf("GetWorkflowTags: scan: %w", err)
		}
		tags[tag] = version
	}
	return tags, rows.Err()
}

// ---------------------------------------------------------------------------
// Routing methods (A/B traffic splitting)
// ---------------------------------------------------------------------------

// SetRoutingRule creates a routing rule for a workflow version.
func (s *MySQLStore) SetRoutingRule(ctx context.Context, workflowName string, targetVersion int, weight float64) error {
	id := uuid.New().String()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO workflow_routing (id, workflow_name, target_version, weight, tenant_id)
		VALUES (?, ?, ?, ?, ?)
	`, id, workflowName, targetVersion, weight, s.tenantID)
	if err != nil {
		return fmt.Errorf("SetRoutingRule: %w", err)
	}
	return nil
}

// RemoveRoutingRule deletes a routing rule by ID, scoped to workflowName --
// cleat#3168. A ruleID that belongs to a different workflow matches nothing
// and is reported the same as a ruleID that does not exist.
func (s *MySQLStore) RemoveRoutingRule(ctx context.Context, workflowName, ruleID string) error {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM workflow_routing WHERE id = ? AND workflow_name = ? AND tenant_id = ?
	`, ruleID, workflowName, s.tenantID)
	if err != nil {
		return fmt.Errorf("RemoveRoutingRule: %w", err)
	}
	// See the PostgreSQL implementation for why rows-affected is checked.
	if n, rErr := res.RowsAffected(); rErr == nil && n == 0 {
		return ErrRoutingRuleNotFound
	}
	return nil
}

// GetRoutingRules returns all routing rules for a workflow.
func (s *MySQLStore) GetRoutingRules(ctx context.Context, workflowName string) ([]RoutingRule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, workflow_name, target_version, weight
		FROM workflow_routing WHERE workflow_name = ? AND tenant_id = ?
	`, workflowName, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("GetRoutingRules: %w", err)
	}
	defer rows.Close()

	var rules []RoutingRule
	for rows.Next() {
		var r RoutingRule
		if err := rows.Scan(&r.ID, &r.WorkflowName, &r.TargetVersion, &r.Weight); err != nil {
			return nil, fmt.Errorf("GetRoutingRules: scan: %w", err)
		}
		rules = append(rules, r)
	}
	return rules, rows.Err()
}

// PickVersionByRouting performs weighted random version selection.
// Returns 0 if no routing rules exist.
func (s *MySQLStore) PickVersionByRouting(ctx context.Context, workflowName string) (int, error) {
	rules, err := s.GetRoutingRules(ctx, workflowName)
	if err != nil {
		return 0, err
	}
	if len(rules) == 0 {
		return 0, nil
	}

	total := 0.0
	for _, r := range rules {
		total += r.Weight
	}
	if total <= 0 {
		return 0, nil
	}

	// Use crypto/rand for weighted selection.
	scale := int64(1_000_000_000)
	scaledTotal := int64(total * float64(scale))
	if scaledTotal <= 0 {
		return 0, nil
	}

	n, err := rand.Int(rand.Reader, big.NewInt(scaledTotal))
	if err != nil {
		return 0, fmt.Errorf("PickVersionByRouting: random: %w", err)
	}
	pick := n.Int64()

	cumulative := int64(0)
	for _, r := range rules {
		cumulative += int64(r.Weight * float64(scale))
		if pick < cumulative {
			return r.TargetVersion, nil
		}
	}
	return rules[len(rules)-1].TargetVersion, nil
}

// ---------------------------------------------------------------------------
// Version Resolution
// ---------------------------------------------------------------------------

// ResolveVersionByTag resolves a tag to a version number.
// If tag is "latest", returns the highest non-deprecated version.
func (s *MySQLStore) ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error) {
	if tag == "latest" {
		return s.ResolveLatestVersion(ctx, workflowName)
	}
	var version int
	err := s.db.QueryRowContext(ctx, `
		SELECT version FROM workflow_tags WHERE workflow_name = ? AND tag = ? AND tenant_id = ?
	`, workflowName, tag, s.tenantID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("ResolveVersionByTag: tag %q not found for workflow %s", tag, workflowName)
	}
	if err != nil {
		return 0, fmt.Errorf("ResolveVersionByTag: %w", err)
	}
	return version, nil
}

// ClaimDueSchedule advances a schedule's next_run_at, but only if it still
// holds expectedNextRun. See the interface doc for why this is a CAS.
func (s *MySQLStore) ClaimDueSchedule(ctx context.Context, name string, expectedNextRun, newNextRun time.Time, runID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE workflow_schedules
		SET next_run_at = ?, last_run_at = UTC_TIMESTAMP(6),
		    last_run_id = CASE WHEN ? = '' THEN last_run_id ELSE ? END
		WHERE name = ? AND tenant_id = ? AND next_run_at = ?
	`, newNextRun, runID, runID, name, s.tenantID, expectedNextRun)
	if err != nil {
		return false, fmt.Errorf("ClaimDueSchedule: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("ClaimDueSchedule: rows affected: %w", err)
	}
	return n == 1, nil
}

// lockChainEndTx locks the END of addressed's continue-as-new chain in tx and returns its id, walking from hint (cleat#4340). See PostgresStore.lockChainEndTx.
func (s *MySQLStore) lockChainEndTx(ctx context.Context, tx *sql.Tx, addressed, hint string) (string, error) {
	return lockChainEnd(addressed, hint,
		func(run string) (string, bool, error) {
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WHERE id = ? AND tenant_id = ? FOR UPDATE`, run, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return "", false, nil
			case err != nil:
				return "", false, err
			}
			return status, true, nil
		},
		func(run string) (string, error) {
			return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE continued_from = ? AND tenant_id = ? FOR SHARE`, run, s.tenantID))
		})
}

// mysqlRefuseIfDeferPhase is the guarded cancel's run-row predicate for MySQL (cleat#3552 S5c-1): ErrDeferPhaseInProgress when the run's pending_terminal_status is set. UNREACHABLE since
// S5e-3: its only callers are the guarded=true branches, which nothing passes (see MySQLStore.preemptivelySettleTo). FOR UPDATE
// makes it a current read, so it sees a writer that committed after this transaction's snapshot was taken (REPEATABLE READ), and the run's row is held by the caller anyway.
// The error is not a deadlock or lock-wait class, so retryingLockConflict returns it on the first attempt.
func mysqlRefuseIfDeferPhase(ctx context.Context, tx *sql.Tx, workflowID, tenantID, verb string) error {
	var pending sql.NullString
	switch err := tx.QueryRowContext(ctx, `SELECT pending_terminal_status FROM workflow_instances WHERE id = ? AND tenant_id = ? FOR UPDATE`, workflowID, tenantID).Scan(&pending); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		return ErrWorkflowNotFound
	default:
		return fmt.Errorf("%s workflow: read the defer-phase marker: %w", verb, err)
	}
	if pending.Valid {
		return ErrDeferPhaseInProgress
	}
	return nil
}

// CancelWorkflowReceipt, TerminateWorkflowReceipt and RequestCancellationReceipt implement SettleReceiptStore: the same verbs, saying which run they acted on (cleat#4340).
func (s *MySQLStore) CancelWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := s.preemptivelySettleTo(ctx, workflowID, reason, statusCancelled, &acted, false)
	return settleReceiptFor(workflowID, acted), err
}

// CancelWorkflowGuardedReceipt and RequestCancellationGuardedReceipt refuse with ErrAdminOpNotImplemented and write nothing (cleat#3552 S5e-3). They were the run-row guard of
// `cancel-guarded` (S5c-1) until the guard became a comparison with the tenant's incarnation, which MySQL has no row to hold: accepting `incarnation` and ignoring it would guard
// nothing. The route answers 501 for a MySQL worker before it asks the store, so this is only what a direct caller of the engine API is told.
func (s *MySQLStore) CancelWorkflowGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	return SettleReceipt{}, adminErrorf(ErrAdminOpNotImplemented, "a guarded cancel names a tenant incarnation, and MySQL has no tenant row to lock (cleat#3552 S5e-3)")
}

func (s *MySQLStore) TerminateWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := s.preemptivelySettleTo(ctx, workflowID, reason, statusTerminated, &acted, false)
	return settleReceiptFor(workflowID, acted), err
}

func (s *MySQLStore) RequestCancellationReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := s.requestCancellationTo(ctx, workflowID, reason, &acted, false)
	return settleReceiptFor(workflowID, acted), err
}

// RequestCancellationGuardedReceipt refuses exactly as CancelWorkflowGuardedReceipt does, for the same reason (cleat#3552 S5e-3).
func (s *MySQLStore) RequestCancellationGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	return SettleReceipt{}, adminErrorf(ErrAdminOpNotImplemented, "a guarded cancel names a tenant incarnation, and MySQL has no tenant row to lock (cleat#3552 S5e-3)")
}

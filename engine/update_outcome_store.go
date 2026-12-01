package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"syscall"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// UpdateOutcomeStore is an UpdateStore that can record an update's outcome on its request row AND settle the caller's promise in ONE transaction (cleat#4611).
//
// Two separate writes can disagree. The request row is written first, so a promise settle that then fails leaves a row that says "completed with this result" beside a promise
// that is still pending (or was rejected), and a guest that reads the answer, as Python and C# do, raises. One transaction means the pair commits together or not at all.
//
// A store that does not implement it (a test fake, a custom store) is still driven through the three UpdateStore methods, with each write retried; only the pair can then disagree.
// ShardedStore implements it by routing to the shard that owns the workflow, and returns errNoCombinedOutcome when that shard's store does not.
//
// A promise that is already settled keeps its first outcome (cleat#4662): the promise UPDATEs carry `status = 'pending'`. A settle that finds it settled returns nil here, because
// the request row beside it behaves the same way on a repeat; a promise that does not exist is ErrPromiseNotFound, and the whole transaction rolls back.
//
// errMsg == "" completes the row with `result` and RESOLVES the promise; a non-empty errMsg completes the row with that error and REJECTS the promise. promiseID == "" completes
// the row alone (a request nobody is waiting on). An empty result resolves the promise with the JSON text null, as the separate writes do (writeUpdateOutcome).
type UpdateOutcomeStore interface {
	SettleUpdateOutcome(ctx context.Context, workflowID, requestID, promiseID, result, errMsg string) error
}

// errNoCombinedOutcome is what a ShardedStore returns when the owning shard's store cannot settle in one transaction; the caller falls back to the separate writes.
var errNoCombinedOutcome = errors.New("this store cannot record an update's outcome and settle its promise in one transaction")

// promiseValueForResult is the value an update's promise is resolved with for a handler result: the result, or the JSON text null for an empty one (a promise's result is a JSON
// column and cannot take "").
func promiseValueForResult(result string) string {
	if result == "" {
		return "null"
	}
	return result
}

// isTransientStoreError reports whether err is a failure that a second attempt at the SAME write can reasonably be expected to get past: a deadlock or serialization failure, a lock
// wait that timed out, or a connection the database or the network dropped. It is deliberately narrow and answers false for anything it does not recognise, unlike
// adaptive_flush's classifier, which retries unknown errors because dropping an event is worse there. Here an unrecognised error is reported to the caller as the update's failure.
//
// A constraint violation, a missing row (ErrPromiseNotFound), a promise that was settled already (ErrPromiseAlreadySettled) and a cancelled context are NOT transient: the identical write fails identically.
func isTransientStoreError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPromiseNotFound) || errors.Is(err, ErrPromiseAlreadySettled) {
		return false
	}
	if errors.Is(err, sql.ErrConnDone) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch string(pqErr.Code) {
		case "40001", "40P01", "53300", "57P01", "57P02", "57P03":
			return true
		}
		if len(pqErr.Code) >= 2 && string(pqErr.Code[:2]) == "08" { // connection exception class
			return true
		}
		return false
	}
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		return isDeadlockError(err) || isLockWaitTimeout(err) || myErr.Number == 2006 || myErr.Number == 2013
	}
	// SQL Server aborts a transaction whose statement was the deadlock victim and reports it again at Commit, in words that carry no error number.
	return isMSSQLDeadlock(err) || containsAny(err.Error(), "transaction was aborted by the server")
}

// ---- PostgreSQL ----

// SettleUpdateOutcome: see UpdateOutcomeStore. The statements are those of CompleteUpdateRequest, ResolvePromise and RejectPromise in the one transaction, with the same sealing,
// the same lease wake and the same notify; the parity test (a_combined_update_outcome_matches_the_separate_writes_test.go) is what keeps them from drifting apart.
func (s *PostgresStore) SettleUpdateOutcome(ctx context.Context, workflowID, requestID, promiseID, result, errMsg string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("settle update outcome: begin: %w", err)
	}
	defer tx.Rollback()

	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("settle update outcome: derive tenant key: %w", err)
	}
	sealedResult, err := encryptJSONColumnForStorage(result, tc)
	if err != nil {
		return fmt.Errorf("settle update outcome: encrypt result: %w", err)
	}
	sealedErrMsg, err := encryptTextColumnForStorage(errMsg, tc)
	if err != nil {
		return fmt.Errorf("settle update outcome: encrypt error_msg: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = $3, error_msg = $4, completed_at = now()
		WHERE workflow_id = $1 AND request_id = $2 AND tenant_id = $5 AND status = 'pending'
	`, workflowID, requestID, jsonOrNull(sealedResult), sealedErrMsg, s.tenantID); err != nil {
		return err
	}
	if promiseID != "" {
		if errMsg != "" {
			res, err := tx.ExecContext(ctx, `
				UPDATE workflow_promises SET status = $2, error_msg = $3, resolved_at = now()
				WHERE promise_id = $1 AND status = 'pending'
			`, promiseID, "rejected", sealedErrMsg)
			if err != nil {
				return err
			}
			if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
				if err := s.leaveSettledPromise(ctx, tx, "reject promise", promiseID); err != nil {
					return err
				}
				return tx.Commit()
			}
			if err := bumpLeasePromiseSeqAndWakeByPromiseID(ctx, tx, promiseID); err != nil {
				return err
			}
		} else {
			sealedValue, err := encryptJSONColumnForStorage(promiseValueForResult(result), tc)
			if err != nil {
				return fmt.Errorf("settle update outcome: encrypt promise result: %w", err)
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE workflow_promises SET status = $2, result = $3, resolved_at = now()
				WHERE promise_id = $1 AND status = 'pending'
			`, promiseID, "resolved", sealedValue)
			if err != nil {
				return err
			}
			if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
				if err := s.leaveSettledPromise(ctx, tx, "resolve promise", promiseID); err != nil {
					return err
				}
				return tx.Commit()
			}
			if err := bumpLeasePromiseSeqAndWakeByPromiseID(ctx, tx, promiseID); err != nil {
				return err
			}
			pgNotify(ctx, tx, s.notifyChannel)
		}
	}
	return tx.Commit()
}

// leaveSettledPromise is what the combined settle does when its guarded promise UPDATE changed no row (cleat#4662): a promise that is absent is ErrPromiseNotFound, as before, and
// the transaction rolls back with it; a promise that is present was settled already, and the first outcome stands. That second case returns nil, and the caller commits the request
// row's write and skips the wake and the notify (nothing changed to wake for).
//
// nil and not ErrPromiseAlreadySettled, deliberately (READ, writeUpdateOutcome): on any error it settles a FAILURE, which also finds the promise settled and so also changes
// nothing, and then answers the guest 1, which a Python or C# guest raises. A replay's harmless re-settle would then fail the run. The request row beside it already behaves this way:
// its guarded UPDATE changes nothing on a repeat and reports nothing. The stored value is not read, so a replay whose handler returned a DIFFERENT result leaves only this warning.
func (s *PostgresStore) leaveSettledPromise(ctx context.Context, tx *sql.Tx, what, promiseID string) error {
	var one int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM workflow_promises WHERE promise_id = $1`, promiseID).Scan(&one)
	return logSettledPromise(ctx, s.log(), err, what, promiseID)
}

// ---- MySQL ----

// SettleUpdateOutcome: see UpdateOutcomeStore. MySQL's separate methods use no transaction at all (each statement commits alone); this one wraps the pair in one.
func (s *MySQLStore) SettleUpdateOutcome(ctx context.Context, workflowID, requestID, promiseID, result, errMsg string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("settle update outcome: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = ?, error_msg = ?, completed_at = NOW(6)
		WHERE workflow_id = ? AND request_id = ? AND status = 'pending' AND tenant_id = ?
	`, jsonOrNull(result), errMsg, workflowID, requestID, s.tenantID); err != nil {
		return err
	}
	if promiseID != "" {
		var res sql.Result
		if errMsg != "" {
			res, err = tx.ExecContext(ctx, `
				UPDATE workflow_promises SET status = ?, error_msg = ?, resolved_at = NOW(6)
				WHERE promise_id = ? AND tenant_id = ? AND status = 'pending'
			`, "rejected", errMsg, promiseID, s.tenantID)
		} else {
			res, err = tx.ExecContext(ctx, `
				UPDATE workflow_promises SET status = ?, result = ?, resolved_at = NOW(6)
				WHERE promise_id = ? AND tenant_id = ? AND status = 'pending'
			`, "resolved", promiseValueForResult(result), promiseID, s.tenantID)
		}
		if err != nil {
			return err
		}
		if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
			// Rows CHANGED, and a pending row always changes `status`: 0 means absent or already settled. See PostgresStore.leaveSettledPromise (cleat#4662).
			var one int
			qerr := tx.QueryRowContext(ctx, `SELECT 1 FROM workflow_promises WHERE promise_id = ? AND tenant_id = ?`, promiseID, s.tenantID).Scan(&one)
			if err := logSettledPromise(ctx, s.log(), qerr, "settle update outcome, promise", promiseID); err != nil {
				return err
			}
			return tx.Commit()
		}
		// The wake is part of the transaction and its error is RETURNED. Ignoring it was the defect cleat-review2 measured on MySQL 8: a wake that loses a deadlock (1213) rolls the WHOLE
		// transaction back and Commit then returns nil, so the row and the promise were lost silently, the guest was told 0 and a later execution re-ran the handler.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET promise_seq = promise_seq + 1,
			    next_wake_at = CASE WHEN status = 'ready' THEN NOW(6) ELSE next_wake_at END
			WHERE id = (SELECT workflow_id FROM workflow_promises
			            WHERE promise_id = ? AND tenant_id = ?)
			  AND tenant_id = ?
		`, promiseID, s.tenantID, s.tenantID); err != nil {
			return fmt.Errorf("settle update outcome: waking the workflow: %w", err)
		}
	}
	return tx.Commit()
}

// ---- SQL Server ----

// SettleUpdateOutcome: see UpdateOutcomeStore.
func (s *MSSQLStore) SettleUpdateOutcome(ctx context.Context, workflowID, requestID, promiseID, result, errMsg string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("settle update outcome: begin: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = @p3, error_msg = @p4, completed_at = SYSUTCDATETIME()
		WHERE workflow_id = @p1 AND request_id = @p2 AND tenant_id = @p5 AND status = 'pending'
	`, workflowID, requestID, jsonOrNull(result), errMsg, s.tenantID); err != nil {
		return err
	}
	if promiseID != "" {
		var res sql.Result
		if errMsg != "" {
			res, err = tx.ExecContext(ctx, `
				UPDATE workflow_promises
				SET status = 'rejected', error_msg = @p2, resolved_at = SYSUTCDATETIME()
				WHERE promise_id = @p1 AND tenant_id = @p3 AND status = 'pending'
			`, promiseID, errMsg, s.tenantID)
		} else {
			res, err = tx.ExecContext(ctx, `
				UPDATE workflow_promises
				SET status = 'resolved', result = @p2, resolved_at = SYSUTCDATETIME()
				WHERE promise_id = @p1 AND tenant_id = @p3 AND status = 'pending'
			`, promiseID, promiseValueForResult(result), s.tenantID)
		}
		if err != nil {
			return err
		}
		if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
			// Absent or already settled: see PostgresStore.leaveSettledPromise (cleat#4662).
			var one int
			qerr := tx.QueryRowContext(ctx, `SELECT 1 FROM workflow_promises WHERE promise_id = @p1 AND tenant_id = @p2`, promiseID, s.tenantID).Scan(&one)
			if err := logSettledPromise(ctx, s.log(), qerr, "settle update outcome, promise", promiseID); err != nil {
				return err
			}
			return tx.Commit()
		}
		// Returned, not ignored: see the MySQL one above. SQL Server aborts the transaction on a deadlock, and Commit then says "the transaction was aborted by the server", which
		// isTransientStoreError now recognises, but it is the statement's own error (1205) that should reach the retry.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET promise_seq = promise_seq + 1,
			    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN SYSUTCDATETIME() ELSE next_wake_at END
			WHERE id = (SELECT workflow_id FROM workflow_promises
			            WHERE promise_id = @p1 AND tenant_id = @p2)
		`, promiseID, s.tenantID); err != nil {
			return fmt.Errorf("settle update outcome: waking the workflow: %w", err)
		}
	}
	return tx.Commit()
}

// ---- sharded ----

// SettleUpdateOutcome routes by workflow ID, as CompleteUpdateRequest does: the request row and its promise belong to one workflow, so they are on one shard.
func (s *ShardedStore) SettleUpdateOutcome(ctx context.Context, workflowID, requestID, promiseID, result, errMsg string) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("settle_update_outcome: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	o, ok := shard.Store.(UpdateOutcomeStore)
	if !ok {
		return errNoCombinedOutcome
	}
	return o.SettleUpdateOutcome(ctx, workflowID, requestID, promiseID, result, errMsg)
}

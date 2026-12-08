package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cespare/xxhash/v2"
)

func (s *PostgresStore) CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("create promise: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_promises (workflow_id, promise_id, promise_name, status, tenant_id)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workflow_id, promise_id) DO NOTHING
	`, workflowID, promiseID, promiseName, "pending", s.tenantID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// ResolvePromise marks a promise as resolved with the given result.
// Also wakes the workflow instance so it can pick up the resolved promise
// on the next poll cycle instead of waiting for the original timeout.

// ErrPromiseNotFound is returned when settling a promise matched no row.
//
// Settling one that does not exist used to be a SILENT no-op in all three
// dialects: the UPDATE ran, matched nothing, and returned nil. Making it
// loud (#818) is what made settling-by-ID-alone safe to introduce (#813):
// a settle that reaches no row now says so, rather than reporting success
// to a caller holding an ID that is wrong or expired.
//
// It says nothing about WHY the row was absent -- no such promise, wrong
// tenant, already purged -- deliberately, and for the same reason
// ErrWorkflowNotFound does not: distinguishing them is an existence oracle
// over IDs the caller was not given.
//
// A settle that finds the promise present but already settled is ErrPromiseAlreadySettled (cleat#4662), or nil when it repeats the stored outcome; neither is
// ErrPromiseNotFound, so a caller that treats "not found" as "try the next shard" is not sent on by a promise that exists.
var ErrPromiseNotFound = errors.New("promise not found")

func (s *PostgresStore) ResolvePromise(ctx context.Context, promiseID, result string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("resolve promise: begin: %w", err)
	}
	defer tx.Rollback()

	// cleat#2312: result is sensitive-at-rest. Unlike CompleteWorkflow's
	// resultJSON, this is NOT coerced first -- result reaches the database
	// exactly as given either way, empty string included, so
	// encryptJSONColumnForStorage's own empty-string pass-through (never
	// seal, same as the uncoerced path) reproduces the pre-existing
	// behaviour for an empty result rather than changing it.
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("resolve promise: derive tenant key: %w", err)
	}
	sealedResult, err := encryptJSONColumnForStorage(result, tc)
	if err != nil {
		return fmt.Errorf("resolve promise: encrypt result: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_promises SET status = $2, result = $3, resolved_at = now()
		WHERE promise_id = $1 AND status = 'pending'
	`, promiseID, "resolved", sealedResult)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		// Nothing was written, so nothing is woken and nothing is notified: the deferred rollback is all that is left to do (cleat#4662).
		return s.refuseSettle(ctx, tx, "resolve promise", promiseID, "resolved", result)
	}
	// Two writes, two different windows, and neither replaces the other --
	// the same shape DeliverSignal uses for signal_seq (cleat#953).
	//
	// next_wake_at wakes a workflow that is ALREADY suspended; 'running' is
	// deliberately excluded, because a claimed workflow's row is about to be
	// overwritten by finalize anyway.
	//
	// promise_seq covers the window that leaves -- a resolution arriving
	// while the workflow is awake. The worker captured this value when it
	// claimed; finalize compares and schedules an immediate wake if it
	// moved. Bumped unconditionally, in this transaction, so the counter and
	// the resolution become visible together (cleat#3171).
	// Since cleat#3245 B3c the lease row holds the only copy written.
	if err := bumpLeasePromiseSeqAndWakeByPromiseID(ctx, tx, promiseID); err != nil {
		return err
	}
	pgNotify(ctx, tx, s.notifyChannel)
	return tx.Commit()
}

// RejectPromise marks a promise as rejected with the given error message.
// Also wakes the workflow instance so it can pick up the rejected promise
// on the next poll cycle instead of waiting for the original timeout.

func (s *PostgresStore) RejectPromise(ctx context.Context, promiseID, errMsg string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("reject promise: begin: %w", err)
	}
	defer tx.Rollback()

	// cleat#2312: error_msg is sensitive-at-rest.
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("reject promise: derive tenant key: %w", err)
	}
	sealedErrMsg, err := encryptTextColumnForStorage(errMsg, tc)
	if err != nil {
		return fmt.Errorf("reject promise: encrypt error_msg: %w", err)
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_promises SET status = $2, error_msg = $3, resolved_at = now()
		WHERE promise_id = $1 AND status = 'pending'
	`, promiseID, "rejected", sealedErrMsg)
	if err != nil {
		return err
	}
	if n, raErr := res.RowsAffected(); raErr == nil && n == 0 {
		return s.refuseSettle(ctx, tx, "reject promise", promiseID, "rejected", errMsg)
	}
	// promise_seq bump: see ResolvePromise's comment above (cleat#3171).
	// Since cleat#3245 B3c the lease row holds the only copy written.
	if err := bumpLeasePromiseSeqAndWakeByPromiseID(ctx, tx, promiseID); err != nil {
		return err
	}
	return tx.Commit()
}

// GetPromise returns the current status and result of a promise.

func (s *PostgresStore) GetPromise(ctx context.Context, workflowID, promiseID string) (status string, result string, errMsg string, err error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("get promise: begin: %w", err)
	}
	defer tx.Rollback()

	var rawStr, errStr sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT status, result::text, error_msg FROM workflow_promises
		WHERE workflow_id = $1 AND promise_id = $2 AND tenant_id = $3
	`, workflowID, promiseID, s.tenantID).Scan(&status, &rawStr, &errStr)
	if errors.Is(err, sql.ErrNoRows) {
		return "pending", "", "", tx.Commit()
	}
	if err != nil {
		return "", "", "", err
	}
	result, errMsg, err = s.decodePromiseColumns(rawStr, errStr)
	if err != nil {
		return "", "", "", fmt.Errorf("get promise: %w", err)
	}
	return status, result, errMsg, tx.Commit()
}

// decodePromiseColumns turns a promise row's stored `result::text` and `error_msg` into what a reader is given: unsealed, as exact JSON text, compacted (GetPromise's output).
func (s *PostgresStore) decodePromiseColumns(rawStr, errStr sql.NullString) (result, errMsg string, err error) {
	// cleat#2312: decrypt before compaction -- this feeds the guest's promise
	// host calls, not only display. `result #>> '{}'` above TEXT-EXTRACTS the
	// jsonb value, stripping a JSON string scalar's quotes -- so a sealed
	// result arrives here as bare base64, decryptTextColumnFromStorage's
	// shape, not decryptPayloadJSON's quoted one. See GetWorkflowByID's
	// identical comment on its own `result #>> '{}'`.
	// The column is read as its exact JSON text; what `#>> '{}'` would return is derived from it (cleat#3807).
	resultStr := sql.NullString{String: extractedJSONText(rawStr.String), Valid: rawStr.Valid}
	extracted := resultStr.String
	if resultStr.Valid {
		decrypted, derr := s.decryptTextColumnFromStorage(resultStr.String, "result")
		if derr != nil {
			return "", "", derr
		}
		resultStr.String = decrypted
	}
	// cleat#3807: `#>> '{}'` above strips a plaintext string scalar's quotes and turns JSON null into SQL NULL;
	// the exact JSON text is what the guest has to unmarshal.
	resultStr.String = exactJSONText(extracted, resultStr.String, rawStr.String)
	if resultStr.String != "" {
		compacted := bytes.NewBuffer(nil)
		if err := json.Compact(compacted, []byte(resultStr.String)); err == nil {
			resultStr.String = compacted.String()
		}
	}
	if errStr.Valid {
		decrypted, derr := s.decryptTextColumnFromStorage(errStr.String, "error_msg")
		if derr != nil {
			return "", "", derr
		}
		errStr.String = decrypted
	}
	return resultStr.String, errStr.String, nil
}

// refuseSettle answers a guarded settle that changed no row, with ONE read in the same transaction whose WHERE clause is the UPDATE's own minus the status predicate, so
// "absent" is exactly the set that answered not-found before the guard (cleat#4662). A read that fails returns its own error, not not-found. The stored value is decrypted
// before it is compared, because a sealed value carries a random nonce and two seals of one value differ.
func (s *PostgresStore) refuseSettle(ctx context.Context, tx *sql.Tx, what, promiseID, wantStatus, wantValue string) error {
	var status string
	var raw, errStr sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT status, result::text, error_msg FROM workflow_promises WHERE promise_id = $1`, promiseID).Scan(&status, &raw, &errStr)
	if errors.Is(err, sql.ErrNoRows) {
		return settleRefusal(what, promiseID, false, "", "", wantStatus, wantValue)
	}
	if err != nil {
		return fmt.Errorf("%s %s: reading the promise that was not updated: %w", what, promiseID, err)
	}
	result, errMsg, err := s.decodePromiseColumns(raw, errStr)
	if err != nil {
		return fmt.Errorf("%s %s: reading the promise that was not updated: %w", what, promiseID, err)
	}
	stored := result
	if status == "rejected" {
		stored = errMsg
	}
	return settleRefusal(what, promiseID, true, status, stored, wantStatus, wantValue)
}

// ListPromises returns all promises for a workflow ordered by creation time.

func (s *PostgresStore) ListPromises(ctx context.Context, workflowID string) ([]PromiseInfo, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("list promises: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT promise_id, promise_name, status, COALESCE(result::text, ''), COALESCE(error_msg, ''), created_at, resolved_at
		FROM workflow_promises
		WHERE workflow_id = $1 AND tenant_id = $2
		ORDER BY priority ASC, created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var promises []PromiseInfo
	for rows.Next() {
		var pi PromiseInfo
		var rawResult string
		var resolvedAt sql.NullTime
		if err := rows.Scan(&pi.PromiseID, &pi.PromiseName, &pi.Status, &rawResult, &pi.ErrorMsg, &pi.CreatedAt, &resolvedAt); err != nil {
			return nil, err
		}
		// cleat#2312: `result #>> '{}'` in the SELECT above text-extracts the
		// jsonb value, stripping a JSON string scalar's quotes -- see
		// GetWorkflowByID's identical comment.
		pi.Result = extractedJSONText(rawResult)
		extractedResult := pi.Result
		if decrypted, derr := s.decryptTextColumnFromStorage(pi.Result, "result"); derr == nil {
			pi.Result = decrypted
		} else {
			s.log().WarnContext(ctx, "decrypt listed promise result failed", "promise_id", pi.PromiseID, "error", derr)
		}
		if decrypted, derr := s.decryptTextColumnFromStorage(pi.ErrorMsg, "error_msg"); derr == nil {
			pi.ErrorMsg = decrypted
		} else {
			s.log().WarnContext(ctx, "decrypt listed promise error_msg failed", "promise_id", pi.PromiseID, "error", derr)
		}
		// cleat#3807: see GetPromise.
		pi.Result = exactJSONText(extractedResult, pi.Result, rawResult)
		if len(pi.Result) > 0 {
			compacted := bytes.NewBuffer(nil)
			if err := json.Compact(compacted, []byte(pi.Result)); err == nil {
				pi.Result = compacted.String()
			}
		}
		if resolvedAt.Valid {
			pi.ResolvedAt = &resolvedAt.Time
		}
		promises = append(promises, pi)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return promises, tx.Commit()
}

// ---- Concurrency Key implementations (Feature 5) ----

// AcquireConcurrencyKey tries to acquire a concurrency key for a workflow.
// Returns true if acquired, false if already held by another workflow.

// ErrUpdateNameUsed is gone, and this note is here so the next reader does not
// reintroduce it. cleat#1416.
//
// It existed because workflow_update_requests was PRIMARY KEY (workflow_id,
// update_name) and completion is an UPDATE ... SET status = 'completed' rather
// than a delete, so a name was consumed for the life of the workflow. cleat#1330
// measured the three dialects refusing the second request three different ways
// and cleat#1392 made them agree on a 409. That 409 was correct for the schema
// that produced it and is now UNREACHABLE rather than wrong -- which is the
// property cleat#1392 chose it for, in its own words:
//
//	If the answer later is "reusable", the new 409 becomes unreachable rather
//	than wrong, and the three-dialect test goes red rather than quiet.
//
// It went red. The three-dialect test now asserts the opposite and is named for
// it. The per-dialect uniqueness detections (pq 23505, MySQL 1062, SQL Server
// 2601/2627) went with it: there is no uniqueness constraint left to violate.
//
// ErrScheduleExists next door is a different case and stays -- schedule names
// ARE unique, by decision.

// CreateUpdateRequest records an update request that carries no caller. It is CreateUpdateRequestWithCaller with "", so the caller column is NULL
// and the rows are what they were before cleat#4514.
func (s *PostgresStore) CreateUpdateRequest(ctx context.Context, workflowID, updateName, payload, promiseID string) error {
	_, err := s.CreateUpdateRequestWithCaller(ctx, workflowID, updateName, payload, promiseID, "")
	return err
}

// CreateUpdateRequestWithCaller records an update request and the caller that made it (docs/design/attested-actor.md row 2). caller is the TEXT of a
// JSON document (Caller.Document()); "" records no caller, exactly as CreateUpdateRequest does.
//
// The caller is its own column, sealed like the payload beside it when sensitive-payload encryption is on, and it never touches the payload's bytes
// (design row 2). It returns the request id the store made, which identifies the row for the audit join (design row 7).
func (s *PostgresStore) CreateUpdateRequestWithCaller(ctx context.Context, workflowID, updateName, payload, promiseID, caller string) (requestID string, err error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return "", fmt.Errorf("create update request: begin: %w", err)
	}
	defer tx.Rollback()

	// encodeJSONPayload, not `"` + payload + `"`: the concatenation produces
	// invalid JSON the moment the payload contains a quote or a backslash, and
	// is then rejected by the very column it exists to satisfy. That is the
	// second half of 2.60c, which fixed it for signals and left this copy
	// behind. IMPROVEMENT-PLAN 3.19.
	requestID, err = newUpdateRequestID()
	if err != nil {
		return "", err
	}

	// cleat#2312: payload is sensitive-at-rest. encodeJSONPayload guarantees
	// non-empty valid JSON, same precondition encryptJSONColumnForStorage
	// already assumes.
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return "", fmt.Errorf("create update request: derive tenant key: %w", err)
	}
	sealedPayload, err := encryptJSONColumnForStorage(encodeJSONPayload(payload), tc)
	if err != nil {
		return "", fmt.Errorf("create update request: encrypt payload: %w", err)
	}
	// The caller is a bare TEXT column sealed in the same wire shape as event_history's string columns (base64, no JSON wrapping). "" stays "" and
	// binds SQL NULL below, never '' and never sealed.
	sealedCaller, err := encryptTextColumnForStorage(caller, tc)
	if err != nil {
		return "", fmt.Errorf("create update request: encrypt caller: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO workflow_update_requests (workflow_id, request_id, update_name, payload, promise_id, status, tenant_id, caller)
		VALUES ($1, $2, $3, $4, $5, 'pending', $6, $7)
	`, workflowID, requestID, updateName, sealedPayload, promiseID, s.tenantID,
		sql.NullString{String: sealedCaller, Valid: caller != ""})
	if err != nil {
		return "", err
	}

	// Wake the workflow, exactly as DeliverSignal does, with the same
	// promise_seq bump ResolvePromise/RejectPromise use (cleat#3171): a
	// dispatch arriving while the workflow is running scheduled nothing
	// before, because 'running' is excluded from the status filter below and
	// finalize overwrites next_wake_at with its own deadline regardless.
	//
	// Not optional: an update is delivered at a DISPATCH POINT in the guest,
	// and a suspended workflow reaches no dispatch point. Without this the
	// request sits pending until something else happens to wake the workflow --
	// which for a workflow waiting on a signal or a long sleep may be never.
	// Since cleat#3245 B3c the lease row holds the only copy written.
	if err := bumpLeasePromiseSeqAndWake(ctx, tx, workflowID); err != nil {
		return "", err
	}
	pgNotify(ctx, tx, s.notifyChannel)
	// The request id names a row, and the handler joins an audit row on it
	// (design row 7). A commit failure rolls the row back, so return "" and not
	// the id: an id alongside an error names a row that was never written.
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return requestID, nil
}

// bumpLeasePromiseSeqAndWakeByPromiseID is ResolvePromise/RejectPromise's
// promise_seq bump and conditional wake on workflow_leases, the only copy
// written since cleat#3245 B3c. Keyed by promiseID through a subquery on
// workflow_promises, rather than a workflowID the
// caller does not have (ResolvePromise/RejectPromise take only a promiseID) --
// a second round trip to resolve one first would be an extra statement this
// mirror doesn't need.
func bumpLeasePromiseSeqAndWakeByPromiseID(ctx context.Context, tx *sql.Tx, promiseID string) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN now() ELSE next_wake_at END
		WHERE id = (SELECT workflow_id FROM workflow_promises WHERE promise_id = $1)
	`, promiseID); err != nil {
		return fmt.Errorf("mirror lease row: %w", err)
	}
	return nil
}

// bumpLeasePromiseSeqAndWake is CreateUpdateRequest's promise_seq bump and
// conditional wake on workflow_leases, the only copy written since cleat#3245
// B3c. Keyed directly by workflowID, which
// CreateUpdateRequest already has as a parameter (unlike ResolvePromise/
// RejectPromise, which only have a promiseID).
func bumpLeasePromiseSeqAndWake(ctx context.Context, tx *sql.Tx, workflowID string) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET promise_seq = promise_seq + 1,
		    next_wake_at = CASE WHEN status IN ('ready', 'suspended') THEN now() ELSE next_wake_at END
		WHERE id = $1
	`, workflowID); err != nil {
		return fmt.Errorf("mirror lease row: %w", err)
	}
	return nil
}

// GetPendingUpdateRequests returns all pending (not yet dispatched) update requests.

func (s *PostgresStore) GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("get pending update requests: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT workflow_id, COALESCE(request_id, update_name), update_name, COALESCE(payload::text, ''), COALESCE(promise_id, ''), status,
		       COALESCE(result::text, ''), COALESCE(error_msg, ''), created_at, caller
		FROM workflow_update_requests
		WHERE workflow_id = $1 AND tenant_id = $2 AND status = 'pending'
		ORDER BY priority ASC, created_at
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var requests []UpdateRequestInfo
	for rows.Next() {
		var r UpdateRequestInfo
		// caller is scanned as a NullString, never COALESCEd to a literal: NULL means no caller, and the sealed value is unsealed below only when
		// the column is present. cleat#4514.
		var caller sql.NullString
		if err := rows.Scan(&r.WorkflowID, &r.RequestID, &r.UpdateName, &r.Payload, &r.PromiseID,
			&r.Status, &r.Result, &r.ErrorMsg, &r.CreatedAt, &caller); err != nil {
			return nil, err
		}
		// cleat#3903: the payload goes through decodeJSONPayload, on the RAW
		// column text, exactly as the MySQL and SQL Server readers of this same
		// column do -- not through `payload #>> '{}'` followed by a compaction.
		//
		// Those two steps are not equivalent, and the difference is the defect:
		// `#>> '{}'` unwraps a JSON string scalar and DISCARDS the fact that it
		// was a string, so the compaction that followed re-parsed the string's
		// CONTENT. `"{\"a\": 1}"` -- a JSON string whose content is an object --
		// therefore arrived as `{"a":1}` here while MySQL, SQL Server and the
		// signal read handed back `{"a": 1}`. decodeJSONPayload unmarshals a JSON
		// string into a Go string and returns that content VERBATIM, and only
		// compacts a value that is not a string, which is what keeps objects
		// agreeing across dialects while leaving a caller's bytes alone.
		//
		// The order matters for sealing (cleat#2312, cleat#3852): a sealed row
		// holds the base64 ciphertext AS A JSON STRING, so it has to be unwrapped
		// to the ciphertext before it can be decrypted, and the plaintext it
		// decrypts to is the JSON text encodeJSONPayload wrote -- quotes included
		// -- so it is passed through decodeJSONPayload again.
		//
		// The unchanged-value guard is load-bearing: a row written before
		// encryption was turned on, or any read with it off, decrypts to what it
		// already was, and the payload `"null"` (the four-character string) must
		// stay `null` rather than become "".
		unwrapped := decodeJSONPayload(r.Payload)
		if decrypted, derr := s.decryptTextColumnFromStorage(unwrapped, "payload"); derr == nil {
			if decrypted != unwrapped {
				r.Payload = decodeJSONPayload(decrypted)
			} else {
				r.Payload = unwrapped
			}
		} else {
			return nil, fmt.Errorf("get pending update requests: %w", derr)
		}
		// cleat#3929: the same defect the payload above had, one column over.
		// `result #>> '{}'` unwrapped a JSON string scalar and DISCARDED the
		// fact that it was a string, so the compaction that followed re-parsed
		// the string's CONTENT -- `"{\"a\": 1}"` came back as `{"a":1}` here
		// while MySQL and SQL Server returned it with its quotes -- and it also
		// turned a JSON null result into "" through COALESCE, where the other
		// two return `null`.
		//
		// The value is JSON TEXT handed onward, not the caller's raw bytes the
		// way a payload is: it is compacted (canonical spacing) and a string
		// result KEEPS its quotes, which is the convention the promise path
		// already settles on (GetPromise compacts after exactJSONText,
		// cleat#3807). So this is compactJSONString over the raw column text,
		// on every dialect, not decodeJSONPayload -- unwrapping would hand back
		// `yes` for the result `"yes"`, which no caller can unmarshal.
		//
		// Sealing (cleat#2312) is why the value is unwrapped first: a sealed row
		// holds the ciphertext AS A JSON STRING, so decryptTextColumnFromStorage
		// needs the ciphertext, and the plaintext it returns is the JSON text
		// that was sealed. The unchanged-value guard keeps an unsealed row on
		// the raw-text path.
		rawResult := r.Result
		unwrappedResult := decodeJSONPayload(rawResult)
		if decrypted, derr := s.decryptTextColumnFromStorage(unwrappedResult, "result"); derr == nil {
			if decrypted != unwrappedResult {
				r.Result = compactJSONString(decrypted)
			} else {
				r.Result = compactJSONString(rawResult)
			}
		} else {
			return nil, fmt.Errorf("get pending update requests: %w", derr)
		}
		if decrypted, derr := s.decryptTextColumnFromStorage(r.ErrorMsg, "error_msg"); derr == nil {
			r.ErrorMsg = decrypted
		} else {
			return nil, fmt.Errorf("get pending update requests: %w", derr)
		}
		// cleat#4514: the caller is a bare TEXT column sealed in the same shape as error_msg, and NULL reads as "". It is never decoded or
		// re-marshalled (design row 8: a later field inside the same document must verify without a second read-side release).
		if caller.Valid {
			decrypted, derr := s.decryptTextColumnFromStorage(caller.String, "caller")
			if derr != nil {
				return nil, fmt.Errorf("get pending update requests: %w", derr)
			}
			r.Caller = decrypted
		}
		requests = append(requests, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return requests, tx.Commit()
}

// CompleteUpdateRequest marks an update request as completed with a result or error.

// jsonOrNull renders "" as SQL NULL rather than as an empty string.
//
// `workflow_update_requests.result` is JSONB on Postgres and JSON on MySQL, and
// **"" is not valid JSON** -- Postgres rejects it with
// `invalid input syntax for type json (22P02)` and MySQL with an invalid-JSON
// error. Every FAILING update completes with an empty result by construction:
// cleat/runtime_updates.go passes "" on all three failure paths (no handler
// registered, validator refusal, handler error), and the worker's stranded-update
// sweep passes "" too.
//
// So before this helper, an update that failed could not be recorded as failed.
// The UPDATE errored, the row stayed `pending`, and the caller's promise was
// never settled -- the exact symptom updates were built to fix, restored on the
// failure path. See IMPROVEMENT-PLAN 3.245.
//
// The column is nullable in all three dialects and GetPendingUpdateRequests
// already reads it back through COALESCE(...,”), so NULL round-trips to "" and
// nothing above the store sees a difference.
//
// All three dialects reject "", and it took a measurement to know that. SQL
// Server stores `result` as NVARCHAR(MAX), and `migrations/mssql/001_schema.sql`
// carries a CHECK on `payload` only -- so reading 001 says MSSQL accepts "" and
// silently holds a non-JSON value. It does not:
// `migrations/mssql/037_json_column_checks.sql` adds
//
//	CHECK (result IS NULL OR ISJSON(result) = 1)
//
// and the falsification failed there too, with a CHECK-constraint conflict
// rather than a JSON parse error. That is CLAUDE.md's rule about migrations --
// find the highest-numbered one that defines a thing before concluding
// anything -- and the first version of this comment broke it.
//
// Re-derive rather than trusting this paragraph:
//
//	grep -rln ck_workflow_update_requests_result migrations/mssql/
func jsonOrNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *PostgresStore) CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("complete update request: begin: %w", err)
	}
	defer tx.Rollback()

	// cleat#2312: result and error_msg are sensitive-at-rest. Both pass
	// through their encrypt helper's own empty-string case unchanged when
	// empty, so jsonOrNull(result) below still sees "" for an empty result
	// and converts it to SQL NULL exactly as before.
	tc, err := s.tenantCipherForWrite()
	if err != nil {
		return fmt.Errorf("complete update request: derive tenant key: %w", err)
	}
	sealedResult, err := encryptJSONColumnForStorage(result, tc)
	if err != nil {
		return fmt.Errorf("complete update request: encrypt result: %w", err)
	}
	sealedErrMsg, err := encryptTextColumnForStorage(errMsg, tc)
	if err != nil {
		return fmt.Errorf("complete update request: encrypt error_msg: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE workflow_update_requests
		SET status = 'completed', result = $3, error_msg = $4, completed_at = now()
		WHERE workflow_id = $1 AND request_id = $2 AND tenant_id = $5 AND status = 'pending'
	`, workflowID, requestID, jsonOrNull(sealedResult), sealedErrMsg, s.tenantID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// NextCronTime, matchField and the cron parser now live in cron.go.

// computeEventChecksum computes an xxHash64 checksum of the event record's data,
// chained with the previous event's checksum so that deleting an event breaks
// the chain for all subsequent events. When previousChecksum is empty (first
// event or unavailable), it is omitted from the computation.
//
// xxHash64 is ~20x faster than SHA-256 and sufficient for integrity verification;
// the chain is not a security boundary (cryptographic hashing is unnecessary).
func computeEventChecksum(rec EventRecord, previousChecksum string) string {
	payload, err := eventRecordToPayload(rec)
	if err != nil {
		data := fmt.Sprintf("%d:%s:%s:%s:%s:%s", rec.Step, rec.EventType, rec.Service, rec.Op, rec.Request, rec.Response)
		h := xxhash.Sum64String(data)
		if previousChecksum == "" {
			return fmt.Sprintf("%016x", h)
		}
		return fmt.Sprintf("%016x", xxhash.Sum64String(previousChecksum+":"+fmt.Sprintf("%016x", h)))
	}
	h := xxhash.Sum64(payload)
	if previousChecksum == "" {
		return fmt.Sprintf("%016x", h)
	}
	return fmt.Sprintf("%016x", xxhash.Sum64String(previousChecksum+":"+fmt.Sprintf("%016x", h)))
}

// VerifyWorkflowEvents loads all events for a workflow, recomputes their
// xxHash64 checksums, and verifies integrity. When the checksum column is
// available (after migration), it compares stored vs. recomputed checksums.
// Before the migration, it computes checksums silently and returns nil.
//
// Required migration for full verification:
//
//	ALTER TABLE event_history ADD COLUMN IF NOT EXISTS checksum TEXT;

package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// applyCreatedAt sets the two fields every read path derives from the
// event_history.created_at column, on every dialect.
//
// One function because there are nine read paths -- three per dialect -- and
// before 2026-09-03 they gave four different answers for the same row. Some
// derived TimestampMs in SQL and truncated it (PostgreSQL's
// `EXTRACT(EPOCH FROM created_at)::BIGINT * 1000` drops the milliseconds),
// some derived it in Go and did not, some never set it at all, and only
// PostgreSQL set CreatedAt. TimestampMs is the replay virtual clock --
// execSession.Now returns the previous history event's value -- so a truncated
// or absent one makes a resumed workflow see a Now() the run that recorded it
// never returned.
//
// A row that was answered over (an await recorded empty and answered later at
// the same step, a write-ahead-intent call completed over its intent row)
// carries the time of the answer in this column since cleat#4465, so that the
// value read here is the one the live run read.
//
// Deriving both in Go from the one column is what makes the nine agree by
// construction rather than by nine people remembering. The SQL-side
// timestamp_ms expressions are gone; there is nothing left for a new read path
// to copy wrongly.
func applyCreatedAt(rec *EventRecord, createdAt time.Time) {
	rec.CreatedAt = createdAt
	rec.TimestampMs = createdAt.UnixMilli()
}

func (s *PostgresStore) LoadEventHistory(ctx context.Context, workflowID string) ([]EventRecord, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("load history: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	history, err := s.readEventHistoryTx(ctx, tx, workflowID)
	if err != nil {
		return nil, err
	}
	return history, tx.Commit()
}

// readEventHistoryTx is LoadEventHistory's read, on a transaction the caller
// owns. It is a function of its own so that the admin operations that are about
// to append an event can ask, inside the transaction that would write it, "can
// this worker read this history?" (adminAppendAudit) -- the same strict read
// replay does, with the same ErrPayloadDecryption, and not a second
// implementation of it.
//
// A decryption failure is returned to the caller, which reports it, so the
// store's own per-field WARN is suppressed here: on the replay path it fired
// twice a claim for every stuck run, about 22,000 lines a day. The counter
// still counts every failed field. cleat#2311.
func (s *PostgresStore) readEventHistoryTx(ctx context.Context, tx *sql.Tx, workflowID string) ([]EventRecord, error) {
	quiet := *s
	quiet.quietDecryptLogs = true
	s = &quiet

	rows, err := tx.QueryContext(ctx, `
		SELECT step, event_type, service, operation, request, response, error,
		       duration_ms, signal_names, timeout_ms, signal_name, signal_payload,
		       defer_description, defer_id, child_name, child_input, run_id, new_input,
		       plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
		       payload,
		       payload_encoding,
		       promise_name, promise_id, promise_result, promise_error,
		       created_at,
		       (intent_at IS NOT NULL AND checksum IS NULL) AS pending
		FROM event_history
		WHERE workflow_id = $1 AND tenant_id = $2
		ORDER BY step
	`, workflowID, s.tenantID)
	if err != nil {
		return nil, fmt.Errorf("load history: %w", err)
	}
	defer rows.Close()

	var history []EventRecord
	for rows.Next() {
		var rec EventRecord
		var service, op, request, response, errMsg sql.NullString
		var durationMs, timeoutMs sql.NullInt64
		var signalNames, signalName, signalPayload sql.NullString
		var deferDesc, deferID sql.NullString
		var childName, childInput, runID, newInput sql.NullString
		var pluginName, pluginFunc, pluginInput, pluginOutput, pluginErr sql.NullString
		var payload sql.NullString
		var promiseName, promiseID, promiseResult, promiseError sql.NullString
		var createdAt sql.NullTime
		var payloadEnc sql.NullInt16

		if err := rows.Scan(&rec.Step, &rec.EventType,
			&service, &op, &request, &response, &errMsg,
			&durationMs, &signalNames, &timeoutMs, &signalName, &signalPayload,
			&deferDesc, &deferID, &childName, &childInput, &runID, &newInput,
			&pluginName, &pluginFunc, &pluginInput, &pluginOutput, &pluginErr,
			&payload,
			&payloadEnc,
			&promiseName, &promiseID, &promiseResult, &promiseError,
			&createdAt, &rec.Pending); err != nil {
			return nil, fmt.Errorf("scan history: %w", err)
		}

		if createdAt.Valid {
			applyCreatedAt(&rec, createdAt.Time)
		}
		rec.Service = service.String
		rec.Op = op.String
		rec.Request = decodePayload(request.String, payloadEnc)
		rec.Response = decodePayload(response.String, payloadEnc)
		rec.Err = errMsg.String
		rec.DurationMs = durationMs.Int64
		rec.SignalNames = signalNames.String
		rec.TimeoutMs = timeoutMs.Int64
		rec.SignalName = signalName.String
		rec.SignalPayload = signalPayload.String
		rec.DeferDescription = deferDesc.String
		rec.DeferID = deferID.String
		rec.ChildName = childName.String
		rec.ChildInput = childInput.String
		rec.RunID = runID.String
		rec.NewInput = newInput.String
		rec.PluginName = pluginName.String
		rec.PluginFunc = pluginFunc.String
		rec.PluginInput = pluginInput.String
		rec.PluginOutput = pluginOutput.String
		rec.PluginError = pluginErr.String
		rec.PromiseName = promiseName.String
		rec.PromiseID = promiseID.String
		rec.PromiseResult = promiseResult.String
		rec.PromiseError = promiseError.String

		// Decrypt event record.
		//
		// A field that will not decrypt fails the LOAD. This is the read that
		// replay acts on, and the placeholder is not data: with it accepted,
		// a worker holding the wrong key ended the run FAILED (checksums on)
		// or DONE on "[DECRYPTION_FAILED]" (checksums off), when a worker
		// with the right key could have finished it. The error wraps
		// ErrPayloadDecryption so the worker can tell "this worker cannot
		// read it" from "the database is down" and release the run.
		// cleat#2311.
		if err := s.decryptEventRecord(&rec, workflowID); err != nil {
			return nil, fmt.Errorf("load history: %w", err)
		}

		if payload.Valid {
			payloadStr, err := s.decryptPayloadJSON(payload.String)
			if err != nil {
				return nil, fmt.Errorf("load history: step %d of workflow %s: %w", rec.Step, workflowID, err)
			}
			populateFromPayload(&rec, []byte(payloadStr))
		}

		history = append(history, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return history, nil
}

// chainOrder returns indices into recs in ascending Step order.
//
// The checksum chain has to be built in step order because that is the order
// VerifyWorkflowEvents recomputes it in (LoadEventHistory is ORDER BY step). A
// batch whose records arrive in some other order would otherwise persist a
// chain that verification can never reproduce, and the workflow would read as
// corrupt for the rest of its life.
func chainOrder(recs []EventRecord) []int {
	order := make([]int, len(recs))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return recs[order[a]].Step < recs[order[b]].Step })
	return order
}

func nullStr(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

func nullInt64(v int64) sql.NullInt64 {
	return sql.NullInt64{Int64: v, Valid: v != 0}
}

func eventRecordToPayload(rec EventRecord) ([]byte, error) {
	payload := make(map[string]any)
	switch rec.EventType {
	case "call_attempt_failed":
		// Deliberately NOT the same shape as "call": no response, and the
		// error is what the attempt is for. Sharing the case would make a
		// failed attempt hash like a completed call.
		payload["service"] = rec.Service
		payload["operation"] = rec.Op
		if rec.Attempt != 0 {
			payload["attempt"] = rec.Attempt
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "call":
		payload["service"] = rec.Service
		payload["operation"] = rec.Op
		payload["request_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Request))
		if rec.Response != "" {
			payload["response_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Response))
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
		// Only when true, so an ordinary retryable failure produces byte-identical
		// payload to what it always did. See EventRecord.ErrNonRetryable.
		if rec.ErrNonRetryable {
			payload["error_non_retryable"] = true
		}
		// Only when set, for the same reason: an unclassified failure keeps
		// producing the payload it always did. "error_code" matches the
		// column name on workflow_instances, which stores the same strings.
		if rec.ErrCode != "" {
			payload["error_code"] = rec.ErrCode
		}
		// Only when true, same convention as error_non_retryable above: an
		// ordinary failure's payload stays byte-identical, so its checksum is
		// unchanged and no existing history reverifies differently.
		if rec.RetriesExhausted {
			payload["retries_exhausted"] = true
		}
		// Only when an operator asserted the outcome, so an ordinary call's
		// payload is byte-identical to what it always was.
		if rec.ResolvedBy != "" {
			payload["resolved_by"] = rec.ResolvedBy
		}
		if rec.DurationMs > 0 {
			payload["duration_ms"] = rec.DurationMs
		}
	case "sleep":
		payload["duration_ms"] = rec.DurationMs
	case "await_signals":
		if rec.SignalNames != "" {
			payload["signal_names"] = rec.SignalNames
		}
		if rec.TimeoutMs > 0 {
			payload["timeout_ms"] = rec.TimeoutMs
		}
	case "signal_received":
		if rec.SignalName != "" {
			payload["signal_name"] = rec.SignalName
		}
		if rec.SignalPayload != "" {
			payload["signal_payload"] = rec.SignalPayload
		}
		// Inside the checksum, and only when set (cleat#4514), so every delivery and send written before it keeps its checksum. A STRING: see EventRecord.Caller.
		if rec.Caller != "" {
			payload["caller"] = rec.Caller
		}
		// A SEND (cleat#4102) records its outcome in Response and replay RETURNS it to the guest, so it is replay-relevant and has to be
		// inside the checksum: an edited outcome must break the chain. Only when Op is set, so a delivery and every send recorded before
		// the outcome existed hash exactly as they always did; adding the keys unconditionally would invalidate every stored chain.
		if rec.Op != "" {
			payload["service"] = rec.Service
			payload["op"] = rec.Op
			if rec.Response != "" {
				payload["outcome"] = rec.Response
			}
		}
	case "defer":
		if rec.DeferDescription != "" {
			payload["defer_description"] = rec.DeferDescription
		}
		if rec.DeferID != "" {
			payload["defer_id"] = rec.DeferID
		}
	case "child_workflow":
		if rec.ChildName != "" {
			payload["child_name"] = rec.ChildName
		}
		if rec.ChildInput != "" {
			payload["child_input"] = rec.ChildInput
		}
		if rec.RunID != "" {
			payload["run_id"] = rec.RunID
		}
		// Neither is read back on replay -- children.go's replay path consumes
		// RunID only, and ParentClosePolicy is enforced against live store
		// state when a parent terminates. Carried anyway, for the reason
		// compactedEvent gives for carrying the same two: the reconstructed
		// event should be a faithful copy rather than a replay-sufficient-but-
		// lossy one, and it costs a line each. It also keeps them out of
		// payloadExemptFields, which is where a field stops being checked.
		if rec.ParentWorkflowID != "" {
			payload["parent_workflow_id"] = rec.ParentWorkflowID
		}
		if rec.ParentClosePolicy != "" {
			payload["parent_close_policy"] = rec.ParentClosePolicy
		}
	case "continue_as_new":
		if rec.NewInput != "" {
			payload["new_input"] = rec.NewInput
		}
		// ContinueAsNewWithVersion reads rec.NewVersion straight off the
		// replayed event (lifecycle.go) to decide which version to restart as.
		// Written here by nothing and carried by no column, so a versioned
		// continue-as-new whose history came back from the database restarted
		// as version 0 -- "current version" -- and could run the wrong code.
		// Measured on PostgreSQL and MySQL: 3 in, 0 out.
		//
		// Only when set, so every event written before this change produces a
		// byte-identical payload and its stored checksum still verifies.
		if rec.NewVersion != 0 {
			payload["new_version"] = rec.NewVersion
		}
		// cleat#5050: the deadlines the event cap's continuation owes its successor. Only when set, so every continue_as_new written before it hashes as it did.
		if rec.WaitDeadlinesOwed != "" {
			payload["wait_deadlines_owed"] = rec.WaitDeadlinesOwed
		}
	case "plugin_call":
		// cleat#5050: the carried deadline a WaitForEvent's claim took. Only when set, so every claim written before it hashes as it did.
		if rec.WaitDeadlineMs > 0 {
			payload["wait_deadline_ms"] = rec.WaitDeadlineMs
		}
		if rec.PluginName != "" {
			payload["plugin_name"] = rec.PluginName
		}
		if rec.PluginFunc != "" {
			payload["plugin_func"] = rec.PluginFunc
		}
		if rec.PluginInput != "" {
			payload["plugin_input"] = rec.PluginInput
		}
		if rec.PluginOutput != "" {
			payload["plugin_output"] = rec.PluginOutput
		}
		if rec.PluginError != "" {
			payload["plugin_error"] = rec.PluginError
		}
	case "create_promise":
		payload["promise_name"] = rec.PromiseName
		payload["promise_id"] = rec.PromiseID
		// A store write that FAILED (cleat#4335): replay answers the call from it, so it is inside the checksum and an edited one breaks the chain. Only
		// when set, so every create recorded before this existed hashes exactly as it did.
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "await_promise", "promise_resolved", "promise_rejected":
		payload["promise_id"] = rec.PromiseID
		// Only when set, so an await recorded before this existed keeps
		// producing the payload it always did. #814: without the timeout on
		// the event there is nothing for a later wake to measure against.
		if rec.TimeoutMs > 0 {
			payload["timeout_ms"] = rec.TimeoutMs
		}
		if rec.PromiseResult != "" {
			payload["promise_result"] = rec.PromiseResult
		}
		if rec.PromiseError != "" {
			payload["promise_error"] = rec.PromiseError
		}
		// The same for a resolve or reject whose store write failed (cleat#4335). An await never sets Err, so its payload is unchanged.
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "update_handler":
		if rec.UpdateHandlerName != "" {
			payload["update_handler_name"] = rec.UpdateHandlerName
		}
	case "update_received":
		if rec.UpdateHandlerName != "" {
			payload["update_handler_name"] = rec.UpdateHandlerName
		}
		if rec.UpdateRequestID != "" {
			payload["update_request_id"] = rec.UpdateRequestID
		}
		// Not omitted when empty: an update whose payload is "" must replay as
		// "" rather than as absent, because the handler is called with it.
		payload["update_payload"] = rec.UpdatePayload
		// Replay reads it (an update delivered across the wait it interrupted, cleat#4511), so it is inside the checksum, and only when true: every event
		// written before it keeps its checksum.
		if rec.UpdateInterruptsWait {
			payload["update_interrupts_wait"] = true
		}
		// Inside the checksum, and only when set (cleat#4514), so every update written before it keeps its checksum. A STRING: see EventRecord.Caller.
		if rec.Caller != "" {
			payload["caller"] = rec.Caller
		}
	case "cancellation_observed":
		// The reason is RETURNED to the guest on replay, so it is in the payload and therefore inside the checksum (the precedent is signal_received's
		// outcome). It is written even when empty: this type has no past records, so there are no existing bytes to keep (cleat#4691).
		payload["cancel_reason"] = rec.Response
		// Only when non-zero, so ordinal 0, the common case, adds nothing.
		if rec.CancelPollOrdinal != 0 {
			payload["cancel_poll_ordinal"] = rec.CancelPollOrdinal
		}
	case "update_completed":
		if rec.UpdateHandlerName != "" {
			payload["update_handler_name"] = rec.UpdateHandlerName
		}
		if rec.UpdateRequestID != "" {
			payload["update_request_id"] = rec.UpdateRequestID
		}
		if rec.UpdateResponse != "" {
			payload["update_response"] = rec.UpdateResponse
		}
		if rec.UpdateError != "" {
			payload["update_error"] = rec.UpdateError
		}
	case "state_mutation":
		if rec.StateKey != "" {
			payload["state_key"] = rec.StateKey
		}
		if rec.StateValue != "" {
			payload["state_value"] = rec.StateValue
		}
		if rec.StateDelta != 0 {
			payload["state_delta"] = rec.StateDelta
		}
		if rec.StateOp != "" {
			payload["state_op"] = rec.StateOp
		}
		// ListState's replay path writes rec.StateKeys to the guest verbatim
		// (lifecycle.go). Written here by nothing and carried by no column, so
		// a ListState replayed from the database handed the guest an empty
		// result where the fresh run handed it the keys -- and reported success
		// while doing it, because StateKey and StateOp both survive, so the
		// divergence guard ahead of it passes. Measured on PostgreSQL and
		// MySQL: ["user:a","user:b"] in, "" out.
		//
		// Only when set, as above.
		if rec.StateKeys != "" {
			payload["state_keys"] = rec.StateKeys
		}
	case "run_detached":
		if rec.DetachedName != "" {
			payload["detached_name"] = rec.DetachedName
		}
		if rec.DetachedInput != "" {
			payload["detached_input"] = rec.DetachedInput
		}
		if rec.DetachedRunID != "" {
			payload["detached_run_id"] = rec.DetachedRunID
		}
		// A start the child-workflow store REFUSED (cleat#4114): the event carries the refusal and no run id, so a replay returns the same
		// failure instead of finding nothing where the event should be.
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "admin_action":
		// Without this arm the payload is "{}", and computeEventChecksum
		// hashes payload alone -- so who forced a workflow and what they did
		// to it would sit entirely outside the checksum, editable in the
		// columns afterwards with VerifyWorkflowEvents still calling the
		// workflow clean. For an audit record that is the whole point of
		// writing it into the history rather than beside it.
		//
		// Note that verifyShadowColumns does NOT cover this: it compares the
		// columns against a record populated from payload, and
		// populateFromPayload only overwrites keys the payload carries, so an
		// absent key inherits the column's own value and always compares
		// equal. An empty payload is invisible to it, not a divergence.
		// TestAdminActionEventPayloadRoundTrip is what holds this arm up.
		// See store_admin.go.
		if rec.Service != "" {
			payload["service"] = rec.Service
		}
		if rec.Op != "" {
			payload["operation"] = rec.Op
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
		// Each key only when the row carried that value. A re-replay of a run
		// with no error and no completion adds nothing, so every admin event
		// written before these keys existed hashes to exactly what it hashed
		// to before -- the same constraint as lock_not_held above. The status
		// rides along only when there is something else to record: every row
		// has one, so emitting it alone would put a key on every re-replay.
		if rec.ReplacedStatus != "" {
			payload["replaced_status"] = rec.ReplacedStatus
		}
		if rec.ReplacedErrorMsg != "" {
			payload["replaced_error_msg"] = rec.ReplacedErrorMsg
		}
		if rec.ReplacedErrorCode != "" {
			payload["replaced_error_code"] = rec.ReplacedErrorCode
		}
		if rec.ReplacedErrorOp != "" {
			payload["replaced_error_op"] = rec.ReplacedErrorOp
		}
		if rec.ReplacedCompletedAt != "" {
			payload["replaced_completed_at"] = rec.ReplacedCompletedAt
		}
	case "side_effect":
		if rec.SideEffectResult != "" {
			payload["side_effect_result"] = rec.SideEffectResult
		}
	case "plugin_call_stream_chunk":
		if rec.PluginName != "" {
			payload["plugin_name"] = rec.PluginName
		}
		if rec.PluginFunc != "" {
			payload["plugin_func"] = rec.PluginFunc
		}
		if rec.PluginInput != "" {
			payload["plugin_input"] = rec.PluginInput
		}
		if rec.PluginOutput != "" {
			payload["plugin_output"] = rec.PluginOutput
		}
		if rec.PluginError != "" {
			payload["plugin_error"] = rec.PluginError
		}
		// The two fields that say WHICH chunk this is. Neither was written
		// here or carried by a column, so both were lost the moment history
		// came back from the database rather than from memory, and
		// stream_finish is the one that matters: recordStreamError marks a
		// stream-level failure as a single chunk with Finish set, and
		// replayPluginCallStreaming recognises that failure by exactly that
		// flag. Without it a recorded FAILURE replays as a SUCCESS whose
		// chunk content is the error text. IMPROVEMENT-PLAN 3.96.
		//
		// Only when set, so every event written before this change produces a
		// byte-identical payload and its stored checksum still verifies --
		// the same discipline error_non_retryable and error_code use above.
		if rec.StreamChunkIndex > 0 {
			payload["stream_chunk_index"] = rec.StreamChunkIndex
		}
		if rec.StreamFinish {
			payload["stream_finish"] = true
		}
		// The code the guest was told. Only when set, so every chunk written
		// before IMPROVEMENT-PLAN 2.35's plugin half keeps its exact payload
		// and its stored checksum -- and decodes to 0, which is
		// callErrorUnknown, which is what those failures actually reported.
		if rec.StreamErrCode != 0 {
			payload["stream_err_code"] = rec.StreamErrCode
		}
		// Plugin output rather than the synthetic failure chunk (cleat#4117). Only when set, so every chunk written before this field keeps
		// its exact payload and its stored checksum still verifies.
		if rec.StreamData {
			payload["stream_data"] = true
		}
	case "scope_acquired":
		if rec.ScopeKey != "" {
			payload["scope_key"] = rec.ScopeKey
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "durable_log":
		if rec.Message != "" {
			payload["message"] = rec.Message
		}
		if rec.LogLevel != "" {
			payload["log_level"] = rec.LogLevel
		}
		if rec.LogKV != "" {
			payload["log_kv"] = rec.LogKV
		}
	case "fetch":
		if rec.FetchMethod != "" {
			payload["fetch_method"] = rec.FetchMethod
		}
		if rec.FetchURL != "" {
			payload["fetch_url"] = rec.FetchURL
		}
		if rec.FetchHeaders != "" {
			payload["fetch_headers"] = rec.FetchHeaders
		}
		if rec.FetchBody != "" {
			payload["fetch_body"] = rec.FetchBody
		}
		if rec.FetchResponse != "" {
			payload["fetch_response_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.FetchResponse))
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "schedule_cron", "delete_cron", "list_crons":
		if rec.CronWorkflowName != "" {
			payload["cron_workflow_name"] = rec.CronWorkflowName
		}
		if rec.CronExpr != "" {
			payload["cron_expr"] = rec.CronExpr
		}
		if rec.CronTimezone != "" {
			payload["cron_timezone"] = rec.CronTimezone
		}
		if rec.CronInput != "" {
			payload["cron_input"] = rec.CronInput
		}
		if rec.CronScheduleID != "" {
			payload["cron_schedule_id"] = rec.CronScheduleID
		}
		if rec.CronResult != "" {
			payload["cron_result"] = rec.CronResult
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "acquire_lock":
		if rec.LockKey != "" {
			payload["lock_key"] = rec.LockKey
		}
		if rec.LockTTLMs > 0 {
			payload["lock_ttl_ms"] = rec.LockTTLMs
		}
		payload["lock_acquired"] = rec.LockAcquired
	case "release_lock":
		if rec.LockKey != "" {
			payload["lock_key"] = rec.LockKey
		}
		// Emitted ONLY when true, so every release event written before this
		// field existed -- and every ordinary release written after -- hashes
		// to exactly what it hashed to before. computeEventChecksum runs over
		// this map, so an unconditional key would rewrite the checksum of every
		// release in every existing history.
		if rec.LockNotHeld {
			payload["lock_not_held"] = true
		}
	case "durable_send":
		if rec.Service != "" {
			payload["service"] = rec.Service
		}
		if rec.Op != "" {
			payload["operation"] = rec.Op
		}
		if rec.Request != "" {
			payload["request_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Request))
		}
	case "durable_schedule_invoke":
		if rec.Service != "" {
			payload["service"] = rec.Service
		}
		if rec.Op != "" {
			payload["operation"] = rec.Op
		}
		if rec.Request != "" {
			payload["request_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Request))
		}
		if rec.DurationMs > 0 {
			payload["duration_ms"] = rec.DurationMs
		}
	case "await_child":
		if rec.RunID != "" {
			payload["run_id"] = rec.RunID
		}
		if rec.Response != "" {
			payload["response_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Response))
		}
		if rec.Err != "" {
			payload["error"] = rec.Err
		}
	case "heartbeat":
		if rec.Service != "" {
			payload["service"] = rec.Service
		}
		if rec.Op != "" {
			payload["operation"] = rec.Op
		}
	case "await_all_children":
		if rec.Request != "" {
			payload["request_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Request))
		}
		if rec.Response != "" {
			payload["response_b64"] = base64.StdEncoding.EncodeToString([]byte(rec.Response))
		}
	}

	// OUTSIDE the switch, because any event type can be produced while the
	// guest is draining its defer table -- a call, a log, a state write. Every
	// other conditional key above belongs to one event type; this one is a
	// property of WHEN the event happened rather than of what it is.
	//
	// Only when true, the same convention as retries_exhausted and
	// lock_not_held: an event recorded by the workflow body produces a
	// byte-identical payload to what it always did, so no history written
	// before this field existed reverifies differently. cleat#1155.
	if rec.InDeferPhase {
		payload["in_defer_phase"] = true
	}
	// Same convention, and the same reason: only when true, so no event written before cleat#4079 reverifies differently.
	if rec.InDeferSegment {
		payload["in_defer_segment"] = true
	}
	// Replay reads it (an await's pair is one call or two, cleat#4277), so it is inside the checksum, and only when true: every event written before it
	// keeps its checksum.
	if rec.FirstRead {
		payload["first_read"] = true
	}
	return sortedJSONMarshal(payload)
}

// sortedJSONMarshal marshals a map to JSON with keys in deterministic
// (lexicographic) order. This is critical for checksum stability: Go's
// json.Marshal iterates map keys in random order, so two calls with the
// same data can produce different byte sequences.
//
// NOTE: This only sorts top-level keys. If any value in the map were a
// nested map[string]any, the keys in that nested map would not be sorted
// and would be non-deterministic. Currently safe because all payload
// values are primitives (string, int, bool).
func sortedJSONMarshal(m map[string]any) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		keyBytes, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(keyBytes)
		buf.WriteByte(':')
		valBytes, err := json.Marshal(m[k])
		if err != nil {
			return nil, err
		}
		buf.Write(valBytes)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func populateFromPayload(rec *EventRecord, payload []byte) {
	var m map[string]any
	if err := json.Unmarshal(payload, &m); err != nil {
		return
	}
	switch rec.EventType {
	case "call_attempt_failed":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
		if v, ok := m["attempt"].(float64); ok {
			rec.Attempt = int(v)
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "call":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
		// Try base64-encoded fields first, fall back to raw strings for backward compat.
		if v, ok := m["request_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Request = string(decoded)
			}
		} else if v, ok := m["request"].(string); ok {
			rec.Request = v
		}
		if v, ok := m["response_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Response = string(decoded)
			}
		} else if v, ok := m["response"].(string); ok {
			rec.Response = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
		// Absent on every event written before 2.35, which is exactly right:
		// those replay as retryable, the behaviour they were recorded under.
		if v, ok := m["error_non_retryable"].(bool); ok {
			rec.ErrNonRetryable = v
		}
		// Absent on every event written before 2.35's second half, and on any
		// failure no ServiceCaller classified. Empty means "nobody said" --
		// never a class -- so nothing downstream can mistake it for one.
		if v, ok := m["error_code"].(string); ok {
			rec.ErrCode = v
		}
		// Absent on every event written before cleat#902, which reads back
		// false -- the classification those events actually had, which is
		// none. A workflow already in flight across the upgrade therefore
		// keeps the dead-lettering behaviour it started with.
		if v, ok := m["retries_exhausted"].(bool); ok {
			rec.RetriesExhausted = v
		}
		if v, ok := m["resolved_by"].(string); ok {
			rec.ResolvedBy = v
		}
		if v, ok := m["duration_ms"].(float64); ok {
			rec.DurationMs = int64(v)
		}
	case "sleep":
		if v, ok := m["duration_ms"].(float64); ok {
			rec.DurationMs = int64(v)
		}
	case "await_signals":
		if v, ok := m["signal_names"].(string); ok {
			rec.SignalNames = v
		}
		if v, ok := m["timeout_ms"].(float64); ok {
			rec.TimeoutMs = int64(v)
		}
	case "signal_received":
		if v, ok := m["signal_name"].(string); ok {
			rec.SignalName = v
		}
		if v, ok := m["signal_payload"].(string); ok {
			rec.SignalPayload = v
		}
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["op"].(string); ok {
			rec.Op = v
		}
		if v, ok := m["outcome"].(string); ok {
			rec.Response = v
		}
		// Any other JSON type is ignored, never re-marshalled: the document is opaque (cleat#4514).
		if v, ok := m["caller"].(string); ok {
			rec.Caller = v
		}
	case "defer":
		if v, ok := m["defer_description"].(string); ok {
			rec.DeferDescription = v
		}
		if v, ok := m["defer_id"].(string); ok {
			rec.DeferID = v
		}
	case "child_workflow":
		if v, ok := m["child_name"].(string); ok {
			rec.ChildName = v
		}
		if v, ok := m["child_input"].(string); ok {
			rec.ChildInput = v
		}
		if v, ok := m["run_id"].(string); ok {
			rec.RunID = v
		}
		if v, ok := m["parent_workflow_id"].(string); ok {
			rec.ParentWorkflowID = v
		}
		if v, ok := m["parent_close_policy"].(string); ok {
			rec.ParentClosePolicy = v
		}
	case "continue_as_new":
		if v, ok := m["new_input"].(string); ok {
			rec.NewInput = v
		}
		// Absent on every continue_as_new written before this change, which
		// replays as it always did: version 0, meaning current. A float64
		// because that is what encoding/json produces for a JSON number.
		if v, ok := m["new_version"].(float64); ok {
			rec.NewVersion = int(v)
		}
		if v, ok := m["wait_deadlines_owed"].(string); ok {
			rec.WaitDeadlinesOwed = v
		}
	case "plugin_call":
		if v, ok := m["wait_deadline_ms"].(float64); ok {
			rec.WaitDeadlineMs = int64(v)
		}
		if v, ok := m["plugin_name"].(string); ok {
			rec.PluginName = v
		}
		if v, ok := m["plugin_func"].(string); ok {
			rec.PluginFunc = v
		}
		if v, ok := m["plugin_input"].(string); ok {
			rec.PluginInput = v
		}
		if v, ok := m["plugin_output"].(string); ok {
			rec.PluginOutput = v
		}
		if v, ok := m["plugin_error"].(string); ok {
			rec.PluginError = v
		}
	case "create_promise", "await_promise", "promise_resolved", "promise_rejected":
		if v, ok := m["promise_name"].(string); ok {
			rec.PromiseName = v
		}
		if v, ok := m["timeout_ms"].(float64); ok {
			rec.TimeoutMs = int64(v)
		}
		if v, ok := m["promise_id"].(string); ok {
			rec.PromiseID = v
		}
		if v, ok := m["promise_result"].(string); ok {
			rec.PromiseResult = v
		}
		if v, ok := m["promise_error"].(string); ok {
			rec.PromiseError = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "update_handler":
		if v, ok := m["update_handler_name"].(string); ok {
			rec.UpdateHandlerName = v
		}
	case "update_received":
		if v, ok := m["update_handler_name"].(string); ok {
			rec.UpdateHandlerName = v
		}
		if v, ok := m["update_request_id"].(string); ok {
			rec.UpdateRequestID = v
		}
		if v, ok := m["update_payload"].(string); ok {
			rec.UpdatePayload = v
		}
		if v, ok := m["update_interrupts_wait"].(bool); ok {
			rec.UpdateInterruptsWait = v
		}
		// Any other JSON type is ignored, never re-marshalled: the document is opaque (cleat#4514).
		if v, ok := m["caller"].(string); ok {
			rec.Caller = v
		}
	case "cancellation_observed":
		if v, ok := m["cancel_reason"].(string); ok {
			rec.Response = v
		}
		if v, ok := m["cancel_poll_ordinal"].(float64); ok {
			rec.CancelPollOrdinal = int(v)
		}
	case "update_completed":
		if v, ok := m["update_handler_name"].(string); ok {
			rec.UpdateHandlerName = v
		}
		if v, ok := m["update_request_id"].(string); ok {
			rec.UpdateRequestID = v
		}
		if v, ok := m["update_response"].(string); ok {
			rec.UpdateResponse = v
		}
		if v, ok := m["update_error"].(string); ok {
			rec.UpdateError = v
		}
	case "state_mutation":
		if v, ok := m["state_key"].(string); ok {
			rec.StateKey = v
		}
		if v, ok := m["state_value"].(string); ok {
			rec.StateValue = v
		}
		if v, ok := m["state_delta"].(float64); ok {
			rec.StateDelta = int64(v)
		}
		if v, ok := m["state_op"].(string); ok {
			rec.StateOp = v
		}
		// Absent on every state_mutation written before this change, which
		// replays as it always did: no keys.
		if v, ok := m["state_keys"].(string); ok {
			rec.StateKeys = v
		}
	case "run_detached":
		if v, ok := m["detached_name"].(string); ok {
			rec.DetachedName = v
		}
		if v, ok := m["detached_input"].(string); ok {
			rec.DetachedInput = v
		}
		if v, ok := m["detached_run_id"].(string); ok {
			rec.DetachedRunID = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "admin_action":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
		for key, dst := range map[string]*string{
			"replaced_status":       &rec.ReplacedStatus,
			"replaced_error_msg":    &rec.ReplacedErrorMsg,
			"replaced_error_code":   &rec.ReplacedErrorCode,
			"replaced_error_op":     &rec.ReplacedErrorOp,
			"replaced_completed_at": &rec.ReplacedCompletedAt,
		} {
			if v, ok := m[key].(string); ok {
				*dst = v
			}
		}
	case "side_effect":
		if v, ok := m["side_effect_result"].(string); ok {
			rec.SideEffectResult = v
		}
	case "plugin_call_stream_chunk":
		if v, ok := m["plugin_name"].(string); ok {
			rec.PluginName = v
		}
		if v, ok := m["plugin_func"].(string); ok {
			rec.PluginFunc = v
		}
		if v, ok := m["plugin_input"].(string); ok {
			rec.PluginInput = v
		}
		if v, ok := m["plugin_output"].(string); ok {
			rec.PluginOutput = v
		}
		if v, ok := m["plugin_error"].(string); ok {
			rec.PluginError = v
		}
		// Absent on every stream chunk written before 3.96, which replays as
		// it always did: index 0 and not finished. A float64 because that is
		// what encoding/json produces for a JSON number.
		if v, ok := m["stream_chunk_index"].(float64); ok {
			rec.StreamChunkIndex = int(v)
		}
		if v, ok := m["stream_finish"].(bool); ok {
			rec.StreamFinish = v
		}
		if v, ok := m["stream_err_code"].(float64); ok {
			rec.StreamErrCode = int(v)
		}
		if v, ok := m["stream_data"].(bool); ok {
			rec.StreamData = v
		}
	case "scope_acquired":
		if v, ok := m["scope_key"].(string); ok {
			rec.ScopeKey = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "durable_log":
		if v, ok := m["message"].(string); ok {
			rec.Message = v
		}
		if v, ok := m["log_level"].(string); ok {
			rec.LogLevel = v
		}
		if v, ok := m["log_kv"].(string); ok {
			rec.LogKV = v
		}
	case "fetch":
		if v, ok := m["fetch_method"].(string); ok {
			rec.FetchMethod = v
		}
		if v, ok := m["fetch_url"].(string); ok {
			rec.FetchURL = v
		}
		if v, ok := m["fetch_headers"].(string); ok {
			rec.FetchHeaders = v
		}
		if v, ok := m["fetch_body"].(string); ok {
			rec.FetchBody = v
		}
		if v, ok := m["fetch_response_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.FetchResponse = string(decoded)
			}
		} else if v, ok := m["fetch_response"].(string); ok {
			rec.FetchResponse = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "schedule_cron", "delete_cron", "list_crons":
		if v, ok := m["cron_workflow_name"].(string); ok {
			rec.CronWorkflowName = v
		}
		if v, ok := m["cron_expr"].(string); ok {
			rec.CronExpr = v
		}
		if v, ok := m["cron_timezone"].(string); ok {
			rec.CronTimezone = v
		}
		if v, ok := m["cron_input"].(string); ok {
			rec.CronInput = v
		}
		if v, ok := m["cron_schedule_id"].(string); ok {
			rec.CronScheduleID = v
		}
		if v, ok := m["cron_result"].(string); ok {
			rec.CronResult = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "acquire_lock":
		if v, ok := m["lock_key"].(string); ok {
			rec.LockKey = v
		}
		if v, ok := m["lock_ttl_ms"].(float64); ok {
			rec.LockTTLMs = int64(v)
		}
		if v, ok := m["lock_acquired"].(float64); ok {
			rec.LockAcquired = int(v)
		}
	case "release_lock":
		if v, ok := m["lock_key"].(string); ok {
			rec.LockKey = v
		}
		if v, ok := m["lock_not_held"].(bool); ok {
			rec.LockNotHeld = v
		}
	case "durable_send":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
		if v, ok := m["request_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Request = string(decoded)
			}
		}
	case "durable_schedule_invoke":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
		if v, ok := m["request_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Request = string(decoded)
			}
		}
		if v, ok := m["duration_ms"].(float64); ok {
			rec.DurationMs = int64(v)
		}
	case "await_child":
		if v, ok := m["run_id"].(string); ok {
			rec.RunID = v
		}
		if v, ok := m["response_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Response = string(decoded)
			}
		} else if v, ok := m["response"].(string); ok {
			rec.Response = v
		}
		if v, ok := m["error"].(string); ok {
			rec.Err = v
		}
	case "heartbeat":
		if v, ok := m["service"].(string); ok {
			rec.Service = v
		}
		if v, ok := m["operation"].(string); ok {
			rec.Op = v
		}
	case "await_all_children":
		if v, ok := m["request_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Request = string(decoded)
			}
		} else if v, ok := m["request"].(string); ok {
			rec.Request = v
		}
		if v, ok := m["response_b64"].(string); ok {
			if decoded, err := base64.StdEncoding.DecodeString(v); err == nil {
				rec.Response = string(decoded)
			}
		} else if v, ok := m["response"].(string); ok {
			rec.Response = v
		}
	}

	// Outside the switch, mirroring where eventRecordToPayload writes it.
	// Absent on every event written before cleat#1155, which reads back false
	// -- meaning "not known to be a defer" -- so a workflow in flight across
	// the upgrade keeps exactly the dead-lettering behaviour it started with,
	// the same compatibility this file already relies on for
	// retries_exhausted.
	if v, ok := m["in_defer_phase"].(bool); ok {
		rec.InDeferPhase = v
	}
	if v, ok := m["in_defer_segment"].(bool); ok {
		rec.InDeferSegment = v
	}
	if v, ok := m["first_read"].(bool); ok {
		rec.FirstRead = v
	}
}

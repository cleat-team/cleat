package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (s *PostgresStore) AppendEventHistoryBatch(ctx context.Context, workflowID string, recs []EventRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("append history batch: begin tx: %w", err)
	}
	defer tx.Rollback()

	if err := s.setRLSOnTx(tx); err != nil {
		return fmt.Errorf("append history batch: set rls: %w", err)
	}

	if err := s.appendEventsInTx(ctx, tx, workflowID, recs); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) appendEventsInTx(ctx context.Context, tx *sql.Tx, workflowID string, recs []EventRecord) error {
	if len(recs) == 0 {
		return nil
	}

	// Seed the chain from what is already persisted, and walk the batch in
	// step order. Both matter: a workflow that suspends and resumes writes its
	// history over several calls (cmd/cleat-worker/setup.go finalizes each
	// segment with only that segment's new events), so restarting the chain at
	// each call makes VerifyWorkflowEvents report every resumed workflow as
	// corrupt.
	order := chainOrder(recs)
	prevChecksum, err := s.previousStoredChecksum(ctx, tx, workflowID, recs[order[0]].Step)
	if err != nil {
		return err
	}

	// For a single event, use direct Exec to avoid a PREPARE round-trip.
	// For multiple events, use PrepareContext to avoid re-parsing per event.
	if len(recs) == 1 {
		if err := s.appendOneEvent(ctx, tx, workflowID, recs[0], prevChecksum); err != nil {
			return err
		}
	} else {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO event_history (workflow_id, step, event_type, service, operation, request, response, error,
				duration_ms, signal_names, timeout_ms, signal_name, signal_payload,
				defer_description, defer_id, child_name, child_input, run_id, new_input,
				plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
				promise_name, promise_id, promise_result, promise_error, payload,
				created_at, checksum, tenant_id, payload_encoding)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33)
			ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE SET response = EXCLUDED.response, error = EXCLUDED.error,
			promise_result = EXCLUDED.promise_result, promise_error = EXCLUDED.promise_error,
			checksum = EXCLUDED.checksum, payload = EXCLUDED.payload, payload_encoding = EXCLUDED.payload_encoding,
			event_type = EXCLUDED.event_type, created_at = EXCLUDED.created_at
			WHERE event_history.event_type IN ('await_child', 'await_promise', 'await_all_children')
			  AND event_history.response IS NULL AND event_history.error IS NULL
			  AND event_history.promise_result IS NULL AND event_history.promise_error IS NULL
			  AND NOT EXISTS (SELECT 1 FROM event_history nx WHERE nx.tenant_id = event_history.tenant_id AND nx.workflow_id = event_history.workflow_id AND nx.step = event_history.step + 1 AND nx.event_type = 'update_received')
		`)
		if err != nil {
			return fmt.Errorf("append events in tx: prepare: %w", err)
		}
		defer stmt.Close()

		for _, i := range order {
			rec := recs[i]
			if err := s.execEventStmt(ctx, stmt, workflowID, rec, prevChecksum); err != nil {
				return err
			}
			prevChecksum = computeEventChecksum(rec, prevChecksum)
		}
	}

	// Set event_count on workflow_instances so quota enforcement has an up-to-date
	// count. SET to the highest step plus one, not "+ len(recs)": see eventCountAfter.
	if _, err := tx.ExecContext(ctx,
		`UPDATE workflow_instances SET event_count = $1 WHERE id = $2`,
		eventCountAfter(recs), workflowID); err != nil {
		return fmt.Errorf("append events in tx: set event_count: %w", err)
	}

	return nil
}

// eventCountAfter is the value workflow_instances.event_count takes once recs have
// been appended: the highest step in them, plus one (cleat#3779).
//
// event_count is "how many events this run has recorded", which equals the
// highest step recorded plus one because a run's steps are dense from 0 (replay
// refuses a history that is not: validateReplayStepDensity). It used to be
// event_count + len(recs), which counts append RECORDS, and the two differ whenever
// a record lands on a row that already exists. That is what an await does: on every
// wake at a still-pending await_child, await_promise or await_all_children the
// engine records the same step again (an upsert, on purpose), so each wake added one
// to the count and nothing to the rows. A parent waiting on a child counted up by
// about one every 30 s on a fixed set of rows, and replay's short-history check
// (cleat#1507) read that as a truncated tail on every healthy run.
//
// A count derived from the steps cannot be inflated by a re-record or a repeated
// finalize, whatever the number of times either happens. It is also self-healing:
// a run whose count was inflated by an older worker is set back to the true value by
// its next non-empty append, so no migration is needed. It is the same number after
// compaction, which deletes the rows below the compaction step but leaves the steps
// above it numbered as they were.
func eventCountAfter(recs []EventRecord) int {
	highest := -1
	for _, r := range recs {
		if r.Step > highest {
			highest = r.Step
		}
	}
	return highest + 1
}

// appendOneEvent inserts a single event without a prepared statement.
// previousStoredChecksum returns the checksum of the last event already stored
// for workflowID before step, or "" when there is none.
//
// It reads the immediately preceding row rather than the last row that has a
// checksum, because that is what VerifyWorkflowEvents does: it walks the
// history in step order and resets the chain to "" whenever a row's checksum is
// missing. Seeding from anything else would agree with the table but not with
// the verifier.
func (s *PostgresStore) previousStoredChecksum(ctx context.Context, tx *sql.Tx, workflowID string, step int) (string, error) {
	if runCreatedInThisTx(ctx, workflowID) { // cleat#5050: the successor this transaction just inserted has no event before step 0
		return "", nil
	}
	var checksum sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT checksum FROM event_history
		WHERE workflow_id = $1 AND tenant_id = $2 AND step < $3
		ORDER BY step DESC LIMIT 1
	`, workflowID, s.tenantID, step).Scan(&checksum)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("append events in tx: previous checksum: %w", err)
	}
	return checksum.String, nil
}

func (s *PostgresStore) appendOneEvent(ctx context.Context, tx *sql.Tx, workflowID string, rec EventRecord, prevChecksum string) error {
	// The checksum is over the PLAINTEXT record, and stays that way:
	// VerifyWorkflowEvents recomputes it from the decrypted record it loads.
	checksum := computeEventChecksum(rec, prevChecksum)
	stored, err := encodeEventForStorage(rec, s.encryption, s.encryptSensitivePayloads, tenantForAAD(s.tenantID))
	if err != nil {
		// cleat#1317: encryption failures were counted nowhere, while their
		// decryption twin has been counted since db.go:176. The asymmetry was
		// not a decision -- RecordEncryptionError existed, was registered and
		// described, and had no caller.
		//
		// Recorded HERE rather than inside encodeEventForStorage because that
		// is a free function with no store receiver and therefore no Metrics.
		// The error is already propagated with context; this only counts it.
		s.recordEncryptionFailure(ctx)
		return fmt.Errorf("append one event: step %d: %w", rec.Step, err)
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO event_history (workflow_id, step, event_type, service, operation, request, response, error,
			duration_ms, signal_names, timeout_ms, signal_name, signal_payload,
			defer_description, defer_id, child_name, child_input, run_id, new_input,
			plugin_name, plugin_func, plugin_input, plugin_output, plugin_error,
			promise_name, promise_id, promise_result, promise_error, payload,
			created_at, checksum, tenant_id, payload_encoding)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33)
		ON CONFLICT (tenant_id, workflow_id, step) DO UPDATE SET response = EXCLUDED.response, error = EXCLUDED.error,
			promise_result = EXCLUDED.promise_result, promise_error = EXCLUDED.promise_error,
			checksum = EXCLUDED.checksum, payload = EXCLUDED.payload, payload_encoding = EXCLUDED.payload_encoding,
			event_type = EXCLUDED.event_type, created_at = EXCLUDED.created_at
			WHERE event_history.event_type IN ('await_child', 'await_promise', 'await_all_children')
			  AND event_history.response IS NULL AND event_history.error IS NULL
			  AND event_history.promise_result IS NULL AND event_history.promise_error IS NULL
			  AND NOT EXISTS (SELECT 1 FROM event_history nx WHERE nx.tenant_id = event_history.tenant_id AND nx.workflow_id = event_history.workflow_id AND nx.step = event_history.step + 1 AND nx.event_type = 'update_received')
	`, workflowID, rec.Step, rec.EventType,
		nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
		nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
		nullStr(rec.SignalName), nullStr(stored.SignalPayload),
		nullStr(rec.DeferDescription), nullStr(rec.DeferID),
		nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
		nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
		nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
		stored.Payload,
		eventCreatedAt(rec),
		checksum, s.tenantID, stored.Encoding)
	if err != nil {
		return fmt.Errorf("append one event: exec step %d: %w", rec.Step, err)
	}
	return nil
}

// execEventStmt executes a prepared INSERT for a single event.
func (s *PostgresStore) execEventStmt(ctx context.Context, stmt *sql.Stmt, workflowID string, rec EventRecord, prevChecksum string) error {
	checksum := computeEventChecksum(rec, prevChecksum)
	stored, err := encodeEventForStorage(rec, s.encryption, s.encryptSensitivePayloads, tenantForAAD(s.tenantID))
	if err != nil {
		// cleat#1317: encryption failures were counted nowhere, while their
		// decryption twin has been counted since db.go:176. The asymmetry was
		// not a decision -- RecordEncryptionError existed, was registered and
		// described, and had no caller.
		//
		// Recorded HERE rather than inside encodeEventForStorage because that
		// is a free function with no store receiver and therefore no Metrics.
		// The error is already propagated with context; this only counts it.
		s.recordEncryptionFailure(ctx)
		return fmt.Errorf("exec event stmt: step %d: %w", rec.Step, err)
	}
	_, err = stmt.ExecContext(ctx, workflowID, rec.Step, rec.EventType,
		nullStr(rec.Service), nullStr(rec.Op), nullStr(stored.Request), nullStr(stored.Response), nullStr(stored.Err),
		nullInt64(rec.DurationMs), nullStr(rec.SignalNames), nullInt64(rec.TimeoutMs),
		nullStr(rec.SignalName), nullStr(stored.SignalPayload),
		nullStr(rec.DeferDescription), nullStr(rec.DeferID),
		nullStr(rec.ChildName), nullStr(stored.ChildInput), nullStr(rec.RunID), nullStr(stored.NewInput),
		nullStr(rec.PluginName), nullStr(rec.PluginFunc), nullStr(stored.PluginInput), nullStr(stored.PluginOutput), nullStr(rec.PluginError),
		nullStr(rec.PromiseName), nullStr(rec.PromiseID), nullStr(stored.PromiseResult), nullStr(stored.PromiseError),
		stored.Payload,
		eventCreatedAt(rec),
		checksum, s.tenantID, stored.Encoding)
	if err != nil {
		return fmt.Errorf("exec event stmt: step %d: %w", rec.Step, err)
	}
	return nil
}

func (s *PostgresStore) AppendEventHistory(ctx context.Context, workflowID string, rec EventRecord) error {
	return s.AppendEventHistoryBatch(ctx, workflowID, []EventRecord{rec})
}

func (s *PostgresStore) VerifyWorkflowEvents(ctx context.Context, workflowID string) error {
	// Load the full event history for the workflow.
	events, err := s.LoadEventHistory(ctx, workflowID)
	if err != nil {
		return fmt.Errorf("verify events: load: %w", err)
	}

	// The compaction state is read before the transaction below opens: it is
	// loaded on its own connection, and holding two per verification is how a
	// small pool is exhausted.
	cs, err := s.LoadCompactionState(ctx, workflowID)
	if err != nil {
		return fmt.Errorf("verify events: load compaction state: %w", err)
	}

	// Try to load stored checksums from the DB. If the column doesn't exist
	// (pre-migration), this query will fail, and we skip verification.
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("verify events: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT step, checksum FROM event_history
		WHERE workflow_id = $1
		ORDER BY step
	`, workflowID)
	if err != nil {
		// Column does not exist yet — skip verification (pre-migration).
		return nil
	}
	defer rows.Close()

	storedChecksums := make(map[int]string)
	for rows.Next() {
		var step int
		var checksum sql.NullString
		if err := rows.Scan(&step, &checksum); err != nil {
			return fmt.Errorf("verify events: scan checksum: %w", err)
		}
		if checksum.Valid && checksum.String != "" {
			storedChecksums[step] = checksum.String
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("verify events: rows: %w", err)
	}

	// If no checksums are stored, verification is not possible yet.
	if len(storedChecksums) == 0 {
		return nil
	}

	// Recompute and compare checksums with chaining, starting from the
	// compaction boundary when the run has been compacted (cleat#3837).
	if err := verifyEventChain(workflowID, events, storedChecksums, cs); err != nil {
		return err
	}

	// The chain above certifies payload, which is the only copy the checksum
	// covers and the only one replay reads. It says nothing about the
	// duplicate columns every SQL consumer reads -- see store_event_shadow.go.
	if err := s.verifyShadowColumns(ctx, tx, workflowID); err != nil {
		return err
	}
	return tx.Commit()
}

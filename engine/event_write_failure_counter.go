package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// MaxConsecutiveEventWriteFailures is how many consecutive segments may end in a failed event write before the run fails (cleat#4167).
// The 20th failed segment is the one that fails it.
const MaxConsecutiveEventWriteFailures int64 = 20

// eventWriteBackoffCeiling is the longest wait EventWriteBackoff returns. Unexported: nothing but EventWriteBackoff reads it.
const eventWriteBackoffCeiling = 5 * time.Minute

// EventWriteBackoff is the wait after the n-th consecutive failed event write: eventWriteRetryAfter doubled n-1 times, capped at
// eventWriteBackoffCeiling. n < 1 is treated as 1. The shift is capped before it is taken, so a large n cannot overflow.
func EventWriteBackoff(n int64) time.Duration {
	if n < 1 {
		n = 1
	}
	// 5s << 6 is already 320s, past the ceiling, so any larger shift is the ceiling too.
	if n > 7 {
		return eventWriteBackoffCeiling
	}
	d := eventWriteRetryAfter << uint(n-1)
	if d > eventWriteBackoffCeiling {
		return eventWriteBackoffCeiling
	}
	return d
}

// eventWriteFailureText is the text of a failed event write that the worker counts, or "" for none. A quota refusal is answered with a
// continue-as-new (cleat#4160) and is a different class, so it is not counted.
func eventWriteFailureText(err error) string {
	if err == nil || errors.Is(err, ErrEventQuotaExceeded) {
		return ""
	}
	// Never "": an empty text is how the worker reads "no failure", and an error whose message is empty is still a failure.
	if text := err.Error(); text != "" {
		return text
	}
	return "event write failed (the error carried no text)"
}

// ErrEventWriteCounterUnsupported is returned by ShardedStore when the owning shard's store does not implement
// EventWriteFailureCounter. The worker reports the run as `uncounted` (unbounded, as before cleat#4167) rather than as an error.
var ErrEventWriteCounterUnsupported = errors.New("the store holding this run does not count event-write failures")

// EventWriteFailureCounter is the stored count of consecutive segments that ended in a failed event write (cleat#4167). It is its own
// interface, like DeferPhaseFailureMarker, so that a store, wrapper or test double without it keeps satisfying WorkflowStore.
type EventWriteFailureCounter interface {
	// NoteEventWriteFailure adds one to the run's write_failure_suspends under the claim's fence (assigned_to = workerID AND
	// generation = generation) and returns the new value. ErrFenceLost when no row matched.
	NoteEventWriteFailure(ctx context.Context, runID, workerID string, generation int64) (int64, error)
	// ClearEventWriteFailures sets it to 0 under the same fence when it is non-zero. Matching nothing is not an error (MySQL counts rows
	// CHANGED, not matched), so it never reports ErrFenceLost.
	ClearEventWriteFailures(ctx context.Context, runID, workerID string, generation int64) error
}

var (
	_ EventWriteFailureCounter = (*PostgresStore)(nil)
	_ EventWriteFailureCounter = (*MySQLStore)(nil)
	_ EventWriteFailureCounter = (*MSSQLStore)(nil)
	_ EventWriteFailureCounter = (*ShardedStore)(nil)
)

// NoteEventWriteFailure is fenced on the lease row, which holds the fence and, since migration 026, the counter. A reclaim mirrors its
// generation bump onto that row in its own transaction, so the two serialize on it.
func (s *PostgresStore) NoteEventWriteFailure(ctx context.Context, runID, workerID string, generation int64) (int64, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return 0, fmt.Errorf("note event write failure: begin: %w", err)
	}
	defer tx.Rollback()
	var n int64
	err = tx.QueryRowContext(ctx, `
		UPDATE workflow_leases
		SET write_failure_suspends = write_failure_suspends + 1
		WHERE id = $1 AND assigned_to = $2 AND generation = $3
		RETURNING write_failure_suspends
	`, runID, workerID, generation).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrFenceLost
	}
	if err != nil {
		return 0, fmt.Errorf("note event write failure: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("note event write failure: commit: %w", err)
	}
	return n, nil
}

// ClearEventWriteFailures runs the same fenced UPDATE as Note and ignores the row count: with `write_failure_suspends <> 0` in the
// predicate, "already zero" and "fence lost" match nothing alike, and a clear that finds nothing to clear is not an error.
func (s *PostgresStore) ClearEventWriteFailures(ctx context.Context, runID, workerID string, generation int64) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("clear event write failures: begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET write_failure_suspends = 0
		WHERE id = $1 AND assigned_to = $2 AND generation = $3 AND write_failure_suspends <> 0
	`, runID, workerID, generation); err != nil {
		return fmt.Errorf("clear event write failures: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("clear event write failures: commit: %w", err)
	}
	return nil
}

// NoteEventWriteFailure is one transaction because MySQL has no RETURNING. The increment always changes the row, so RowsAffected (rows
// CHANGED on MySQL) of 0 means the fence did not match.
func (s *MySQLStore) NoteEventWriteFailure(ctx context.Context, runID, workerID string, generation int64) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("note event write failure: begin: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET write_failure_suspends = write_failure_suspends + 1
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, runID, workerID, s.tenantID, generation)
	if err != nil {
		return 0, fmt.Errorf("note event write failure: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, ErrFenceLost
	}
	var n int64
	if err := tx.QueryRowContext(ctx, `
		SELECT write_failure_suspends FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, runID, s.tenantID).Scan(&n); err != nil {
		return 0, fmt.Errorf("note event write failure: read back: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("note event write failure: commit: %w", err)
	}
	return n, nil
}

// ClearEventWriteFailures is one autocommit statement, as MySQL's Heartbeat is, and ignores the row count.
func (s *MySQLStore) ClearEventWriteFailures(ctx context.Context, runID, workerID string, generation int64) error {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances
		SET write_failure_suspends = 0
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ? AND write_failure_suspends <> 0
	`, runID, workerID, s.tenantID, generation); err != nil {
		return fmt.Errorf("clear event write failures: %w", err)
	}
	return nil
}

// NoteEventWriteFailure reads the new value through OUTPUT ... INTO, because dbo.workflow_instances carries triggers and a bare OUTPUT
// is refused on such a table (Msg 334), as the claim already works around.
func (s *MSSQLStore) NoteEventWriteFailure(ctx context.Context, runID, workerID string, generation int64) (int64, error) {
	var out int64
	err := withRollbackGuaranteedRetry(ctx, "note event write failure", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.noteEventWriteFailureOnce(ctx, runID, workerID, generation)
		return err
	})
	if err != nil {
		return 0, err
	}
	return out, nil
}

func (s *MSSQLStore) noteEventWriteFailureOnce(ctx context.Context, runID, workerID string, generation int64) (int64, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("note event write failure: begin: %w", err)
	}
	defer tx.Rollback()
	var n int64
	err = tx.QueryRowContext(ctx, `
		DECLARE @t TABLE (n BIGINT);
		UPDATE workflow_instances
		SET write_failure_suspends = write_failure_suspends + 1
		OUTPUT INSERTED.write_failure_suspends INTO @t
		WHERE id = @p1 AND assigned_to = @p2 AND generation = @p3;
		SELECT n FROM @t;
	`, runID, workerID, generation).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrFenceLost
	}
	if err != nil {
		return 0, fmt.Errorf("note event write failure: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("note event write failure: commit: %w", err)
	}
	return n, nil
}

// ClearEventWriteFailures ignores the row count, like the other two.
func (s *MSSQLStore) ClearEventWriteFailures(ctx context.Context, runID, workerID string, generation int64) error {
	return withRollbackGuaranteedRetry(ctx, "clear event write failures", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		tx, err := s.beginTxWithContext(ctx)
		if err != nil {
			return fmt.Errorf("clear event write failures: begin: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET write_failure_suspends = 0
			WHERE id = @p1 AND assigned_to = @p2 AND generation = @p3 AND write_failure_suspends <> 0
		`, runID, workerID, generation); err != nil {
			return fmt.Errorf("clear event write failures: %w", err)
		}
		return tx.Commit()
	})
}

// NoteEventWriteFailure routes by run ID, exactly as FinalizeWorkflowSegment does. A shard whose store does not count returns
// ErrEventWriteCounterUnsupported.
func (s *ShardedStore) NoteEventWriteFailure(ctx context.Context, runID, workerID string, generation int64) (int64, error) {
	shard := s.getShard(runID)
	if shard == nil {
		return 0, fmt.Errorf("note_event_write_failure: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	c, ok := shard.Store.(EventWriteFailureCounter)
	if !ok {
		return 0, ErrEventWriteCounterUnsupported
	}
	return c.NoteEventWriteFailure(ctx, runID, workerID, generation)
}

// ClearEventWriteFailures routes by run ID, like NoteEventWriteFailure.
func (s *ShardedStore) ClearEventWriteFailures(ctx context.Context, runID, workerID string, generation int64) error {
	shard := s.getShard(runID)
	if shard == nil {
		return fmt.Errorf("clear_event_write_failures: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	c, ok := shard.Store.(EventWriteFailureCounter)
	if !ok {
		return ErrEventWriteCounterUnsupported
	}
	return c.ClearEventWriteFailures(ctx, runID, workerID, generation)
}

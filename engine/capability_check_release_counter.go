package engine

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MaxConsecutiveCapabilityCheckReleases is how many consecutive capability_check releases a run may have stored before the next claim
// that still finds a required capability missing fails the run instead of releasing it again, so the run ends on its (N+1)th claim
// (cleat#4946).
//
// 60 is about five minutes at the 5 s unservable-release backoff: long enough for a rolling deploy to bring up a worker that serves the
// capability, which is the window cleat#1710 releases for. It is derived for that window and deliberately the same number as the
// plugin_check bound (MaxConsecutivePluginCheckReleases) rather than copied silently: the same backoff, the same reasoning about a
// rollout. The bound counts CLAIMS, not time, and nothing routes a claim to a worker by capability, so a pool in which only a small
// fraction f of the claiming workers serves the capability can fail a run a capable worker could have served: roughly (1-f)^N, DERIVED
// and not measured, assuming claims are spread evenly.
//
// What the bound costs, stated because it is a choice: a run it fails ends `failed`, not `dead_lettered`, so RetryWorkflow does not bring
// it back when a capable worker is deployed later. It is not a retry exhaustion, which is the dead letter queue's meaning.
const MaxConsecutiveCapabilityCheckReleases int64 = 60

// ErrCapabilityCheckCounterUnsupported is returned by ShardedStore when the owning shard's store does not implement
// CapabilityCheckReleaser. The worker then releases the run uncounted (as before cleat#4946) rather than treating it as an error.
var ErrCapabilityCheckCounterUnsupported = errors.New("the store holding this run does not count capability_check releases")

// CapabilityCheckReleaser is the stored count of consecutive capability_check releases (cleat#4946). It is its own interface, like
// PluginCheckReleaser, so that a store, wrapper or test double without it keeps satisfying WorkflowStore -- and, more importantly, so
// that the two bounds are structurally independent: a release through this interface adds to this counter and to nothing else.
//
// Why a reason-specific method and not a reason parameter on ReleaseWorkflow: ReleaseWorkflow is on WorkflowStore and has callers in the
// worker, the three stores, ShardedStore and several doubles; a parameter edits all of them for no gain, and a separate method makes
// "no other reason increments" structural, because no other code path can reach the +1.
type CapabilityCheckReleaser interface {
	// ReleaseForCapabilityCheck is ReleaseWorkflow plus capability_check_releases = capability_check_releases + 1, in the SAME UPDATE
	// and under the same fence. ErrFenceLost when no row matched.
	ReleaseForCapabilityCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error
	// ClearCapabilityCheckReleases sets the count to 0 under the fence when it is non-zero. Matching nothing is not an error (MySQL counts
	// rows CHANGED, not matched), so it never reports ErrFenceLost.
	ClearCapabilityCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error
}

var (
	_ CapabilityCheckReleaser = (*PostgresStore)(nil)
	_ CapabilityCheckReleaser = (*MySQLStore)(nil)
	_ CapabilityCheckReleaser = (*MSSQLStore)(nil)
	_ CapabilityCheckReleaser = (*ShardedStore)(nil)
)

// Each dialect's UPDATE below is its own complete string literal in its own function, copied from that dialect's ReleaseWorkflow with
// one more SET term. They are not built from a shared helper on purpose: the tenant-predicate guards are source-text scans keyed on the
// enclosing function, and the MySQL one cannot see SQL built by concatenation. The test
// the_capability_check_release_counter_is_stored_fenced_and_cleared_test.go (subtest parity) pins that this release path releases a row
// identically to ReleaseWorkflow, which is what stops the copies drifting apart.

// ReleaseForCapabilityCheck is copied from ReleaseWorkflow, including pgNotify, so a release whose wake is already due is heard by a
// listener. The wake is in practice always in the future (the worker floors it at the unservable backoff).
func (s *PostgresStore) ReleaseForCapabilityCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("release for capability check: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = $3,
		    capability_check_releases = capability_check_releases + 1
		WHERE id = $1 AND assigned_to = $2 AND generation = $4
	`, workflowID, workerID, nextWakeAt, generation)
	if err != nil {
		return fmt.Errorf("release for capability check: update lease: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for capability check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	pgNotify(ctx, tx, s.notifyChannel)
	return tx.Commit()
}

// ClearCapabilityCheckReleases runs a fenced UPDATE and ignores the row count: with `capability_check_releases <> 0` in the predicate,
// "already zero" and "fence lost" match nothing alike, and a clear that finds nothing to clear is not an error.
func (s *PostgresStore) ClearCapabilityCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("clear capability check releases: begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET capability_check_releases = 0
		WHERE id = $1 AND assigned_to = $2 AND generation = $3 AND capability_check_releases <> 0
	`, workflowID, workerID, generation); err != nil {
		return fmt.Errorf("clear capability check releases: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("clear capability check releases: commit: %w", err)
	}
	return nil
}

// ReleaseForCapabilityCheck retries only on errors SQL Server guarantees it rolled back, as ReleaseWorkflow does.
func (s *MSSQLStore) ReleaseForCapabilityCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	return withRollbackGuaranteedRetry(ctx, "release for capability check", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.releaseForCapabilityCheckOnce(ctx, workflowID, workerID, generation, nextWakeAt)
	})
}

func (s *MSSQLStore) releaseForCapabilityCheckOnce(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("release for capability check: begin: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = @p3,
		    capability_check_releases = capability_check_releases + 1
		WHERE id = @p1 AND assigned_to = @p2 AND generation = @p4
	`, workflowID, workerID, nextWakeAt, generation)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for capability check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	return tx.Commit()
}

// ClearCapabilityCheckReleases ignores the row count, like the other two dialects.
func (s *MSSQLStore) ClearCapabilityCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	return withRollbackGuaranteedRetry(ctx, "clear capability check releases", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		tx, err := s.beginTxWithContext(ctx)
		if err != nil {
			return fmt.Errorf("clear capability check releases: begin: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET capability_check_releases = 0
			WHERE id = @p1 AND assigned_to = @p2 AND generation = @p3 AND capability_check_releases <> 0
		`, workflowID, workerID, generation); err != nil {
			return fmt.Errorf("clear capability check releases: %w", err)
		}
		return tx.Commit()
	})
}

// ReleaseForCapabilityCheck routes by workflow ID, as ReleaseWorkflow does. A shard whose store does not count returns
// ErrCapabilityCheckCounterUnsupported and its ReleaseWorkflow is NOT called: the worker, not the store, decides the fallback.
func (s *ShardedStore) ReleaseForCapabilityCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("release_for_capability_check: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	r, ok := shard.Store.(CapabilityCheckReleaser)
	if !ok {
		return ErrCapabilityCheckCounterUnsupported
	}
	return r.ReleaseForCapabilityCheck(ctx, workflowID, workerID, generation, nextWakeAt)
}

// ClearCapabilityCheckReleases routes by workflow ID, like ReleaseForCapabilityCheck.
func (s *ShardedStore) ClearCapabilityCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("clear_capability_check_releases: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	r, ok := shard.Store.(CapabilityCheckReleaser)
	if !ok {
		return ErrCapabilityCheckCounterUnsupported
	}
	return r.ClearCapabilityCheckReleases(ctx, workflowID, workerID, generation)
}

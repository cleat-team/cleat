package engine

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// MaxConsecutivePluginCheckReleases is how many consecutive plugin_check releases a run may have stored before the next claim that still
// finds a plugin missing fails the run instead of releasing it again, so the run ends on its (N+1)th claim (cleat#4857).
//
// 60 is about five minutes at the 5 s unservable-release backoff: long enough for a rolling deploy to bring up a worker that has the
// plugin, which is the window cleat#1710 releases for. The bound counts CLAIMS, not time, and nothing routes a claim to a worker by
// plugin, so a pool in which only a small fraction f of the claiming workers has the plugin can fail a run a capable worker could have
// served: roughly (1-f)^N, DERIVED and not measured, assuming claims are spread evenly. A deployment that keeps a few capable workers
// among many that lack the plugin should not rely on the unbounded behaviour this replaced.
const MaxConsecutivePluginCheckReleases int64 = 60

// ErrPluginCheckCounterUnsupported is returned by ShardedStore when the owning shard's store does not implement PluginCheckReleaser. The
// worker then releases the run uncounted (as before cleat#4857) rather than treating it as an error.
var ErrPluginCheckCounterUnsupported = errors.New("the store holding this run does not count plugin_check releases")

// PluginCheckReleaser is the stored count of consecutive plugin_check releases (cleat#4857). It is its own interface, like
// EventWriteFailureCounter, so that a store, wrapper or test double without it keeps satisfying WorkflowStore.
//
// Why a reason-specific method and not a reason parameter on ReleaseWorkflow: ReleaseWorkflow is on WorkflowStore and has callers in
// the worker, the three stores, ShardedStore and several doubles; a parameter edits all of them for no gain, and a separate method makes
// "no other reason increments" structural, because no other code path can reach the +1.
type PluginCheckReleaser interface {
	// ReleaseForPluginCheck is ReleaseWorkflow plus plugin_check_releases = plugin_check_releases + 1, in the SAME UPDATE and under the
	// same fence. ErrFenceLost when no row matched.
	ReleaseForPluginCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error
	// ClearPluginCheckReleases sets the count to 0 under the fence when it is non-zero. Matching nothing is not an error (MySQL counts
	// rows CHANGED, not matched), so it never reports ErrFenceLost.
	ClearPluginCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error
}

var (
	_ PluginCheckReleaser = (*PostgresStore)(nil)
	_ PluginCheckReleaser = (*MySQLStore)(nil)
	_ PluginCheckReleaser = (*MSSQLStore)(nil)
	_ PluginCheckReleaser = (*ShardedStore)(nil)
)

// Each dialect's UPDATE below is its own complete string literal in its own function, copied from that dialect's ReleaseWorkflow with
// one more SET term. They are not built from a shared helper on purpose: the tenant-predicate guards are source-text scans keyed on the
// enclosing function, and the MySQL one cannot see SQL built by concatenation. The test
// the_plugin_check_release_counter_is_stored_fenced_and_cleared_test.go (subtest parity) pins that the two release paths release a row
// identically, which is what stops the copies drifting apart.

// ReleaseForPluginCheck is copied from ReleaseWorkflow, including pgNotify, so a release whose wake is already due is heard by a
// listener. The wake is in practice always in the future (the worker floors it at the unservable backoff).
func (s *PostgresStore) ReleaseForPluginCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("release for plugin check: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = $3,
		    plugin_check_releases = plugin_check_releases + 1
		WHERE id = $1 AND assigned_to = $2 AND generation = $4
	`, workflowID, workerID, nextWakeAt, generation)
	if err != nil {
		return fmt.Errorf("release for plugin check: update lease: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for plugin check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	pgNotify(ctx, tx, s.notifyChannel)
	return tx.Commit()
}

// ClearPluginCheckReleases runs a fenced UPDATE and ignores the row count: with `plugin_check_releases <> 0` in the predicate, "already
// zero" and "fence lost" match nothing alike, and a clear that finds nothing to clear is not an error.
func (s *PostgresStore) ClearPluginCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("clear plugin check releases: begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET plugin_check_releases = 0
		WHERE id = $1 AND assigned_to = $2 AND generation = $3 AND plugin_check_releases <> 0
	`, workflowID, workerID, generation); err != nil {
		return fmt.Errorf("clear plugin check releases: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("clear plugin check releases: commit: %w", err)
	}
	return nil
}

// ReleaseForPluginCheck retries only on errors SQL Server guarantees it rolled back, as ReleaseWorkflow does.
func (s *MSSQLStore) ReleaseForPluginCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	return withRollbackGuaranteedRetry(ctx, "release for plugin check", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.releaseForPluginCheckOnce(ctx, workflowID, workerID, generation, nextWakeAt)
	})
}

func (s *MSSQLStore) releaseForPluginCheckOnce(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("release for plugin check: begin: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = @p3,
		    plugin_check_releases = plugin_check_releases + 1
		WHERE id = @p1 AND assigned_to = @p2 AND generation = @p4
	`, workflowID, workerID, nextWakeAt, generation)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for plugin check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	return tx.Commit()
}

// ClearPluginCheckReleases ignores the row count, like the other two dialects.
func (s *MSSQLStore) ClearPluginCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	return withRollbackGuaranteedRetry(ctx, "clear plugin check releases", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		tx, err := s.beginTxWithContext(ctx)
		if err != nil {
			return fmt.Errorf("clear plugin check releases: begin: %w", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET plugin_check_releases = 0
			WHERE id = @p1 AND assigned_to = @p2 AND generation = @p3 AND plugin_check_releases <> 0
		`, workflowID, workerID, generation); err != nil {
			return fmt.Errorf("clear plugin check releases: %w", err)
		}
		return tx.Commit()
	})
}

// ReleaseForPluginCheck routes by workflow ID, as ReleaseWorkflow does. A shard whose store does not count returns
// ErrPluginCheckCounterUnsupported and its ReleaseWorkflow is NOT called: the worker, not the store, decides the fallback.
func (s *ShardedStore) ReleaseForPluginCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("release_for_plugin_check: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	r, ok := shard.Store.(PluginCheckReleaser)
	if !ok {
		return ErrPluginCheckCounterUnsupported
	}
	return r.ReleaseForPluginCheck(ctx, workflowID, workerID, generation, nextWakeAt)
}

// ClearPluginCheckReleases routes by workflow ID, like ReleaseForPluginCheck.
func (s *ShardedStore) ClearPluginCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	shard := s.getShard(workflowID)
	if shard == nil {
		return fmt.Errorf("clear_plugin_check_releases: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	r, ok := shard.Store.(PluginCheckReleaser)
	if !ok {
		return ErrPluginCheckCounterUnsupported
	}
	return r.ClearPluginCheckReleases(ctx, workflowID, workerID, generation)
}

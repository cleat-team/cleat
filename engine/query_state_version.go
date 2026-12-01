package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// cleat#4552. A run's published query state carries a version: query_state_version, which every statement that assigns query_state adds 0 or 1 to, in the same UPDATE
// (1 only when the stored value changed). A reader that has seen version n asks for "state at least this new" with min_state_version=n, and the worker waits for it.
//
// What the number promises, and what it does not:
//
//   - It never goes down, and it is 0 until a write changes the state of a run that carried none.
//   - version >= n means the stored state is at least as new as the state that had version n.
//   - Nothing about gaps, and nothing about what two equal versions mean: a write that stores the same value does not move it, EXCEPT on PostgreSQL with
//     --encrypt-sensitive-payloads, where every write seals the state afresh with a random nonce and the comparison below is between two ciphertexts that never
//     match: there the version counts WRITES, so a repeated state moves it, an empty state published for the first time moves it from 0, and the backfill's "holds state"
//     test is true of every sealed run. MySQL and SQL Server do not seal query_state and compare plain values. Equal versions are not a claim that two reads saw equal
//     state, and a changed version is not a claim that the state changed.
//   - It is per run. A continued run (ContinueAsNew) is a new run with its own version, starting at 0.

// QueryStateVersionInfo is what a bounded wait polls: the run's version and its status, which is all it needs to decide "reached", "not yet" and "never".
type QueryStateVersionInfo struct {
	// Version is the run's query_state_version.
	Version int64
	// Status is the run's status. Unreachable() is the question a waiter asks of it.
	Status string
}

// Unreachable reports whether no write can follow, so a version below the one a waiter wants will never be reached. It is isSettledStatus and not "terminating": a run in
// its defer phase still runs guest code, and the final write of its state happens when that phase ends.
func (i QueryStateVersionInfo) Unreachable() bool { return isSettledStatus(i.Status) }

// QueryStateVersionReader is the cheap read a bounded wait polls: one primary-key row, no payload, no decryption. It is an optional interface rather than a method of
// WorkflowStore so a store that predates it needs no stub; every store in this package implements it and TestEveryStoreReadsTheQueryStateVersion says so.
type QueryStateVersionReader interface {
	// ReadQueryStateVersion returns the run's version and status. found is false for a run that does not exist (or belongs to another tenant), which is not an error.
	ReadQueryStateVersion(ctx context.Context, runID string) (info QueryStateVersionInfo, found bool, err error)
}

var (
	_ QueryStateVersionReader = (*PostgresStore)(nil)
	_ QueryStateVersionReader = (*MySQLStore)(nil)
	_ QueryStateVersionReader = (*MSSQLStore)(nil)
	_ QueryStateVersionReader = (*ShardedStore)(nil)
)

// ReadQueryStateVersion reads the version from the payload row and the status from the lease row, the two halves of a run on PostgreSQL.
func (s *PostgresStore) ReadQueryStateVersion(ctx context.Context, runID string) (QueryStateVersionInfo, bool, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read query state version: begin: %w", err)
	}
	defer tx.Rollback()

	var info QueryStateVersionInfo
	err = tx.QueryRowContext(ctx, `
		SELECT p.query_state_version, l.status
		FROM workflow_leases l JOIN workflow_payloads p ON l.id = p.id
		WHERE l.id = $1 AND l.tenant_id = $2
	`, runID, s.tenantID).Scan(&info.Version, &info.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return QueryStateVersionInfo{}, false, tx.Commit()
	}
	if err != nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read query state version: %w", err)
	}
	return info, true, tx.Commit()
}

// ReadQueryStateVersion reads one workflow_instances row, which is where MySQL keeps both halves.
func (s *MySQLStore) ReadQueryStateVersion(ctx context.Context, runID string) (QueryStateVersionInfo, bool, error) {
	var info QueryStateVersionInfo
	err := s.db.QueryRowContext(ctx, `
		SELECT query_state_version, status FROM workflow_instances WHERE id = ? AND tenant_id = ?
	`, runID, s.tenantID).Scan(&info.Version, &info.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return QueryStateVersionInfo{}, false, nil
	}
	if err != nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read query state version: %w", err)
	}
	return info, true, nil
}

// ReadQueryStateVersion reads one workflow_instances row, under the tenant's own SESSION_CONTEXT like the sibling reads (cleat#2210).
func (s *MSSQLStore) ReadQueryStateVersion(ctx context.Context, runID string) (QueryStateVersionInfo, bool, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read query state version: begin: %w", err)
	}
	defer tx.Rollback()

	var info QueryStateVersionInfo
	err = tx.QueryRowContext(ctx, `
		SELECT query_state_version, status FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2
	`, runID, s.tenantID).Scan(&info.Version, &info.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return QueryStateVersionInfo{}, false, nil
	}
	if err != nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read query state version: %w", err)
	}
	return info, true, nil
}

// ReadQueryStateVersion routes to the shard that owns the run, as GetQueryState does. A shard whose store cannot read it is an error, not "not found": answering "no such
// run" for a run that exists would tell a waiter its run is gone.
func (s *ShardedStore) ReadQueryStateVersion(ctx context.Context, runID string) (QueryStateVersionInfo, bool, error) {
	shard := s.getShard(runID)
	if shard == nil {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read_query_state_version: no shard available -- check shard configuration in CLEAT_SHARD_CONFIG")
	}
	r, ok := shard.Store.(QueryStateVersionReader)
	if !ok {
		return QueryStateVersionInfo{}, false, fmt.Errorf("read_query_state_version: the store for this shard (%T) does not read query state versions", shard.Store)
	}
	return r.ReadQueryStateVersion(ctx, runID)
}

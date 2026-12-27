package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/lib/pq"
)

// The three dialects' statements for cleat#3782 (see child_wake.go). Each store runs lockAwaitedChildrenTx as the FIRST thing a `ready` finalize does inside its
// transaction, before appendEventsInTx, and wakeParentNowTx after the procedure and the fence check.
//
// Postgres reads workflow_leases (status, parent_workflow_id, continued_from live there) and relies on RLS for the tenant; MySQL and SQL Server read
// workflow_instances and name the tenant.

// childWakeChunk bounds the ids in one statement. MySQL and SQL Server cap a statement's bound parameters; 500 stays well under both.
const childWakeChunk = 500

func idPlaceholders(n int, one func(i int) string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = one(i)
	}
	return strings.Join(parts, ",")
}

func idArgs(args []any, ids []string) []any {
	for _, id := range ids {
		args = append(args, id)
	}
	return args
}

func scanStrings(rows *sql.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanStatuses(rows *sql.Rows, err error) (map[string]string, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// ---- PostgreSQL ----

// lockAwaitedChildrenTx is the check described in child_wake.go. FOR SHARE conflicts with the child's FOR NO KEY UPDATE (its status UPDATE); FOR KEY SHARE would not.
func (s *PostgresStore) lockAwaitedChildrenTx(ctx context.Context, tx *sql.Tx, runID string, w ChildWake) (bool, error) {
	return lockAwaitedChildren(w, childWakeQueries{
		ownChildren: func(ids []string) ([]string, error) {
			return scanStrings(tx.QueryContext(ctx, `SELECT id FROM workflow_leases WHERE parent_workflow_id = $1 AND id = ANY($2)`, runID, pq.Array(ids)))
		},
		lockStatuses: func(ids []string) (map[string]string, error) {
			return scanStatuses(tx.QueryContext(ctx, `SELECT id, status FROM workflow_leases WHERE id = ANY($1) ORDER BY id FOR SHARE`, pq.Array(ids)))
		},
		continuedFrom: func(ids []string) (map[string]bool, error) {
			got, err := scanStrings(tx.QueryContext(ctx, `SELECT continued_from FROM workflow_leases WHERE continued_from = ANY($1)`, pq.Array(ids)))
			return boolSet(got), err
		},
	})
}

// wakeParentNowTx moves the finalizing run's next_wake_at to now. Never later: the predicate admits only a row whose wake is still in the future.
func (s *PostgresStore) wakeParentNowTx(ctx context.Context, tx *sql.Tx, runID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE workflow_leases SET next_wake_at = now() WHERE id = $1 AND status = 'ready' AND next_wake_at > now()`, runID)
	if err != nil {
		return false, fmt.Errorf("wake parent now: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---- MySQL ----

func (s *MySQLStore) lockAwaitedChildrenTx(ctx context.Context, tx *sql.Tx, runID string, w ChildWake) (bool, error) {
	in := func(n int) string { return idPlaceholders(n, func(int) string { return "?" }) }
	return lockAwaitedChildren(w, childWakeQueries{
		ownChildren: func(ids []string) ([]string, error) {
			var out []string
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				got, err := scanStrings(tx.QueryContext(ctx, `SELECT id FROM workflow_instances WHERE tenant_id = ? AND parent_workflow_id = ? AND id IN (`+in(len(chunk))+`)`,
					idArgs([]any{s.tenantID, runID}, chunk)...))
				if err != nil {
					return nil, err
				}
				out = append(out, got...)
			}
			return out, nil
		},
		lockStatuses: func(ids []string) (map[string]string, error) {
			out := map[string]string{}
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				got, err := scanStatuses(tx.QueryContext(ctx, `SELECT id, status FROM workflow_instances WHERE tenant_id = ? AND id IN (`+in(len(chunk))+`) ORDER BY id FOR SHARE`,
					idArgs([]any{s.tenantID}, chunk)...))
				if err != nil {
					return nil, err
				}
				for k, v := range got {
					out[k] = v
				}
			}
			return out, nil
		},
		continuedFrom: func(ids []string) (map[string]bool, error) {
			var out []string
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				// FOR SHARE, and not a plain read: under REPEATABLE READ the first statement above fixed this transaction's snapshot BEFORE the share lock waited,
				// so a plain read would miss a successor committed during that wait. A locking read sees the latest committed rows.
				got, err := scanStrings(tx.QueryContext(ctx, `SELECT continued_from FROM workflow_instances WHERE tenant_id = ? AND continued_from IN (`+in(len(chunk))+`) FOR SHARE`,
					idArgs([]any{s.tenantID}, chunk)...))
				if err != nil {
					return nil, err
				}
				out = append(out, got...)
			}
			return boolSet(out), nil
		},
	})
}

// wakeParentNowTx: MySQL's affected-row count is rows CHANGED, which equals rows matched here because the predicate forces a new value.
func (s *MySQLStore) wakeParentNowTx(ctx context.Context, tx *sql.Tx, runID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET next_wake_at = NOW(6) WHERE id = ? AND tenant_id = ? AND status = 'ready' AND next_wake_at > NOW(6)`, runID, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("wake parent now: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---- SQL Server ----

// lockAwaitedChildrenTx. Production runs READ_COMMITTED_SNAPSHOT ON (mssql_change_feed_read.go), where a plain read takes no lock and would not wait for an uncommitted
// child; REPEATABLEREAD holds the shared lock to the end of the transaction, as FOR SHARE does (precedent: plugins/notifications/host_functions.go).
func (s *MSSQLStore) lockAwaitedChildrenTx(ctx context.Context, tx *sql.Tx, runID string, w ChildWake) (bool, error) {
	in := func(first, n int) string {
		return idPlaceholders(n, func(i int) string { return fmt.Sprintf("@p%d", first+i) })
	}
	return lockAwaitedChildren(w, childWakeQueries{
		ownChildren: func(ids []string) ([]string, error) {
			var out []string
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				got, err := scanStrings(tx.QueryContext(ctx, `SELECT id FROM workflow_instances WHERE tenant_id = @p1 AND parent_workflow_id = @p2 AND id IN (`+in(3, len(chunk))+`)`,
					idArgs([]any{s.tenantID, runID}, chunk)...))
				if err != nil {
					return nil, err
				}
				out = append(out, got...)
			}
			return out, nil
		},
		lockStatuses: func(ids []string) (map[string]string, error) {
			out := map[string]string{}
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				got, err := scanStatuses(tx.QueryContext(ctx, `SELECT id, status FROM workflow_instances WITH (REPEATABLEREAD, ROWLOCK) WHERE tenant_id = @p1 AND id IN (`+in(2, len(chunk))+`) ORDER BY id`,
					idArgs([]any{s.tenantID}, chunk)...))
				if err != nil {
					return nil, err
				}
				for k, v := range got {
					out[k] = v
				}
			}
			return out, nil
		},
		continuedFrom: func(ids []string) (map[string]bool, error) {
			var out []string
			for _, chunk := range chunkIDs(ids, childWakeChunk) {
				got, err := scanStrings(tx.QueryContext(ctx, `SELECT continued_from FROM workflow_instances WHERE tenant_id = @p1 AND continued_from IN (`+in(2, len(chunk))+`)`,
					idArgs([]any{s.tenantID}, chunk)...))
				if err != nil {
					return nil, err
				}
				out = append(out, got...)
			}
			return boolSet(out), nil
		},
	})
}

func (s *MSSQLStore) wakeParentNowTx(ctx context.Context, tx *sql.Tx, runID string) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET next_wake_at = SYSUTCDATETIME() WHERE id = @p1 AND tenant_id = @p2 AND status = 'ready' AND next_wake_at > SYSUTCDATETIME()`, runID, s.tenantID)
	if err != nil {
		return false, fmt.Errorf("wake parent now: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func boolSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

package tenantdrop

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

type auditLockPair struct {
	id   int64
	mode string
}

const auditLocksSQL = `SELECT l.relation, l.mode, l.relation::regclass::text FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
 WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.granted
 AND c.relkind IN ('r', 'p', 'v', 'm', 'f') AND c.relnamespace <> 'pg_catalog'::regnamespace
 ORDER BY l.relation, l.mode`

func queryAudit(ctx context.Context, tx *sql.Tx, query string, consume func(*sql.Rows) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	scanErr := consume(rows)
	iterErr := rows.Err()
	return errors.Join(scanErr, iterErr, rows.Close())
}

func auditLocks(ctx context.Context, tx *sql.Tx, query string) ([]AuditLock, error) {
	var locks []AuditLock
	err := queryAudit(ctx, tx, query, func(rows *sql.Rows) error {
		for rows.Next() {
			var lock AuditLock
			if err := rows.Scan(&lock.ID, &lock.Mode, &lock.Name); err != nil {
				return err
			}
			locks = append(locks, lock)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read audit relation locks: %w", err)
	}
	return locks, nil
}

// RunBound checks the PostgreSQL lock delta for a statement on rel. On SQL
// Server the caller supplies held reads and checks the final inventory by name.
// consume must only read rows into local buffers. A nil consumer executes a statement
// that has no result. Callers must discard their buffers and roll back on error.
func RunBound(ctx context.Context, tx *sql.Tx, dialect string, rel AuditRelation, mode string, query string, consume func(*sql.Rows) error, args ...any) error {
	run := func() error {
		if consume != nil {
			return queryAudit(ctx, tx, query, consume, args...)
		}
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}
	switch dialect {
	case "mssql":
		return run()
	case "postgres":
	default:
		return fmt.Errorf("unsupported audit binding dialect %q", dialect)
	}
	before, err := auditLocks(ctx, tx, auditLocksSQL)
	if err != nil {
		return err
	}
	held := make(map[auditLockPair]bool, len(before))
	for _, lock := range before {
		held[auditLockPair{lock.ID, lock.Mode}] = true
	}

	if err := run(); err != nil {
		return err
	}
	after, err := auditLocks(ctx, tx, auditLocksSQL)
	if err != nil {
		return err
	}
	moved := &ErrAuditMoved{Phase: comparisonIdentity, Expected: rel, Mode: mode}
	var expected, unexpected bool
	for _, lock := range after {
		if held[auditLockPair{lock.ID, lock.Mode}] {
			continue
		}
		moved.Locks = append(moved.Locks, lock)
		if lock.Mode != mode || !rel.contains(lock.ID) {
			unexpected = true
		} else if lock.ID == rel.ID {
			expected = true
		}
	}
	if !expected || unexpected {
		return moved
	}
	return nil
}

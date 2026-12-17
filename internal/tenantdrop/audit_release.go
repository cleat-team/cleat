package tenantdrop

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
)

func drainAuditRows(rows *sql.Rows) error {
	for rows.Next() {
	}
	return rows.Err()
}

// CountReservedAudit locks existing heads without creating one and counts all
// tenant rows. The counts correspond to the relations in inventory order.
func CountReservedAudit(ctx context.Context, tx *sql.Tx, dialect string, relations []AuditRelation, tenantID uuid.UUID) ([]int64, error) {
	tenant := tenantID.String()
	for _, rel := range relations {
		if !rel.is(auditHeads) {
			continue
		}
		if dialect == "mssql" {
			lock := auditHeadExistsSQL(rel.qualified(dialect), "@p2")
			for _, stream := range []string{"access", "domain"} {
				if err := RunBound(ctx, tx, dialect, rel, "", lock, drainAuditRows, tenant, stream); err != nil {
					return nil, fmt.Errorf("lock audit head in %s: %w", rel.Schema, err)
				}
			}
		} else {
			// Both streams can have heads. The next read counts every stream.
			_, lock := AuditHeadStatements(dialect, rel.Schema)
			if err := RunBound(ctx, tx, dialect, rel, "RowShareLock", lock, drainAuditRows, tenant, "access", "domain"); err != nil {
				return nil, fmt.Errorf("lock audit heads in %s: %w", rel.Schema, err)
			}
		}
	}

	counts := make([]int64, len(relations))
	for i, rel := range relations {
		table := rel.qualified(dialect)
		query := fmt.Sprintf("SELECT count(*) FROM %s WHERE tenant_id = $1", table)
		if dialect == "mssql" {
			if rel.is(auditEvents) {
				if err := RunBound(ctx, tx, dialect, rel, "", AuditEventsPinSQL(rel.Schema, rel.Table), drainAuditRows, tenant); err != nil {
					return nil, fmt.Errorf("pin audit events in %s: %w", rel.Schema, err)
				}
			}
			query = fmt.Sprintf("SELECT COUNT_BIG(*) FROM %s WHERE tenant_id = @p1", table)
		}
		err := RunBound(ctx, tx, dialect, rel, "AccessShareLock", query, func(rows *sql.Rows) error {
			if !rows.Next() {
				return sql.ErrNoRows
			}
			if err := rows.Scan(&counts[i]); err != nil {
				return err
			}
			return drainAuditRows(rows)
		}, tenant)
		if err != nil {
			return nil, fmt.Errorf("count audit rows in %s.%s: %w", rel.Schema, rel.Table, err)
		}
	}
	return counts, nil
}

// CheckReleaseInventory verifies that the held SQL Server reads reached the inventoried names.
func CheckReleaseInventory(ctx context.Context, tx *sql.Tx, dialect string, baseline []AuditRelation) error {
	return checkAuditInventory(ctx, tx, dialect, baseline, "release_inventory")
}

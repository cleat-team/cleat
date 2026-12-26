package tenantdrop

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/google/uuid"
)

// AuditCount is a tenant's row count for a raw stream in one schema.
type AuditCount struct {
	Schema, Stream    string
	Events, Unchained int64
}

// AuditEventsPinSQL renders the SQL Server pin used before counting a table.
func AuditEventsPinSQL(schema, table string) string {
	return fmt.Sprintf(`SELECT TOP (1) 1 FROM %s.%s WITH (INDEX(idx_audit_events_tenant_ts), FORCESEEK, HOLDLOCK) WHERE tenant_id = @p1`,
		BracketQuote(schema), BracketQuote(table))
}

// CountAudit groups tenant rows while the caller holds the writer's head locks.
func CountAudit(ctx context.Context, tx *sql.Tx, dialect string, relations []AuditRelation, tenantID uuid.UUID) ([]AuditCount, error) {
	if dialect != "postgres" && dialect != "mssql" {
		return nil, fmt.Errorf("unsupported audit count dialect %q", dialect)
	}
	var counts []AuditCount
	for _, rel := range relations {
		if !rel.is(auditEvents) {
			continue
		}
		consume := func(rows *sql.Rows) error {
			for rows.Next() {
				count := AuditCount{Schema: rel.Schema}
				if err := rows.Scan(&count.Stream, &count.Events, &count.Unchained); err != nil {
					return err
				}
				counts = append(counts, count)
			}
			return nil
		}
		table := rel.qualified(dialect)
		tenant := tenantID.String()
		var err error
		if dialect == "postgres" {
			query := fmt.Sprintf(`SELECT stream, count(*), count(*) - count(seq) FROM %s WHERE tenant_id = $1 GROUP BY stream`, table)
			err = RunBound(ctx, tx, dialect, rel, "AccessShareLock", query, consume, tenant)
		} else {
			err = queryAudit(ctx, tx, AuditEventsPinSQL(rel.Schema, rel.Table), func(rows *sql.Rows) error {
				for rows.Next() {
					var one int
					if err := rows.Scan(&one); err != nil {
						return err
					}
				}
				return nil
			}, tenant)
			if err != nil {
				return nil, fmt.Errorf("pin tenant audit events in %s: %w", rel.Schema, err)
			}
			query := fmt.Sprintf(`SELECT stream, COUNT_BIG(*), COUNT_BIG(*) - COUNT_BIG(seq) FROM %s WHERE tenant_id = @p1 GROUP BY stream`, table)
			err = queryAudit(ctx, tx, query, consume, tenant)
		}
		if err != nil {
			return nil, fmt.Errorf("count tenant audit events in %s: %w", rel.Schema, err)
		}
	}
	return counts, nil
}

package tenantdrop

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
)

// AuditRelation identifies an inventoried table and its baseline descendants.
type AuditRelation struct {
	Schema, Table string
	ID            int64
	Descendants   []int64
	kind          string // canonical catalog match, including case-insensitive SQL Server names
}

const (
	auditEvents        = "audit_events"
	auditHeads         = "audit_chain_heads"
	comparisonIdentity = "comparison_identity"
)

// AuditLock identifies a relation lock observed on the transaction's connection.
type AuditLock struct {
	ID   int64
	Mode string
	Name string
}

// ErrAuditMoved reports an audit observation that cannot safely be used for deletion.
type ErrAuditMoved struct {
	Phase          string
	Expected       AuditRelation
	Mode           string
	Added, Missing []AuditRelation
	Locks          []AuditLock
	Stream         string
}

func (e *ErrAuditMoved) Error() string {
	return fmt.Sprintf("audit moved (%s): expected %s.%s (id %d), mode %q, stream %q, observed locks %v, added %v, missing %v",
		e.Phase, e.Expected.Schema, e.Expected.Table, e.Expected.ID, e.Mode, e.Stream, e.Locks, e.Added, e.Missing)
}

// InventoryAudit serializes the PostgreSQL registry and collects the audit relation identities.
func InventoryAudit(ctx context.Context, tx *sql.Tx, dialect string) ([]AuditRelation, error) {
	if dialect == "postgres" {
		if _, err := tx.ExecContext(ctx, "LOCK TABLE admin.plugin_tables IN SHARE MODE"); err != nil {
			return nil, fmt.Errorf("lock plugin registry: %w", err)
		}
	}
	return readAuditInventory(ctx, tx, dialect)
}

const postgresAuditInventory = `WITH RECURSIVE roots AS (
 SELECT schema_name, table_name, to_regclass(format('%I.%I', schema_name, table_name))::oid AS oid
 FROM admin.plugin_tables WHERE tenant_scoped AND table_name IN ('audit_events', 'audit_chain_heads')
 ), descendants(root, child) AS (
 SELECT oid, oid FROM roots WHERE oid IS NOT NULL
 UNION SELECT d.root, i.inhrelid FROM descendants d JOIN pg_inherits i ON i.inhparent = d.child
 )
 SELECT r.schema_name, r.table_name, r.oid, d.child, r.table_name
 FROM roots r JOIN descendants d ON d.root = r.oid
 ORDER BY r.schema_name, r.table_name, d.child`

const mssqlAuditInventory = `SELECT s.name, t.name, t.object_id, t.object_id,
 CASE WHEN t.name = 'audit_events' THEN 'audit_events' ELSE 'audit_chain_heads' END
 FROM sys.tables t JOIN sys.schemas s ON t.schema_id = s.schema_id
 WHERE t.name IN ('audit_events', 'audit_chain_heads')
 AND EXISTS (SELECT 1 FROM sys.columns c WHERE c.object_id = t.object_id AND c.name = 'tenant_id')
 ORDER BY s.name, t.name`

func readAuditInventory(ctx context.Context, tx *sql.Tx, dialect string) ([]AuditRelation, error) {
	var query string
	switch dialect {
	case "postgres":
		query = postgresAuditInventory
	case "mssql":
		query = mssqlAuditInventory
	default:
		return nil, fmt.Errorf("unsupported audit inventory dialect %q", dialect)
	}
	var relations []AuditRelation
	err := queryAudit(ctx, tx, query, func(rows *sql.Rows) error {
		for rows.Next() {
			var rel AuditRelation
			var child int64
			if err := rows.Scan(&rel.Schema, &rel.Table, &rel.ID, &child, &rel.kind); err != nil {
				return err
			}
			if len(relations) == 0 || relations[len(relations)-1].ID != rel.ID {
				relations = append(relations, rel)
			}
			if child != rel.ID {
				last := &relations[len(relations)-1]
				last.Descendants = append(last.Descendants, child)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("inventory audit relations: %w", err)
	}
	return relations, nil
}

func (r AuditRelation) is(table string) bool {
	if r.kind != "" {
		return r.kind == table
	}
	return r.Table == table
}

func (r AuditRelation) contains(id int64) bool {
	return id == r.ID || slices.Contains(r.Descendants, id)
}

func (r AuditRelation) qualified(dialect string) string {
	quote := quoteIdent
	if dialect == "mssql" {
		quote = BracketQuote
	}
	return quote(r.Schema) + "." + quote(r.Table)
}

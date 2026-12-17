package auth_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/cleat-team/cleat/internal/tenantdrop"
)

// deletedAuditSQL renders Q5's tenant-scoped DELETE and the JSON projection
// consumed by compare-deleted. SQL Server's scratch table is session-local.
func deletedAuditSQL(dialect, schema string) (create, deleteRows, read, drop string) {
	if dialect == "postgres" {
		table := pgQuote(schema) + ".audit_events"
		return "", fmt.Sprintf(`DELETE FROM %s WHERE tenant_id = $1 RETURNING
 json_build_object('id', id, 'stream', stream, 'seq', seq, 'micros', (EXTRACT(EPOCH FROM timestamp) * 1000000)::bigint,
 'method', method, 'path', path, 'status_code', status_code, 'user_id', user_id, 'ip_address', ip_address,
 'user_agent', user_agent, 'duration_ms', duration_ms, 'metadata', metadata::text, 'prev_hash', prev_hash, 'row_hash', row_hash)`, table), "", ""
	}
	table := tenantdrop.BracketQuote(schema) + ".audit_events"
	const output = `deleted.id, deleted.stream, deleted.seq,
 DATEDIFF_BIG(MICROSECOND, CAST('1970-01-01T00:00:00+00:00' AS DATETIMEOFFSET), deleted.[timestamp]),
 deleted.method, deleted.path, deleted.status_code, deleted.user_id, deleted.ip_address, deleted.user_agent,
 deleted.duration_ms, deleted.metadata, deleted.prev_hash, deleted.row_hash`
	create = `CREATE TABLE #disposal_deleted (
 id uniqueidentifier, stream nvarchar(16), seq bigint, micros bigint,
 method nvarchar(max), path nvarchar(max), status_code int, user_id nvarchar(max), ip_address nvarchar(max),
 user_agent nvarchar(max), duration_ms int, metadata nvarchar(max), prev_hash char(64), row_hash char(64))`
	return create, fmt.Sprintf("DELETE FROM %s OUTPUT %s INTO #disposal_deleted WHERE tenant_id = @p1", table, output),
		`SELECT (SELECT d.* FOR JSON PATH, WITHOUT_ARRAY_WRAPPER, INCLUDE_NULL_VALUES) FROM #disposal_deleted AS d`,
		"DROP TABLE #disposal_deleted"
}

func pgQuote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// writeDeletedAuditRows drains JSON objects into the caller's private scratch file.
func writeDeletedAuditRows(rows *sql.Rows, dst io.Writer) error {
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(dst, line); err != nil {
			return err
		}
	}
	return rows.Err()
}

// deleteAuditRows executes Q5's projection on the transaction's session.
func deleteAuditRows(ctx context.Context, tx *sql.Tx, dialect string, rel tenantdrop.AuditRelation, tenant string, dst io.Writer) (err error) {
	create, deleteRows, read, drop := deletedAuditSQL(dialect, rel.Schema)
	consume := func(rows *sql.Rows) error { return writeDeletedAuditRows(rows, dst) }
	if dialect == "postgres" {
		return tenantdrop.RunBound(ctx, tx, dialect, rel, "RowExclusiveLock", deleteRows, consume, tenant)
	}
	if _, err := tx.ExecContext(ctx, create); err != nil {
		return err
	}
	defer func() {
		_, dropErr := tx.ExecContext(ctx, drop)
		err = errors.Join(err, dropErr)
	}()
	if err := tenantdrop.RunBound(ctx, tx, dialect, rel, "", deleteRows, nil, tenant); err != nil {
		return err
	}
	return tenantdrop.RunBound(ctx, tx, dialect, rel, "", read, consume)
}

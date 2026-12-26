package tenantdrop

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// AuditHead is a raw stream checkpoint, including the zero head.
type AuditHead struct {
	Schema, Stream string
	Seq            int64
	Hash           string
}

func auditHeadExistsSQL(table, streamParam string) string {
	return fmt.Sprintf("SELECT 1 FROM %s WITH (UPDLOCK, HOLDLOCK) WHERE tenant_id = @p1 AND stream = %s", table, streamParam)
}

// AuditHeadStatements renders the checked drop's writer-equivalent statements.
func AuditHeadStatements(dialect, schema string) (ensure, lock string) {
	table := (AuditRelation{Schema: schema, Table: auditHeads}).qualified(dialect)
	if dialect == "mssql" {
		return fmt.Sprintf(`IF NOT EXISTS (%s)
 INSERT INTO %s (tenant_id, seq, hash, stream) VALUES (@p1, 0, @p2, @p3)`, auditHeadExistsSQL(table, "@p3"), table),
			fmt.Sprintf(`SELECT seq, hash FROM %s WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1 AND stream = @p2`, table)
	}
	return fmt.Sprintf(`INSERT INTO %s (tenant_id, seq, hash, stream) VALUES ($1, 0, $2, $3), ($1, 0, $2, $4) ON CONFLICT (tenant_id, stream) DO NOTHING`, table),
		fmt.Sprintf(`SELECT stream, seq, hash FROM %s WHERE tenant_id = $1 AND stream IN ($2, $3) FOR UPDATE`, table)
}

// LockAuditHeads ensures and locks access and domain heads until the transaction ends.
func LockAuditHeads(ctx context.Context, tx *sql.Tx, dialect string, relations []AuditRelation, tenantID uuid.UUID, afterAccessLock func(string)) ([]AuditHead, error) {
	if dialect != "postgres" && dialect != "mssql" {
		return nil, fmt.Errorf("unsupported audit heads dialect %q", dialect)
	}
	var heads []AuditHead
	for _, rel := range relations {
		if !rel.is(auditHeads) {
			continue
		}
		ensure, lock := AuditHeadStatements(dialect, rel.Schema)
		zero := strings.Repeat("0", 64)
		tenant := tenantID.String()
		if dialect == "postgres" {
			if err := RunBound(ctx, tx, dialect, rel, "RowExclusiveLock", ensure, nil, tenant, zero, "access", "domain"); err != nil {
				return nil, fmt.Errorf("ensure the tenant's audit chain head in %s: %w", rel.Schema, err)
			}
			var read []AuditHead
			err := RunBound(ctx, tx, dialect, rel, "RowShareLock", lock, func(rows *sql.Rows) error {
				var err error
				read, err = scanAuditHeads(rows, rel, "access", "domain")
				return err
			}, tenant, "access", "domain")
			if err != nil {
				return nil, fmt.Errorf("lock the tenant's audit chain heads in %s: %w", rel.Schema, err)
			}
			heads = append(heads, read...)
			if afterAccessLock != nil {
				afterAccessLock(rel.Schema)
			}
			continue
		}

		for _, stream := range []string{"access", "domain"} {
			if _, err := tx.ExecContext(ctx, ensure, tenant, zero, stream); err != nil {
				return nil, fmt.Errorf("ensure the tenant's audit chain head in %s: %w", rel.Schema, err)
			}
			var read []AuditHead
			err := queryAudit(ctx, tx, lock, func(rows *sql.Rows) error {
				var err error
				read, err = scanAuditHeads(rows, rel, stream)
				return err
			}, tenant, stream)
			if err != nil {
				return nil, fmt.Errorf("lock the tenant's audit chain head in %s: %w", rel.Schema, err)
			}
			heads = append(heads, read...)
			if stream == "access" && afterAccessLock != nil {
				afterAccessLock(rel.Schema)
			}
		}
	}
	return heads, nil
}

func scanAuditHeads(rows *sql.Rows, rel AuditRelation, streams ...string) ([]AuditHead, error) {
	found := make(map[string]AuditHead, len(streams))
	for rows.Next() {
		head := AuditHead{Schema: rel.Schema, Stream: streams[0]}
		columns := []any{&head.Seq, &head.Hash}
		if len(streams) == 2 {
			columns = append([]any{&head.Stream}, columns...)
		}
		if err := rows.Scan(columns...); err != nil {
			return nil, err
		}
		if _, exists := found[head.Stream]; exists {
			return nil, &ErrAuditMoved{Phase: comparisonIdentity, Expected: rel, Stream: head.Stream}
		}
		found[head.Stream] = head
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var heads []AuditHead
	for _, stream := range streams {
		head, exists := found[stream]
		if !exists {
			return nil, &ErrAuditMoved{Phase: comparisonIdentity, Expected: rel, Stream: stream}
		}
		heads = append(heads, head)
	}
	if len(found) != len(heads) {
		return nil, &ErrAuditMoved{Phase: comparisonIdentity, Expected: rel}
	}
	return heads, nil
}

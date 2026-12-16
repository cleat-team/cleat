package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	mssql "github.com/microsoft/go-mssqldb"
)

func checkMSSQLSortableStateKeysDeploy(ctx context.Context, tx *sql.Tx) error {
	// Use the same unqualified tracking table as the SQL Server runner.
	var applied int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = N'46'`).Scan(&applied)
	var serverErr mssql.Error
	if errors.Is(err, sql.ErrNoRows) || (errors.As(err, &serverErr) && serverErr.Number == 208) {
		return ErrSortableStateKeysUnsupported
	}
	return err
}

func (s *MSSQLStore) workflowDefSortableStateKeys(ctx context.Context, name string, version int) ([]string, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var length sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT COL_LENGTH(N'dbo.workflow_defs', N'sortable_state_keys')`).Scan(&length)
	if err != nil || !length.Valid {
		return nil, err
	}
	keys, err := s.readSortableStateKeys(ctx, tx, name, version)
	if err != nil {
		return nil, err
	}
	return keys, tx.Commit()
}

func (s *MSSQLStore) readSortableStateKeys(ctx context.Context, tx *sql.Tx, name string, version int) ([]string, error) {
	var stored sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT sortable_state_keys FROM workflow_defs
		WHERE tenant_id = @p1 AND name = @p2 AND version = @p3`, s.tenantID, name, version).Scan(&stored)
	if err != nil {
		return nil, fmt.Errorf("read sortable state keys: %w", err)
	}
	return decodeMSSQLSortableStateKeys(stored)
}

func decodeMSSQLSortableStateKeys(stored sql.NullString) ([]string, error) {
	if !stored.Valid {
		return nil, nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(stored.String), &keys); err != nil {
		return nil, fmt.Errorf("decode sortable state keys: %w", err)
	}
	if keys == nil {
		return nil, errors.New("decode sortable state keys: expected a JSON array")
	}
	return CanonicalSortableStateKeys(keys)
}

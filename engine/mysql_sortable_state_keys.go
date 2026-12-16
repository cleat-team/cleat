package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/go-sql-driver/mysql"
)

func checkMySQLSortableStateKeysDeploy(ctx context.Context, tx *sql.Tx) error {
	var applied bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = '29')`).Scan(&applied)
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 {
		return ErrSortableStateKeysUnsupported
	}
	if err != nil {
		return err
	}
	if !applied {
		return ErrSortableStateKeysUnsupported
	}
	return nil
}

func decodeMySQLSortableStateKeys(raw []byte) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	var keys []string
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil, fmt.Errorf("decode sortable_state_keys: %w", err)
	}
	return keys, nil
}

func (s *MySQLStore) checkStoredSortableStateKeys(ctx context.Context, tx *sql.Tx, def *WorkflowDef, keys []string) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT sortable_state_keys FROM workflow_defs
		WHERE tenant_id = ? AND name = ? AND version = ? FOR UPDATE`, s.tenantID, def.Name, def.Version).Scan(&raw); err != nil {
		return err
	}
	stored, err := decodeMySQLSortableStateKeys(raw)
	if err != nil {
		return err
	}
	return checkSortableStateKeysVersion(def.Name, def.Version, stored, keys)
}

func (s *MySQLStore) workflowDefSortableStateKeys(ctx context.Context, name string, version int) ([]string, error) {
	var present bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?
		  AND COLUMN_NAME = 'sortable_state_keys')`, "workflow_defs").Scan(&present)
	if err != nil || !present {
		return nil, err
	}
	var raw []byte
	if err := s.db.QueryRowContext(ctx, `SELECT sortable_state_keys FROM workflow_defs
		WHERE tenant_id = ? AND name = ? AND version = ?`, s.tenantID, name, version).Scan(&raw); err != nil {
		return nil, err
	}
	keys, err := decodeMySQLSortableStateKeys(raw)
	slices.Sort(keys)
	return keys, err
}

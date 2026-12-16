package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/lib/pq"
)

var (
	ErrSortableStateKeysInvalid     = errors.New("invalid sortable_state_keys")
	ErrSortableStateKeysUnsupported = errors.New("sortable_state_keys requires a supported database migration")
	ErrSortableStateKeysIsolation   = errors.New("non-empty sortable_state_keys requires default_transaction_isolation of read committed or lower")
	ErrSortableStateKeysImmutable   = errors.New("sortable_state_keys is immutable for a workflow version")
)

var sortableStateKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,64}$`)

// CanonicalSortableStateKeys validates a declaration and returns a sorted copy.
// A nil declaration represents omission.
func CanonicalSortableStateKeys(keys []string) ([]string, error) {
	if len(keys) > 8 {
		return nil, fmt.Errorf("%w: at most eight keys are allowed", ErrSortableStateKeysInvalid)
	}
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	for i, key := range sorted {
		if !sortableStateKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("%w: key %q must contain 1 to 64 ASCII letters, digits, dots, underscores or hyphens", ErrSortableStateKeysInvalid, key)
		}
		if i > 0 && sorted[i-1] == key {
			return nil, fmt.Errorf("%w: duplicate key %q", ErrSortableStateKeysInvalid, key)
		}
	}
	return sorted, nil
}

// WorkflowDefSortableStateKeys returns the stored declaration for deploy replies
// and deduplication. Stores without the projection feature have an empty set.
func WorkflowDefSortableStateKeys(ctx context.Context, store WorkflowStore, name string, version int) ([]string, error) {
	if reader, ok := store.(interface {
		workflowDefSortableStateKeys(context.Context, string, int) ([]string, error)
	}); ok {
		keys, err := reader.workflowDefSortableStateKeys(ctx, name, version)
		if keys != nil || err != nil {
			return keys, err
		}
	}
	return []string{}, nil
}

func (s *ShardedStore) workflowDefSortableStateKeys(ctx context.Context, name string, version int) ([]string, error) {
	shard := s.getShard(name)
	if shard == nil {
		return nil, fmt.Errorf("read sortable state keys: no shard available")
	}
	return WorkflowDefSortableStateKeys(ctx, shard.Store, name, version)
}

func (s *PostgresStore) workflowDefSortableStateKeys(ctx context.Context, name string, version int) ([]string, error) {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Check the column independently of the admission gate so replies can echo
	// an existing declaration even if its migration record has been removed.
	var present bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid = 'workflow_defs'::regclass
		AND attname = 'sortable_state_keys' AND NOT attisdropped)`).Scan(&present)
	if err != nil || !present {
		return nil, err
	}
	var keys []string
	err = tx.QueryRowContext(ctx, `SELECT sortable_state_keys FROM workflow_defs
		WHERE tenant_id = $1 AND name = $2 AND version = $3`, s.tenantID, name, version).Scan(pq.Array(&keys))
	if err != nil {
		return nil, err
	}
	slices.Sort(keys)
	return keys, tx.Commit()
}

// CheckSortableStateKeysDeploy verifies admission before the CLI considers an
// unchanged binary. DeployWorkflowDef repeats the check inside its write.
func CheckSortableStateKeysDeploy(ctx context.Context, store WorkflowStore, keys []string) error {
	if keys == nil {
		return nil
	}
	if mysql, ok := store.(*MySQLStore); ok {
		tx, err := mysql.beginTxReadCommitted(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		return checkMySQLSortableStateKeysDeploy(ctx, tx)
	}
	if ms, ok := store.(*MSSQLStore); ok {
		tx, err := ms.beginTxWithContext(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		return checkMSSQLSortableStateKeysDeploy(ctx, tx)
	}
	pg, ok := store.(*PostgresStore)
	if !ok {
		return ErrSortableStateKeysUnsupported
	}
	tx, err := pg.beginTxWithRLS(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return checkPostgresSortableStateKeysDeploy(ctx, tx, keys)
}

func checkPostgresSortableStateKeysDeploy(ctx context.Context, tx *sql.Tx, keys []string) error {
	// Resolve the same workflow_defs table the deploy will write. The first
	// schema on search_path may exist without containing the workflow tables.
	var schema string
	err := tx.QueryRowContext(ctx, `SELECT n.nspname
		FROM pg_catalog.pg_class AS c
		JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
		WHERE c.oid = pg_catalog.to_regclass('workflow_defs')`).Scan(&schema)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSortableStateKeysUnsupported
	}
	if err != nil {
		return err
	}
	var applied bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM `+pq.QuoteIdentifier(schema)+`.schema_migrations WHERE version = '31')`).Scan(&applied)
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
		return ErrSortableStateKeysUnsupported
	}
	if err != nil {
		return err
	}
	if !applied {
		return ErrSortableStateKeysUnsupported
	}
	if len(keys) == 0 {
		return nil
	}
	var isolation string
	if err := tx.QueryRowContext(ctx, `SHOW default_transaction_isolation`).Scan(&isolation); err != nil {
		return err
	}
	if isolation == "repeatable read" || isolation == "serializable" {
		return ErrSortableStateKeysIsolation
	}
	return nil
}

func (s *PostgresStore) checkStoredSortableStateKeys(ctx context.Context, tx *sql.Tx, def *WorkflowDef, keys []string) error {
	var stored []string
	err := tx.QueryRowContext(ctx, `SELECT sortable_state_keys FROM workflow_defs
		WHERE tenant_id = $1 AND name = $2 AND version = $3 FOR UPDATE`, s.tenantID, def.Name, def.Version).Scan(pq.Array(&stored))
	if err != nil {
		return err
	}
	return checkSortableStateKeysVersion(def.Name, def.Version, stored, keys)
}

func checkSortableStateKeysVersion(name string, version int, stored, keys []string) error {
	slices.Sort(stored)
	if !slices.Equal(stored, keys) {
		return fmt.Errorf("%w: %s v%d declares %v", ErrSortableStateKeysImmutable, name, version, stored)
	}
	return nil
}

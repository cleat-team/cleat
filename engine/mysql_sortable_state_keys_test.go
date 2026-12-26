package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/migration"
	"github.com/go-sql-driver/mysql"
)

func TestMySQLSortableStateDeclaration(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 0)
	ctx := context.Background()
	def := WorkflowDef{Name: "sort-declaration", Version: 1, WASMBytes: []byte{1},
		SortableStateKeys: []string{"rank", "A"}}
	if err := store.DeployWorkflowDef(ctx, &def); err != nil {
		t.Fatal(err)
	}
	for _, keys := range [][]string{{"A", "rank"}, nil, {}, {"Rank", "A"}} {
		def.SortableStateKeys = keys
		err := store.DeployWorkflowDef(ctx, &def)
		if keys == nil || slices.Equal(keys, []string{"A", "rank"}) {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, ErrSortableStateKeysImmutable) {
			t.Fatalf("changing declaration to %v: %v", keys, err)
		}
	}
	got, err := WorkflowDefSortableStateKeys(ctx, store, def.Name, 1)
	if err != nil || !slices.Equal(got, []string{"A", "rank"}) {
		t.Fatalf("stored declaration %v: %v", got, err)
	}
	def.Version = 2
	def.SortableStateKeys = []string{}
	if err := store.DeployWorkflowDef(ctx, &def); err != nil {
		t.Fatal(err)
	}
	def.SortableStateKeys = []string{"rank"}
	if err := store.DeployWorkflowDef(ctx, &def); !errors.Is(err, ErrSortableStateKeysImmutable) {
		t.Fatalf("adding keys to an existing empty declaration: %v", err)
	}
	for _, tc := range []struct {
		version int
		value   any
	}{{1, `["A","Rank"]`}, {1, `["A","rank "]`}, {1, nil}, {2, `["rank"]`}, {2, `[]`}} {
		_, err := db.Exec(`UPDATE workflow_defs SET sortable_state_keys = ? WHERE name = ? AND version = ?`, tc.value, def.Name, tc.version)
		var e *mysql.MySQLError
		if !errors.As(err, &e) || string(e.SQLState[:]) != "45000" || e.Message != ErrSortableStateKeysImmutable.Error() {
			t.Fatalf("direct declaration change %+v: %v", tc, err)
		}
	}
	if _, err := db.Exec(`UPDATE workflow_defs SET sortable_state_keys = sortable_state_keys WHERE name = ?`, def.Name); err != nil {
		t.Fatal(err)
	}
	var exact, folded bool
	if err := db.QueryRow(`SELECT (CONVERT(? USING ascii) COLLATE ascii_bin) MEMBER OF (sortable_state_keys),
		(CONVERT(? USING ascii) COLLATE ascii_bin) MEMBER OF (sortable_state_keys)
		FROM workflow_defs WHERE tenant_id = ? AND name = ? AND version = 1`,
		"rank", "Rank", DefaultTenantUUID, def.Name).Scan(&exact, &folded); err != nil || !exact || folded {
		t.Fatalf("membership rank=%t Rank=%t: %v", exact, folded, err)
	}
}

func TestMySQLSortableStateMigrationResume(t *testing.T) {
	db, store, _ := mysqlChangeFeedDB(t, 28)
	ctx := context.Background()
	// The current upsert also uses the independent memory column. Keep the
	// sortable-state migration pending while exercising its legacy SQL arm.
	replayWorkflowMaxMemoryDDL(t, db, migration.DialectMySQL)
	def := WorkflowDef{Name: "sort-pending", Version: 1, WASMBytes: []byte{1}}
	if err := store.DeployWorkflowDef(ctx, &def); err != nil {
		t.Fatalf("legacy upsert: %v", err)
	}
	def.Version = 2
	def.SortableStateKeys = []string{"rank"}
	checkRefused := func() {
		t.Helper()
		if err := store.DeployWorkflowDef(ctx, &def); !errors.Is(err, ErrSortableStateKeysUnsupported) {
			t.Fatalf("stated deploy before migration record: %v", err)
		}
	}
	checkRefused()
	if _, err := db.Exec(`RENAME TABLE schema_migrations TO sort_migration_records`); err != nil {
		t.Fatal(err)
	}
	checkRefused()
	if _, err := db.Exec(`RENAME TABLE sort_migration_records TO schema_migrations`); err != nil {
		t.Fatal(err)
	}

	const file = "029_a_declared_state_key_is_projected.sql"
	raw, err := os.ReadFile(filepath.Join("..", "migrations", "mysql", file))
	if err != nil {
		t.Fatal(err)
	}
	prefix, _, found := strings.Cut(string(raw), "CREATE TRIGGER workflow_instances_state_sort_au")
	if !found {
		t.Fatal("missing final trigger")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "mysql"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "mysql", file), []byte(prefix+"CREATE TRIGGER interrupted_install ;;\nDELIMITER ;\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var mysqlErr *mysql.MySQLError
	err = migration.NewRunner(db, migration.DialectMySQL, root).Run(ctx)
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1064 {
		t.Fatalf("interrupted migration: %v", err)
	}
	var version string
	err = db.QueryRow(`SELECT version FROM schema_migrations WHERE version = '29'`).Scan(&version)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("interrupted migration recorded %q: %v", version, err)
	}
	if err := db.QueryRow(`SELECT COLUMN_NAME FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE()
		AND TABLE_NAME = 'workflow_defs' AND COLUMN_NAME = 'sortable_state_keys'`).Scan(new(string)); err != nil {
		t.Fatalf("prefix failed to install the column: %v", err)
	}
	checkRefused()

	runner := migration.NewRunner(db, migration.DialectMySQL, "../migrations")
	for i := 0; i < 2; i++ {
		if err := runner.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueryRow(`SELECT version FROM schema_migrations WHERE version = '29'`).Scan(&version); err != nil || version != "29" {
		t.Fatalf("record after resuming = %q: %v", version, err)
	}
	var catalogCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM information_schema.TRIGGERS
		WHERE TRIGGER_SCHEMA = DATABASE() AND DEFINER = CURRENT_USER() AND (
			(TRIGGER_NAME = 'workflow_defs_sortable_state_keys_bu' AND EVENT_OBJECT_TABLE = 'workflow_defs'
			 AND ACTION_TIMING = 'BEFORE' AND EVENT_MANIPULATION = 'UPDATE') OR
			(TRIGGER_NAME = 'workflow_instances_state_sort_ai' AND EVENT_OBJECT_TABLE = 'workflow_instances'
			 AND ACTION_TIMING = 'AFTER' AND EVENT_MANIPULATION = 'INSERT') OR
			(TRIGGER_NAME = 'workflow_instances_state_sort_au' AND EVENT_OBJECT_TABLE = 'workflow_instances'
			 AND ACTION_TIMING = 'AFTER' AND EVENT_MANIPULATION = 'UPDATE'))`).Scan(&catalogCount); err != nil || catalogCount != 3 {
		t.Fatalf("matching catalog triggers = %d: %v", catalogCount, err)
	}
	var indexColumns string
	if err := db.QueryRow(`SELECT GROUP_CONCAT(COLUMN_NAME ORDER BY SEQ_IN_INDEX)
		FROM information_schema.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_state_sort'
		AND INDEX_NAME = 'ix_workflow_state_sort_order'`).Scan(&indexColumns); err != nil ||
		indexColumns != "tenant_id,state_key,sort_bytes,run_id" {
		t.Fatalf("projection index columns = %q: %v", indexColumns, err)
	}
	if err := store.DeployWorkflowDef(ctx, &def); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE schema_migrations RENAME COLUMN version TO saved_version`); err != nil {
		t.Fatal(err)
	}
	err = CheckSortableStateKeysDeploy(ctx, store, def.SortableStateKeys)
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1054 || errors.Is(err, ErrSortableStateKeysUnsupported) {
		t.Fatalf("expected genuine tracking-table query error: %v", err)
	}
	keys, err := WorkflowDefSortableStateKeys(ctx, store, def.Name, def.Version)
	if err != nil || !slices.Equal(keys, def.SortableStateKeys) {
		t.Fatalf("stored declaration independent of migration record: %v, %v", keys, err)
	}
}

var errSortableCommit = errors.New("injected sortable declaration commit failure")

type sortableCommitConnector struct{ driver.Connector }

func (c sortableCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sortableCommitConn{Conn: conn, ConnBeginTx: conn.(driver.ConnBeginTx)}, nil
}

type sortableCommitConn struct {
	driver.Conn
	driver.ConnBeginTx
}

func (c sortableCommitConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	tx, err := c.ConnBeginTx.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return sortableCommitTx{tx}, nil
}

type sortableCommitTx struct{ driver.Tx }

func (tx sortableCommitTx) Commit() error {
	return errors.Join(tx.Rollback(), errSortableCommit)
}

func TestMySQLSortableStateDeploymentIsAtomic(t *testing.T) {
	db, _, name := mysqlChangeFeedDB(t, 0)
	cfg, err := mysql.ParseDSN(os.Getenv("CLEAT_TEST_MYSQL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = name
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool := sql.OpenDB(sortableCommitConnector{connector})
	defer pool.Close()
	store := NewMySQLStore(pool)
	def := WorkflowDef{Name: "sort-atomic", Version: 1, WASMBytes: []byte{1}, SortableStateKeys: []string{"rank"}}
	if err := store.DeployWorkflowDef(context.Background(), &def); !errors.Is(err, errSortableCommit) {
		t.Fatalf("expected injected commit error, got %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_defs WHERE name = ?`, def.Name).Scan(&n); err != nil || n != 0 {
		t.Fatalf("definition count after failed commit = %d: %v", n, err)
	}
}

type sortableRaceConnector struct {
	driver.Connector
	arrived chan<- struct{}
	release <-chan struct{}
}

func (c sortableRaceConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return sortableRaceConn{Conn: conn, ConnBeginTx: conn.(driver.ConnBeginTx), arrived: c.arrived, release: c.release}, nil
}

type sortableRaceConn struct {
	driver.Conn
	driver.ConnBeginTx
	arrived chan<- struct{}
	release <-chan struct{}
}

func (c sortableRaceConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if strings.HasPrefix(query, "INSERT INTO workflow_defs") {
		c.arrived <- struct{}{}
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func TestMySQLSortableStateFirstDeployRace(t *testing.T) {
	db, _, name := mysqlChangeFeedDB(t, 0)
	cfg, err := mysql.ParseDSN(os.Getenv("CLEAT_TEST_MYSQL"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = name
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		t.Fatal(err)
	}
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	pool := sql.OpenDB(sortableRaceConnector{connector, arrived, release})
	defer pool.Close()
	store := NewMySQLStore(pool)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type result struct {
		key string
		err error
	}
	results := make(chan result, 2)
	const definition = "sort-first-race"
	for _, key := range []string{"first", "second"} {
		go func() {
			err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: definition, Version: 1,
				WASMBytes: []byte(key), SortableStateKeys: []string{key}})
			results <- result{key, err}
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case early := <-results:
			t.Fatalf("deploy %s returned before both upserts: %v", early.key, early.err)
		case <-ctx.Done():
			t.Fatal("timed out waiting for both replacement reads to miss")
		}
	}
	close(release)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrSortableStateKeysImmutable) {
		t.Fatalf("expected one successful deploy and one immutable conflict: %+v, %+v", winner, loser)
	}
	var artifact, declaration string
	if err := db.QueryRow(`SELECT wasm_bytes, JSON_UNQUOTE(JSON_EXTRACT(sortable_state_keys, '$[0]'))
		FROM workflow_defs WHERE name = ? AND version = 1`, definition).Scan(&artifact, &declaration); err != nil ||
		artifact != winner.key || declaration != winner.key {
		t.Fatalf("stored bytes=%q keys=%q, winner=%q: %v", artifact, declaration, winner.key, err)
	}
}

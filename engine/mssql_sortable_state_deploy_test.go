package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cleat-team/cleat/migration"
)

func TestMSSQLSortableStateUpgrade(t *testing.T) {
	db, _ := mssqlFeedScratchDB(t, "4647_upgrade")
	ctx := context.Background()
	store := NewMSSQLStore(db)
	def := &WorkflowDef{Name: "sortable", Version: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{}}
	checkGate := func() {
		t.Helper()
		if err := store.DeployWorkflowDef(ctx, def); !errors.Is(err, ErrSortableStateKeysUnsupported) {
			t.Fatalf("deploy without migration record = %v, want unsupported", err)
		}
		if err := CheckSortableStateKeysDeploy(ctx, store, def.SortableStateKeys); !errors.Is(err, ErrSortableStateKeysUnsupported) {
			t.Fatalf("preflight without migration record = %v, want unsupported", err)
		}
	}
	checkGate() // The tracking table does not exist yet.

	root := filepath.Dir(migrationsDir(t))
	dir := filepath.Join(root, "mssql")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, entry := range entries {
		name := entry.Name()
		n, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil || n > 45 || !strings.HasSuffix(name, ".sql") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		old["mssql/"+name] = &fstest.MapFile{Data: data}
	}
	if err := migration.NewRunner(db, migration.DialectMSSQL, "").WithFS(old).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var column, table, policy sql.NullInt64
	if err := db.QueryRowContext(ctx, `SELECT COL_LENGTH(N'dbo.workflow_defs', N'sortable_state_keys'),
		OBJECT_ID(N'dbo.workflow_state_sort'), OBJECT_ID(N'dbo.TenantFilter_WorkflowStateSort', N'SP')`).Scan(&column, &table, &policy); err != nil {
		t.Fatal(err)
	}
	if column.Valid || table.Valid || policy.Valid {
		t.Fatal("migration 046 is already installed")
	}
	verifyKeys := func(want []string) {
		t.Helper()
		keys, err := WorkflowDefSortableStateKeys(ctx, store, def.Name, def.Version)
		if err != nil || keys == nil || !slices.Equal(keys, want) {
			t.Fatalf("stored keys = %v, want %v: %v", keys, want, err)
		}
	}
	// The current upsert also uses the independent memory column. Keep the
	// sortable-state migration pending while exercising its legacy SQL arm.
	replayWorkflowMaxMemoryDDL(t, db, migration.DialectMSSQL)
	deployMSSQLState(t, store, 1, nil)
	verifyKeys(nil)
	checkGate()
	conn := mssqlFeedConn(t, db, DefaultTenantUUID)
	execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, query_state)
		VALUES (N'old', N'sortable', 1, @p1, N'{"rank":"old"}')`, DefaultTenantUUID)
	execMSSQLState(t, conn, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, status, completed_at)
		VALUES (N'expired', N'sortable', 1, @p1, N'done', DATEADD(day, -2, SYSUTCDATETIME()))`, DefaultTenantUUID)
	if n, err := store.DeleteCompletedWorkflows(ctx, time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("retention before migration 046 = %d, %v", n, err)
	}

	if err := migration.NewRunner(db, migration.DialectMSSQL, root).Run(ctx); err != nil {
		t.Fatal(err)
	}
	verifyKeys(nil)
	requireMSSQLProjection(t, conn, "old", nil)
	deployMSSQLState(t, store, 1, []string{})
	deployMSSQLState(t, store, 2, []string{"rank", "other"})
	def.Version = 2
	verifyKeys([]string{"other", "rank"})
	if err := CheckSortableStateKeysDeploy(ctx, store, []string{"rank"}); err != nil {
		t.Fatalf("recorded preflight: %v", err)
	}

	mssqlFeedExec(t, db, `DELETE FROM schema_migrations WHERE version = N'46'`)
	checkGate()
	deployMSSQLState(t, store, 2, nil)
	verifyKeys([]string{"other", "rank"})
}

func TestMSSQLSortableStateDeclarationImmutability(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_declarations")
	ctx := rig.ctx
	store := rig.storeFor(rig.tenantA)
	app := rig.appConn(rig.tenantA)
	deployMSSQLState(t, store, 1, []string{"rank", "other"})
	deployMSSQLState(t, store, 1, []string{"other", "rank"})
	deployMSSQLState(t, store, 1, nil)
	deployMSSQLState(t, store, 2, []string{})
	execMSSQLState(t, app, `INSERT INTO dbo.workflow_instances (id, def_name, def_version, tenant_id, query_state)
		VALUES (N'live', N'sortable', 1, @p1, N'{"rank":"kept"}')`, rig.tenantA)

	for _, keys := range [][]string{{}, {"rank"}, {"Rank", "other"}, {"other", "rank", "extra"}} {
		err := store.DeployWorkflowDef(ctx, &WorkflowDef{
			Name: "sortable", Version: 1, WASMBytes: []byte{1}, ReplaceUnderOpenRuns: true, SortableStateKeys: keys,
		})
		if !errors.Is(err, ErrSortableStateKeysImmutable) {
			t.Errorf("forced deployment changing set to %v: %v", keys, err)
		}
	}
	for _, declaration := range []any{nil, `["other","Rank"]`, `["other","rank","extra"]`, `["rank"]`, `["other","rank"] `} {
		_, err := app.ExecContext(ctx, `UPDATE dbo.workflow_defs SET sortable_state_keys = @p1 WHERE name = N'sortable' AND version = 1`, declaration)
		requireMSSQLStateError(t, err, 50052, "sortable_state_keys")
	}
	execMSSQLState(t, app, `UPDATE dbo.workflow_defs SET sortable_state_keys = sortable_state_keys WHERE name = N'sortable'`)
	_, err := app.ExecContext(ctx, `UPDATE dbo.workflow_defs SET sortable_state_keys = sortable_state_keys,
		version = version WHERE name = N'sortable'`)
	requireMSSQLStateError(t, err, 50052, "definition identity columns")
	_, err = app.ExecContext(ctx, `UPDATE dbo.workflow_defs
		SET sortable_state_keys = N'["other","rank"]', max_history_length = 99 WHERE name = N'sortable'`)
	requireMSSQLStateError(t, err, 50052, "sortable_state_keys")
	maxHistory, err := store.LoadWorkflowConfig(ctx, "sortable", 1)
	if err != nil || maxHistory != 0 {
		t.Fatalf("multi-row declaration update partially committed: max history = %v, err = %v", maxHistory, err)
	}
	_, err = app.ExecContext(ctx, `DELETE FROM dbo.workflow_defs WHERE name = N'sortable' AND version = 1`)
	requireMSSQLStateError(t, err, 547, "fk_instances_def")
	requireMSSQLProjection(t, app, "live", map[string][]byte{"rank": []byte("kept")})

	// A fault after the MERGE changes its readback so the store must roll back
	// the insert. A separately committed MERGE would leave the version behind.
	mssqlFeedExec(t, rig.admin, `DISABLE TRIGGER dbo.trg_workflow_defs_sortable_state_keys ON dbo.workflow_defs`)
	mssqlFeedExec(t, rig.admin, `CREATE TRIGGER dbo.sort_corrupt_readback ON dbo.workflow_defs AFTER INSERT AS
		BEGIN
		    SET NOCOUNT ON;
		    UPDATE d SET sortable_state_keys = N'["wrong"]'
		    FROM dbo.workflow_defs AS d JOIN inserted AS i
		      ON d.tenant_id = i.tenant_id AND d.name = i.name AND d.version = i.version
		    WHERE i.version = 3;
		END`)
	err = store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "sortable", Version: 3, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}})
	if !errors.Is(err, ErrSortableStateKeysImmutable) {
		t.Fatalf("corrupted readback deploy = %v", err)
	}
	versions, err := store.ListVersions(ctx, "sortable")
	if err != nil || !slices.Equal(versions, []int{2, 1}) {
		t.Fatalf("failed deploy left versions %v: %v", versions, err)
	}
}

func TestMSSQLSortableStateConflictingFirstDeploys(t *testing.T) {
	rig := mssqlFeedProducerRig(t, "4647_first_deploy", withRCSI())
	store := rig.storeFor(rig.tenantA)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, key := range []string{"left", "right"} {
		go func() {
			<-start
			results <- store.DeployWorkflowDef(rig.ctx, &WorkflowDef{
				Name: "sortable", Version: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{key},
			})
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrSortableStateKeysImmutable) {
		t.Fatalf("conflicting first deploys = %v, %v, want one success and one immutable refusal", first, second)
	}
}

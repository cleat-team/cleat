package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// A plain tenant drop is local to the unsharded worker's engine database A.
// A change that makes the drop reach former shard B turns this test red by
// counting B's unsettled run or by removing B's schedule or run.
func TestADropBesideAFormerShard(t *testing.T) {
	// Require explicit opt-in for two PostgreSQL databases. Jobs supplying
	// only another dialect should skip even if localhost has PostgreSQL.
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Skip("PostgreSQL DSN required for the two-database former shard fixture")
	}
	ctx := context.Background()
	ownerA := testutil.ScratchDatabase(t, testutil.DialectPostgres, "drop_shard_a")
	ownerB := testutil.ScratchDatabase(t, testutil.DialectPostgres, "drop_shard_b")
	var databaseA, databaseB string
	if err := ownerA.QueryRowContext(ctx, "SELECT current_database()").Scan(&databaseA); err != nil {
		t.Fatalf("read engine database A name: %v", err)
	}
	if err := ownerB.QueryRowContext(ctx, "SELECT current_database()").Scan(&databaseB); err != nil {
		t.Fatalf("read former shard B database name: %v", err)
	}
	if databaseA == databaseB {
		t.Fatalf("A and B must be distinct databases, both are %q", databaseA)
	}

	const (
		tenantName   = "former-shard-tenant"
		actor        = "former-shard-test"
		defName      = "former-shard-workflow"
		defVersion   = 1
		scheduleName = "P"
	)
	tenantID := uuid.New()
	runID := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	provisionRequest := auth.ProvisionRequest{
		TenantID: tenantID,
		Name:     tenantName,
		OrgName:  "former-shard-org",
		Creator:  actor,
	}
	provision, err := auth.NewTenantStore(ownerA).ProvisionTenant(ctx, provisionRequest)
	if err != nil {
		t.Fatalf("provision tenant on A: %v", err)
	}
	if provision.Outcome != auth.ProvisionCreated || provision.Tenant.ID != tenantID {
		t.Fatalf("provision on A returned %s for %s, want created for %s", provision.Outcome, provision.Tenant.ID, tenantID)
	}
	shards, err := NewShardedStore(
		[]ShardConfig{{Name: "B"}, {Name: "A"}},
		[]WorkflowStore{NewPostgresStore(ownerB), NewPostgresStore(ownerA)},
		make([]func() error, 2), // ScratchDatabase owns both pools.
	)
	if err != nil {
		t.Fatalf("model former sharded store over [B, A]: %v", err)
	}
	if got := shards.getShard(runID.String()).Config.Name; got != "B" {
		t.Fatalf("run %s routes to %s, want B", runID, got)
	}

	// Seed as the owner with hand SQL in the columns written by cleat/v0.7.1
	// (engine/db.go and engine/store_lifecycle.go). CreateSchedule fans out to
	// both databases. Only B gets the run. The released lease INSERT leaves
	// status at its ready default. Schedule and payload inputs here are
	// unsealed fixture bytes. The release seals them and this test never reads them.
	const insertSchedule = `
		INSERT INTO public.workflow_schedules
			(tenant_id, name, def_name, entry_point, cron_expression, input, disabled_at, next_run_at)
		VALUES ($1, $2, $3, 'run', '0 * * * *', $4, NULL, now() + interval '1 hour')`
	input := []byte("{}")
	seed := func(shard string, db *sql.DB, withRun bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("begin owner fixture on %s: %v", shard, err)
		}
		defer tx.Rollback()
		exec := func(row, stmt string, args ...any) {
			t.Helper()
			if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
				t.Fatalf("seed %s on %s: %v", row, shard, err)
			}
		}
		exec("definition", `INSERT INTO public.workflow_defs (tenant_id, name, version, wasm_bytes, abi_version)
			VALUES ($1, $2, $3, $4, 2)`, tenantID, defName, defVersion, []byte("fixture"))
		exec("schedule P", insertSchedule, tenantID, scheduleName, defName, input)
		if withRun {
			exec("instance", `INSERT INTO public.workflow_instances (id, tenant_id, parent_close_policy)
				VALUES ($1, $2, 'ABANDON')`, runID, tenantID)
			exec("lease", `INSERT INTO public.workflow_leases (id, tenant_id, task_queue, priority, next_wake_at)
				VALUES ($1, $2, 'default', 0, now() - interval '1 millisecond')`, runID, tenantID)
			exec("payload", `INSERT INTO public.workflow_payloads (id, tenant_id, input, def_name, def_version)
				VALUES ($1, $2, $3, $4, $5)`, runID, tenantID, input, defName, defVersion)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit owner fixture on %s: %v", shard, err)
		}
	}
	seed("A", ownerA, false)
	seed("B", ownerB, true)

	assertEnabledSchedule := func(stage string, db *sql.DB) {
		t.Helper()
		var enabled bool
		err := db.QueryRowContext(ctx, `SELECT disabled_at IS NULL FROM public.workflow_schedules
			WHERE tenant_id = $1 AND name = $2`, tenantID, scheduleName).Scan(&enabled)
		if err != nil {
			t.Fatalf("%s: read schedule %s: %v", stage, scheduleName, err)
		}
		if !enabled {
			t.Fatalf("%s: schedule %s is disabled", stage, scheduleName)
		}
	}
	assertFormerShardRows := func(stage string) {
		t.Helper()
		assertEnabledSchedule(stage, ownerB)
		var status, definition string
		var version int
		err := ownerB.QueryRowContext(ctx, `
			SELECT l.status, p.def_name, p.def_version
			FROM public.workflow_instances i
			JOIN public.workflow_leases l ON l.id = i.id AND l.tenant_id = i.tenant_id
			JOIN public.workflow_payloads p ON p.id = i.id AND p.tenant_id = i.tenant_id
			WHERE i.tenant_id = $1 AND i.id = $2`, tenantID, runID).Scan(&status, &definition, &version)
		if err != nil {
			t.Fatalf("%s: read run %s: %v", stage, runID, err)
		}
		if status != "ready" || definition != defName || version != defVersion {
			t.Fatalf("%s: run %s is %s with definition %s v%d, want ready with %s v%d",
				stage, runID, status, definition, version, defName, defVersion)
		}
	}
	assertFormerShardRows("PRECONDITION FAILED on B before drop")
	assertEnabledSchedule("PRECONDITION FAILED on A before drop", ownerA)
	for _, table := range []string{"admin.tenants", "admin.tenant_api_keys", "public.workflow_defs", "public.workflow_schedules"} {
		if countTenantRowsIn(t, ctx, ownerA, table, tenantID.String()) == 0 {
			t.Fatalf("PRECONDITION FAILED on A: %s has no tenant row before drop. A zero count afterwards would prove nothing for that table", table)
		}
	}

	runtimeA := openFormerShardDropRuntime(t, ctx, databaseA)
	store := auth.NewTenantStore(runtimeA)
	if err := store.SetTenantSuspended(ctx, tenantID, true); err != nil {
		t.Fatalf("suspend tenant on A as cleat_app: %v", err)
	}
	dropped, err := store.DropTenant(ctx, auth.DropRequest{TenantID: tenantID, DroppedBy: actor, Schema: "public"})
	var refused *auth.DropRefusedError
	if errors.As(err, &refused) && refused.Reason == auth.DropRefusedUnsettledRuns {
		t.Fatalf("drop on A refused for %d unsettled run(s); B's run must be outside its count", refused.Unsettled)
	}
	if err != nil {
		t.Fatalf("drop tenant on A as cleat_app: %v", err)
	}
	if dropped.AlreadyDropped || dropped.Tombstone.TenantID != tenantID {
		t.Fatalf("drop on A returned tombstone for %s (already dropped: %t), want fresh tombstone for %s",
			dropped.Tombstone.TenantID, dropped.AlreadyDropped, tenantID)
	}

	var surviving []string
	for _, table := range tenantOwnedTables(t, ctx, ownerA) {
		if count := countTenantRowsIn(t, ctx, ownerA, table, tenantID.String()); count != 0 {
			surviving = append(surviving, fmt.Sprintf("%s (%d rows)", table, count))
		}
	}
	if len(surviving) > 0 {
		t.Fatalf("after drop on A, tenant %s has surviving rows in %v", tenantID, surviving)
	}
	var tombstoneName, droppedBy string
	err = ownerA.QueryRowContext(ctx, `SELECT name, dropped_by FROM admin.tenant_tombstones
		WHERE dropped_tenant_id = $1`, tenantID).Scan(&tombstoneName, &droppedBy)
	if err != nil {
		t.Fatalf("read tombstone on A after drop for %s: %v", tenantID, err)
	}
	if tombstoneName != tenantName || droppedBy != actor {
		t.Fatalf("tombstone on A for %s has name %q and actor %q, want %q and %q",
			tenantID, tombstoneName, droppedBy, tenantName, actor)
	}
	assertFormerShardRows("B after drop on A")
}

func openFormerShardDropRuntime(t *testing.T, ctx context.Context, database string) *sql.DB {
	t.Helper()
	config, err := pq.NewConfig(testutil.PostgresTestDSN())
	if err != nil {
		t.Fatal("parse PostgreSQL test DSN for runtime pool")
	}
	// OpenPostgresRLSTestDB uses cleat_rls_test_role, which lacks EXECUTE on
	// admin.drop_tenant. Set cleat_app at startup on every connection here.
	// session_user remains the DSN login. Privilege and RLS checks use current_user.
	config.Database = database
	config.Options = strings.TrimSpace(config.Options + " -c role=cleat_app")
	connector, err := pq.NewConnectorConfig(config)
	if err != nil {
		t.Fatal("configure PostgreSQL runtime pool")
	}
	db := sql.OpenDB(connector)
	t.Cleanup(func() { db.Close() })
	var currentDB, role string
	var superuser, bypassRLS bool
	err = db.QueryRowContext(ctx, `SELECT current_database(), current_user, rolsuper, rolbypassrls
		FROM pg_roles WHERE rolname = current_user`).Scan(&currentDB, &role, &superuser, &bypassRLS)
	if err != nil {
		t.Fatalf("read runtime database and role for %s: %v", database, err)
	}
	if currentDB != database || role != "cleat_app" || superuser || bypassRLS {
		t.Fatalf("runtime pool uses database %q role %q (superuser=%t, bypass RLS=%t), want %q as cleat_app with RLS",
			currentDB, role, superuser, bypassRLS, database)
	}
	return db
}

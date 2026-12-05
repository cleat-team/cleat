package engine

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// TestTheTenantPolicyBoundsRowIsSeededWithNoBounds is (g), the seed half,
// measured through the READER on every dialect: the row is seeded
// `writes_only` with six NULL retention bounds, and it exists exactly once.
//
// A per-dialect test rather than PostgreSQL-only, because GetTenantPolicyBounds
// is new code on MySQL and SQL Server too: a wrong level, a wrong column order
// or a mis-scanned bit/tinyint(1) would otherwise be invisible on two dialects.
func TestTheTenantPolicyBoundsRowIsSeededWithNoBounds(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()

			reader, ok := store.(TenantPolicyBoundsReader)
			if !ok {
				t.Fatalf("%T does not implement TenantPolicyBoundsReader", store)
			}
			got, err := reader.GetTenantPolicyBounds(ctx)
			if err != nil {
				t.Fatalf("reading the seeded bounds row: %v", err)
			}
			if got != policyBoundsWantUnset {
				t.Fatalf("the seeded bounds read %+v, want %+v.\n\n"+
					"Seeding the read floor 'all' would make every tenant resolve to 'all' "+
					"and the tenant's own setting inert (design section 5.2).", got, policyBoundsWantUnset)
			}

			// "Exists exactly once", asserted rather than inferred from the two
			// refusals in test (d).
			db := tenantPolicyStoreDB(t, store)
			var n int
			if err := db.QueryRowContext(ctx,
				`SELECT count(*) FROM `+tenantPolicyBoundsTable(store)).Scan(&n); err != nil {
				t.Fatalf("counting the bounds rows: %v", err)
			}
			if n != 1 {
				t.Fatalf("tenant_policy_bounds holds %d rows, want exactly 1", n)
			}
		})
	}
}

// TestTheTenantPolicyBoundsRefuseAnAbsentRow pins the "no live flag fallback"
// decision: an absent bounds row is an error, not a zero value.
//
// Its own bootstrapScratchDB, because it DELETES the seeded row. Deleting from
// the shared test database would leave every later test in the package with no
// bounds row and no repair -- the migration is recorded and never re-seeds. A
// scratch database rebuilds the seed on every run.
func TestTheTenantPolicyBoundsRefuseAnAbsentRow(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_tenant_policy_bounds_absent_test")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `DELETE FROM tenant_policy_bounds`); err != nil {
		t.Fatalf("removing the bounds row: %v", err)
	}
	store := NewPostgresStore(db)
	_, err := store.GetTenantPolicyBounds(ctx)
	if err == nil {
		t.Fatalf("an absent bounds row read as a zero value; it must be an error.\n\n" +
			"The migration seeds exactly one row, so no row means a partially-migrated " +
			"deployment, and the design's 'no live flag fallback' says to fail toward " +
			"recording rather than silently widening.")
	}
	if !errors.Is(err, errNoTenantPolicyBoundsRow) {
		t.Fatalf("an absent bounds row returned %v, want errNoTenantPolicyBoundsRow", err)
	}
}

// TestTheApplicationRoleCannotWriteTheTenantPolicyBounds is (g), the privilege
// half, on PostgreSQL.
//
// The table is the unit, not the setter: cleat_app may READ the bounds and may
// not INSERT/UPDATE/DELETE them, and the operator's setter (which cleat_app may
// execute, exactly as it may execute change_feed_set_retention) is the only
// write path. The alternative reading -- cleat_app may not execute the setter
// either -- needs a separate operator role, which this repo does not have; it
// is recorded as a deviation in the PR body so a reviewer can overrule it.
func TestTheApplicationRoleCannotWriteTheTenantPolicyBounds(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_tenant_policy_bounds_privilege_test")

	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("reading current_schema: %v", err)
	}

	// The premise: the role exists and can read the table at all. Without this
	// every refusal below could be a permission error on the wrong object.
	var canSelect bool
	if err := db.QueryRow(
		`SELECT has_table_privilege('cleat_app', 'tenant_policy_bounds', 'SELECT')`).Scan(&canSelect); err != nil {
		t.Fatalf("has_table_privilege SELECT: %v", err)
	}
	if !canSelect {
		t.Fatalf("cleat_app cannot SELECT tenant_policy_bounds, so the refusals below would prove nothing")
	}

	// One transaction PER statement: a 42501 aborts the transaction, so three
	// statements in one would report 25P02 on the second and third regardless
	// of their privilege.
	refused := []struct{ what, sql string }{
		{"updating", `UPDATE tenant_policy_bounds SET audit_read_floor = 'all'`},
		{"inserting into", `INSERT INTO tenant_policy_bounds (id) VALUES (false)`},
		{"deleting from", `DELETE FROM tenant_policy_bounds`},
	}
	for _, c := range refused {
		c := c
		asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
			if _, err := tx.Exec(c.sql); sqlState(err) != "42501" {
				t.Errorf("cleat_app %s the bounds: err = %v, want 42501", c.what, err)
			}
		})
	}

	// PUBLIC may not execute the setter; cleat_app may.
	const signature = `admin.tenant_policy_set_bounds(text, text, integer, integer, integer, integer, integer, integer)`
	var publicCanExec bool
	if err := db.QueryRow(`SELECT has_function_privilege('public', $1, 'EXECUTE')`, signature).Scan(&publicCanExec); err != nil {
		t.Fatalf("has_function_privilege on the setter: %v", err)
	}
	if publicCanExec {
		t.Errorf("PUBLIC can execute %s; the setter is an operator action", signature)
	}
	asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
		if _, err := tx.Exec(`SELECT admin.tenant_policy_set_bounds($1, 'writes_only', NULL, NULL, NULL, NULL, NULL, NULL)`, schema); err != nil {
			t.Errorf("cleat_app cannot call the operator's setter: %v.\n\n"+
				"The table is what the application role may not write; the setter is the "+
				"one write path, and this repo has no separate operator role.", err)
		}
	})
}

// TestTheApplicationRoleCannotWriteTheTenantPolicyBoundsOnSQLServer is (g)'s
// SQL Server half. It reads the catalog rather than attempting the write: the
// application principal is a ROLE (cleat_app_role), not a database user, so
// EXECUTE AS USER cannot impersonate it. sys.database_permissions is the
// authoritative record of the DENY, and the PostgreSQL half proves the same
// intent by attempting the write.
func TestTheApplicationRoleCannotWriteTheTenantPolicyBoundsOnSQLServer(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectMSSQL)
	t.Cleanup(func() { db.Close() })
	testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)

	for priv, want := range map[string]string{"SELECT": "GRANT", "INSERT": "DENY", "UPDATE": "DENY", "DELETE": "DENY"} {
		var state string
		err := db.QueryRow(`
			SELECT state_desc FROM sys.database_permissions
			WHERE class = 1 AND major_id = OBJECT_ID(N'dbo.tenant_policy_bounds')
			  AND grantee_principal_id = DATABASE_PRINCIPAL_ID(N'cleat_app_role')
			  AND permission_name = @p1`, priv).Scan(&state)
		if err != nil || state != want {
			t.Errorf("cleat_app_role %s on dbo.tenant_policy_bounds: state %q err %v, want %s", priv, state, err, want)
		}
	}
}

// TestADroppedTenantTakesItsTenantPolicyAndLeavesTheBounds is (h): dropping a
// tenant removes its tenant_settings row (and with it the policy values) and
// leaves the database-wide bounds row alone.
//
// internal/tenantdrop/ needs no change: every list there keys on a tenant_id
// column, and tenant_policy_bounds has none. This test is what measures that
// claim rather than reading it.
//
// Its own bootstrapScratchDB so the mutant can rebuild the schema.
func TestADroppedTenantTakesItsTenantPolicyAndLeavesTheBounds(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_tenant_drop_policy_test")
	ctx := context.Background()
	store := NewPostgresStore(db)

	const tenant = "cccccccc-0000-0000-0000-00000000000c"
	if _, err := db.ExecContext(ctx,
		`INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, 'drop-policy', 'drop-policy')`,
		tenant); err != nil {
		t.Fatalf("seeding the tenant: %v", err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO tenant_settings (tenant_id, audit_read_logging, retention_events_days)
		VALUES ($1, 'writes_only', 30)`, tenant); err != nil {
		t.Fatalf("seeding the policy row: %v", err)
	}

	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("reading current_schema: %v", err)
	}
	if _, err := db.ExecContext(ctx, `SELECT admin.drop_tenant($1, $2)`, tenant, schema); err != nil {
		t.Fatalf("dropping the tenant: %v", err)
	}

	var settings int
	if err := db.QueryRowContext(ctx,
		`SELECT count(*) FROM tenant_settings WHERE tenant_id = $1`, tenant).Scan(&settings); err != nil {
		t.Fatalf("counting the dropped tenant's settings: %v", err)
	}
	if settings != 0 {
		t.Fatalf("the dropped tenant still has %d tenant_settings row(s)", settings)
	}
	var bounds int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM tenant_policy_bounds`).Scan(&bounds); err != nil {
		t.Fatalf("counting the bounds rows: %v", err)
	}
	if bounds != 1 {
		t.Fatalf("after a tenant drop tenant_policy_bounds holds %d rows, want exactly 1", bounds)
	}
	if _, err := store.GetTenantPolicyBounds(ctx); err != nil {
		t.Fatalf("dropping a tenant removed or broke the database-wide bounds row: %v", err)
	}
}

// --- ShardedStore ---

// tenantPolicyStubShard is a shard store that answers the policy interfaces.
// It uses no DSN, so the sharded tests neither skip nor need a ledger line.
type tenantPolicyStubShard struct {
	stubWorkflowStore
	name     string
	policy   TenantPolicy
	rev      TenantPolicyRevision
	writeErr error
}

func (s *tenantPolicyStubShard) GetTenantPolicy(context.Context) (TenantPolicy, error) {
	return s.policy, nil
}

func (s *tenantPolicyStubShard) ReadTenantPolicyForUpdate(context.Context) (TenantPolicy, TenantPolicyRevision, error) {
	return s.policy, s.rev, nil
}

func (s *tenantPolicyStubShard) WriteTenantPolicy(_ context.Context, p TenantPolicy, rev TenantPolicyRevision) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.policy = p
	s.rev = TenantPolicyRevision{UpdatedAt: time.Now(), Existed: true}
	return nil
}

func twoTenantPolicyShards() (*ShardedStore, *tenantPolicyStubShard, *tenantPolicyStubShard) {
	a := &tenantPolicyStubShard{name: "shard-a"}
	b := &tenantPolicyStubShard{name: "shard-b"}
	ss, err := NewShardedStore(
		[]ShardConfig{{Name: "shard-a"}, {Name: "shard-b"}},
		[]WorkflowStore{a, b},
		[]func() error{func() error { return nil }, func() error { return nil }},
	)
	if err != nil {
		panic(err)
	}
	return ss, a, b
}

// TestAShardedStoreRoundTripsATenantPolicy is (a) on ShardedStore. It reads
// EACH SHARD DIRECTLY after the write: an assertion through ShardedStore would
// pass with a writer that landed only on shard 0.
func TestAShardedStoreRoundTripsATenantPolicy(t *testing.T) {
	ss, a, b := twoTenantPolicyShards()
	ctx := context.Background()

	writer, reader := policyWriterReader(t, ss)
	_, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
	if err != nil {
		t.Fatalf("read for update: %v", err)
	}
	if rev.Shards == nil || len(rev.Shards) != 2 {
		t.Fatalf("revision carries %d shard revision(s), want 2", len(rev.Shards))
	}
	want := TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Days: 30}}
	if err := writer.WriteTenantPolicy(ctx, want, rev); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got, err := reader.GetTenantPolicy(ctx); err != nil || got != want {
		t.Fatalf("read through ShardedStore = %+v (err %v), want %+v", got, err, want)
	}
	// The assertion that catches a shard-0-only writer.
	if a.policy != want {
		t.Errorf("shard-a holds %+v, want %+v", a.policy, want)
	}
	if b.policy != want {
		t.Errorf("shard-b holds %+v, want %+v -- a writer that lands on one shard leaves the read (which takes the first non-zero) disagreeing with the rest", b.policy, want)
	}
}

// TestAShardedTenantPolicyWriteNamesTheShardThatFailed is (i): a partial
// failure stops, names what was written and what failed, and leaves the earlier
// shards holding the new value.
func TestAShardedTenantPolicyWriteNamesTheShardThatFailed(t *testing.T) {
	ss, a, b := twoTenantPolicyShards()
	ctx := context.Background()
	writer, _ := policyWriterReader(t, ss)

	_, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
	if err != nil {
		t.Fatalf("read for update: %v", err)
	}
	b.writeErr = errors.New("shard-b is unreachable")

	want := TenantPolicy{ReadLogging: ReadLoggingWritesOnly}
	err = writer.WriteTenantPolicy(ctx, want, rev)
	var partial *TenantPolicyShardWriteError
	if !errors.As(err, &partial) {
		t.Fatalf("write returned %v, want *TenantPolicyShardWriteError", err)
	}
	if partial.Failed != "shard-b" {
		t.Errorf("Failed = %q, want shard-b", partial.Failed)
	}
	if len(partial.Written) != 1 || partial.Written[0] != "shard-a" {
		t.Errorf("Written = %v, want [shard-a]", partial.Written)
	}
	if a.policy != want {
		t.Errorf("shard-a holds %+v, want %+v: the shards before the failure keep the new value", a.policy, want)
	}
	if b.policy != (TenantPolicy{}) {
		t.Errorf("shard-b holds %+v, want the old (zero) value", b.policy)
	}
	if !errors.Is(err, b.writeErr) || !errors.Is(err, partial.Err) {
		t.Errorf("the shard error is not unwrappable: %v", err)
	}
}

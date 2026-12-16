package auditlog

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/internal/tenantdrop"
	droptest "github.com/cleat-team/cleat/internal/tenantdrop/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
	mssql "github.com/microsoft/go-mssqldb"
)

func TestCheckedDropAuditPrimitives(t *testing.T) {
	for _, d := range chainDialects {
		if d.dialect == plugin.DialectMySQL {
			continue
		}
		t.Run(d.name, func(t *testing.T) {
			e := newChainEnv(t, d)
			runtime := dropRuntimeDB(t, e)
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			tenant := uuid.New()
			if d.dialect == plugin.DialectPostgres {
				probePostgresAuditIdentity(t, ctx, e.owner, runtime, tenant)
			} else {
				probeMSSQLAuditPin(t, ctx, e.owner, runtime, tenant)
			}
			probeAuditWriter(t, ctx, e, runtime, tenant)
			probeMissingAuditHead(t, ctx, e, runtime)
		})
	}
}

func dropRuntimeDB(t *testing.T, e *chainEnv) *sql.DB {
	t.Helper()
	if e.d.dialect == plugin.DialectPostgres {
		db := testutil.OpenPostgresRLSTestDB(t, e.owner)
		mustAuditSQL(t, e.owner, "GRANT SELECT, UPDATE ON admin.plugin_tables TO "+testutil.PostgresRLSTestRole)
		return db
	}
	loginName := "audit_drop_" + uuid.NewString()[:8]
	login := tenantdrop.BracketQuote(loginName)
	const password = "AuditDropFixture2026!"
	mustAuditSQL(t, e.owner, "CREATE LOGIN "+login+" WITH PASSWORD = '"+password+"', CHECK_POLICY = OFF")
	t.Cleanup(func() {
		// The pool has closed, but SQL Server can still be processing its
		// disconnect when cleanup arrives on the owner's connection.
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			_, err := e.owner.ExecContext(ctx, "DROP LOGIN "+login)
			if err == nil {
				return
			}
			if !hasAuditMSSQLError(err, 15434) {
				t.Errorf("drop runtime login: %v", err)
				return
			}
			select {
			case <-ctx.Done():
				t.Errorf("drop runtime login after disconnect: %v", err)
				return
			case <-ticker.C:
			}
		}
	})
	mustAuditSQL(t, e.owner, "CREATE USER "+login+" FOR LOGIN "+login)
	mustAuditSQL(t, e.owner, "ALTER ROLE cleat_app_role ADD MEMBER "+login)
	for _, table := range []string{"audit_chain_heads", "audit_events"} {
		mustAuditSQL(t, e.owner, "GRANT SELECT, INSERT, UPDATE, DELETE ON dbo."+table+" TO cleat_app_role")
	}
	dsn, err := url.Parse(e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	dsn.User = url.UserPassword(loginName, password)
	db, err := sql.Open(e.d.driver, dsn.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func mustAuditSQL(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func beginAuditProbe(t *testing.T, ctx context.Context, db *sql.DB, dialect string, tenant uuid.UUID) (*sql.Tx, int, func()) {
	t.Helper()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	pidSQL := "SELECT pg_backend_pid(), current_user, (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)"
	if dialect == "mssql" {
		pidSQL = "SELECT @@SPID, USER_NAME(), IS_SRVROLEMEMBER('sysadmin')"
		if _, err := conn.ExecContext(ctx, "EXEC sp_set_session_context @key = N'tenant_id', @value = @p1", tenant.String()); err != nil {
			t.Fatal(err)
		}
	}
	var pid int
	var principal string
	var privileged bool
	if err := conn.QueryRowContext(ctx, pidSQL).Scan(&pid, &principal, &privileged); err != nil {
		t.Fatal(err)
	}
	if privileged || principal == "dbo" {
		t.Fatalf("expected runtime role, got %s", principal)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dialect == "postgres" {
		if _, err := tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenant.String()); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
	}
	t.Logf("%s runtime transaction, principal %s, session %d", dialect, principal, pid)
	return tx, pid, func() {
		tx.Rollback()
		if dialect == "mssql" {
			if _, err := conn.ExecContext(context.Background(), "EXEC sp_set_session_context @key = N'tenant_id', @value = NULL"); err != nil {
				t.Errorf("clear tenant scope: %v", err)
			}
		}
		conn.Close()
	}
}

func auditInventory(t *testing.T, ctx context.Context, tx *sql.Tx, dialect string) []tenantdrop.AuditRelation {
	t.Helper()
	relations, err := tenantdrop.InventoryAudit(ctx, tx, dialect)
	if err != nil || len(relations) != 2 {
		t.Fatalf("audit inventory: %+v, %v", relations, err)
	}
	return relations
}

func assertAuditPhase(t *testing.T, err error, phase string) *tenantdrop.ErrAuditMoved {
	t.Helper()
	var moved *tenantdrop.ErrAuditMoved
	if !errors.As(err, &moved) || moved.Phase != phase {
		t.Fatalf("expected %s, got %v", phase, err)
	}
	return moved
}

func probePostgresAuditIdentity(t *testing.T, ctx context.Context, owner, runtime *sql.DB, tenant uuid.UUID) {
	t.Helper()
	var events tenantdrop.AuditRelation
	func() {
		tx, _, release := beginAuditProbe(t, ctx, runtime, "postgres", tenant)
		defer release()
		relations := auditInventory(t, ctx, tx, "postgres")
		counts, err := tenantdrop.CountAudit(ctx, tx, "postgres", relations, tenant)
		if err != nil || len(counts) != 0 {
			t.Fatalf("empty grouped read: %+v, %v", counts, err)
		}
		events = relations[slices.IndexFunc(relations, func(r tenantdrop.AuditRelation) bool { return r.Table == "audit_events" })]
		assertPostgresAuditLock(t, ctx, tx, events.ID, "AccessShareLock")
		moved := assertAuditPhase(t, countAuditError(ctx, tx, relations, tenant), "comparison_identity")
		if moved.Expected.ID != events.ID || len(moved.Locks) != 0 {
			t.Fatalf("repeated read should add no locks: %+v", moved)
		}
		t.Logf("empty grouped read added AccessShareLock on events oid %d; repeat added nothing", events.ID)
	}()
	func() {
		tx, _, release := beginAuditProbe(t, ctx, runtime, "postgres", tenant)
		defer release()
		relations := auditInventory(t, ctx, tx, "postgres")
		assertAuditPhase(t, tenantdrop.CheckAuditDeletion(ctx, tx, "postgres", relations), "post_delete_identity")
		result, err := tx.ExecContext(ctx, "DELETE FROM public.audit_events WHERE false")
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 0 {
			t.Fatalf("no-match DELETE: %d, %v", n, err)
		}
		assertPostgresAuditLock(t, ctx, tx, events.ID, "RowExclusiveLock")
		if err := tenantdrop.CheckAuditDeletion(ctx, tx, "postgres", relations); err != nil {
			t.Fatalf("no-match DELETE did not bind to events oid %d: %v", events.ID, err)
		}
		changed := slices.Clone(relations)
		for i := range changed {
			if changed[i].Table == "audit_chain_heads" {
				changed[i].ID = 0 // heads do not participate in the inclusion check
			}
		}
		assertAuditPhase(t, tenantdrop.CheckAuditDeletion(ctx, tx, "postgres", changed), "post_delete_inventory")
		t.Logf("no-match DELETE added RowExclusiveLock on events oid %d; transaction rolls back", events.ID)
	}()

	mustAuditSQL(t, owner, "CREATE SCHEMA audit_probe")
	mustAuditSQL(t, owner, "GRANT USAGE ON SCHEMA audit_probe TO "+testutil.PostgresRLSTestRole)
	mustAuditSQL(t, owner, "CREATE TABLE audit_probe.audit_events (LIKE public.audit_events)")
	mustAuditSQL(t, owner, "GRANT SELECT, DELETE ON audit_probe.audit_events TO "+testutil.PostgresRLSTestRole)
	swap := "ALTER SCHEMA public RENAME TO audit_original; ALTER SCHEMA audit_probe RENAME TO public"
	restore := "ALTER SCHEMA public RENAME TO audit_probe; ALTER SCHEMA audit_original RENAME TO public"
	func() {
		tx, _, release := beginAuditProbe(t, ctx, runtime, "postgres", tenant)
		defer func() {
			release()
			mustAuditSQL(t, owner, restore)
		}()
		baseline := auditInventory(t, ctx, tx, "postgres")
		mustAuditSQL(t, owner, swap)
		moved := assertAuditPhase(t, countAuditError(ctx, tx, baseline, tenant), "comparison_identity")
		if moved.Expected.ID != events.ID || len(moved.Locks) != 1 || moved.Locks[0].ID == events.ID ||
			moved.Locks[0].Mode != "AccessShareLock" {
			t.Fatalf("rebound read lock diagnostics: %+v", moved)
		}
		t.Logf("rebound grouped read refused: expected %d, observed %+v", events.ID, moved.Locks)
	}()
	func() {
		tx, _, release := beginAuditProbe(t, ctx, runtime, "postgres", tenant)
		defer release()
		baseline := auditInventory(t, ctx, tx, "postgres")
		for _, table := range []string{"public.audit_events", "audit_probe.audit_events"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE false"); err != nil {
				t.Fatal(err)
			}
		}
		moved := assertAuditPhase(t, tenantdrop.CheckAuditDeletion(ctx, tx, "postgres", baseline), "post_delete_identity")
		if len(moved.Locks) != 1 || len(moved.Missing) != 0 || moved.Locks[0].ID == events.ID {
			t.Fatalf("outside DELETE lock diagnostics: %+v", moved)
		}
	}()
	mustAuditSQL(t, owner, "CREATE TABLE audit_probe.child () INHERITS (public.audit_events)")
	defer mustAuditSQL(t, owner, "DROP TABLE audit_probe.child")
	func() {
		tx, _, release := beginAuditProbe(t, ctx, runtime, "postgres", tenant)
		defer release()
		baseline := auditInventory(t, ctx, tx, "postgres")
		if err := countAuditError(ctx, tx, baseline, tenant); err != nil {
			t.Fatalf("bound grouped read should include its inherited child: %v", err)
		}
	}()
}

func assertPostgresAuditLock(t *testing.T, ctx context.Context, tx *sql.Tx, id int64, mode string) {
	t.Helper()
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
  WHERE pid = pg_backend_pid() AND locktype = 'relation' AND granted AND relation = $1::oid AND mode = $2)`, id, mode).Scan(&held)
	if err != nil || !held {
		t.Fatalf("runtime did not hold %s on oid %d: %v", mode, id, err)
	}
}

func countAuditError(ctx context.Context, tx *sql.Tx, relations []tenantdrop.AuditRelation, tenant uuid.UUID) error {
	_, err := tenantdrop.CountAudit(ctx, tx, "postgres", relations, tenant)
	return err
}

func probeMSSQLAuditPin(t *testing.T, ctx context.Context, owner, runtime *sql.DB, tenant uuid.UUID) {
	t.Helper()
	droptest.StageAuditPairMSSQL(t, owner, "dbo", "_stage", true)
	assertMSSQLStagingGrants(t, ctx, owner)
	for _, table := range []string{"audit_events", "audit_events_stage"} {
		func() {
			tx, _, release := beginAuditProbe(t, ctx, runtime, "mssql", tenant)
			defer release()
			if table == "audit_events" {
				baseline := auditInventory(t, ctx, tx, "mssql")
				counts, err := tenantdrop.CountAudit(ctx, tx, "mssql", baseline, tenant)
				if err != nil || len(counts) != 0 {
					t.Fatalf("empty SQL Server grouped count of %s: %+v, %v", table, counts, err)
				}
			} else {
				var one int
				err := tx.QueryRowContext(ctx, tenantdrop.AuditEventsPinSQL("dbo", table), tenant.String()).Scan(&one)
				if !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("empty pin of %s: %v", table, err)
				}
			}
			contender, err := owner.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer contender.Close()
			defer contender.ExecContext(context.Background(), "SET LOCK_TIMEOUT -1")
			if _, err := contender.ExecContext(ctx, "SET LOCK_TIMEOUT 2000"); err != nil {
				t.Fatal(err)
			}
			rename := func(from, to string) error {
				_, err := contender.ExecContext(ctx, "EXEC sp_rename @p1, @p2, 'OBJECT'", "dbo."+from, to)
				return err
			}
			err = rename(table, table+"_rename")
			if !hasAuditMSSQLError(err, 1222) {
				if err == nil {
					_ = rename(table+"_rename", table)
				}
				t.Fatalf("rename %s while pinned: want 1222, got %v", table, err)
			}
			// Roll back before checking the same contender and name can actually rename.
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			err = rename(table, table+"_rename")
			if table == "audit_events" && hasAuditMSSQLError(err, 15336) {
				// The migrated table has a schema-bound RLS dependency. The staging table
				// below is the control that can actually complete the rename.
				t.Logf("empty pin of %s blocked owner sp_rename with 1222; unpinned rename reached RLS dependency (15336)", table)
				return
			}
			if err != nil {
				t.Fatalf("unpinned rename of %s: %v", table, err)
			}
			if err := rename(table+"_rename", table); err != nil {
				t.Fatal(err)
			}
			t.Logf("empty pin of %s blocked owner sp_rename with 1222; control rename succeeded after rollback", table)
		}()
	}
	// Use a separate transaction to check the unhinted grouped count and identity
	// inventory without the staging names participating.
	tx, _, release := beginAuditProbe(t, ctx, runtime, "mssql", tenant)
	defer release()
	baseline := auditInventory(t, ctx, tx, "mssql")
	counts, err := tenantdrop.CountAudit(ctx, tx, "mssql", baseline, tenant)
	if err != nil || len(counts) != 0 {
		t.Fatalf("empty SQL Server grouped count: %+v, %v", counts, err)
	}
	if err := tenantdrop.CheckAuditDeletion(ctx, tx, "mssql", baseline); err != nil {
		t.Fatal(err)
	}
	baseline[0].ID = 0
	assertAuditPhase(t, tenantdrop.CheckAuditDeletion(ctx, tx, "mssql", baseline), "post_delete_inventory")
}

func assertMSSQLStagingGrants(t *testing.T, ctx context.Context, owner *sql.DB) {
	t.Helper()
	for _, table := range []string{"dbo.audit_events", "dbo.audit_chain_heads"} {
		var missing int
		err := owner.QueryRowContext(ctx, `SELECT COUNT(*) FROM (
   SELECT grantee_principal_id, permission_name, state FROM sys.database_permissions
   WHERE class = 1 AND major_id = OBJECT_ID(@p1, 'U') AND minor_id = 0 AND state IN ('G', 'W')
   EXCEPT
   SELECT grantee_principal_id, permission_name, state FROM sys.database_permissions
   WHERE class = 1 AND major_id = OBJECT_ID(@p2, 'U') AND minor_id = 0 AND state IN ('G', 'W')
  ) AS missing`, table, table+"_stage").Scan(&missing)
		if err != nil || missing != 0 {
			t.Fatalf("staging grants for %s: %d missing, %v", table, missing, err)
		}
	}
}

func hasAuditMSSQLError(err error, code int32) bool {
	var serverErr mssql.Error
	return errors.As(err, &serverErr) && (serverErr.Number == code ||
		slices.ContainsFunc(serverErr.All, func(e mssql.Error) bool { return e.Number == code }))
}

func probeAuditWriter(t *testing.T, ctx context.Context, e *chainEnv, runtime *sql.DB, tenant uuid.UUID) {
	t.Helper()
	p := &Plugin{db: &engine.SQLDBAdapter{DB: runtime, Dialect: e.d.dialect}, dialect: e.d.dialect,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	now := time.Now().UTC()
	for _, stream := range []string{streamAccess, streamDomain} {
		appendStream(t, p, tenant, stream, now)
	}
	e.exec(tenant, "INSERT INTO audit_events (id, tenant_id, method, path, stream) VALUES ($1, $2, 'GET', '/unchained', 'access')", uuid.NewString(), tenant.String())

	for _, tc := range []struct {
		name, stream string
		tenant       uuid.UUID
		initialSeq   int64
	}{
		{"warm_access", streamAccess, tenant, 1},
		{"warm_domain", streamDomain, tenant, 1},
		{"cold_access", streamAccess, uuid.New(), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, pid, release := beginAuditProbe(t, ctx, runtime, e.d.name, tc.tenant)
			defer release()
			relations := auditInventory(t, ctx, tx, e.d.name)
			var hooks []string
			heads, err := tenantdrop.LockAuditHeads(ctx, tx, e.d.name, relations, tc.tenant, func(schema string) {
				hooks = append(hooks, schema)
				if tc.initialSeq == 0 {
					var count int
					query := "SELECT count(*) FROM public.audit_chain_heads WHERE tenant_id = $1"
					want := 2
					if e.d.dialect == plugin.DialectMSSQL {
						query = "SELECT count(*) FROM dbo.audit_chain_heads WHERE tenant_id = @p1"
						want = 1 // the domain ensure must still be pending
					}
					if err := tx.QueryRowContext(ctx, query, tc.tenant.String()).Scan(&count); err != nil || count != want {
						t.Errorf("access hook saw %d ensured heads, want %d: %v", count, want, err)
					}
				}
			})
			if err != nil || len(heads) != 2 || heads[0].Stream != streamAccess || heads[1].Stream != streamDomain ||
				!slices.Equal(hooks, []string{heads[0].Schema}) {
				t.Fatalf("heads and access hook: %+v, %v, %v", heads, hooks, err)
			}
			for _, head := range heads {
				wantSeq := tc.initialSeq
				if tc.name == "warm_domain" && head.Stream == streamAccess {
					wantSeq++
				}
				if head.Seq != wantSeq || (head.Hash == zeroHashHex) != (head.Seq == 0) {
					t.Fatalf("unexpected head: %+v", head)
				}
			}

			eventID := uuid.New()
			done := make(chan error, 1)
			writerCtx, cancel := context.WithTimeout(plugin.ForTenant(ctx, tc.tenant), 8*time.Second)
			defer cancel()
			go func() {
				defer close(done)
				done <- p.appendChained(writerCtx, chainEvent{id: eventID, tenantID: tc.tenant, stream: tc.stream,
					method: "GET", path: "/checked-drop-writer", statusCode: 200})
			}()
			defer func() {
				cancel()
				tx.Rollback()
				<-done
			}()
			// Observe the wait before CountAudit can take any events-table pin.
			waitForAuditWriter(t, writerCtx, e, pid, done)
			counts, err := tenantdrop.CountAudit(ctx, tx, e.d.name, relations, tc.tenant)
			if err != nil {
				t.Fatal(err)
			}
			if tc.initialSeq == 0 {
				if len(counts) != 0 {
					t.Fatalf("cold tenant counts: %+v", counts)
				}
			} else {
				accessCount := int64(2)
				if tc.name == "warm_domain" {
					accessCount++ // warm_access committed an append before this transaction.
				}
				if len(counts) != 2 ||
					!slices.Contains(counts, tenantdrop.AuditCount{Schema: heads[0].Schema, Stream: streamAccess, Events: accessCount, Unchained: 1}) ||
					!slices.Contains(counts, tenantdrop.AuditCount{Schema: heads[0].Schema, Stream: streamDomain, Events: 1}) {
					t.Fatalf("warm tenant counts: %+v", counts)
				}
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("writer did not complete after rollback: %v", err)
			}
			var seq int64
			e.scan(tc.tenant, "SELECT seq FROM audit_events WHERE id = $1 AND stream = $2", []any{eventID.String(), tc.stream}, &seq)
			if seq != tc.initialSeq+1 {
				t.Fatalf("appended id %s has seq %d", eventID, seq)
			}
			t.Logf("real %s writer waited on runtime session %d, then committed %s at seq %d after rollback", tc.stream, pid, eventID, seq)
		})
	}
}

func waitForAuditWriter(t *testing.T, ctx context.Context, e *chainEnv, pid int, done <-chan error) {
	t.Helper()
	query := "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))"
	if e.d.dialect == plugin.DialectMSSQL {
		query = "SELECT CAST(CASE WHEN EXISTS (SELECT 1 FROM sys.dm_exec_requests WHERE blocking_session_id = @p1) THEN 1 ELSE 0 END AS bit)"
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("writer completed before rollback: %v", err)
		case <-ctx.Done():
			t.Fatalf("observe writer wait: %v", ctx.Err())
		case <-ticker.C:
			var waiting bool
			if err := e.owner.QueryRowContext(ctx, query, pid).Scan(&waiting); err != nil {
				t.Fatalf("observe writer wait: %v", err)
			}
			if waiting {
				return
			}
		}
	}
}

func probeMissingAuditHead(t *testing.T, ctx context.Context, e *chainEnv, runtime *sql.DB) {
	t.Helper()
	// Suppress the ensure's new rows while allowing the statement to succeed.
	if e.d.dialect == plugin.DialectPostgres {
		mustAuditSQL(t, e.owner, `CREATE FUNCTION public.skip_audit_head() RETURNS trigger LANGUAGE plpgsql AS
   $$ BEGIN RETURN NULL; END $$;
   CREATE TRIGGER skip_audit_head BEFORE INSERT ON public.audit_chain_heads
    FOR EACH ROW EXECUTE FUNCTION public.skip_audit_head()`)
	} else {
		mustAuditSQL(t, e.owner, `CREATE TRIGGER dbo.skip_audit_head ON dbo.audit_chain_heads
   INSTEAD OF INSERT AS BEGIN SET NOCOUNT ON; END`)
	}
	tenant := uuid.New()
	tx, _, release := beginAuditProbe(t, ctx, runtime, e.d.name, tenant)
	defer release()
	baseline := auditInventory(t, ctx, tx, e.d.name)
	_, err := tenantdrop.LockAuditHeads(ctx, tx, e.d.name, baseline, tenant, func(string) {
		t.Error("access lock hook fired without a validated access head")
	})
	moved := assertAuditPhase(t, err, "comparison_identity")
	if moved.Expected.Table != "audit_chain_heads" || moved.Stream != streamAccess {
		t.Fatalf("missing head diagnostics: %+v", moved)
	}
}

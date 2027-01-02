package engine

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/google/uuid"
)

// cleat#3647 note 2. Two SQL Server procedures set the connection's SESSION_CONTEXT tenant_id to each
// tenant they visit and put the caller's value back at the end and in CATCH:
//
//   - dbo.library_clashing_names (migration 010), run by the library publisher's login;
//   - admin.drop_tenant (migration 026, which replaced 003's body), run by the APPLICATION login (001_schema
//     grants EXECUTE on schema admin to cleat_app_role; a cleat_admin member is denied), which is the login
//     the tenant-scoped stores use.
//
// A client cancel is a TDS attention, and CATCH does not run on one, so a call cancelled inside either
// procedure leaves the last tenant it set in the SESSION. Measured 2026-10-31 (cleat#3647): the same
// session reads that tenant afterwards, for both procedures. No edit to either procedure can fix that.
// Measured on go-mssqldb v1.11.2 on 2026-10-31, and re-run on the pinned v1.12.0 on 2026-12-31 (SQL Server
// 2022, 16.0.4335.5, READ_COMMITTED_SNAPSHOT off): both arms pass, and each logs a cancel that arrived mid-procedure.
// Measured again on 2027-01-02 (cleat#5407) with READ_COMMITTED_SNAPSHOT ON, on the same server and driver: the
// RCS-on subtest below passes for both procedures, each logging "still held tenant ... arrived mid-procedure".
//
// What stops it reaching the next statement is NOT the procedures. It is go-mssqldb: database/sql
// asks the driver to reset the session when a connection is reused, and the driver sends the reset, which
// clears SESSION_CONTEXT. This test pins THAT, because a driver bump, a different pooler or a changed
// connection setting can lose it silently, and nothing else in the suite would notice: every statement
// would simply run as whichever tenant the last cancelled call happened to be visiting.
//
// The first check is the one that carries the guard: a context left set by hand must be cleared by
// reusing the same physical connection. The cancelled calls add the realistic shape (a cancel arriving
// while the procedure is inside its loop, on the engine's own path: BeginTx on a pool).
//
// Measured elsewhere since this test was written, and not repeated here: the worker's HTTP handler end to
// end, and how the tenant-scoped stores set their own context on a pooled connection (cleat#3677 and
// cleat#3682 pin them).
//
// READ_COMMITTED_SNAPSHOT on needs its own blockers, because a snapshot reader does not wait for the table
// lock the RCS-off arms use: measured (cleat#5407), the same clash reader under RCS on finished while that
// lock was held, so no cancel arrived. The reader arm is therefore blocked by a schema change, an ALTER TABLE
// inside the blocker's transaction: it holds Sch-M until the rollback, and even a snapshot reader needs
// Sch-S, which waits (LCK_M_SCH_S, at the procedure's INSERT, after it set a tenant). That holds only when the
// procedure already has a cached plan to recompile: measured, the first call after the switch to RCS had none
// and waited at the procedure's top, before anything was set, so the arm runs the procedure once first (the
// warm-up) and the same blocker then stops it at the INSERT. The drop arm's DELETE still waits for the
// exclusive table lock (LCK_M_IX). Both RCS-on arms fail as UNMEASURED if the cancel arrived before a tenant
// was set, where the RCS-off arms log it.
//
// NOT covered (cleat#5407 closed the RCS item; these two stay):
//   - any driver or pooler other than go-mssqldb under database/sql: UNMEASURED, because no second SQL Server
//     driver or pooler exists in any module's dependency graph in this repository and none was added for this;
//   - code outside auth and engine.MSSQLStore that sets a session context: audited for cleat#5407, read only,
//     and no path was found that reads a policy table without setting its own context; the site-by-site
//     table is in that pull request.
func TestACancelledCallThatSetsTheSessionContextIsNotSeenByTheNextPoolUse(t *testing.T) {
	rig := newMSSQLLibRig(t)
	// RCS off is a checked precondition of the first two arms and not a hope about the database the DSN
	// names: on a database that has it on, this turns it off (and the cleanup puts it back) before any
	// pool of this test is opened.
	rig.setRCSI(t, false)
	c := newPrefixCase(t, rig)
	c.tdialect = testutil.DialectMSSQL
	c.registerTenants(t)
	ctx := context.Background()

	clashArm := func(t *testing.T, b ctxBlocker, requireMidCall, warm bool) {
		c.openPublisher(t)
		c.pub.SetMaxOpenConns(1)
		lib := c.library(t, "cancelctx")
		if warm {
			b.warm = func(ctx context.Context) error {
				_, err := libraryPrefixClashes(ctx, c.pub, DialectMSSQL, lib)
				return err
			}
		}
		cancelledCallLeavesNothingOnThePool(t, c, c.pub, b, requireMidCall, func(ctx context.Context, q libraryPrefixQueryer) error {
			_, err := libraryPrefixClashes(ctx, q, DialectMSSQL, lib)
			return err
		})
	}

	dropArm := func(t *testing.T, b ctxBlocker, requireMidCall bool) {
		victim := uuid.NewString()
		const pw = "Cancel3647!pw1"
		login := scratchObjectName(t)
		var dbName string
		if err := rig.admin.QueryRowContext(ctx, `SELECT DB_NAME()`).Scan(&dbName); err != nil {
			t.Fatalf("UNMEASURED: reading the database name: %v", err)
		}
		principal := "[" + login + "]"
		for _, step := range []struct{ create, cleanup string }{
			{`CREATE LOGIN ` + principal + ` WITH PASSWORD = N'` + pw + `', CHECK_POLICY = OFF`, `DROP LOGIN ` + principal},
			{`CREATE USER ` + principal + ` FOR LOGIN ` + principal, `DROP USER ` + principal},
			{`ALTER ROLE [cleat_app_role] ADD MEMBER ` + principal, `ALTER ROLE [cleat_app_role] DROP MEMBER ` + principal},
		} {
			if _, err := rig.admin.ExecContext(ctx, step.create); err != nil {
				t.Fatalf("UNMEASURED: setup for %s: %v", step.cleanup, err)
			}
			t.Cleanup(func() {
				if _, err := rig.admin.ExecContext(context.Background(), step.cleanup); err != nil {
					t.Errorf("%s: %v", step.cleanup, err)
				}
			})
		}
		t.Logf("created scratch login and user %s", login)
		if _, err := rig.admin.ExecContext(ctx, `INSERT INTO admin.tenants (tenant_id, name) VALUES (@p1, @p2)`, victim, login); err != nil {
			t.Fatalf("UNMEASURED: insert victim: %v", err)
		}
		t.Cleanup(func() {
			if _, err := rig.admin.ExecContext(context.Background(), `DELETE FROM admin.tenants WHERE tenant_id = @p1`, victim); err != nil {
				t.Errorf("delete victim: %v", err)
			}
		})
		u, err := url.Parse(os.Getenv("CLEAT_TEST_MSSQL"))
		if err != nil {
			t.Fatal("UNMEASURED: invalid SQL Server DSN")
		}
		qv := u.Query()
		qv.Set("database", dbName)
		u.RawQuery = qv.Encode()
		u.User = url.UserPassword(login, pw)
		app, err := sql.Open("sqlserver", u.String())
		if err != nil {
			t.Fatalf("UNMEASURED: opening the application login: %v", err)
		}
		t.Cleanup(func() { app.Close() })
		app.SetMaxOpenConns(1)

		// The statement is the one auth.TenantStore.DropTenant runs (auth/tenant_drop.go).
		cancelledCallLeavesNothingOnThePool(t, c, app, b, requireMidCall, func(ctx context.Context, q libraryPrefixQueryer) error {
			rows, err := q.QueryContext(ctx, `EXEC admin.drop_tenant @tenant_id = @p1`, victim)
			if rows != nil {
				rows.Close()
			}
			return err
		})

		// The cancels above must have ROLLED BACK (XACT_ABORT), or "cancelled mid-drop" was not what ran.
		var n int
		if err := rig.admin.QueryRowContext(ctx, `SELECT count(*) FROM admin.tenants WHERE tenant_id = @p1`, victim).Scan(&n); err != nil {
			t.Fatalf("UNMEASURED: counting the victim: %v", err)
		}
		if n != 1 {
			t.Fatalf("the victim's admin.tenants row count is %d after the cancelled drops, want 1: a cancelled drop did not roll back, so what was cancelled is not what this test describes", n)
		}
		if _, err := app.ExecContext(ctx, `EXEC admin.drop_tenant @tenant_id = @p1`, victim); err != nil {
			t.Fatalf("a normal drop of the same tenant afterwards failed: %v", err)
		}
	}

	// RCS off: the blocker is a table lock that both procedures' first statement waits for.
	t.Run("the publisher's clash reader", func(t *testing.T) {
		clashArm(t, ctxBlocker{desc: "a TABLOCKX on dbo.workflow_defs", stmt: `SELECT TOP 1 1 FROM dbo.workflow_defs WITH (TABLOCKX, HOLDLOCK)`}, false, false)
	})
	t.Run("admin.drop_tenant on the application login", func(t *testing.T) {
		dropArm(t, ctxBlocker{desc: "a TABLOCKX on dbo.workflow_tags", stmt: `SELECT TOP 1 1 FROM dbo.workflow_tags WITH (TABLOCKX, HOLDLOCK)`}, false)
	})

	// RCS on (cleat#5407). A snapshot reader does not take the shared lock a TABLOCKX blocks, so the reader
	// arm is blocked by a schema change instead: an ALTER holds Sch-M until the transaction ends, and even a
	// snapshot reader needs Sch-S to compile and run its statement. The drop arm's DELETE still waits on an
	// exclusive table lock. Both refuse a cancel that came before any tenant was set, because under RCS on
	// the likelier failure is a blocker that stopped the procedure before it set anything.
	t.Run("READ_COMMITTED_SNAPSHOT on", func(t *testing.T) {
		rig.setRCSI(t, true)
		t.Run("the publisher's clash reader", func(t *testing.T) {
			clashArm(t, ctxBlocker{desc: "a schema change (Sch-M) on dbo.workflow_defs", stmt: `ALTER TABLE dbo.workflow_defs ADD blocker_5407 INT NULL`}, true, true)
		})
		t.Run("admin.drop_tenant on the application login", func(t *testing.T) {
			dropArm(t, ctxBlocker{desc: "a TABLOCKX on dbo.workflow_tags", stmt: `SELECT TOP 1 1 FROM dbo.workflow_tags WITH (TABLOCKX, HOLDLOCK)`}, true)
		})
	})
}

// ctxBlocker is what holds the procedure up: desc names it in messages, stmt runs in the blocker's
// transaction and is rolled back with it. warm, when set, runs once BEFORE the blocker is taken, on every
// attempt: the schema-change blocker only stops the procedure at its INSERT, after it set a tenant, when
// the procedure already has a cached plan to recompile; with no cached plan (the RCS switch clears them)
// the compile itself waits, at the top, before anything is set (measured, cleat#5407).
type ctxBlocker struct {
	desc, stmt string
	warm       func(context.Context) error
}

type ctxReader interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readSessionContext(t *testing.T, q ctxReader) (int, string) {
	t.Helper()
	var spid int
	var v sql.NullString
	if err := q.QueryRowContext(context.Background(),
		`SELECT @@SPID, CAST(SESSION_CONTEXT(N'tenant_id') AS NVARCHAR(100))`).Scan(&spid, &v); err != nil {
		t.Fatalf("UNMEASURED: reading the session context: %v", err)
	}
	if !v.Valid {
		return spid, "<NULL>"
	}
	return spid, v.String
}

// cancelledCallLeavesNothingOnThePool runs `call` on a pool of ONE connection, cancels it while it is
// blocked inside the procedure, and asserts the next use of the same physical connection reads no tenant.
// requireMidCall turns "the cancel left no tenant behind" from a log line into an UNMEASURED failure: it
// is what the RCS-on arms pass, since there a blocker that stops the procedure before it sets a tenant is
// the likely fault and a green would have measured nothing.
func cancelledCallLeavesNothingOnThePool(t *testing.T, c *prefixCase, pool *sql.DB, b ctxBlocker, requireMidCall bool, call func(context.Context, libraryPrefixQueryer) error) {
	t.Helper()
	ctx := context.Background()

	// 1. THE GUARD, and a known-positive for the read. A context left set by hand is seen on the same
	// session (so this read CAN see a leak), and reusing the connection must clear it.
	pin, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	spid0, _ := readSessionContext(t, pin)
	if _, err := pin.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = N'LEAK-CONTROL'`); err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	if _, seen := readSessionContext(t, pin); seen != "LEAK-CONTROL" {
		t.Fatalf("UNMEASURED: a context set by hand reads back as %q, so this read cannot see a leak", seen)
	}
	pin.Close()
	spid1, reused := readSessionContext(t, pool)
	if spid1 != spid0 {
		t.Fatalf("UNMEASURED: the pool handed back session %d, not %d, so reuse of one connection was not tested", spid1, spid0)
	}
	if reused != "<NULL>" {
		t.Fatalf("reusing connection %d from the pool read %q: the driver no longer resets the session on reuse, and a call cancelled inside a procedure that sets SESSION_CONTEXT will hand the next statement a tenant it never chose (cleat#3647)", spid1, reused)
	}

	// 2. A cancel that arrives while the procedure is inside its loop, on the engine's own path.
	run := func(pinned bool) (spid int, after string, offset int) {
		blocker, err := c.rig.admin.Conn(ctx)
		if err != nil {
			t.Fatalf("UNMEASURED: %v", err)
		}
		btx, err := blocker.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("UNMEASURED: %v", err)
		}
		release := func() { _ = btx.Rollback(); blocker.Close() }
		defer release()
		if b.warm != nil {
			if err := b.warm(ctx); err != nil {
				t.Fatalf("UNMEASURED: the warm-up call before the blocker: %v", err)
			}
		}
		if _, err := btx.ExecContext(ctx, b.stmt); err != nil {
			t.Fatalf("UNMEASURED: taking the blocker (%s): %v", b.desc, err)
		}

		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		var cn *sql.Conn
		var tx *sql.Tx
		if pinned {
			if cn, err = pool.Conn(ctx); err != nil {
				t.Fatalf("UNMEASURED: %v", err)
			}
			spid, _ = readSessionContext(t, cn)
			go func() { done <- call(cctx, cn) }()
		} else {
			spid, _ = readSessionContext(t, pool)
			if tx, err = pool.BeginTx(cctx, nil); err != nil {
				t.Fatalf("UNMEASURED: %v", err)
			}
			go func() { done <- call(cctx, tx) }()
		}
		blocked := false
		var waitType, waiting string
		offset = -1
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline) && !blocked; {
			// A call that returned while the blocker was held did not wait on it: say so now, and not after
			// the deadline as "never blocked".
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("UNMEASURED: the call returned %v before session %d blocked on %s", err, spid, b.desc)
				}
				t.Fatalf("UNMEASURED: session %d never blocked on %s, so no cancel arrived mid-call (the call completed while it was held)", spid, b.desc)
			default:
			}
			var n int
			if err := c.rig.admin.QueryRowContext(ctx,
				`SELECT count(*), ISNULL(MAX(r.wait_type), N''), ISNULL(MAX(r.statement_start_offset), -1), ISNULL(MAX(LEFT(REPLACE(REPLACE(SUBSTRING(t.text, r.statement_start_offset/2+1, 400), CHAR(13), N' '), CHAR(10), N' '), 40)), N'')
				 FROM sys.dm_exec_requests r OUTER APPLY sys.dm_exec_sql_text(r.sql_handle) t WHERE r.session_id = @p1 AND r.blocking_session_id <> 0`, spid).Scan(&n, &waitType, &offset, &waiting); err != nil {
				t.Fatalf("UNMEASURED: reading dm_exec_requests: %v", err)
			}
			if blocked = n > 0; !blocked {
				time.Sleep(20 * time.Millisecond)
			}
		}
		if !blocked {
			t.Fatalf("UNMEASURED: session %d never blocked on %s, so no cancel arrived mid-call", spid, b.desc)
		}
		t.Logf("session %d blocked (wait %s, at offset %d %q) on %s", spid, waitType, offset, waiting, b.desc)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("UNMEASURED: the call returned %v, want context.Canceled", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("UNMEASURED: the cancelled call never returned")
		}
		release()
		if pinned {
			_, after = readSessionContext(t, cn)
			cn.Close()
		} else {
			_ = tx.Rollback()
			var spid2 int
			spid2, after = readSessionContext(t, pool)
			if spid2 != spid {
				t.Fatalf("UNMEASURED: the next use was session %d, not the cancelled %d", spid2, spid)
			}
		}
		return spid, after, offset
	}

	// The same session, before the pool can reset it: shows the cancel really arrived inside the procedure.
	// If a procedure ever restores itself on an attention this reads no tenant; that is good news and not a
	// failure, since the guard in 1 and the assertion below still hold.
	spid, same, midOffset := run(true)
	if same == "<NULL>" {
		if requireMidCall {
			t.Fatalf("UNMEASURED: session %d held no tenant after the cancel, so the cancel did not arrive mid-procedure (%s stopped it before it set one, or it restored itself)", spid, b.desc)
		}
		t.Logf("session %d held no tenant after a cancel: the procedure restored itself, or the cancel came before it set one", spid)
	} else {
		t.Logf("session %d still held tenant %s after the cancel, so the cancel arrived mid-procedure", spid, same)
	}
	spid, after, offset := run(false)
	// The attempt asserted on below returns to the pool before it can be read, so it cannot show a tenant
	// itself. Under RCS on the blocker only stops the procedure past the tenant setter when a plan is cached,
	// and the warm-up is repeated on every attempt, so this attempt is held to the position the pinned one
	// was shown to hold a tenant at: the same statement offset, and not -1 (the wait in the compile at the top).
	if requireMidCall && (offset < 0 || offset != midOffset) {
		t.Fatalf("UNMEASURED: the attempt asserted on waited at statement offset %d, not at offset %d where the pinned attempt held a tenant, so it is not shown to be a cancel mid-procedure (%s)", offset, midOffset, b.desc)
	}
	if after != "<NULL>" {
		t.Errorf("the next use of connection %d after a cancelled call read tenant %q: the pool handed a tenant to a statement that never chose it", spid, after)
	}
}

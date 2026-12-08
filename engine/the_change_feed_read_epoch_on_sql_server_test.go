package engine

// cleat#4553 (SQL Server, read): the cursor's epoch is the hash of the feed's own UUID and recovery_fork_guid, or the UUID alone when the probe cannot answer.

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestASQLServerFeedCursorFromAnotherEpochIsExpired(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rde1")
	st := newReadFixtureMS(t, rig, "r1")
	cur := latestMS(t, st)
	// reset-epoch is the sweeper-and-setter change's. Here the epoch is changed by writing a new UUID into change_feed_meta directly, as sa.
	if _, err := rig.admin.ExecContext(context.Background(), `UPDATE dbo.change_feed_meta SET epoch = NEWID() WHERE id = 1`); err != nil {
		t.Fatalf("setup: change the epoch: %v", err)
	}
	if _, err := readMS(t, st, &cur, 10); err != ErrChangeFeedCursorExpired {
		t.Fatalf("a cursor of another epoch: err = %v, want ErrChangeFeedCursorExpired", err)
	}
}

func TestTheSQLServerEpochProbeUnderTheApplicationRole(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rde2")
	rig.deployDef(rig.tenantA, readDef)
	rig.enable()
	metaEpoch := mssqlFeedEpoch(t, rig.admin)
	adminDSN, err := mssqlFeedDSNFor(mssqlFeedAdminDSN(), rig.dbName)
	if err != nil {
		t.Fatal(err)
	}
	fresh := func(dsn string) *sql.DB { // its own pool: the probe line is logged once per pool
		db, err := sql.Open("sqlserver", dsn)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	storeOn := func(db *sql.DB) (*MSSQLStore, *syncBuf) {
		var buf syncBuf
		return NewMSSQLStore(db).WithTenant(rig.tenantA).WithLogger(slog.New(slog.NewTextHandler(&buf, nil))), &buf
	}
	ctx := context.Background()

	// MEASURE what the default probe gives each login on this fresh database; the PR quotes both.
	for _, arm := range []struct{ name, dsn string }{{"cleat_app_role login", rig.appDSN}, {"sa", adminDSN}} {
		db := fresh(arm.dsn)
		id, branch, err := probeMSSQLChangeFeedIdentity(ctx, db, mssqlFeedDefaultProbe)
		n, _ := mssqlErrNumber(err)
		t.Logf("MEASURED default probe, %s: identity=%q branch=%q err=%v (SQL Server error %d)", arm.name, id, branch, err, n)
		if err != nil {
			t.Errorf("the default probe under %s returned an error that is not a refusal: %v (add its number to mssqlFeedProbeRefused if it is one)", arm.name, err)
		}
	}

	if _, err := rig.admin.ExecContext(ctx, `CREATE TABLE dbo.feed_probe_denied (v nvarchar(36) NOT NULL); INSERT INTO dbo.feed_probe_denied VALUES (N'x'); DENY SELECT ON dbo.feed_probe_denied TO cleat_app_role`); err != nil {
		t.Fatalf("setup: the denied table: %v", err)
	}
	fallback := effectiveEpoch(metaEpoch, "")
	for _, tc := range []struct {
		name, stmt, wantLog string
	}{
		{"refused (Msg 229)", `SELECT CONVERT(nvarchar(36), v) FROM dbo.feed_probe_denied`, "refused (SQL Server error 229)"},
		{"no row", `SELECT CONVERT(nvarchar(36), recovery_fork_guid) FROM sys.database_recovery_status WHERE 1 = 0`, "unavailable (no row visible to this login)"},
		{"NULL", `SELECT CONVERT(nvarchar(36), NULL)`, "unavailable (recovery_fork_guid is NULL)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, buf := storeOn(fresh(rig.appDSN))
			p, err := readReqMS(t, st, ChangeFeedRead{DefName: readDef, Latest: true, mssqlIdentitySQL: tc.stmt})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if p.Next.Epoch != fallback {
				t.Fatalf("epoch %q, want the feed's own UUID %q", p.Next.Epoch, fallback)
			}
			// Caught by the TEXT: for "no row" and "NULL" an empty identity gives the same epoch as the fallback by construction, so only the log names the branch.
			if !strings.Contains(buf.String(), tc.wantLog) || strings.Contains(buf.String(), "probe: allowed") {
				t.Fatalf("log %q, want it to name %q and not 'allowed'", buf.String(), tc.wantLog)
			}
			readReqMS(t, st, ChangeFeedRead{DefName: readDef, Latest: true, mssqlIdentitySQL: tc.stmt})
			if c := strings.Count(buf.String(), "change feed epoch probe"); c != 1 {
				t.Fatalf("the probe line was written %d times for one pool, want once", c)
			}
		})
	}
	t.Run("allowed", func(t *testing.T) {
		st, buf := storeOn(fresh(rig.appDSN))
		p, err := readReqMS(t, st, ChangeFeedRead{DefName: readDef, Latest: true, mssqlIdentitySQL: `SELECT N'11111111-1111-1111-1111-111111111111'`})
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if want := effectiveEpoch(metaEpoch, "11111111-1111-1111-1111-111111111111"); p.Next.Epoch != want || p.Next.Epoch == fallback {
			t.Fatalf("epoch %q, want the hash %q, which differs from the fallback %q", p.Next.Epoch, want, fallback)
		}
		if !strings.Contains(buf.String(), fmt.Sprint("probe: allowed")) {
			t.Fatalf("no 'allowed' line: %q", buf.String())
		}
	})
}

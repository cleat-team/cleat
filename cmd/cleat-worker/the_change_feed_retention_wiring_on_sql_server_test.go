package main

// cleat#4553 (SQL Server, sweeper and setter): the worker's retention pass reaches *engine.MSSQLStore's SweepChangeFeed through the type assertion at
// runRetentionSweepAt, with all three run-retention flags at 0, and does nothing noisy with the feed off. READ: retentionLoop's feed arm and the other-tenants arm are
// unconditional (no all-flags-zero early return), so a SQL Server worker that implements the interface sweeps its own tenant's feed at start and then daily, and, because
// *MSSQLStore is a TenantLister, every served tenant's feed too.
//
// Each test owns a PRIVATE database (mssqlHBRig builds one per tenant). The one skip site is privateMSSQLWorkerRig: an unset DSN skips, a set but unreachable one fails.

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func privateMSSQLWorkerRig(t *testing.T, tenant string) *hbRig {
	t.Helper()
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping the SQL Server change feed worker tests")
	}
	return mssqlHBRig(t, tenant)
}

// seedAgedFeedRowsMS INSERTs n aged feed rows for a tenant on a connection pinned to it (never aged by UPDATE: pos is a rowversion).
func seedAgedFeedRowsMS(t *testing.T, db *sql.DB, tenant string, n int) {
	t.Helper()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenant); err != nil {
		t.Fatalf("pin: %v", err)
	}
	for i := 0; i < n; i++ {
		if _, err := c.ExecContext(ctx, `INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state)
			VALUES (@p1, N'd', @p2, 1, 0, N'running', N'changed', DATEADD(DAY, -30, SYSDATETIMEOFFSET()), N'{"n":1}')`, tenant, "r"+string(rune('a'+i))); err != nil {
			t.Fatalf("setup: seed row %d: %v", i, err)
		}
	}
}

func feedRowCountMS(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, tenant); err != nil {
		t.Fatalf("pin: %v", err)
	}
	var n int
	if err := c.QueryRowContext(ctx, `SELECT count(*) FROM dbo.workflow_changes WHERE tenant_id = @p1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestASQLServerWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed(t *testing.T) {
	rig := privateMSSQLWorkerRig(t, "cccccccc-0000-4000-8000-0000000000a1")
	if _, err := rig.db.Exec(`EXEC admin.change_feed_enable`); err != nil {
		t.Fatalf("enable: %v", err)
	}
	seedAgedFeedRowsMS(t, rig.db, engine.DefaultTenantUUID, 3)
	if n := feedRowCountMS(t, rig.db, engine.DefaultTenantUUID); n != 3 {
		t.Fatalf("PRECONDITION FAILED: %d feed rows, want 3", n)
	}
	w := newTestWorkerFromStore(rig.ownStore)
	buf := &lockedBuf{}
	w.logger = slog.New(slog.NewTextHandler(buf, nil))
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if n := feedRowCountMS(t, rig.db, engine.DefaultTenantUUID); n != 0 {
		t.Fatalf("%d feed rows remain after a retention pass with all three flags at 0; log: %s", n, buf.String())
	}
	if !bytes.Contains([]byte(buf.String()), []byte("retention: swept the change feed")) {
		t.Fatalf("the log has no \"retention: swept the change feed\" line: %s", buf.String())
	}
}

func TestASQLServerWorkerWithTheFeedOffSweepsNothingAndLogsNothing(t *testing.T) {
	rig := privateMSSQLWorkerRig(t, "cccccccc-0000-4000-8000-0000000000a2")
	var en bool
	if err := rig.db.QueryRow(`SELECT enabled FROM dbo.change_feed_meta WHERE id = 1`).Scan(&en); err != nil || en {
		t.Fatalf("setup: the switch reads enabled=%v (%v), want off: the off state must be this test's own", en, err)
	}
	seedAgedFeedRowsMS(t, rig.db, engine.DefaultTenantUUID, 3)
	w := newTestWorkerFromStore(rig.ownStore)
	buf := &lockedBuf{}
	w.logger = slog.New(slog.NewTextHandler(buf, nil))
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if n := feedRowCountMS(t, rig.db, engine.DefaultTenantUUID); n != 3 {
		t.Fatalf("%d feed rows remain, want 3: a feed that is off was swept", n)
	}
	if bytes.Contains([]byte(buf.String()), []byte("change feed")) {
		t.Fatalf("the log mentions the change feed with the feed off: %s", buf.String())
	}
}

func TestASQLServerWorkerSweepsAnotherServedTenantsFeed(t *testing.T) {
	const other = "cccccccc-0000-4000-8000-0000000000a3"
	rig := privateMSSQLWorkerRig(t, other)
	rig.register(t, other)
	if _, err := rig.db.Exec(`EXEC admin.change_feed_enable`); err != nil {
		t.Fatalf("enable: %v", err)
	}
	seedAgedFeedRowsMS(t, rig.db, other, 3)
	if n := feedRowCountMS(t, rig.db, other); n != 3 {
		t.Fatalf("PRECONDITION FAILED: %d feed rows for the other tenant, want 3", n)
	}
	w := newTestWorkerFromStore(rig.ownStore)
	defer w.cancel()
	buf := &lockedBuf{}
	w.logger = slog.New(slog.NewTextHandler(buf, nil))
	w.storeTenantID = engine.DefaultTenantUUID
	w.storeFactory = rig.factory
	w.claimAcrossTenants = true
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if n := feedRowCountMS(t, rig.db, other); n != 0 {
		t.Fatalf("%d feed rows of another served tenant remain after a retention pass; log: %s", n, buf.String())
	}
}

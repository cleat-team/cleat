package engine

// cleat#4553 (SQL Server, setter and reset-epoch): migration 032's two operator procedures. The application IS cleat_app_role and 001 grants EXECUTE on the whole admin
// schema to it, so these tests measure what is reachable, not a tenant-level refusal (there is none; see 032's header).

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

type metaMS struct {
	enabled   bool
	retention int
	epoch     string
	changedAt time.Time
}

func readMetaMS(t *testing.T, rig *mssqlFeedRig) metaMS {
	t.Helper()
	var m metaMS
	if err := rig.admin.QueryRowContext(context.Background(),
		`SELECT enabled, retention_days, LOWER(CONVERT(nvarchar(36), epoch)), changed_at FROM dbo.change_feed_meta WHERE id = 1`).Scan(&m.enabled, &m.retention, &m.epoch, &m.changedAt); err != nil {
		t.Fatalf("read change_feed_meta: %v", err)
	}
	return m
}

func setRetentionMS(rig *mssqlFeedRig, days any) (int, error) {
	var got int
	err := rig.admin.QueryRowContext(context.Background(), `EXEC admin.change_feed_set_retention @p1`, days).Scan(&got)
	return got, err
}

func TestTheSQLServerRetentionSetterStoresAndReturnsTheValue(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st1")
	rig.enable()
	before := readMetaMS(t, rig)
	for i := 0; i < 2; i++ { // twice: @@ROWCOUNT counts rows matched, so the same value again is not "no row"
		got, err := setRetentionMS(rig, 3)
		if err != nil || got != 3 {
			t.Fatalf("set 3 (call %d): got %d err %v", i+1, got, err)
		}
	}
	after := readMetaMS(t, rig)
	if after.retention != 3 {
		t.Fatalf("stored retention = %d, want 3", after.retention)
	}
	if after.enabled != before.enabled || after.epoch != before.epoch || !after.changedAt.Equal(before.changedAt) {
		t.Fatalf("the setter changed more than retention_days: before %+v after %+v", before, after)
	}
}

func TestTheSQLServerRetentionSetterRefusesABadCall(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st2")
	for _, c := range []struct {
		name string
		arg  any
	}{{"zero", 0}, {"negative", -1}, {"null", nil}, {"too large", 2147483647}} {
		_, err := setRetentionMS(rig, c.arg)
		if err == nil || !strings.Contains(err.Error(), "admin.change_feed_set_retention") || !strings.Contains(err.Error(), "positive whole number of days") && !strings.Contains(err.Error(), "too large") {
			t.Fatalf("%s: err = %v, want the procedure's own refusal (50051), not the CHECK's", c.name, err)
		}
		if m := readMetaMS(t, rig); m.retention != 7 {
			t.Fatalf("%s: a refused call changed the stored retention to %d", c.name, m.retention)
		}
	}
	if _, err := rig.admin.ExecContext(context.Background(), `DELETE FROM dbo.change_feed_meta`); err != nil {
		t.Fatalf("setup: delete the meta row: %v", err)
	}
	if _, err := setRetentionMS(rig, 5); err == nil || !strings.Contains(err.Error(), "no row") {
		t.Fatalf("a missing meta row: err = %v, want the 50050 refusal", err)
	}
}

func TestTheNextSQLServerSweepUsesTheNewRetention(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st3")
	st := newReadFixtureMS(t, rig, "r1")
	insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(3))
	if out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS); err != nil || out.Swept {
		t.Fatalf("at retention 7 the 3-day row must survive: %+v err %v", out, err)
	}
	if _, err := setRetentionMS(rig, 2); err != nil {
		t.Fatalf("set retention: %v", err)
	}
	out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
	if err != nil || !out.Swept || out.RowsDeleted != 1 {
		t.Fatalf("at retention 2 the 3-day row must be swept: %+v err %v", out, err)
	}
}

func TestTheSQLServerAdminProceduresAreReachableOnlyByTheApplicationRole(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st4")
	ctx := context.Background()
	// (a) a database user with no grant and no role is refused (229).
	user := fmt.Sprintf("nogrant_%d", time.Now().UnixNano()%1000000)
	c, err := rig.admin.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer c.Close()
	if _, err := c.ExecContext(ctx, fmt.Sprintf(`CREATE USER [%s] WITHOUT LOGIN`, user)); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if _, err := c.ExecContext(ctx, fmt.Sprintf(`EXECUTE AS USER = N'%s'`, user)); err != nil {
		t.Fatalf("execute as: %v", err)
	}
	for _, proc := range []string{"admin.change_feed_set_retention 5", "admin.change_feed_reset_epoch"} {
		_, err := c.ExecContext(ctx, `EXEC `+proc)
		if err == nil || !strings.Contains(err.Error(), "permission was denied") && !strings.Contains(err.Error(), "229") {
			t.Fatalf("a user with no grant ran %q: err = %v, want 229", proc, err)
		}
	}
	if _, err := c.ExecContext(ctx, `REVERT`); err != nil {
		t.Fatalf("revert: %v", err)
	}
	// (b) the application login can run both, and reset-epoch empties every tenant's feed.
	st := newReadFixtureMS(t, rig, "r1")
	_ = st
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		insertAgedFeedRowMS(t, rig, tn, "ra", 1, daysAgo(1))
		if countTenantMS(t, rig, tn, "workflow_changes") != 1 {
			t.Fatalf("PRECONDITION FAILED: %s has no row", tn)
		}
	}
	app := rig.appConn(rig.tenantA)
	var got int
	if err := app.QueryRowContext(ctx, `EXEC admin.change_feed_set_retention 5`).Scan(&got); err != nil || got != 5 {
		t.Fatalf("the app login's set_retention: %d err %v", got, err)
	}
	var epoch string
	if err := app.QueryRowContext(ctx, `EXEC admin.change_feed_reset_epoch`).Scan(&epoch); err != nil || epoch == "" {
		t.Fatalf("the app login's reset_epoch: %q err %v", epoch, err)
	}
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		if n := countTenantMS(t, rig, tn, "workflow_changes"); n != 0 {
			t.Fatalf("tenant %s still has %d rows after the app login's reset", tn, n)
		}
	}
	// (c) the same login may not write the meta row directly (026's DENY).
	if _, err := app.ExecContext(ctx, `UPDATE dbo.change_feed_meta SET retention_days = 3`); err == nil || !strings.Contains(err.Error(), "229") && !strings.Contains(err.Error(), "denied") {
		t.Fatalf("a direct UPDATE of change_feed_meta by the app login: err = %v, want 229", err)
	}
}

func TestResettingTheSQLServerEpochEmptiesTheFeedAndKeepsTheSwitch(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st5")
	st := newReadFixtureMS(t, rig, "r1")
	if _, err := setRetentionMS(rig, 4); err != nil {
		t.Fatalf("setup: %v", err)
	}
	old := latestMS(t, st)
	var maxPos uint64
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		maxPos = insertAgedFeedRowMS(t, rig, tn, "ra", 1, daysAgo(1))
		ageHeadMS(t, rig, tn, "ra", daysAgo(1))
		seedMarkMS(t, rig, tn, 5)
		for _, tb := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
			if countTenantMS(t, rig, tn, tb) == 0 {
				t.Fatalf("PRECONDITION FAILED: %s of %s is empty", tb, tn)
			}
		}
	}
	before := readMetaMS(t, rig)
	var epoch string
	if err := rig.admin.QueryRowContext(context.Background(), `EXEC admin.change_feed_reset_epoch`).Scan(&epoch); err != nil {
		t.Fatalf("reset_epoch: %v", err)
	}
	after := readMetaMS(t, rig)
	if after.epoch == before.epoch || after.epoch != epoch {
		t.Fatalf("epoch before %s, after %s, returned %s: want a new one, returned", before.epoch, after.epoch, epoch)
	}
	if after.enabled != before.enabled || after.retention != 4 {
		t.Fatalf("the switch changed: before %+v after %+v", before, after)
	}
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		for _, tb := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
			if n := countTenantMS(t, rig, tn, tb); n != 0 {
				t.Fatalf("%s of %s has %d rows after the reset", tb, tn, n)
			}
		}
	}
	for _, tb := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if n := partitionRowsMS(t, rig, tb); n != 0 {
			t.Fatalf("%s has %d rows (RLS-blind) after the reset", tb, n)
		}
	}
	if err := expiredAt(t, st, old.Epoch, 1); err != ErrChangeFeedCursorExpired {
		t.Fatalf("an old cursor after the reset: err = %v, want ErrChangeFeedCursorExpired", err)
	}
	if pos := insertAgedFeedRowMS(t, rig, rig.tenantA, "rn", 1, time.Now().UTC()); pos <= maxPos {
		t.Fatalf("a new row has position %d, not above the old maximum %d: positions must stay monotonic across epochs", pos, maxPos)
	}
}

func TestResettingTheSQLServerEpochRefusesAMissingMetaRowAndEmptiesNothing(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "st6")
	newReadFixtureMS(t, rig, "r1")
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		insertAgedFeedRowMS(t, rig, tn, "ra", 1, daysAgo(1))
		if countTenantMS(t, rig, tn, "workflow_changes") != 1 {
			t.Fatalf("PRECONDITION FAILED: %s has no row", tn)
		}
	}
	if _, err := rig.admin.ExecContext(context.Background(), `DELETE FROM dbo.change_feed_meta`); err != nil {
		t.Fatalf("setup: delete the meta row: %v", err)
	}
	_, err := rig.admin.ExecContext(context.Background(), `EXEC admin.change_feed_reset_epoch`)
	if err == nil || !strings.Contains(err.Error(), "no row") {
		t.Errorf("reset with no meta row: err = %v, want the 50050 refusal", err)
	}
	for _, tn := range []string{rig.tenantA, rig.tenantB} {
		if n := countTenantMS(t, rig, tn, "workflow_changes"); n != 1 {
			t.Errorf("tenant %s has %d rows after a refused reset, want 1: the TRUNCATEs committed", tn, n)
		}
	}
}

package engine

import (
	"database/sql"
	"strconv"
	"testing"
)

// cleat#4553, slice 3a. Helpers shared by the tests of the change feed's sweeper. No Test function lives here.

// feedXmin is the cluster-wide visibility bound right now. Rows seeded below it (feedXmin - 30, say) are eligible for a sweep with no waiting.
func feedXmin(t *testing.T, db *sql.DB) uint64 {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&s); err != nil {
		t.Fatalf("reading the bound: %v", err)
	}
	x, _ := strconv.ParseUint(s, 10, 64)
	if x < 100 {
		t.Fatalf("PRECONDITION: the bound is %d, too low to seed rows below it", x)
	}
	return x
}

// seedFeedRow inserts one feed row with an explicit xid and an explicit age (a Postgres interval text such as '10 days', measured back from now()) and returns its position. The row belongs
// to `tenant` and the feedDefName definition. The scratch database is owned by a superuser, so this bypasses row-level security: the sweep under test is what is being exercised.
func seedFeedRow(t *testing.T, db *sql.DB, tenant, runID string, xid uint64, age string) ChangeFeedPosition {
	t.Helper()
	var seq int64
	err := db.QueryRow(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, xid, changed_at)
		VALUES ($1, $2, $3, 1, 'created', $4::text::xid8, now() - $5::interval) RETURNING seq`,
		tenant, feedDefName, runID, strconv.FormatUint(xid, 10), age).Scan(&seq)
	if err != nil {
		t.Fatalf("seed feed row %s: %v", runID, err)
	}
	return ChangeFeedPosition{XID: xid, Seq: seq}
}

func feedRowPresent(t *testing.T, db *sql.DB, runID string) bool {
	t.Helper()
	return feedCount(t, db, runID) > 0
}

func markRow(t *testing.T, db *sql.DB, tenant string) (pos ChangeFeedPosition, ok bool) {
	t.Helper()
	var x string
	err := db.QueryRow(`SELECT low_water_xid::text, low_water_seq FROM workflow_change_marks WHERE tenant_id = $1`, tenant).Scan(&x, &pos.Seq)
	if err == sql.ErrNoRows {
		return pos, false
	}
	if err != nil {
		t.Fatalf("reading the mark: %v", err)
	}
	pos.XID, _ = strconv.ParseUint(x, 10, 64)
	return pos, true
}

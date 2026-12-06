package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestASweepPicksTheNumericallyHighestEligiblePositionNotInDecimalStringOrder checks
// the differing-width known-positive (READ: seedFeedRow accepts explicit xids).
func TestASweepPicksTheNumericallyHighestEligiblePositionNotInDecimalStringOrder(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_digit_order", false)
	enableFeed(t, db, schema)
	nine := seedFeedRow(t, db, store.tenantID, "digit-9", 9, "10 days")
	hundred := seedFeedRow(t, db, store.tenantID, "digit-100", 100, "10 days")
	r := sweepOnce(t, store)
	if r.Bound <= hundred.XID {
		t.Fatalf("PRECONDITION: bound %d must pass xid %d", r.Bound, hundred.XID)
	}
	if !r.Swept || r.P != hundred {
		t.Fatalf("P = %+v (Swept=%v), want numeric maximum %+v; decimal-string order picks xid %d ('9' > '100')", r.P, r.Swept, hundred, nine.XID)
	}
	for _, id := range []string{"digit-9", "digit-100"} {
		if feedRowPresent(t, db, id) {
			t.Errorf("%s survived the numeric prefix sweep", id)
		}
	}
	if m, ok := markRow(t, db, store.tenantID); !ok || m != hundred {
		t.Errorf("mark = %+v (present %v), want %+v", m, ok, hundred)
	}
}

const sweepFindStmt = `SELECT xid::text, seq FROM workflow_changes
 WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
 ORDER BY (xid::text)::xid8 DESC, seq DESC LIMIT 1`

// TestTheSweepsFindPSortsByTheNumericXid8Expression checks the sort binding.
// READ: bootstrapScratchDB connects as the scratch owner; EXPLAIN without ANALYZE
// does not execute the statement. Production RLS plans remain UNMEASURED here;
// measuring them requires a non-owner connection with the production tenant context.
func TestTheSweepsFindPSortsByTheNumericXid8Expression(t *testing.T) {
	src, err := os.ReadFile("store_change_feed_sweep.go")
	if err != nil {
		t.Fatal(err)
	}
	collapse := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if !strings.Contains(collapse(string(src)), collapse(sweepFindStmt)) {
		t.Fatal("the test's statement is not the sweeper's any more")
	}
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_plan", false)
	enableFeed(t, db, schema)
	base := feedXmin(t, db)
	for i := uint64(0); i < 60; i++ {
		seedFeedRow(t, db, store.tenantID, fmt.Sprintf("plan-%d", i), base-60+i, "10 days")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, "ANALYZE workflow_changes"); err != nil {
		t.Fatal(err)
	}
	var cutoff time.Time
	var bound string
	if err := db.QueryRowContext(ctx, `SELECT now() - retention, pg_snapshot_xmin(pg_current_snapshot())::text FROM change_feed_meta`).Scan(&cutoff, &bound); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := db.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+sweepFindStmt, store.tenantID, cutoff, bound).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	type planNode struct {
		NodeType string            `json:"Node Type"`
		SortKey  []string          `json:"Sort Key"`
		Plans    []json.RawMessage `json:"Plans"`
	}
	var roots []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &roots); err != nil {
		t.Fatal(err)
	}
	found := false
	var walk func(json.RawMessage)
	walk = func(raw json.RawMessage) {
		var node planNode
		if err := json.Unmarshal(raw, &node); err != nil {
			t.Fatal(err)
		}
		if node.NodeType == "Sort" {
			found = true
			t.Logf("Sort Key: %v", node.SortKey)
			if !strings.Contains(strings.Join(node.SortKey, " "), "::xid8") {
				t.Errorf("Sort Key %v lacks the numeric ::xid8 expression", node.SortKey)
			}
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	for _, root := range roots {
		walk(root.Plan)
	}
	if !found {
		t.Fatalf("no Sort node: bare-column order can choose the primary-key backward walk; re-measure the bars before accepting this plan: %s", raw)
	}
}

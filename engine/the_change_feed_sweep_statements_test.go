package engine

// cleat#4740. The sweeper's three measured statements, in ONE untagged file, and the check that they are still the
// statements engine/store_change_feed_sweep.go runs. No Test function lives here.
//
// Untagged on purpose: the //go:build pgfeedmeasure measurement (engine/the_change_feed_sweeps_scan_cost_measure_test.go)
// and the untagged plan-shape test (engine/the_sweeps_scan_uses_the_new_index_test.go) both compile into package engine,
// so a second copy of these declarations would be a duplicate-declaration build failure under -tags pgfeedmeasure. One
// copy, one source of truth, both builds see it.
//
// The text is verbatim from engine/store_change_feed_sweep.go: step 2 at :68-71, step 3 at :83-85, step 6 at :133-136.
// collapseWhitespace below makes the comparison independent of the source's indentation.

import (
	"os"
	"strings"
	"testing"
)

const sweepFindPSQL = `SELECT xid::text, seq FROM workflow_changes
		  WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
		  ORDER BY xid DESC, seq DESC LIMIT 1`

const sweepDeletePrefixSQL = `DELETE FROM workflow_changes WHERE tenant_id = $1 AND (xid, seq) <= ($2::text::xid8, $3::bigint)`

const sweepDeleteHeadsSQL = `DELETE FROM workflow_change_heads h
		  WHERE h.tenant_id = $1 AND h.changed_at < $2
		    AND NOT EXISTS (SELECT 1 FROM workflow_payloads p WHERE p.tenant_id = h.tenant_id AND p.id = h.run_id)`

func collapseWhitespace(s string) string { return strings.Join(strings.Fields(s), " ") }

// assertStatementsMatchTheSweeper is the known-positive that the thing measured is the thing shipped: a change to the
// sweeper's SQL makes the measurement fail instead of silently measuring a statement that no longer runs.
func assertStatementsMatchTheSweeper(t *testing.T) {
	t.Helper()
	src, err := os.ReadFile("store_change_feed_sweep.go") // go test's working directory is the package directory
	if err != nil {
		t.Fatalf("reading the sweeper: %v", err)
	}
	collapsed := collapseWhitespace(string(src))
	for _, s := range []string{sweepFindPSQL, sweepDeletePrefixSQL, sweepDeleteHeadsSQL} {
		if !strings.Contains(collapsed, collapseWhitespace(s)) {
			t.Fatalf("the measurement's statement is not the sweeper's any more: %q", firstLine(s))
		}
	}
}

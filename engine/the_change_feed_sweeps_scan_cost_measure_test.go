//go:build pgfeedmeasure

package engine

// cleat#4740. MEASUREMENT ONLY, in no CI build: //go:build pgfeedmeasure, like engine/mysql_change_feed_cost_measure_test.go,
// engine/mssql_claim_throughput_measure_test.go and cmd/cleat-worker/held_runs_gate_measure_test.go.
//
// TestTheChangeFeedSweepsScanCost FAILS rather than skipping when no PostgreSQL DSN is set, because a measurement that
// quietly skipped would be published as a number. TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects
// SKIPS without one: it has one skip site, which fires before any connection, recorded in scripts/skip-baseline.txt.
// No scripts/skip-ledger.d/ fragment, because no CI job builds this tag (cleat#5018).
//
//	/usr/bin/time -l go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanCost$' -count=1 -v -timeout 150m
//	go test ./engine/ -tags pgfeedmeasure -run '^TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects$' -count=1 -v -timeout 5m
//
// What it measures: the three statements of engine/store_change_feed_sweep.go (step 2, find P; step 3, delete the
// prefix; step 6, the heads) — EXPLAIN (ANALYZE, BUFFERS, SETTINGS) of each, and the whole transaction — on a feed
// built to the shape TASK.md describes. Stage 1 is REAL: runs created through the store with the feed on, so the
// triggers of migration 016 write the rows, and only their SHAPE is copied. Stage 2 is SYNTHETIC (INSERT ... SELECT
// from generate_series) and labelled so everywhere. ONE container on ONE machine; the numbers describe the container
// named in the PR body, not a production deployment.
//
// Exercise it with a scratch database it creates and drops (bootstrapScratchDB). It reads and writes no other database.
//
// Environment:
//   CLEAT_TEST_POSTGRES (or CLEAT_TEST_DB)  the container this run names (required)
//   CLEAT_FEED_MEASURE_SELFTEST_ONLY=1      TestTheChangeFeedSweepsScanCost only: run only the statement-fidelity and scan_rows
//                                           parse checks, no database (for the mutant). The lossy-bitmap fixture ignores it.
//   CLEAT_FEED_MEASURE_LOSSY_EXACT=1        the lossy-bitmap fixture's exact comparison; set it ONLY on the digest-pinned
//                                           16.14 image (Re-derivation in the doc)
//   CLEAT_FEED_MEASURE_SKIP=<id,id>         cut these case ids; each prints UNMEASURED (cut) and is excluded
//   CLEAT_FEED_MEASURE_ONLY=<id,id>         run ONLY these case ids (everything else, Stage 1 included, prints UNMEASURED)
//   CLEAT_FEED_MEASURE_XID_BASE=<n>         run the digit_boundary case with xid base n (1000000 re-derives the numeric-order
//                                           positive control); off by default, because its seed crosses a digit width
//   CLEAT_FEED_MEASURE_INDEX_BUILD_TIME=<name|both>  at first_5m, time CREATE INDEX for that candidate name

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// statePadBytes is CHOSEN, not measured: Stage 1 publishes one query_state per run whose `pad` field is this long, so
	// the feed rows carry a state width in the range a real workflow's query_state reaches (it is what gives Stage 1 a
	// p90 far above its p50, which Stage 2 then copies as a distribution). The page prints this value, the p50, the p90
	// and the unpadded p50, so the widths Stage 2 copies are not hidden choices.
	statePadBytes = 200

	// inversionPeriod is CHOSEN (design section 6 names the phenomenon, not a rate). It is prime, so it is coprime to
	// rowsPerRun and to rowsPerRun*tenants for every rowsPerRun < 97 and every tenant count this run uses.
	inversionPeriod = 97

	// realRunTarget is Stage 1's size. Stage 1's SHAPE is what Stage 2 copies; 2,000 runs is enough for a stable p50.
	realRunTarget = 2000

	// READ (docs/benchmarks/change-feed-sweeper-scan.md section 1d): cleat#4740's seed used one
	// decimal width to avoid its text-order defect.
	// Keep that seed comparable after cleat#4796's numeric-order fix; digit_boundary is the positive control.
	sweepXIDBase = uint64(20_000_000)
)

// The sweeper's three measured statements, verbatim from engine/store_change_feed_sweep.go, and the check that they are
// still the statements it runs. The comparison collapses whitespace, so it is independent of the source's indentation
// and does not pin a line number that an earlier edit can shift.
const sweepFindPSQL = `SELECT xid::text, seq FROM workflow_changes
		  WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
		  ORDER BY (xid::text)::xid8 DESC, seq DESC LIMIT 1`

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

var (
	sweepExecTimeRe   = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)
	sweepBuffersRe    = regexp.MustCompile(`Buffers: shared hit=(\d+)(?: read=(\d+))?`)
	sweepActualRowsRe = regexp.MustCompile(`actual time=[0-9.]+\.\.[0-9.]+ rows=(\d+)`)
	sweepNodeRe       = regexp.MustCompile(`actual time=[0-9.]+\.\.[0-9.]+ rows=(\d+) loops=(\d+)`)
	sweepRemovedRe    = regexp.MustCompile(`Rows Removed by Filter: (\d+)`)
	sweepRecheckRe    = regexp.MustCompile(`Rows Removed by Index Recheck: (\d+)`)
)

type sweepPlanFacts struct {
	Text      string
	ExecMs    float64
	Hit       int64
	Read      int64
	Rows      int64 // the root node's actual rows
	ChildRows int64 // the root's direct child's actual rows: a DELETE without RETURNING reports 0 at the ModifyTable root, and this is what it deleted
	Removed   int64
	// RecheckRemoved: loops-corrected sum of "Rows Removed by Index Recheck" over every node. Kept apart from Removed,
	// which is logged as removed_by_filter.
	RecheckRemoved int64
	// ScanRows: for each scan node, (actual rows + Rows Removed by Filter + Rows Removed by Index Recheck) x loops,
	// summed. A scan node is a node whose name contains "Scan", EXCEPT "Bitmap Index Scan": its rows are TIDs that the
	// Bitmap Heap Scan above it re-reads, so counting both would count those rows twice. Defined for the plan shapes
	// assertScanRowsParse covers: seq, parallel seq, index-only, exact bitmap heap, lossy bitmap heap, and parallel
	// bitmap heap with recheck. On those it is the visible rows the scan nodes examined. Two limits: a tuple rejected as
	// invisible (dead, or not yet visible) appears in no EXPLAIN counter, so it is not counted; and "Subquery Scan",
	// "CTE Scan", "Function Scan", "Values Scan", "WorkTable Scan" and "Named Tuplestore Scan" match the name rule but
	// read no heap, and "Foreign Scan" and "Custom Scan" count non-heap rows, so a plan containing one is outside the
	// definition: explainAnalyze refuses such a plan (OutsideDefinition) rather than report a number. A parallel node
	// reports three per-loop averages, each rounded on its own, so the count is APPROXIMATE for it: off by at most
	// 1.5 x loops per scan node (0.5 x loops from each of rows, removed-by-filter and removed-by-recheck).
	ScanRows int64
	// OutsideDefinition names the first node whose name matches the scan rule but reads no heap ("Subquery Scan",
	// "CTE Scan", "Function Scan"); empty when there is none.
	OutsideDefinition string
	RootNode          string
}

// sweepOutsideScanNodes: scan nodes that match the "Scan" name rule but are outside scan_rows' definition.
var sweepOutsideScanNodes = []string{"Subquery Scan", "CTE Scan", "Function Scan", "Values Scan", "WorkTable Scan",
	"Named Tuplestore Scan", "Foreign Scan", "Custom Scan"}

func parseSweepPlan(text string) sweepPlanFacts {
	f := sweepPlanFacts{Text: text}
	if m := sweepExecTimeRe.FindStringSubmatch(text); m != nil {
		f.ExecMs, _ = strconv.ParseFloat(m[1], 64)
	}
	if m := sweepBuffersRe.FindStringSubmatch(text); m != nil {
		f.Hit, _ = strconv.ParseInt(m[1], 10, 64)
		if m[2] != "" {
			f.Read, _ = strconv.ParseInt(m[2], 10, 64)
		}
	}
	if m := sweepActualRowsRe.FindStringSubmatch(text); m != nil {
		f.Rows, _ = strconv.ParseInt(m[1], 10, 64)
	}
	// "Rows Removed by Filter" and "Rows Removed by Index Recheck" are both PER LOOP, so a parallel node's count multiplies by its loops. Walk the lines so
	// each removed-count is attributed to the node line above it.
	loops := int64(1)
	inScan := false // the most recent node is a scan node whose filter removals count as rows read
	rootSeen, childSeen := false, false
	for _, line := range strings.Split(text, "\n") {
		if m := sweepNodeRe.FindStringSubmatch(line); m != nil {
			loops, _ = strconv.ParseInt(m[2], 10, 64)
			name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "->"))
			if i := strings.Index(name, "  ("); i >= 0 {
				name = name[:i]
			}
			inScan = strings.Contains(name, "Scan") && !strings.Contains(name, "Bitmap Index Scan")
			if inScan {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				f.ScanRows += n * loops
				for _, bad := range sweepOutsideScanNodes {
					if strings.Contains(name, bad) && f.OutsideDefinition == "" {
						f.OutsideDefinition = name
					}
				}
			}
			if !rootSeen {
				rootSeen = true
				continue
			}
			// The FIRST "->" line after the root is the direct child. A child that genuinely returned 0 must not be
			// overwritten by a deeper node's count (a Delete whose anti-join matched nothing deletes 0, and the scan
			// beneath it still reports every row it looked at).
			if !childSeen && strings.Contains(line, "->") {
				f.ChildRows, _ = strconv.ParseInt(m[1], 10, 64)
				childSeen = true
			}
		}
		if m := sweepRemovedRe.FindStringSubmatch(line); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			f.Removed += n * loops
			if inScan {
				f.ScanRows += n * loops
			}
		}
		if m := sweepRecheckRe.FindStringSubmatch(line); m != nil {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			f.RecheckRemoved += n * loops
			if inScan {
				f.ScanRows += n * loops
			}
		}
	}
	if line := firstLine(text); line != "" {
		if i := strings.Index(line, "  (actual"); i >= 0 {
			line = line[:i]
		}
		f.RootNode = strings.TrimSpace(line)
	}
	return f
}

func sweepMeasureMedian(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := append([]float64{}, xs...)
	sort.Float64s(c)
	return c[len(c)/2]
}

func sweepMeasureSpread(xs []float64) (lo, hi float64) {
	if len(xs) == 0 {
		return 0, 0
	}
	c := append([]float64{}, xs...)
	sort.Float64s(c)
	return c[0], c[len(c)-1]
}

func sweepFloatsText(xs []float64) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.FormatFloat(x, 'f', 1, 64)
	}
	return strings.Join(parts, "/")
}

func sweepLoadAverage() string {
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return "unknown"
	}
	return strings.Trim(strings.TrimSpace(string(out)), "{} ")
}

// explainAnalyze runs EXPLAIN (ANALYZE, BUFFERS, SETTINGS) <statement> with the parameters bound through the extended
// query protocol's UNNAMED statement — the same call the sweeper makes (tx.QueryRowContext(ctx, stmt, args...)), and a
// custom plan every execution. A DELETE runs: the caller is inside a transaction and rolls it back.
func explainAnalyze(t *testing.T, ctx context.Context, conn *sql.Conn, stmt string, args ...any) sweepPlanFacts {
	t.Helper()
	rows, err := conn.QueryContext(ctx, "EXPLAIN (ANALYZE, BUFFERS, SETTINGS) "+stmt, args...)
	if err != nil {
		t.Fatalf("EXPLAIN ANALYZE %q: %v", firstLine(stmt), err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scanning the plan: %v", err)
		}
		b.WriteString(line + "\n")
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the plan: %v", err)
	}
	f := parseSweepPlan(b.String())
	if f.OutsideDefinition != "" {
		t.Fatalf("UNMEASURED: the plan contains %q, which reads no heap and is outside scan_rows' definition:\n%s", f.OutsideDefinition, f.Text)
	}
	return f
}

// explainEstimate returns the top node's estimated rows and the whole plan as JSON. Used by the binding control: if the
// planner never sees the parameter value, two very different values produce the same estimate.
func explainEstimate(t *testing.T, ctx context.Context, conn *sql.Conn, stmt string, args ...any) (float64, string) {
	t.Helper()
	rows, err := conn.QueryContext(ctx, "EXPLAIN (FORMAT JSON) "+stmt, args...)
	if err != nil {
		t.Fatalf("EXPLAIN (FORMAT JSON) %q: %v", firstLine(stmt), err)
	}
	defer rows.Close()
	var raw string
	if rows.Next() {
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scanning the JSON plan: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the JSON plan: %v", err)
	}
	var doc []struct {
		Plan struct {
			PlanRows float64 `json:"Plan Rows"`
		} `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil || len(doc) == 0 {
		t.Fatalf("parsing the JSON plan: %v (%d bytes)", err, len(raw))
	}
	return doc[0].Plan.PlanRows, raw
}

// inSweepTx runs fn inside BEGIN; set_config('cleat.tenant_id', …); … ; ROLLBACK on ONE pinned connection. The ROLLBACK
// is deferred, so a t.Fatalf between the BEGIN and the end (anywhere in fn) still closes the transaction before the
// connection returns to the pool — CONTRACT: an open transaction a test holds is closed on every exit path.
func inSweepTx(t *testing.T, ctx context.Context, conn *sql.Conn, tenant string, fn func()) {
	t.Helper()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatalf("BEGIN: %v", err)
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		rbCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, _ = conn.ExecContext(rbCtx, "ROLLBACK")
		cancel()
	}()
	if _, err := conn.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenant); err != nil {
		t.Fatalf("set_config cleat.tenant_id: %v", err)
	}
	fn()
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("ROLLBACK: %v", err)
	}
	finished = true
}

func vacuumAnalyze(t *testing.T, db *sql.DB, tables ...string) {
	t.Helper()
	for _, tbl := range tables {
		if _, err := db.Exec("VACUUM (ANALYZE) " + tbl); err != nil {
			t.Fatalf("VACUUM (ANALYZE) %s: %v", tbl, err)
		}
	}
}

func sweepCount(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", query, err)
	}
	return n
}

func sweepTenantUUID(n int) string {
	return fmt.Sprintf("00000000-0000-0000-0000-%012d", n)
}

// dropCandidateIndexes is a PRECONDITION, not tidying: if a later migration ever ships one of these two index names,
// bootstrapScratchDB applies it to every scratch database, so without the drop the "before" rows would already carry it
// and the page's "without the index" figure could not be re-derived by the command the page publishes. Until then the
// drops match nothing and the row still prints candidate_indexes=none.
func dropCandidateIndexes(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, name := range []string{"idx_workflow_changes_sweep_position", "idx_workflow_changes_sweep_time"} {
		if _, err := db.Exec("DROP INDEX IF EXISTS " + name); err != nil {
			t.Fatalf("dropping a candidate index: %v", err)
		}
	}
}

func candidateIndexesPresent(t *testing.T, db *sql.DB) string {
	t.Helper()
	var names []string
	rows, err := db.Query(`SELECT indexname FROM pg_indexes WHERE tablename = 'workflow_changes' AND indexname = ANY($1) ORDER BY indexname`,
		[]string{"idx_workflow_changes_sweep_position", "idx_workflow_changes_sweep_time"})
	if err != nil {
		t.Fatalf("reading candidate indexes: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scanning an index name: %v", err)
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, "+")
}

func disableAutovacuum(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`ALTER TABLE workflow_changes SET (autovacuum_enabled = false, toast.autovacuum_enabled = false)`,
		`ALTER TABLE workflow_change_heads SET (autovacuum_enabled = false)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("disabling autovacuum: %v", err)
		}
	}
}

// sweepRealShape is Stage 1's measured row shape, which Stage 2 copies. low and high are length(state::text) less the
// 9 bytes of the generator's JSON wrapper. highEvery is how many rows carry `high`, derived from the measured mean:
// a uniform p50 seed would stand in for a distribution whose mean is about 4.9x its p50, and statement 2 is a
// sequential scan, so its buffers scale with the mean width rather than the p50.
type sweepRealShape struct {
	low, high, highEvery, rowsPerRun int64
}

// stage1FallbackShape is the shape the page records for Stage 1, used only when CLEAT_FEED_MEASURE_ONLY cuts Stage 1
// (the digit_boundary case does not need the real stage, and re-running it should not need 2,000 store calls).
var stage1FallbackShape = sweepRealShape{low: 5, high: 226, highEvery: 4, rowsPerRun: 4}

// seedSynthetic builds the feed at the shape Stage 1 reported. Order: instances → payloads → heads → feed rows →
// ANALYZE. The feed switch is never turned on here (a synthetic workflow_payloads insert with it on would fire the
// 016 trigger and write real feed rows); the measured statements do not read the switch.
func seedSynthetic(t *testing.T, db *sql.DB, rows int64, spanDays, tenants int, shape sweepRealShape, base uint64) {
	t.Helper()
	rowsPerRun := shape.rowsPerRun
	if rows%rowsPerRun != 0 {
		t.Fatalf("SEED: %d rows is not a multiple of rows_per_run=%d", rows, rowsPerRun)
	}
	if shape.highEvery < 1 {
		t.Fatalf("SEED: highEvery=%d is not a positive stride", shape.highEvery)
	}
	runs := rows / rowsPerRun
	step := func(name, query string, args ...any) {
		start := time.Now()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		t.Logf("PGFEEDSWEEP|seed_step=%s|ms=%d", name, time.Since(start).Milliseconds())
	}

	step("instances", `
INSERT INTO workflow_instances (id, tenant_id)
SELECT 'syn-' || r || '-' || (r % $2),
       ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid
  FROM generate_series(0, $1 - 1) r`, runs, tenants)

	// One run in five keeps no payload: the tombstone shape statement 6's NOT EXISTS sees.
	// The rule is on the run's index WITHIN ITS TENANT (r / tenants), not on r: r % 5 aliases with the tenant stride
	// 5 divides, so at 20 tenants every one of tenant 1's runs would be a tombstone and at others none would be —
	// the same aliasing class as g % 100 for the inversions, and it would make statement 6 measure the wrong work.
	step("payloads", `
INSERT INTO workflow_payloads (id, tenant_id)
SELECT 'syn-' || r || '-' || (r % $2),
       ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid
  FROM generate_series(0, $1 - 1) r
 WHERE (r / $2) % 5 <> 0`, runs, tenants)

	// Every head is older than the cutoff: the conservative (worst) shape for statement 6.
	step("heads", `
INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq, last_status, changed_at)
SELECT ('00000000-0000-0000-0000-' || lpad(((r % $2) + 1)::text, 12, '0'))::uuid,
       'syn-' || r || '-' || (r % $2), 1, 'done', now() - interval '10 days'
  FROM generate_series(0, $1 - 1) r`, runs, tenants)

	// seq is written explicitly (OVERRIDING SYSTEM VALUE) so the (xid, seq) order is exactly generate_series order,
	// whatever the parallel plan does. The inversion period MUST be coprime to rowsPerRun*tenants: 97 is prime.
	// The state width is Stage 1's DISTRIBUTION, not its p50: one row in highEvery is `high` bytes and the rest `low`,
	// so the mean width matches the measured mean. A seq scan's buffers scale with the mean, not the median.
	step("changes", `
INSERT INTO workflow_changes
       (tenant_id, def_name, run_id, change_seq, status, kind, changed_at, state, xid, seq)
OVERRIDING SYSTEM VALUE
SELECT ('00000000-0000-0000-0000-' || lpad(((((g - 1) / $2) % $3) + 1)::text, 12, '0'))::uuid,
       'def-' || ((g - 1) % 10),
       'syn-' || ((g - 1) / $2) || '-' || (((g - 1) / $2) % $3),
       1 + (g - 1) % $2,
       (ARRAY['running','done',NULL]::text[])[1 + (g - 1) % 3],
       (ARRAY['created','changed','changed','changed','deleted']::text[])[1 + (g - 1) % 5],
       now() - ($4::int * interval '1 day') * (1.0 - (g - 1)::float8 / $1),
       jsonb_build_object('k', repeat('x', CASE WHEN (g - 1) % $7 = $7 - 1 THEN $6::int ELSE $5::int END)),
       (($8::bigint + g - CASE WHEN g % 97 = 0 THEN 5000 ELSE 0 END)::bigint)::text::xid8,
       g
  FROM generate_series(1, $1) g`, rows, rowsPerRun, tenants, spanDays, shape.low, shape.high, shape.highEvery, int64(base))

	step("sequence", `SELECT setval('workflow_changes_seq_seq', (SELECT max(seq) FROM workflow_changes))`)
}

func printSeedRow(t *testing.T, db *sql.DB, id string, rows int64, tenants int, spanDays int, shape sweepRealShape, seedMs int64, base uint64, allowMixedDigits bool) {
	t.Helper()
	var minLen, maxLen, meanLen sql.NullFloat64
	if err := db.QueryRow(`SELECT min(length(state::text)), max(length(state::text)), avg(length(state::text)) FROM workflow_changes`).
		Scan(&minLen, &maxLen, &meanLen); err != nil {
		t.Fatalf("reading the state width: %v", err)
	}
	var minDigits, maxDigits int64
	if err := db.QueryRow(`SELECT min(length(xid::text)), max(length(xid::text)) FROM workflow_changes`).Scan(&minDigits, &maxDigits); err != nil {
		t.Fatalf("reading the xid width: %v", err)
	}
	t.Logf("PGFEEDSWEEP|seed=%s|rows=%d|tenants=%d|span=%dd|rows_per_run=%d|state_low=%d|state_high=%d|state_high_every=%d|state_len_min=%.0f|state_len_max=%.0f|state_len_mean=%.1f|xid_digits_min=%d|xid_digits_max=%d|seed_ms=%d|base_xid=%d|changes_bytes=%d|analyzed=yes",
		id, rows, tenants, spanDays, shape.rowsPerRun, shape.low, shape.high, shape.highEvery, minLen.Float64, maxLen.Float64, meanLen.Float64,
		minDigits, maxDigits, seedMs, base,
		sweepCount(t, db, `SELECT pg_total_relation_size('workflow_changes')`))
	// READ: preserve the single-width seed used by cleat#4740 for comparable arithmetic.
	// digit_boundary is exempt so it can check numeric ordering across decimal widths.
	if minDigits != maxDigits && !allowMixedDigits {
		t.Fatalf("PRECONDITION: seeded xids span %d..%d decimal digits; only digit_boundary may change the historical seed's width", minDigits, maxDigits)
	}
}

// controlInversions is PER TENANT: the global fraction reads ≈1 % even when every inversion sits in one tenant, which
// is exactly the aliasing g % 100 had. A tenant with ≥500 rows outside [0.5, 2.0] stops the run.
func controlInversions(t *testing.T, db *sql.DB, id string, tenants int) {
	t.Helper()
	rows, err := db.Query(`
WITH ordered AS (
  SELECT tenant_id, seq, xid, lag(xid) OVER (PARTITION BY tenant_id ORDER BY seq) AS prev_xid
    FROM workflow_changes)
SELECT tenant_id::text, count(*) AS rows,
       count(*) FILTER (WHERE prev_xid IS NOT NULL AND xid < prev_xid) AS inversions,
       round(100.0 * count(*) FILTER (WHERE prev_xid IS NOT NULL AND xid < prev_xid)
             / nullif(count(*) FILTER (WHERE prev_xid IS NOT NULL), 0), 3) AS pct
  FROM ordered GROUP BY tenant_id ORDER BY tenant_id`)
	if err != nil {
		t.Fatalf("inversion control: %v", err)
	}
	defer rows.Close()
	var pcts []float64
	var bad []string
	type trow struct {
		tenant string
		n, inv int64
		pct    float64
	}
	var all []trow
	for rows.Next() {
		var r trow
		if err := rows.Scan(&r.tenant, &r.n, &r.inv, &r.pct); err != nil {
			t.Fatalf("scanning the inversion control: %v", err)
		}
		all = append(all, r)
		pcts = append(pcts, r.pct)
		if r.n >= 500 && (r.pct < 0.5 || r.pct > 2.0) {
			bad = append(bad, fmt.Sprintf("%s rows=%d inversions=%d pct=%.3f", r.tenant, r.n, r.inv, r.pct))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading the inversion control: %v", err)
	}
	if tenants <= 20 {
		for _, r := range all {
			t.Logf("PGFEEDSWEEP|inversion|case=%s|tenant=%s|rows=%d|inversions=%d|pct=%.3f", id, r.tenant, r.n, r.inv, r.pct)
		}
	} else {
		sort.Float64s(pcts)
		t.Logf("PGFEEDSWEEP|inversion|case=%s|tenants=%d|min_pct=%.3f|median_pct=%.3f|max_pct=%.3f",
			id, len(all), pcts[0], pcts[len(pcts)/2], pcts[len(pcts)-1])
	}
	if len(bad) > 0 {
		t.Fatalf("INVERSION CONTROL FAILED (aliasing): a tenant with >=500 rows is outside [0.5,2.0]: %s", strings.Join(bad, "; "))
	}
}

type sweepCase struct {
	id            string
	rows          int64
	spanDays      int
	tenants       int
	firstSweep    bool
	delReps       int
	txnReps       int
	cutoffAdvance time.Duration // steady_1m_dayafter only: the next day's pass
	boundRows     int64         // rows the BOUND must clear; defaults to rows. The day-after case reads a smaller table whose xids are still the original seed's.
	baseOverride  uint64        // digit_boundary only: its seed crosses a decimal digit boundary on purpose
}

// caseBase is the xid base this case seeds above. Every case but digit_boundary uses the run's one base, so the
// visibility-bound precondition in runRealStage covers them.
func caseBase(base uint64, cfg sweepCase) uint64 {
	if cfg.baseOverride != 0 {
		return cfg.baseOverride
	}
	return base
}

type sweepCaseRow struct {
	caseID                                             string
	seedRows                                           int64
	tenants                                            int
	tenant                                             string
	span                                               string
	rowsPerRun                                         int64
	kind                                               string
	changesRows, headsRows, changesRowsT1, headsRowsT1 int64
	changesBytes                                       int64
	cutoff                                             time.Time
	bound                                              string
	planCache                                          string
	candidates                                         string
}

func (r sweepCaseRow) prefix() string {
	return fmt.Sprintf("PGFEEDSWEEP|case=%s|seed_rows=%d|changes_rows=%d|heads_rows=%d|changes_rows_t1=%d|heads_rows_t1=%d|tenants=%d|tenant=%s|span=%s|rows_per_run=%d|kind=%s|changes_bytes=%d|cutoff=%s|bound=%s|load=%s",
		r.caseID, r.seedRows, r.changesRows, r.headsRows, r.changesRowsT1, r.headsRowsT1, r.tenants, r.tenant, r.span,
		r.rowsPerRun, r.kind, r.changesBytes, r.cutoff.UTC().Format(time.RFC3339), r.bound, sweepLoadAverage())
}

func sweepCaseRowFor(t *testing.T, db *sql.DB, cfg sweepCase, tenant string, rowsPerRun int64, cutoff time.Time, bound string, planCache string, candidates string) sweepCaseRow {
	t.Helper()
	r := sweepCaseRow{
		caseID: cfg.id, seedRows: cfg.rows, tenants: cfg.tenants, tenant: tenant,
		span: fmt.Sprintf("%dd", cfg.spanDays), rowsPerRun: rowsPerRun,
		kind: "steady", changesBytes: sweepCount(t, db, `SELECT pg_total_relation_size('workflow_changes')`),
		cutoff: cutoff, bound: bound, planCache: planCache, candidates: candidates,
	}
	if cfg.firstSweep {
		r.kind = "first"
	}
	r.changesRows = sweepCount(t, db, `SELECT count(*) FROM workflow_changes`)
	r.headsRows = sweepCount(t, db, `SELECT count(*) FROM workflow_change_heads`)
	r.changesRowsT1 = sweepCount(t, db, `SELECT count(*) FROM workflow_changes WHERE tenant_id = $1`, tenant)
	r.headsRowsT1 = sweepCount(t, db, `SELECT count(*) FROM workflow_change_heads WHERE tenant_id = $1`, tenant)
	return r
}

func logStatementRow(t *testing.T, r sweepCaseRow, stmt string, reps, discarded int, times []float64, f sweepPlanFacts, deleted int64) {
	t.Helper()
	med := sweepMeasureMedian(times)
	lo, hi := sweepMeasureSpread(times)
	stmtRows := f.Rows
	if stmt != "2" {
		// A DELETE without RETURNING reports 0 rows at its ModifyTable root; the root's direct child is the
		// subtree that produced the rows it consumed, and that child's actual rows is the deleted count.
		deleted = f.ChildRows
		stmtRows = 0
	}
	t.Logf("%s|stmt=%s|reps=%d|discarded=%d|facts_rep=last|median_ms=%.1f|spread_ms=%.1f..%.1f|runs_ms=%s|hit=%d|read=%d|stmt_rows=%d|deleted=%d|removed_by_filter=%d|removed_by_recheck=%d|scan_rows=%d|plan=%s|rls=bypassed|plan_cache_mode=%s|candidate_indexes=%s",
		r.prefix(), stmt, reps, discarded, med, lo, hi, sweepFloatsText(times), f.Hit, f.Read, stmtRows, deleted, f.Removed, f.RecheckRemoved, f.ScanRows, f.RootNode, r.planCache, r.candidates)
	// The denominator beside the verdict, TENANT-SCOPED: on a multi-tenant table the whole-table count is a different
	// population, so deleted/table-count would read as 1 % where the case is a 20 % cut of the measured tenant.
	switch stmt {
	case "3":
		if r.changesRowsT1 > 0 {
			t.Logf("%s|control=stmt3|deleted=%d|changes_rows_t1=%d|pct_of_tenant_rows=%.2f", r.prefix(), deleted, r.changesRowsT1, 100*float64(deleted)/float64(r.changesRowsT1))
		}
	case "6":
		if r.headsRowsT1 > 0 {
			t.Logf("%s|control=stmt6|deleted=%d|heads_rows_t1=%d|pct_of_tenant_heads=%.2f|note=fresh seed expects ~20, day-after expects ~0", r.prefix(), deleted, r.headsRowsT1, 100*float64(deleted)/float64(r.headsRowsT1))
		}
	}
}

// measureCase runs the per-statement protocol and the whole-transaction timing for one prepared database.
func measureCase(t *testing.T, db *sql.DB, cfg sweepCase, rowsPerRun int64, base uint64) {
	t.Helper()
	ctx := context.Background()
	tenant := sweepTenantUUID(1)

	var retentionSecs int64
	if err := db.QueryRow(`SELECT extract(epoch FROM retention)::bigint FROM change_feed_meta`).Scan(&retentionSecs); err != nil {
		t.Fatalf("reading retention: %v", err)
	}
	retention := time.Duration(retentionSecs) * time.Second
	var cutoff time.Time
	if err := db.QueryRow(`SELECT now() - retention FROM change_feed_meta`).Scan(&cutoff); err != nil {
		t.Fatalf("reading the cutoff: %v", err)
	}
	cutoff = cutoff.Add(cfg.cutoffAdvance)
	boundRows := cfg.rows
	if cfg.boundRows > 0 {
		boundRows = cfg.boundRows
	}
	bound := strconv.FormatUint(base+uint64(boundRows)+1000, 10)

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("pinning a connection: %v", err)
	}
	defer conn.Close()
	var planCache string
	if err := conn.QueryRowContext(ctx, `SELECT current_setting('plan_cache_mode')`).Scan(&planCache); err != nil {
		t.Fatalf("reading plan_cache_mode: %v", err)
	}

	candidates := candidateIndexesPresent(t, db)
	r := sweepCaseRowFor(t, db, cfg, tenant, rowsPerRun, cutoff, bound, planCache, candidates)
	t.Logf("%s|retention=%s|tenants_measured=1", r.prefix(), retention)

	// ---- statement 2, 5 reps (first discarded). No VACUUM: it is a plain SELECT and dirties nothing.
	var t2 []float64
	var f2 sweepPlanFacts
	for i := 0; i < 5; i++ {
		inSweepTx(t, ctx, conn, tenant, func() {
			f := explainAnalyze(t, ctx, conn, sweepFindPSQL, tenant, cutoff, bound)
			if i > 0 {
				t2 = append(t2, f.ExecMs)
			}
			f2 = f
		})
	}
	// The plan printed is the RETAINED repetition's: f2 is the last execution, and its Text is the plan whose
	// hit/read/removed_by_filter/scan_rows the stmt row reports. (Until cleat#4863 this printed repetition 1 beside
	// repetition 5's numbers.)
	t.Logf("PGFEEDSWEEP|plan_text|case=%s|stmt=2|rep=last\n%s", cfg.id, f2.Text)
	logStatementRow(t, r, "2", 5, 1, t2, f2, 0)

	// ---- P, once, BEFORE the timed transaction (a second statement-2 execution inside it would inflate bar (b)).
	var pXID sql.NullString
	var pSeq sql.NullInt64
	err = conn.QueryRowContext(ctx, sweepFindPSQL, tenant, cutoff, bound).Scan(&pXID, &pSeq)
	if err != nil && err != sql.ErrNoRows {
		t.Fatalf("reading P: %v", err)
	}
	if err == sql.ErrNoRows {
		t.Logf("%s|stmt=3|UNMEASURED (no P: the prefix delete has nothing to delete at this cutoff)", r.prefix())
	} else {
		t.Logf("%s|p_xid=%s|p_seq=%d", r.prefix(), pXID.String, pSeq.Int64)
		var t3 []float64
		var f3 sweepPlanFacts
		for i := 0; i < cfg.delReps; i++ {
			inSweepTx(t, ctx, conn, tenant, func() {
				f := explainAnalyze(t, ctx, conn, sweepDeletePrefixSQL, tenant, pXID.String, pSeq.Int64)
				if i >= sweepDiscarded(cfg.delReps) {
					t3 = append(t3, f.ExecMs)
				}
				f3 = f
			})
			if i < cfg.delReps-1 {
				vacuumAnalyze(t, db, "workflow_changes")
			}
		}
		t.Logf("PGFEEDSWEEP|plan_text|case=%s|stmt=3|rep=last\n%s", cfg.id, f3.Text)
		logStatementRow(t, r, "3", cfg.delReps, sweepDiscarded(cfg.delReps), t3, f3, 0)
	}

	// ---- statement 6, 5 reps.
	var t6 []float64
	var f6 sweepPlanFacts
	for i := 0; i < 5; i++ {
		inSweepTx(t, ctx, conn, tenant, func() {
			f := explainAnalyze(t, ctx, conn, sweepDeleteHeadsSQL, tenant, cutoff)
			if i > 0 {
				t6 = append(t6, f.ExecMs)
			}
			f6 = f
		})
		if i < 4 {
			vacuumAnalyze(t, db, "workflow_change_heads")
		}
	}
	t.Logf("PGFEEDSWEEP|plan_text|case=%s|stmt=6|rep=last\n%s", cfg.id, f6.Text)
	logStatementRow(t, r, "6", 5, 1, t6, f6, 0)

	// ---- the whole transaction, bar (b): BEGIN; set_config; stmt2; stmt3(P from the timed stmt2); stmt6; ROLLBACK.
	// The timed statement 2's OWN result feeds the timed statement 3 — one statement-2 execution, exactly as the real
	// sweeper does, so the untimed pre-read above is not charged to bar (b) and the transaction is not inflated by a
	// second copy of the thing being measured. Its rep count matches the DELETE's: 5 where the delete is small,
	// 1 at first_1m / first_5m.
	var txnTimes []float64
	var sumOfStmts []float64
	for i := 0; i < cfg.txnReps; i++ {
		var txMs, s2ms float64
		var s3, s6 sweepPlanFacts
		start := time.Now()
		inSweepTx(t, ctx, conn, tenant, func() {
			s2start := time.Now()
			var x sql.NullString
			var s sql.NullInt64
			err := conn.QueryRowContext(ctx, sweepFindPSQL, tenant, cutoff, bound).Scan(&x, &s)
			s2ms = float64(time.Since(s2start).Microseconds()) / 1000.0
			if err != nil && err != sql.ErrNoRows {
				t.Fatalf("the transaction's find P: %v", err)
			}
			if err == nil {
				s3 = explainAnalyze(t, ctx, conn, sweepDeletePrefixSQL, tenant, x.String, s.Int64)
			}
			s6 = explainAnalyze(t, ctx, conn, sweepDeleteHeadsSQL, tenant, cutoff)
		})
		txMs = float64(time.Since(start).Microseconds()) / 1000.0
		if i >= sweepDiscarded(cfg.txnReps) {
			txnTimes = append(txnTimes, txMs)
			sumOfStmts = append(sumOfStmts, s2ms+s3.ExecMs+s6.ExecMs)
		}
		if i < cfg.txnReps-1 {
			vacuumAnalyze(t, db, "workflow_changes", "workflow_change_heads")
		}
	}
	medT := sweepMeasureMedian(txnTimes)
	medS := sweepMeasureMedian(sumOfStmts)
	lo, hi := sweepMeasureSpread(txnTimes)
	t.Logf("%s|txn=2+3+6|reps=%d|discarded=%d|median_ms=%.1f|spread_ms=%.1f..%.1f|runs_ms=%s|sum_of_stmts_ms=%.1f|candidate_indexes=%s",
		r.prefix(), cfg.txnReps, sweepDiscarded(cfg.txnReps), medT, lo, hi, sweepFloatsText(txnTimes), medS, r.candidates)
}

// sweepDiscarded is 1 for a 5-rep series (the cold-cache first run) and 0 for a one-rep series, where there is no
// second run to discard the first in favour of.
func sweepDiscarded(reps int) int {
	if reps <= 1 {
		return 0
	}
	return 1
}

// controlBinding is the known-positive that the parameter values reach the planner and the executor. Control 3
// (changed_at, which has statistics) decides; control 2 (xid8, which may have none) is recorded beside it — a weak
// discriminator must not halt a correct run.
func controlBinding(t *testing.T, ctx context.Context, conn *sql.Conn, tenant string, cutoff time.Time, bound string) {
	t.Helper()
	estBound1, planBound1 := explainEstimate(t, ctx, conn, sweepFindPSQL, tenant, cutoff, "1")
	estReal, planReal := explainEstimate(t, ctx, conn, sweepFindPSQL, tenant, cutoff, bound)
	var rowsBound1 int64
	_ = conn.QueryRowContext(ctx, `SELECT count(*) FROM (`+sweepFindPSQL+`) q`, tenant, cutoff, "1").Scan(&rowsBound1)
	t.Logf("PGFEEDSWEEP|control=bound1|est_rows_bound1=%.1f|est_rows_real=%.1f|same_plan=%v|rows_with_bound1=%d",
		estBound1, estReal, planBound1 == planReal, rowsBound1)

	estOld, planOld := explainEstimate(t, ctx, conn, sweepFindPSQL, tenant, cutoff.AddDate(0, 0, -60), bound)
	estNew, planNew := explainEstimate(t, ctx, conn, sweepFindPSQL, tenant, cutoff.AddDate(0, 0, 1), bound)
	t.Logf("PGFEEDSWEEP|control=cutoff|est_rows_60d_ago=%.1f|est_rows_tomorrow=%.1f|same_plan=%v", estOld, estNew, planOld == planNew)
	if planOld == planNew && estOld == estNew {
		t.Fatalf("CONTROL FAILED: statement 2 with cutoff now()-60d and now()+1d produced the same plan and estimate (%.1f rows), so the cutoff value is not reaching the planner — the binding mechanism is not the one the page states", estOld)
	}
}

// runSeededCase prepares one synthetic database and measures it.
func runSeededCase(t *testing.T, cfg sweepCase, shape sweepRealShape, base uint64) {
	t.Helper()
	if cutByEnv(cfg.id) {
		t.Logf("PGFEEDSWEEP|case=%s|UNMEASURED (cut: %s; re-run without it in CLEAT_FEED_MEASURE_SKIP)", cfg.id, cfg.id)
		return
	}
	base = caseBase(base, cfg)
	db := bootstrapScratchDB(t, "cleat_feed_measure_"+cfg.id)
	dropCandidateIndexes(t, db)
	disableAutovacuum(t, db)
	start := time.Now()
	seedSynthetic(t, db, cfg.rows, cfg.spanDays, cfg.tenants, shape, base)
	seedMs := time.Since(start).Milliseconds()
	vacuumAnalyze(t, db, "workflow_changes", "workflow_change_heads", "workflow_payloads", "workflow_instances")
	printSeedRow(t, db, cfg.id, cfg.rows, cfg.tenants, cfg.spanDays, shape, seedMs, base, cfg.baseOverride != 0)
	controlInversions(t, db, cfg.id, cfg.tenants)
	if cfg.id == "first_100k" {
		ctx := context.Background()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatalf("pinning a connection for the controls: %v", err)
		}
		defer conn.Close()
		var cutoff time.Time
		if err := db.QueryRow(`SELECT now() - retention FROM change_feed_meta`).Scan(&cutoff); err != nil {
			t.Fatalf("reading the cutoff: %v", err)
		}
		controlBinding(t, ctx, conn, sweepTenantUUID(1), cutoff, strconv.FormatUint(base+uint64(cfg.rows)+1000, 10))
	}
	measureCase(t, db, cfg, shape.rowsPerRun, base)
	if cfg.id == "steady_1m" {
		measureIndexCandidates(t, db, cfg, shape.rowsPerRun, base)
	}
	// Shape B's operator-facing upgrade cost: the CREATE INDEX build time at 5,000,000 rows. It is produced only when
	// asked for by name, because it is expensive and only one candidate ships.
	if cfg.id == "first_5m" {
		if name := strings.TrimSpace(os.Getenv("CLEAT_FEED_MEASURE_INDEX_BUILD_TIME")); name != "" {
			for _, cand := range []struct{ name, ddl string }{
				{"idx_workflow_changes_sweep_position", `CREATE INDEX idx_workflow_changes_sweep_position ON workflow_changes (tenant_id, xid, seq)`},
				{"idx_workflow_changes_sweep_time", `CREATE INDEX idx_workflow_changes_sweep_time ON workflow_changes (tenant_id, changed_at, xid, seq)`},
			} {
				if name != "both" && name != cand.name {
					continue
				}
				start := time.Now()
				if _, err := db.Exec(cand.ddl); err != nil {
					t.Fatalf("5M CREATE INDEX %s: %v", cand.name, err)
				}
				t.Logf("PGFEEDSWEEP|index_build_5m|name=%s|rows=%d|build_ms=%d", cand.name, cfg.rows, time.Since(start).Milliseconds())
				if _, err := db.Exec("DROP INDEX " + cand.name); err != nil {
					t.Fatalf("5M DROP INDEX %s: %v", cand.name, err)
				}
			}
		} else {
			t.Logf("PGFEEDSWEEP|index_build_5m|UNMEASURED (set CLEAT_FEED_MEASURE_INDEX_BUILD_TIME=<candidate>|both)")
		}
	}
}

func cutByEnv(id string) bool {
	if only := strings.TrimSpace(os.Getenv("CLEAT_FEED_MEASURE_ONLY")); only != "" {
		keep := false
		for _, c := range strings.Split(only, ",") {
			if strings.TrimSpace(c) == id {
				keep = true
			}
		}
		return !keep
	}
	for _, c := range strings.Split(os.Getenv("CLEAT_FEED_MEASURE_SKIP"), ",") {
		if strings.TrimSpace(c) == id {
			return true
		}
	}
	return false
}

// measureIndexCandidates is §5.1: both candidates are measured AT THE BAR CASE before one is chosen, and a candidate
// meeting only bar (b) is evaluable because the whole transaction is re-run with it, not only statements 2 and 3.
func measureIndexCandidates(t *testing.T, db *sql.DB, cfg sweepCase, rowsPerRun int64, base uint64) {
	t.Helper()
	ctx := context.Background()
	tenant := sweepTenantUUID(1)
	var cutoff time.Time
	if err := db.QueryRow(`SELECT now() - retention FROM change_feed_meta`).Scan(&cutoff); err != nil {
		t.Fatalf("reading the cutoff: %v", err)
	}
	bound := strconv.FormatUint(base+uint64(cfg.rows)+1000, 10)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("pinning a connection: %v", err)
	}
	defer conn.Close()

	candidates := []struct{ name, ddl string }{
		{"idx_workflow_changes_sweep_position", `CREATE INDEX idx_workflow_changes_sweep_position ON workflow_changes (tenant_id, xid, seq)`},
		{"idx_workflow_changes_sweep_time", `CREATE INDEX idx_workflow_changes_sweep_time ON workflow_changes (tenant_id, changed_at, xid, seq)`},
	}
	for _, cand := range candidates {
		start := time.Now()
		if _, err := db.Exec(cand.ddl); err != nil {
			// A candidate that cannot be built is a measured result for THAT candidate; it must not end the run and
			// discard the baseline and the candidates already measured.
			t.Logf("PGFEEDSWEEP|case=%s|candidate=%s|UNMEASURED (create failed: %v)", cfg.id, cand.name, err)
			continue
		}
		buildMs := time.Since(start).Milliseconds()
		if _, err := db.Exec(`ANALYZE workflow_changes`); err != nil {
			t.Fatalf("ANALYZE after %s: %v", cand.name, err)
		}
		r := sweepCaseRowFor(t, db, cfg, tenant, rowsPerRun, cutoff, bound, "auto", cand.name)
		t.Logf("%s|candidate=%s|index_build_ms=%d", r.prefix(), cand.name, buildMs)

		var t2 []float64
		var f2 sweepPlanFacts
		for i := 0; i < 5; i++ {
			inSweepTx(t, ctx, conn, tenant, func() {
				f := explainAnalyze(t, ctx, conn, sweepFindPSQL, tenant, cutoff, bound)
				if i > 0 {
					t2 = append(t2, f.ExecMs)
				}
				f2 = f
			})
		}
		t.Logf("PGFEEDSWEEP|plan_text|case=%s|candidate=%s|stmt=2|rep=last\n%s", cfg.id, cand.name, f2.Text)
		logStatementRow(t, r, "2", 5, 1, t2, f2, 0)

		var pX sql.NullString
		var pS sql.NullInt64
		if err := conn.QueryRowContext(ctx, sweepFindPSQL, tenant, cutoff, bound).Scan(&pX, &pS); err != nil {
			t.Fatalf("reading P with %s: %v", cand.name, err)
		}
		var t3 []float64
		var f3 sweepPlanFacts
		for i := 0; i < 5; i++ {
			inSweepTx(t, ctx, conn, tenant, func() {
				f := explainAnalyze(t, ctx, conn, sweepDeletePrefixSQL, tenant, pX.String, pS.Int64)
				if i > 0 {
					t3 = append(t3, f.ExecMs)
				}
				f3 = f
			})
			if i < 4 {
				vacuumAnalyze(t, db, "workflow_changes")
			}
		}
		t.Logf("PGFEEDSWEEP|plan_text|case=%s|candidate=%s|stmt=3|rep=last\n%s", cfg.id, cand.name, f3.Text)
		logStatementRow(t, r, "3", 5, 1, t3, f3, 0)

		var txn []float64
		for i := 0; i < 5; i++ {
			var txMs float64
			start := time.Now()
			inSweepTx(t, ctx, conn, tenant, func() {
				// ONE execution of statement 2, whose own result feeds statement 3 — the same protocol as the
				// baseline transaction in measureCase, so the two transaction columns are comparable. (An earlier
				// revision ran an EXPLAIN ANALYZE here as well, charging both candidates an extra statement-2
				// execution the baseline did not pay.)
				var x sql.NullString
				var s sql.NullInt64
				if err := conn.QueryRowContext(ctx, sweepFindPSQL, tenant, cutoff, bound).Scan(&x, &s); err == nil {
					_ = explainAnalyze(t, ctx, conn, sweepDeletePrefixSQL, tenant, x.String, s.Int64)
				}
				_ = explainAnalyze(t, ctx, conn, sweepDeleteHeadsSQL, tenant, cutoff)
			})
			txMs = float64(time.Since(start).Microseconds()) / 1000.0
			if i > 0 {
				txn = append(txn, txMs)
			}
			if i < 4 {
				vacuumAnalyze(t, db, "workflow_changes", "workflow_change_heads")
			}
		}
		lo, hi := sweepMeasureSpread(txn)
		t.Logf("%s|candidate=%s|txn=2+3+6|reps=5|discarded=1|median_ms=%.1f|spread_ms=%.1f..%.1f|runs_ms=%s|index_build_ms=%d",
			r.prefix(), cand.name, sweepMeasureMedian(txn), lo, hi, sweepFloatsText(txn), buildMs)

		if _, err := db.Exec("DROP INDEX " + cand.name); err != nil {
			t.Fatalf("dropping %s: %v", cand.name, err)
		}
		if _, err := db.Exec(`ANALYZE workflow_changes`); err != nil {
			t.Fatalf("ANALYZE after dropping %s: %v", cand.name, err)
		}
	}
}

// assertScanRowsParse needs no database, and returns the number of fixtures it checked. Three plan texts are SYNTHETIC
// (labelled so), written in PostgreSQL 16's EXPLAIN (ANALYZE, BUFFERS) text format with costs present, so the
// "(cost=... rows=N ...)" group must not be read as actual rows. One is CAPTURED from a real lossy bitmap heap scan.
// It is the known-positive for ScanRows' attribution rules.
func assertScanRowsParse(t *testing.T) int {
	t.Helper()
	cases := []struct {
		name, text    string
		want, recheck int64
		outside       string // OutsideDefinition expected
	}{
		{"parallel_seq", `Limit  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
  ->  Gather Merge  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
        Workers Planned: 2
        ->  Sort  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=3)
              Sort Key: (((xid)::text)::xid8) DESC, seq DESC
              ->  Parallel Seq Scan on workflow_changes  (cost=0.00..2.00 rows=40000 width=16) (actual time=0.1..1.0 rows=40000 loops=3)
                    Filter: ((tenant_id = 't'::text) AND (changed_at < now()))
                    Rows Removed by Filter: 293333
Execution Time: 1.0 ms`, 999999, 0, ""},
		{"index_only", `Limit  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
  ->  Sort  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
        ->  Index Only Scan using synthetic_idx on workflow_changes  (cost=0.00..2.00 rows=120000 width=16) (actual time=0.1..1.0 rows=120000 loops=1)
Execution Time: 1.0 ms`, 120000, 0, ""},
		{"bitmap", `Limit  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
  ->  Sort  (cost=1.00..2.00 rows=1 width=16) (actual time=1.0..1.0 rows=1 loops=1)
        ->  Bitmap Heap Scan on workflow_changes  (cost=1.00..2.00 rows=500 width=16) (actual time=0.1..1.0 rows=500 loops=1)
              Filter: (changed_at < now())
              Rows Removed by Filter: 100
              ->  Bitmap Index Scan on synthetic_idx  (cost=0.00..1.00 rows=600 width=0) (actual time=0.1..0.1 rows=600 loops=1)
Execution Time: 1.0 ms`, 600, 0, ""},
		// SYNTHETIC: a parallel bitmap heap scan with an index recheck, so the loops factor is exercised on the new line, and
		// neither the Gather root (no "Scan" in its name) nor the Bitmap Index Scan child is summed.
		{"parallel_bitmap_recheck", `Gather  (cost=1.00..2.00 rows=30000 width=16) (actual time=1.0..1.0 rows=30000 loops=1)
  Workers Planned: 2
  ->  Parallel Bitmap Heap Scan on workflow_changes  (cost=1.00..2.00 rows=10000 width=16) (actual time=0.1..1.0 rows=10000 loops=3)
        Recheck Cond: (changed_at < now())
        Rows Removed by Index Recheck: 1000
        Filter: (seq > 0)
        Rows Removed by Filter: 500
        Heap Blocks: exact=100 lossy=20
        ->  Bitmap Index Scan on synthetic_idx  (cost=0.00..1.00 rows=31500 width=0) (actual time=0.1..0.1 rows=31500 loops=1)
Execution Time: 1.0 ms`, 34500, 3000, ""},
		// CAPTURED from postgres 16.14 (digest 95206741a5b2...), 2026-12-14, by
		// TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects. The two numbers were read off this text by hand:
		// 30000 rows + 30000 removed by filter + 200519 removed by index recheck, and the recheck line alone.
		{"lossy_bitmap_captured", `Bitmap Heap Scan on scan_rows_lossy_fixture  (cost=661.10..9035.38 rows=302 width=69) (actual time=1.315..17.009 rows=30000 loops=1)
  Recheck Cond: (k < 200)
  Rows Removed by Index Recheck: 200519
  Filter: ((id % 2) = 0)
  Rows Removed by Filter: 30000
  Heap Blocks: exact=600 lossy=3104
  Buffers: shared hit=3757
  ->  Bitmap Index Scan on scan_rows_lossy_fixture_k  (cost=0.00..661.02 rows=60347 width=0) (actual time=1.229..1.230 rows=60000 loops=1)
        Index Cond: (k < 200)
        Buffers: shared hit=53
Settings: search_path = 'public, pg_temp', enable_seqscan = 'off', enable_indexscan = 'off', max_parallel_workers_per_gather = '0', work_mem = '64kB'
Planning:
  Buffers: shared hit=6
Planning Time: 0.096 ms
Execution Time: 17.628 ms`, sweepLossyFixtureScanRows, sweepLossyFixtureRecheck, ""},
		// SYNTHETIC: a Subquery Scan above a Seq Scan. The harness must refuse it (OutsideDefinition names the node),
		// because the Subquery Scan's rows are rows its child produced, not rows read from a heap.
		{"subquery_scan_refused", `Subquery Scan on s  (cost=0.00..2.00 rows=100 width=16) (actual time=0.1..1.0 rows=100 loops=1)
  ->  Seq Scan on workflow_changes  (cost=0.00..2.00 rows=100 width=16) (actual time=0.1..1.0 rows=100 loops=1)
Execution Time: 1.0 ms`, 200, 0, "Subquery Scan on s"},
		// SYNTHETIC: a Values Scan, one of the other names that contain "Scan" and read no heap.
		{"values_scan_refused", `Values Scan on "*VALUES*"  (cost=0.00..0.01 rows=2 width=4) (actual time=0.0..0.0 rows=2 loops=1)
Execution Time: 1.0 ms`, 2, 0, `Values Scan on "*VALUES*"`},
	}
	for _, c := range cases {
		got := parseSweepPlan(c.text)
		if got.ScanRows != c.want {
			t.Fatalf("assertScanRowsParse %s: scan_rows=%d, want %d", c.name, got.ScanRows, c.want)
		}
		if got.OutsideDefinition != c.outside {
			t.Fatalf("assertScanRowsParse %s: OutsideDefinition=%q, want %q", c.name, got.OutsideDefinition, c.outside)
		}
		if got.RecheckRemoved != c.recheck {
			t.Fatalf("assertScanRowsParse %s: removed_by_recheck=%d, want %d", c.name, got.RecheckRemoved, c.recheck)
		}
	}
	return len(cases)
}

// sweepLossyFixtureScanRows and sweepLossyFixtureRecheck: read by hand from the lossy leg's plan text, captured on
// postgres 16.14 (digest-pinned, docs/benchmarks/change-feed-sweeper-scan.md Re-derivation), 2026-12-14. cleat#5018.
const (
	sweepLossyFixtureScanRows = 260519
	sweepLossyFixtureRecheck  = 200519
)

func TestTheChangeFeedSweepsScanCost(t *testing.T) {
	assertStatementsMatchTheSweeper(t)
	n := assertScanRowsParse(t)
	if os.Getenv("CLEAT_FEED_MEASURE_SELFTEST_ONLY") != "" {
		t.Logf("PGFEEDSWEEP|selftest=ok|the three statements match the sweeper|scan_rows parse ok (%d fixtures)", n)
		return
	}
	if !postgresConfiguredForTest() {
		t.Fatalf("MEASUREMENT, not a skip: set CLEAT_TEST_POSTGRES to the container this run names")
	}

	// ---- environment
	var pgVersion string
	envDB, err := sql.Open("postgres", testutilPostgresDSN(t))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := envDB.QueryRow(`SELECT version()`).Scan(&pgVersion); err != nil {
		t.Fatalf("version(): %v", err)
	}
	envDB.Close()
	t.Logf("PGFEEDSWEEP|env|machine=%s/%s|go=%s|pg=%q|image=postgres:16.14@sha256:95206741a5b214807675e14165369d05b93a9cf692223b616d07cca227e74b0b|load=%s",
		runtime.GOOS, runtime.GOARCH, runtime.Version(), pgVersion, sweepLoadAverage())

	// ---- Stage 1: REAL rows, written by the 016 triggers.
	shape, base := runRealStage(t)

	// ---- Stage 2: SYNTHETIC, labelled.
	cases := []sweepCase{
		{id: "first_100k", rows: 100_000, spanDays: 30, tenants: 1, firstSweep: true, delReps: 5, txnReps: 5},
		{id: "steady_1m", rows: 1_000_000, spanDays: 8, tenants: 1, delReps: 5, txnReps: 5},
		{id: "steady_1m_20tenants", rows: 1_000_000, spanDays: 8, tenants: 20, delReps: 5, txnReps: 5},
		{id: "steady_1m_200tenants", rows: 1_000_000, spanDays: 8, tenants: 200, delReps: 5, txnReps: 5},
		{id: "first_5m", rows: 5_000_000, spanDays: 30, tenants: 1, firstSweep: true, delReps: 1, txnReps: 1},
	}
	// The digit_boundary case is opt-in: its seed deliberately crosses a decimal digit width, which the other cases
	// assert cannot happen to them. READ: it is the numeric-order positive control, and it
	// needs only its own small table — `CLEAT_FEED_MEASURE_ONLY=digit_boundary` keeps the run to seconds.
	if raw := strings.TrimSpace(os.Getenv("CLEAT_FEED_MEASURE_XID_BASE")); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || n == 0 {
			t.Fatalf("CLEAT_FEED_MEASURE_XID_BASE=%q is not a positive xid", raw)
		}
		cases = append(cases, sweepCase{id: "digit_boundary", rows: 100_000, spanDays: 30, tenants: 1,
			firstSweep: true, delReps: 1, txnReps: 1, baseOverride: n})
	}
	// first_1m runs with its day-after case inside ONE subtest: a second bootstrapScratchDB with the same name would
	// DROP the database and rebuild it, destroying the committed first sweep the day-after case is defined on.
	t.Run("first_1m_then_dayafter", func(t *testing.T) {
		if cutByEnv("first_1m") {
			t.Log("PGFEEDSWEEP|case=first_1m|UNMEASURED (cut)")
			return
		}
		cfg := sweepCase{id: "first_1m", rows: 1_000_000, spanDays: 30, tenants: 1, firstSweep: true, delReps: 1, txnReps: 1}
		db := bootstrapScratchDB(t, "cleat_feed_measure_first_1m")
		dropCandidateIndexes(t, db)
		disableAutovacuum(t, db)
		start := time.Now()
		seedSynthetic(t, db, cfg.rows, cfg.spanDays, cfg.tenants, shape, base)
		seedMs := time.Since(start).Milliseconds()
		vacuumAnalyze(t, db, "workflow_changes", "workflow_change_heads", "workflow_payloads", "workflow_instances")
		printSeedRow(t, db, cfg.id, cfg.rows, cfg.tenants, cfg.spanDays, shape, seedMs, base, false)
		controlInversions(t, db, cfg.id, cfg.tenants)
		measureCase(t, db, cfg, shape.rowsPerRun, base)

		// ---- §2.6.2: ONE committed first sweep, so the day-after case has the table it is defined on.
		commitFirstSweep(t, db, sweepTenantUUID(1), base+uint64(cfg.rows)+1000)
		vacuumAnalyze(t, db, "workflow_changes", "workflow_change_heads")
		left := sweepCount(t, db, `SELECT count(*) FROM workflow_changes`)
		headsLeft := sweepCount(t, db, `SELECT count(*) FROM workflow_change_heads`)
		t.Logf("PGFEEDSWEEP|committed_sweep|case=first_1m|changes_rows=%d|heads_rows=%d", left, headsLeft)

		// The bound must still be above every xid the ORIGINAL seed wrote: the committed sweep deleted rows, not
		// transaction ids, so the surviving rows carry xids up to base+1,000,000. Reading the bound off `left`
		// would put it below them and the case would find no P.
		dayAfter := sweepCase{id: "steady_1m_dayafter", rows: left, spanDays: 8, tenants: 1,
			cutoffAdvance: 24 * time.Hour, delReps: 5, txnReps: 5, boundRows: cfg.rows}
		measureCase(t, db, dayAfter, shape.rowsPerRun, base)
	})

	for _, cfg := range cases {
		cfg := cfg
		t.Run(cfg.id, func(t *testing.T) {
			runSeededCase(t, cfg, shape, base)
		})
	}
}

// commitFirstSweep commits one real sweep (statements 1, 2, 3, 6) with the same-day cutoff, leaving the table the
// day-after case is defined on. It is NOT itself a measurement.
func commitFirstSweep(t *testing.T, db *sql.DB, tenant string, bound uint64) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("pinning a connection: %v", err)
	}
	defer conn.Close()
	var cutoff time.Time
	if err := db.QueryRow(`SELECT now() - retention FROM change_feed_meta`).Scan(&cutoff); err != nil {
		t.Fatalf("reading the cutoff: %v", err)
	}
	boundS := strconv.FormatUint(bound, 10)
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatalf("BEGIN: %v", err)
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		rbCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		_, _ = conn.ExecContext(rbCtx, "ROLLBACK")
		cancel()
	}()
	if _, err := conn.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenant); err != nil {
		t.Fatalf("set_config: %v", err)
	}
	var pX sql.NullString
	var pS sql.NullInt64
	if err := conn.QueryRowContext(ctx, sweepFindPSQL, tenant, cutoff, boundS).Scan(&pX, &pS); err != nil {
		t.Fatalf("committed sweep, find P: %v", err)
	}
	if pX.Valid {
		if _, err := conn.ExecContext(ctx, sweepDeletePrefixSQL, tenant, pX.String, pS.Int64); err != nil {
			t.Fatalf("committed sweep, delete prefix: %v", err)
		}
	}
	if _, err := conn.ExecContext(ctx, sweepDeleteHeadsSQL, tenant, cutoff); err != nil {
		t.Fatalf("committed sweep, delete heads: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatalf("committed sweep, COMMIT: %v", err)
	}
	committed = true
}

// runRealStage creates runs through the store with the feed on, so the 016 triggers write the rows, then reports the
// rows' SHAPE — the only numbers Stage 2 copies. It returns that shape (the p50 and p90 state widths less the 9 bytes
// of the generator's JSON wrapper, the stride that reproduces their mean, and the rows-per-run mode) and the xid base
// the synthetic seed sits above.
func runRealStage(t *testing.T) (shape sweepRealShape, base uint64) {
	t.Helper()
	if cutByEnv("real") {
		t.Logf("PGFEEDSWEEP|stage=real|UNMEASURED (cut: synthetic cases copy the page's recorded shape "+
			"low=%d high=%d every=%d rows_per_run=%d)", stage1FallbackShape.low, stage1FallbackShape.high,
			stage1FallbackShape.highEvery, stage1FallbackShape.rowsPerRun)
		// Fall back to the page's recorded shape so the synthetic cases can still run.
		return stage1FallbackShape, sweepXIDBase
	}
	store, db, schema := newFeedStore(t, "cleat_feed_measure_real", false)
	enableFeed(t, db, schema)
	ctx := context.Background()

	start := time.Now()
	done := int64(0)
	for i := int64(0); i < realRunTarget; i++ {
		if i > 0 && time.Since(start) > 8*time.Minute {
			break
		}
		id := newIntentWorkflow(t, ctx, store, fmt.Sprintf("measure-%04d", i))
		wf, err := claimSpecific(t, ctx, store, id, "measure-worker")
		if err != nil {
			t.Fatalf("claiming %s: %v", id, err)
		}
		for _, st := range []map[string]string{
			{"phase": "a"},
			{"phase": "b", "n": "1"},
			{"phase": "c", "n": "2", "pad": strings.Repeat("x", statePadBytes)},
		} {
			if err := store.PublishQueryState(ctx, id, "measure-worker", wf.Generation, st); err != nil {
				t.Fatalf("publishing query state for %s: %v", id, err)
			}
		}
		done++
	}

	var p50, p90, meanLen, unpaddedP50 float64
	var maxLen int64
	if err := db.QueryRow(`
SELECT percentile_disc(0.5) WITHIN GROUP (ORDER BY length(state::text)),
       percentile_disc(0.9) WITHIN GROUP (ORDER BY length(state::text)),
       max(length(state::text)),
       avg(length(state::text))
  FROM workflow_changes WHERE state IS NOT NULL`).Scan(&p50, &p90, &maxLen, &meanLen); err != nil {
		t.Fatalf("reading the state width: %v", err)
	}
	if err := db.QueryRow(`
SELECT coalesce(percentile_disc(0.5) WITHIN GROUP (ORDER BY length(state::text)), 0)
  FROM workflow_changes WHERE state IS NOT NULL AND state->>'pad' IS NULL`).Scan(&unpaddedP50); err != nil {
		t.Fatalf("reading the unpadded state width: %v", err)
	}

	type hist struct{ perRun, runs int64 }
	var hs []hist
	hrows, err := db.Query(`SELECT c, count(*) FROM (SELECT run_id, count(*) AS c FROM workflow_changes GROUP BY run_id) x GROUP BY c ORDER BY c`)
	if err != nil {
		t.Fatalf("rows-per-run histogram: %v", err)
	}
	for hrows.Next() {
		var h hist
		if err := hrows.Scan(&h.perRun, &h.runs); err != nil {
			t.Fatalf("scanning the histogram: %v", err)
		}
		hs = append(hs, h)
	}
	hrows.Close()
	var mode, modeRuns int64
	for _, h := range hs {
		if h.runs > modeRuns || (h.runs == modeRuns && h.perRun > mode) {
			mode, modeRuns = h.perRun, h.runs
		}
	}
	var inv int64
	if err := db.QueryRow(`
WITH o AS (SELECT changed_at, lag(changed_at) OVER (ORDER BY xid, seq) AS prev FROM workflow_changes)
SELECT count(*) FILTER (WHERE prev IS NOT NULL AND changed_at < prev) FROM o`).Scan(&inv); err != nil {
		t.Fatalf("real interleaving rate: %v", err)
	}
	var distinctDefs, distinctKinds, total int64
	if err := db.QueryRow(`SELECT count(DISTINCT def_name), count(DISTINCT kind), count(*) FROM workflow_changes`).
		Scan(&distinctDefs, &distinctKinds, &total); err != nil {
		t.Fatalf("distinct shapes: %v", err)
	}

	histText := make([]string, len(hs))
	for i, h := range hs {
		histText[i] = fmt.Sprintf("%d:%d", h.perRun, h.runs)
	}
	t.Logf("PGFEEDSWEEP|stage=real|runs=%d|wall_ms=%d|feed_rows=%d|rows_per_run_histogram=%s|rows_per_run_mode=%d|state_p50=%.1f|state_p90=%.1f|state_max=%d|state_mean=%.1f|state_unpadded_p50=%.1f|pad_bytes_chosen=%d|distinct_def_name=%d|distinct_kind=%d|backward_changed_at_pairs=%d|changes_bytes=%d|feed=unsealed",
		done, time.Since(start).Milliseconds(), total, strings.Join(histText, ","), mode, p50, p90, maxLen, meanLen,
		unpaddedP50, statePadBytes, distinctDefs, distinctKinds, inv,
		sweepCount(t, db, `SELECT pg_total_relation_size('workflow_changes')`))

	if mode == 0 {
		t.Fatalf("UNMEASURED: the real stage wrote no rows, so Stage 2 has no shape to copy")
	}
	// The inversion period must be coprime to rowsPerRun AND to rowsPerRun*tenants. 97 is prime; assert it rather than
	// trusting the note (rowsPerRun == 1 is fine — 97 % 1 == 0 is not an aliasing defect, so do not test that).
	if mode%inversionPeriod == 0 {
		t.Fatalf("rows_per_run=%d shares a factor with the inversion period %d; the inversions would land in a subset of tenants", mode, inversionPeriod)
	}
	// {"k": "…"} around repeat('x', n) is 9 bytes of jsonb text.
	low, high := int64(p50)-9, int64(p90)-9
	if low < 1 {
		low = 1
	}
	if high < low {
		high = low
	}
	// Stage 2 copies the DISTRIBUTION, not just the median: one row in highEvery carries the p90 width and the rest
	// the p50 width, so the mean width — which is what a sequential scan's buffers scale with — matches the measured
	// mean. Without statistics to fit, the fraction comes from the three percentiles themselves.
	highEvery := int64(1)
	if meanLen > p50 && p90 > p50 {
		highEvery = int64(math.Round((p90 - p50) / (meanLen - p50)))
	}
	if highEvery < 2 {
		highEvery = 2
	}
	// +9 for the generator's {"k": "…"} wrapper, so this is comparable with the measured length(state::text) mean.
	t.Logf("PGFEEDSWEEP|stage=real|shape_copied|state_low=%d|state_high=%d|state_high_every=%d|seed_text_mean=%.1f|"+
		"measured_text_mean=%.1f|rows_per_run=%d", low, high, highEvery,
		(float64(highEvery-1)*float64(low)+float64(high))/float64(highEvery)+9, meanLen, mode)
	xmin := feedXmin(t, db)
	if sweepXIDBase <= xmin {
		t.Fatalf("PRECONDITION: the seed base %d is not above the live visibility bound %d", sweepXIDBase, xmin)
	}
	return sweepRealShape{low: low, high: high, highEvery: highEvery, rowsPerRun: mode}, sweepXIDBase
}

// TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects: cleat#5018. Forces a lossy bitmap heap scan on a
// 300,000-row table (work_mem = 64kB), then a control with room for an exact bitmap (64MB), and checks scan_rows.
//
// With matched = rows with k < 200 (what the index matches), selected = rows that also pass id % 2 = 0 (what the query
// returns), total = table rows, lossy = the plan's "Heap Blocks: lossy=" count:
//
//	A1  scan_rows - removed_by_recheck == matched: every row the index matched is counted exactly once, and the
//	    recheck rejects are the only addition.
//	A2  scan_rows > matched: the recheck rejects are counted at all (the parser before
//	    cleat#5018 returned matched, which already includes the filter's rejects).
//	A3  removed_by_recheck is inside bounds computed from SQL, independent of the parser. A lossy page is read whole,
//	    so it contributes at most max_pp rows: upper bound lossy*max_pp. Each lossy page holds at least min_pp rows,
//	    and the rows that are not rejected by recheck are at most matched, so rejects >= lossy*min_pp - matched. The
//	    bound used is (lossy-1)*min_pp - matched, which gives one page of slack: min_pp is taken over every page except
//	    the last, which is partly filled and could hold fewer rows than any other. A red A3 on another image or block
//	    size means the bound's inputs (min_pp, max_pp, lossy) or the parser disagree; the logged row has all of them.
//	A4  scan_rows <= total: a scan cannot examine more rows than the table has.
//	A5  the plan's root rows == selected: the query itself returned the right rows.
//	A6  (only with CLEAT_FEED_MEASURE_LOSSY_EXACT=1, on the digest-pinned image) exact equality with the number read
//	    from a captured plan.
//	C1-C4  the control: exact bitmap (no "lossy="), removed_by_recheck == 0, scan_rows == matched, root rows == selected.
func TestTheChangeFeedSweepsScanRowsCountALossyBitmapsRecheckRejects(t *testing.T) {
	if !postgresConfiguredForTest() {
		t.Skip("no PostgreSQL DSN configured (this file's Environment block): the lossy-bitmap fixture needs a server it may create a scratch database on")
	}
	ctx := context.Background()
	name := fmt.Sprintf("cleat_scanrows_lossy_%d_%s", os.Getpid(), strconv.FormatInt(time.Now().UnixNano(), 36))
	db := bootstrapScratchDB(t, name)
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("pinning a connection: %v", err)
	}
	defer conn.Close() // before t.Cleanup's DROP DATABASE: an open session would leak the database
	exec := func(stmt string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	count := func(q string) int64 {
		t.Helper()
		var n int64
		if err := conn.QueryRowContext(ctx, q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	exec(`CREATE TABLE scan_rows_lossy_fixture (id int, k int, pad text) WITH (autovacuum_enabled = false)`)
	exec(`INSERT INTO scan_rows_lossy_fixture SELECT g, ((g::bigint * 7919) % 1000)::int, repeat('x', 60) FROM generate_series(1, 300000) g`)
	exec(`CREATE INDEX scan_rows_lossy_fixture_k ON scan_rows_lossy_fixture (k)`)
	exec(`VACUUM ANALYZE scan_rows_lossy_fixture`)
	exec(`SET enable_seqscan = off`)
	exec(`SET enable_indexscan = off`)
	exec(`SET max_parallel_workers_per_gather = 0`)

	const query = `SELECT * FROM scan_rows_lossy_fixture WHERE k < 200 AND id % 2 = 0`
	matched := count(`SELECT count(*) FROM scan_rows_lossy_fixture WHERE k < 200`)
	selected := count(`SELECT count(*) FROM scan_rows_lossy_fixture WHERE k < 200 AND id % 2 = 0`)
	total := count(`SELECT count(*) FROM scan_rows_lossy_fixture`)
	var minPP, maxPP int64
	if err := conn.QueryRowContext(ctx, `WITH b AS (SELECT (ctid::text::point)[0]::bigint AS blk, count(*) AS c FROM scan_rows_lossy_fixture GROUP BY 1)
SELECT min(c) FILTER (WHERE blk < (SELECT max(blk) FROM b)), max(c) FROM b`).Scan(&minPP, &maxPP); err != nil {
		t.Fatalf("rows per page: %v", err)
	}
	var pg, blockSize, versionNum string
	if err := conn.QueryRowContext(ctx, `SELECT version(), current_setting('block_size'), current_setting('server_version_num')`).Scan(&pg, &blockSize, &versionNum); err != nil {
		t.Fatalf("version: %v", err)
	}
	lossyRe := regexp.MustCompile(`lossy=(\d+)`)
	heapBlocksRe := regexp.MustCompile(`Heap Blocks:[^\n]*`)
	logLeg := func(leg, workMem, exact string, f sweepPlanFacts) {
		t.Logf("PGFEEDSWEEP|lossy_fixture|leg=%s|pg=%q|block_size=%s|work_mem=%s|exact=%s|heap_blocks=%s|scan_rows=%d|removed_by_recheck=%d|removed_by_filter=%d|matched=%d|selected=%d|total=%d|min_pp=%d|max_pp=%d",
			leg, pg, blockSize, workMem, exact, heapBlocksRe.FindString(f.Text), f.ScanRows, f.RecheckRemoved, f.Removed, matched, selected, total, minPP, maxPP)
	}

	// ---- lossy leg
	exec(`SET work_mem = '64kB'`)
	f := explainAnalyze(t, ctx, conn, query)
	logLeg("lossy", "64kB", "NOT COMPARED", f)
	t.Logf("PGFEEDSWEEP|lossy_fixture|plan_text\n%s", f.Text)
	lm := lossyRe.FindStringSubmatch(f.Text)
	if !strings.Contains(f.Text, "Bitmap Heap Scan") || lm == nil || lm[1] == "0" {
		t.Fatalf("UNMEASURED: could not force a lossy bitmap heap scan, so scan_rows was not tested:\n%s", f.Text)
	}
	lossy, _ := strconv.ParseInt(lm[1], 10, 64)
	if got := f.ScanRows - f.RecheckRemoved; got != matched {
		t.Errorf("A1 scan_rows-removed_by_recheck=%d, want matched=%d", got, matched)
	}
	if f.ScanRows <= matched {
		t.Errorf("A2 scan_rows=%d is not above matched=%d: recheck rejects not counted", f.ScanRows, matched)
	}
	lo, hi := (lossy-1)*minPP-matched, lossy*maxPP
	if f.RecheckRemoved < lo || f.RecheckRemoved > hi {
		t.Errorf("A3 removed_by_recheck=%d outside SQL bounds [%d, %d] (lossy=%d min_pp=%d max_pp=%d)", f.RecheckRemoved, lo, hi, lossy, minPP, maxPP)
	}
	if f.ScanRows > total {
		t.Errorf("A4 scan_rows=%d exceeds the table's %d rows", f.ScanRows, total)
	}
	if f.Rows != selected {
		t.Errorf("A5 plan rows=%d, want selected=%d", f.Rows, selected)
	}

	// A6: exact equality, only on the digest-pinned image. The opt-in is a CLAIM about the server, so check what it can.
	exact := "NOT COMPARED (CLEAT_FEED_MEASURE_LOSSY_EXACT unset; the SQL bounds A1-A5 ran; the captured-plan self-test pins the number)"
	if os.Getenv("CLEAT_FEED_MEASURE_LOSSY_EXACT") == "1" {
		if versionNum != "160014" || blockSize != "8192" {
			t.Fatalf("UNMEASURED: CLEAT_FEED_MEASURE_LOSSY_EXACT=1 claims the pinned 16.14 image, but this server reports server_version_num=%s block_size=%s", versionNum, blockSize)
		}
		exact = "compared"
		if f.ScanRows != sweepLossyFixtureScanRows || f.RecheckRemoved != sweepLossyFixtureRecheck {
			t.Errorf("A6 scan_rows=%d removed_by_recheck=%d, want exactly %d/%d (pinned image)\n%s", f.ScanRows, f.RecheckRemoved, int64(sweepLossyFixtureScanRows), int64(sweepLossyFixtureRecheck), f.Text)
		}
	}
	t.Logf("PGFEEDSWEEP|lossy_fixture|exact=%s", exact)

	// ---- control leg: the same query with room for an exact bitmap
	exec(`SET work_mem = '64MB'`)
	c := explainAnalyze(t, ctx, conn, query)
	logLeg("control", "64MB", "n/a", c)
	if !strings.Contains(c.Text, "Bitmap Heap Scan") || !strings.Contains(c.Text, "Heap Blocks: exact=") {
		t.Fatalf("UNMEASURED: the 64MB control did not run an exact bitmap heap scan:\n%s", c.Text)
	}
	if lossyRe.MatchString(c.Text) {
		t.Errorf("C1 the 64MB control is lossy:\n%s", c.Text)
	}
	if c.RecheckRemoved != 0 {
		t.Errorf("C2 control removed_by_recheck=%d, want 0", c.RecheckRemoved)
	}
	if c.ScanRows != matched {
		t.Errorf("C3 control scan_rows=%d, want matched=%d", c.ScanRows, matched)
	}
	if c.Rows != selected {
		t.Errorf("C4 control plan rows=%d, want selected=%d", c.Rows, selected)
	}
}

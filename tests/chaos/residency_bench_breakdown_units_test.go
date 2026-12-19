//go:build chaos

package chaos

// The pure, database-free parts of the per-wait breakdown row (residency_bench_breakdown_test.go, tags `chaos bench`): the Prometheus text
// parser, the window arithmetic and its gate, the worker-log parser, the breakdown row's provenance keys and the MySQL base-DSN transform, each
// with the test that gives it a known answer. They sit behind `chaos` ALONE for the reason residency_bench_units_test.go gives (cleat#4493): no
// CI job compiles `chaos bench`, so anything only the benchmark file defines is compiled by nothing and a parser that silently returns a zero
// would be found by whoever next read the published rows.
//
// Everything here is deliberately a pure function over text. The row it feeds decides what a number MEANS; these decide whether a number exists
// at all, which is the distinction the whole breakdown rests on: an absent series is UNMEASURED, and a series that is present and reads 0 is a
// measured zero. A parser that conflated the two would publish a cheap wake for a worker that never recorded one.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// promSample is one histogram's _count and _sum for one label set: enough to take an exact mean over a window without any bucket interpolation.
// With a delta of exactly one observation the mean IS that observation.
type promSample struct {
	Count uint64
	Sum   float64
}

// parsePromHistogram selects exactly one series of the histogram `name` from a Prometheus exposition body and returns its _count and _sum. want
// is a label subset: every pair must be present and equal; the series may carry other labels (worker_id, for one) and always does.
//
// found is a first-class result and NOT the same as count 0. A series a worker has never recorded is not exported at all, and a parser that
// returned (0, 0, nil) for it would publish a zero for something that was never measured — the empty green this row's whole method is written
// against. A series that is present with count 0 is a measured zero and comes back found=true.
//
// Two matching series are reported as ambiguous rather than the first one being picked: an exposition can carry the same metric under two
// label sets, and choosing between them silently is how a number from the wrong series gets published with the right metric's name on it.
//
// The _bucket lines are deliberately not read. Their values are CUMULATIVE and summing them answers a different question ("how many observations
// are at or below each bound") than _count, so a parser built on them would disagree with this one on any non-trivial distribution — which is
// the negative control the unit test runs on purpose.
func parsePromHistogram(body, name string, want map[string]string) (promSample, bool, string) {
	countName, sumName := name+"_count", name+"_sum"
	var counts []uint64
	var sums []float64
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, labels, value, ok := parsePromLine(line)
		if !ok || (series != countName && series != sumName) {
			continue
		}
		if !promLabelsContain(labels, want) {
			continue
		}
		if series == countName {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return promSample{}, false, fmt.Sprintf("%s carries %q, which is not an integer count", series, value)
			}
			counts = append(counts, n)
			continue
		}
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return promSample{}, false, fmt.Sprintf("%s carries %q, which is not a number", series, value)
		}
		sums = append(sums, f)
	}
	if len(counts) == 0 && len(sums) == 0 {
		return promSample{}, false, fmt.Sprintf("no series named %s matches %s: the worker has not recorded this observation, which is not a zero", name, promWant(want))
	}
	if len(counts) > 1 || len(sums) > 1 {
		return promSample{}, false, fmt.Sprintf("%s matches %d _count and %d _sum series for %s: ambiguous, and picking one would publish the wrong series' number", name, len(counts), len(sums), promWant(want))
	}
	if len(counts) == 0 {
		return promSample{}, false, fmt.Sprintf("%s has a _sum but no _count for %s: the exposition is incomplete", name, promWant(want))
	}
	if len(sums) == 0 {
		return promSample{}, false, fmt.Sprintf("%s has a _count but no _sum for %s: the exposition is incomplete", name, promWant(want))
	}
	return promSample{Count: counts[0], Sum: sums[0]}, true, ""
}

// parsePromLine splits one exposition sample line into its metric name, labels and value. The label block may contain `,`, `}` and spaces inside
// a quoted value, so the closing brace is found by scanning quotes rather than by strings.LastIndex.
func parsePromLine(line string) (series string, labels map[string]string, value string, ok bool) {
	i := strings.IndexAny(line, "{ \t")
	if i <= 0 {
		return "", nil, "", false
	}
	series = line[:i]
	rest := line[i:]
	labels = map[string]string{}
	if strings.HasPrefix(rest, "{") {
		j, closed := promClosingBrace(rest)
		if !closed {
			return "", nil, "", false
		}
		labels = parsePromLabels(rest[1:j])
		rest = rest[j+1:]
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", nil, "", false
	}
	// The last field is the value; a timestamp may follow it on a push-gateway line, and taking the last would read the timestamp. The engine's
	// own writer emits no timestamp (monitoring/prometheus/metrics.go), so the FIRST field is the value.
	return series, labels, fields[0], true
}

// promClosingBrace returns the index of the brace that closes the one at s[0], skipping quoted text and escapes.
func promClosingBrace(s string) (int, bool) {
	quoted, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quoted:
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == '}' && !quoted:
			return i, true
		}
	}
	return 0, false
}

// parsePromLabels parses `k="v",k2="v2"` (without the braces). A value is unquoted with strconv.Unquote so an escaped quote or backslash in a
// label survives; a malformed block yields what could be parsed and no error, because a label nobody asked about is not worth failing a scrape
// over — the selector decides whether the series is the one wanted.
func parsePromLabels(s string) map[string]string {
	out := map[string]string{}
	var parts []string
	start, quoted, escaped := 0, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case escaped:
			escaped = false
		case c == '\\' && quoted:
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if unq, err := strconv.Unquote(v); err == nil {
			v = unq
		}
		out[k] = v
	}
	return out
}

// promLabelsContain reports whether every pair in want is present and equal in have.
func promLabelsContain(have, want map[string]string) bool {
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// promWant renders a selector for a message, in a stable order, so a failure says which series was asked for.
func promWant(want map[string]string) string {
	if len(want) == 0 {
		return "any label set"
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%q", k, want[k]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// delta is one component over one window: how many observations the window saw and their mean in milliseconds. A counter that went backwards,
// or a sum that did, is not a delta this row can use — it means the two scrapes were not the same series — and is reported rather than wrapped
// around into a huge unsigned count.
func delta(before, after promSample) (count uint64, meanMs float64, why string) {
	if after.Count < before.Count {
		return 0, 0, fmt.Sprintf("the _count went backwards over the window (%d then %d): the two scrapes are not the same series", before.Count, after.Count)
	}
	if after.Sum < before.Sum {
		return 0, 0, fmt.Sprintf("the _sum went backwards over the window (%g then %g): the two scrapes are not the same series", before.Sum, after.Sum)
	}
	count = after.Count - before.Count
	if count == 0 {
		return 0, 0, ""
	}
	return count, (after.Sum - before.Sum) / float64(count) * 1000, ""
}

// expectDelta is the gate that makes a window attributable: exactly one observation of the component happened inside it. Two claim observations
// in a wake window are the idle poll and the real claim, and their mean is a number about neither; zero is a window that did not contain the
// component at all. Both are UNMEASURED with the count printed, never averaged.
func expectDelta(n uint64, what string) error {
	if n != 1 {
		return fmt.Errorf("%s: the window saw %d observation(s), want exactly 1", what, n)
	}
	return nil
}

// parseWorkerLines reads the window's slice of the worker's JSON log for one run: how many `claimed workflow` lines it carries and what the
// `workflow completed` line says. from is a byte offset into log (the length recorded immediately before the signal), so the slice starts at a
// line boundary in practice; a partial first line is simply not valid JSON and is skipped.
//
// The two lines are unconditional in cmd/cleat-worker/setup.go (:4332, :5414), which is why they can be used here at all: CLEAT_DEBUG_TIMING is
// not set, and the only timing line it would add is unreachable for every campaign guest anyway.
func parseWorkerLines(log string, from int, id string) (claimed int, replayMs, finalizeMs int64, completed bool, why string) {
	if from < 0 || from > len(log) {
		from = 0
	}
	for _, line := range strings.Split(log[from:], "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		if wid, _ := rec["workflow_id"].(string); wid != id {
			continue
		}
		switch msg, _ := rec["msg"].(string); msg {
		case "claimed workflow":
			claimed++
		case "workflow completed":
			completed = true
			replayMs = promJSONInt(rec["replay_ms"])
			finalizeMs = promJSONInt(rec["finalize_ms"])
			if _, ok := rec["replay_ms"]; !ok {
				why = "the workflow completed line carries no replay_ms field"
			}
			if _, ok := rec["finalize_ms"]; !ok {
				why = "the workflow completed line carries no finalize_ms field"
			}
		}
	}
	return claimed, replayMs, finalizeMs, completed, why
}

// promJSONInt reads a JSON number decoded into any, as an integer number of milliseconds. A missing or non-numeric field reads 0 and the caller's
// agreement gate refuses it with the other reading printed beside it.
func promJSONInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case json.Number:
		i, _ := n.Int64()
		return i
	}
	return 0
}

// benchBreakdownHeaderKeys are the provenance keys the breakdown row adds. They are required only when `breakdown` is selected, exactly as the
// five queries keys are: a CLEAT_BENCH_ROWS=signal invocation has no breakdown windows to describe and must not fail on keys it cannot fill.
//
// replay_fit is required on EVERY breakdown cell even though only the gate cell computes a fit. A conditional key inside a conditional list would
// be a second condition the header guard cannot see, and the earlier draft left a non-gate cell no legal value to write. Such a cell writes
// "n/a: gate cell only", which is a statement about the row rather than an empty key, so the guard still sees provenance carried.
var benchBreakdownHeaderKeys = []string{
	"breakdown_windows", "metrics_source", "history_proxy", "history_proxy_events",
	"replay_includes", "instantiation_status", "debug_timing", "replay_fit",
}

// benchMySQLBaseDSN strips the database name from a MySQL DSN, which is what engine.NewMySQLStoreFactory expects: it appends a per-tenant
// database name itself (engine/mysql_store.go:1049-1057). This is cmd/cleatctl/dialect.go:265's transform, kept here because tests/chaos must not
// import the CLI, and tested against the shapes this harness writes.
//
//	"root:pw@tcp(127.0.0.1:3306)/mysql?tls=false&parseTime=true"  ->  "root:pw@tcp(127.0.0.1:3306)/?tls=false&parseTime=true"
//	"root:pw@tcp(127.0.0.1:3306)/"                                ->  "root:pw@tcp(127.0.0.1:3306)/"
//	"root:pw@tcp(127.0.0.1:3306)"                                 ->  unchanged
func benchMySQLBaseDSN(dsn string) string {
	slash := strings.LastIndex(dsn, "/")
	if slash < 0 {
		return dsn
	}
	after := dsn[slash+1:]
	if q := strings.IndexByte(after, '?'); q >= 0 {
		return dsn[:slash+1] + after[q:]
	}
	return dsn[:slash+1]
}

// ---- the self-tests

// promFixture is a slice of a real exposition: two claim series (so the selector has something to choose between), a replay histogram with
// cumulative buckets whose naive sum is NOT the count, and a label value containing a comma.
const promFixture = `# HELP cleat_claim_latency_seconds Time to claim a workflow from the queue
# TYPE cleat_claim_latency_seconds histogram
cleat_claim_latency_seconds_bucket{worker_id="w1",workflow_name="",le="0.001"} 0
cleat_claim_latency_seconds_bucket{worker_id="w1",workflow_name="",le="0.005"} 1
cleat_claim_latency_seconds_bucket{worker_id="w1",workflow_name="",le="+Inf"} 2
cleat_claim_latency_seconds_count{worker_id="w1",workflow_name=""} 2
cleat_claim_latency_seconds_sum{worker_id="w1",workflow_name=""} 0.0123
cleat_claim_latency_seconds_count{worker_id="w1",workflow_name="other"} 7
cleat_claim_latency_seconds_sum{worker_id="w1",workflow_name="other"} 1.5
# HELP cleat_replay_duration_seconds Duration of workflow replay execution
# TYPE cleat_replay_duration_seconds histogram
cleat_replay_duration_seconds_bucket{worker_id="w1",le="0.1"} 0
cleat_replay_duration_seconds_bucket{worker_id="w1",le="0.5"} 1
cleat_replay_duration_seconds_bucket{worker_id="w1",le="+Inf"} 3
cleat_replay_duration_seconds_count{worker_id="w1"} 3
cleat_replay_duration_seconds_sum{worker_id="w1"} 1.2345
cleat_some_gauge{worker_id="w1",note="a,b"} 4
`

func TestBenchBreakdownParserReadsOneSeriesAndRefusesTheRest(t *testing.T) {
	s, found, why := parsePromHistogram(promFixture, "cleat_claim_latency_seconds", map[string]string{"workflow_name": ""})
	if !found || why != "" {
		t.Fatalf("the empty-workflow-name claim series was not found: found=%v why=%q", found, why)
	}
	if s.Count != 2 || s.Sum != 0.0123 {
		t.Errorf("claim series = count %d sum %g, want count 2 sum 0.0123 (the OTHER series has count 7 and must not be chosen)", s.Count, s.Sum)
	}
	if s, found, why := parsePromHistogram(promFixture, "cleat_replay_duration_seconds", nil); !found || why != "" || s.Count != 3 || s.Sum != 1.2345 {
		t.Errorf("replay series = %+v found=%v why=%q, want count 3 sum 1.2345", s, found, why)
	}
	// The negative control this parser exists for: a reader that summed the per-bucket values would report 1 for the claim histogram (0+1) and 4
	// for replay (0+1+3), and either would be published as an observation count. The correct reading is the _count line.
	var naive uint64
	for _, line := range strings.Split(promFixture, "\n") {
		series, labels, value, ok := parsePromLine(strings.TrimSpace(line))
		if !ok || series != "cleat_claim_latency_seconds_bucket" || !promLabelsContain(labels, map[string]string{"workflow_name": ""}) {
			continue
		}
		if n, err := strconv.ParseUint(value, 10, 64); err == nil {
			naive += n
		}
	}
	if naive == s.Count {
		t.Fatalf("the per-bucket sum (%d) agrees with _count (%d) on this fixture, so the fixture cannot tell the two readings apart", naive, s.Count)
	}
}

func TestBenchBreakdownParserTreatsAbsenceAsUnmeasuredNotZero(t *testing.T) {
	if _, found, why := parsePromHistogram(promFixture, "cleat_wasm_load_latency_seconds", nil); found || why == "" {
		t.Errorf("a histogram the page does not carry: found=%v why=%q, want found=false and a reason (absence is not a zero)", found, why)
	}
	// A series that IS present and reads zero is a measured zero and must come back found: that is the only way the held arm's measured zeros are
	// distinguishable from a worker that never recorded anything.
	body := "cleat_wasm_load_latency_seconds_count{worker_id=\"w1\",def_name=\"chaosscript\"} 0\n" +
		"cleat_wasm_load_latency_seconds_sum{worker_id=\"w1\",def_name=\"chaosscript\"} 0\n"
	s, found, why := parsePromHistogram(body, "cleat_wasm_load_latency_seconds", map[string]string{"def_name": "chaosscript"})
	if !found || why != "" || s.Count != 0 || s.Sum != 0 {
		t.Errorf("a present series reading 0: %+v found=%v why=%q, want found=true count 0", s, found, why)
	}
}

func TestBenchBreakdownParserReportsAnAmbiguousSelector(t *testing.T) {
	body := "cleat_claim_latency_seconds_count{worker_id=\"w1\",workflow_name=\"\"} 1\n" +
		"cleat_claim_latency_seconds_sum{worker_id=\"w1\",workflow_name=\"\"} 0.1\n" +
		"cleat_claim_latency_seconds_count{worker_id=\"w2\",workflow_name=\"\"} 2\n" +
		"cleat_claim_latency_seconds_sum{worker_id=\"w2\",workflow_name=\"\"} 0.2\n"
	if _, found, why := parsePromHistogram(body, "cleat_claim_latency_seconds", map[string]string{"workflow_name": ""}); found || !strings.Contains(why, "ambiguous") {
		t.Errorf("two matching series: found=%v why=%q, want found=false and an ambiguity", found, why)
	}
}

func TestBenchBreakdownLabelParsingKeepsQuotedCommas(t *testing.T) {
	series, labels, value, ok := parsePromLine(`cleat_some_gauge{worker_id="w1",note="a,}b\"c"} 4`)
	if !ok || series != "cleat_some_gauge" || value != "4" {
		t.Fatalf("parsePromLine = %q %v %q ok=%v", series, labels, value, ok)
	}
	if labels["note"] != `a,}b"c` {
		t.Errorf("the quoted label value = %q, want a,}b\"c", labels["note"])
	}
}

func TestBenchBreakdownDeltaAndItsGate(t *testing.T) {
	before := promSample{Count: 3, Sum: 0.3}
	after := promSample{Count: 4, Sum: 0.325}
	n, ms, why := delta(before, after)
	if why != "" || n != 1 || ms < 24.9 || ms > 25.1 {
		t.Errorf("delta = %d, %g ms, %q; want 1 observation at 25 ms", n, ms, why)
	}
	if err := expectDelta(n, "claim"); err != nil {
		t.Errorf("one observation was refused: %v", err)
	}
	// Two observations in the window is the idle-poll-plus-the-claim case: the gate must refuse it, naming the count, rather than averaging.
	if _, _, why := delta(before, promSample{Count: 5, Sum: 0.33}); why != "" {
		t.Errorf("a two-observation window was reported as a scrape error: %q", why)
	} else if n, _, _ := delta(before, promSample{Count: 5, Sum: 0.33}); n != 2 {
		t.Fatalf("delta over two observations = %d, want 2", n)
	}
	if err := expectDelta(2, "claim"); err == nil || !strings.Contains(err.Error(), "2 observation") {
		t.Errorf("expectDelta(2) = %v, want a refusal naming 2", err)
	}
	if err := expectDelta(0, "claim"); err == nil {
		t.Errorf("expectDelta(0) was accepted; a window with no observation is UNMEASURED, never a zero")
	}
	if _, _, why := delta(before, promSample{Count: 2, Sum: 0.2}); why == "" {
		t.Errorf("a counter that went backwards was accepted; it means the two scrapes are not one series")
	}
}

func TestBenchBreakdownWorkerLinesParseTheLog(t *testing.T) {
	log := `{"time":"t0","level":"INFO","msg":"claimed workflow","worker_id":"w","workflow_id":"run-1","def_name":"chaosscript"}
{"time":"t1","level":"INFO","msg":"claimed workflow","worker_id":"w","workflow_id":"run-2"}
TIMING: not json at all
{"time":"t2","level":"INFO","msg":"workflow completed","worker_id":"w","workflow_id":"run-1","replay_ms":12,"finalize_ms":3}
`
	claimed, replay, finalize, completed, why := parseWorkerLines(log, 0, "run-1")
	if claimed != 1 || !completed || replay != 12 || finalize != 3 || why != "" {
		t.Errorf("run-1: claimed=%d replay=%d finalize=%d completed=%v why=%q; want 1, 12, 3, true", claimed, replay, finalize, completed, why)
	}
	// A line belonging to another run must not be attributed to this one: with --concurrency 1 the worker still logs other runs at another time.
	if claimed, _, _, completed, _ := parseWorkerLines(log, 0, "run-2"); claimed != 1 || completed {
		t.Errorf("run-2: claimed=%d completed=%v; want 1 and false (its completed line is not in the slice)", claimed, completed)
	}
	// from starts the slice after an earlier run's lines.
	cut := strings.Index(log, `{"time":"t2"`)
	if claimed, _, _, completed, _ := parseWorkerLines(log, cut, "run-1"); claimed != 0 || !completed {
		t.Errorf("from the completed line on: claimed=%d completed=%v, want 0 and true", claimed, completed)
	}
	if _, _, _, completed, _ := parseWorkerLines(log, 0, "run-absent"); completed {
		t.Errorf("a run with no completed line read as completed")
	}
}

func TestBenchBreakdownMySQLBaseDSN(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"root:pw@tcp(127.0.0.1:3306)/mysql?tls=false&parseTime=true", "root:pw@tcp(127.0.0.1:3306)/?tls=false&parseTime=true"},
		{"root:pw@tcp(127.0.0.1:3306)/", "root:pw@tcp(127.0.0.1:3306)/"},
		{"root:pw@tcp(127.0.0.1:3306)", "root:pw@tcp(127.0.0.1:3306)"},
		{"root:pw@/db", "root:pw@/"},
		{"root:pw@/db?parseTime=true", "root:pw@/?parseTime=true"},
	} {
		if got := benchMySQLBaseDSN(tc.in); got != tc.want {
			t.Errorf("benchMySQLBaseDSN(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// The transform must leave a database-less DSN unchanged and must move only the database segment: a value that stripped the query would make
	// parseTime disappear, and a MySQL history read needs it (engine/mysql_events.go:349-352).
	if got := benchMySQLBaseDSN("root:pw@tcp(h:3306)/mysql?parseTime=true"); !strings.Contains(got, "parseTime=true") {
		t.Errorf("the base DSN lost its query parameters: %q", got)
	}
}

func TestBenchBreakdownIsASelectableRowWithConditionalKeys(t *testing.T) {
	get := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	c, err := parseBenchConfig(get(map[string]string{"CLEAT_BENCH_ROWS": "breakdown"}))
	if err != nil || !c.Rows["breakdown"] || c.Rows["signal"] {
		t.Errorf("CLEAT_BENCH_ROWS=breakdown: %+v, %v; want the breakdown row alone", c, err)
	}
	full := map[string]any{}
	for _, k := range append(append([]string(nil), dlHeaderKeysWrittenOut...), benchBreakdownHeaderKeys...) {
		full[k] = "x"
	}
	without := map[string]any{}
	for k, v := range full {
		without[k] = v
	}
	for _, k := range benchBreakdownHeaderKeys {
		delete(without, k)
	}
	if missing := benchHeaderMissing(without, true, false); len(missing) != 0 {
		t.Errorf("a header without the breakdown keys reported %v missing with withBreakdown=false, want none", missing)
	}
	if missing := benchHeaderMissing(without, true, true); len(missing) != len(benchBreakdownHeaderKeys) {
		t.Errorf("a header without the breakdown keys reported %v missing with withBreakdown=true, want the eight breakdown keys", missing)
	}
	// The mirror of the queries case: dropping an ordinary key is still reported when the breakdown condition is on, so the skip did not leak.
	delete(without, "db_role")
	if missing := benchHeaderMissing(without, true, true); len(missing) != len(benchBreakdownHeaderKeys)+1 {
		t.Errorf("with withBreakdown=true and db_role dropped: %v missing, want the breakdown keys plus db_role", missing)
	}
	// An empty value is absent, as for every other key: a breakdown key somebody meant to fill in is missing provenance.
	fullWithEmpty := map[string]any{}
	for k, v := range full {
		fullWithEmpty[k] = v
	}
	fullWithEmpty["replay_fit"] = "  "
	if missing := benchHeaderMissing(fullWithEmpty, true, true); len(missing) != 1 || missing[0] != "replay_fit" {
		t.Errorf("replay_fit set to whitespace reported %v missing, want [replay_fit]", missing)
	}
}

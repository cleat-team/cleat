//go:build chaos

package chaos

// The pure, database-free parts of the dialect latency benchmark (residency_bench_dialects_test.go, tags `chaos bench`): the per-dialect spec
// table, the statements the rows execute, the raw-row provenance keys, and the two knobs' parsers, each with the test that gives it a known
// answer. They sit behind `chaos` ALONE for the reason residency_bench_units_test.go gives (cleat#4493): no CI job compiles `chaos bench`, so
// anything only those files define is compiled by nothing, and a change that broke a placeholder or a table name would be found by whoever next
// read a silent zero. The dialect benchmark is compiled by hand; the code that decides what it runs is compiled and run by every Chaos job.
//
// The spec table is where a dialect's placeholders, time functions and table names are decided ONCE, and residency_bench_dialects_test.go builds
// the statements it executes from it here — so the self-tests check the SQL that actually runs, not a copy of it kept beside it.

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// swDialect is one non-PostgreSQL dialect's SQL dialect, for the signal-wake benchmark (signal_wake_dialects_bench_test.go) and, embedded, for
// the latency benchmark below. It lives here rather than in the signal-wake file so the agreement test at the bottom of this file can reach it
// with `chaos` alone; the signal-wake benchmark keeps using it unchanged.
type swDialect struct {
	name, envVar, sqlDriver, workerDriver, ph1, nowExpr, nowPlus2s, instances string
	period                                                                    time.Duration // W: the top-rung period the settles are stratified over
}

var swAllDialects = []swDialect{
	{"mysql", "CLEAT_TEST_MYSQL", "mysql", "mysql", "?", "NOW(6)", "NOW(6) + INTERVAL 2 SECOND", "`cleat_00000000_0000_0000_0000_000000000000`.workflow_instances", 3 * time.Second},
	{"mssql", "CLEAT_TEST_MSSQL", "sqlserver", "mssql", "@p1", "SYSUTCDATETIME()", "DATEADD(second, 2, SYSUTCDATETIME())", "workflow_instances", 30 * time.Second},
}

// swWorkerArgs is the command line swLaunchWith starts for a dialect worker. poll is a PARAMETER rather than a constant because two callers
// want different ones: the signal-wake precedent measures the product default (500ms), and the latency benchmark must run at the poll its
// header records (CLEAT_BENCH_POLL). It was hardcoded here once, which made CLEAT_BENCH_POLL a knob that was recorded and never reached the
// worker: every row in such a run would have been taken at 500ms under a header claiming another value.
func swWorkerArgs(d swDialect, workerDSN, svcURL, addr, poll string, extra ...string) []string {
	args := []string{
		"--driver", d.workerDriver, "--db", workerDSN, "--migrate-on-start",
		"--bench-svc-url", svcURL, "--api-addr", addr,
		"--poll", poll, "--concurrency", "1", "--heartbeat", "1s",
	}
	return append(args, extra...)
}

// dlTenantDatabase is the single tenant's database on MySQL, where every table named below lives. MySQL is one database per tenant, so the base
// database carries the same schema with no rows: an unqualified SELECT there reads zero and an unqualified DELETE there deletes nothing, both
// without an error (docs/operations/change-feed.md; engine/mysql_store.go TenantDB). It is a FIXED name, shared by every run against one MySQL
// server, which is why a cell drops it first (dlFreshDB).
const dlTenantDatabase = "cleat_00000000_0000_0000_0000_000000000000"

// dlDialect is one dialect this benchmark measures: the SQL dialect above, plus the qualified table names its probes need and the quantity its
// `queries` row counts. A dialect with no entry in dlAll is not measured, and TestEveryDialectNamesItsQueriesQuantity says so rather than
// letting a dialect run with a blank quantity and publish a number whose unit is unknown.
type dlDialect struct {
	swDialect
	events            string // fully qualified on MySQL, bare on SQL Server
	quantity, counter string // what the queries row counts, and the source that counts it
}

var dlAll = []dlDialect{
	{
		swDialect: swDialect{"mysql", "CLEAT_TEST_MYSQL", "mysql", "mysql", "?", "NOW(6)", "NOW(6) + INTERVAL 2 SECOND", "`" + dlTenantDatabase + "`.workflow_instances", 3 * time.Second},
		events:    "`" + dlTenantDatabase + "`.event_history",
		quantity:  "statements",
		counter:   "SHOW GLOBAL STATUS Questions (client statements, instance-wide)",
	},
	{
		swDialect: swDialect{"mssql", "CLEAT_TEST_MSSQL", "sqlserver", "mssql", "@p1", "SYSUTCDATETIME()", "DATEADD(second, 2, SYSUTCDATETIME())", "workflow_instances", 30 * time.Second},
		events:    "event_history",
		quantity:  "batches",
		counter:   "sys.dm_os_performance_counters Batch Requests/sec (cumulative, instance-wide)",
	},
}

// dlDialectNamed returns the entry for name, and whether there is one.
func dlDialectNamed(name string) (dlDialect, bool) {
	for _, d := range dlAll {
		if d.name == name {
			return d, true
		}
	}
	return dlDialect{}, false
}

func dlWanted(want []string, name string) bool {
	for _, w := range want {
		if w == name {
			return true
		}
	}
	return false
}

// dlSelectCells decides which cells an invocation measures: the dialects CLEAT_BENCH_DIALECTS names (every dialect whose DSN is set when it is
// unset). A dialect asked for by name with no DSN is an error rather than a quietly smaller matrix, and so is a selection of none.
func dlSelectCells(want []string, get func(string) string) ([]dlDialect, error) {
	var cells []dlDialect
	for _, d := range dlAll {
		if get(d.envVar) == "" {
			if dlWanted(want, d.name) {
				return nil, fmt.Errorf("CLEAT_BENCH_DIALECTS asked for %s but %s is not set", d.name, d.envVar)
			}
			continue
		}
		if want != nil && !dlWanted(want, d.name) {
			continue
		}
		cells = append(cells, d)
	}
	if len(cells) == 0 {
		return nil, fmt.Errorf("no dialect to measure: set CLEAT_TEST_MYSQL and/or CLEAT_TEST_MSSQL to an owner DSN on a server this run owns " +
			"(and CLEAT_BENCH_DIALECTS to the ones you want)")
	}
	return cells, nil
}

// dlCheckOneOut refuses a run that selects more than one cell while CLEAT_BENCH_OUT names a single file. reportBench creates the output with
// os.Create, so a second cell truncates the first cell's rows with no error and leaves a file named for whichever cell the caller expected:
// a green result that measured nothing. One cell per invocation is the documented way to run these.
func dlCheckOneOut(out string, cells []dlDialect) error {
	if out == "" || len(cells) < 2 {
		return nil
	}
	names := make([]string, len(cells))
	for i, d := range cells {
		names[i] = d.name
	}
	return fmt.Errorf("CLEAT_BENCH_OUT=%s names one file but %d dialect cells were selected (%s): each cell writes its own file with os.Create, "+
		"so the second would truncate the first's rows with no error. Set CLEAT_BENCH_DIALECTS to one dialect, or unset CLEAT_BENCH_OUT",
		out, len(cells), strings.Join(names, ", "))
}

// dlDatabaseNameFor names the cell's database for a session and a clock stamp. The session is part of the name so two sessions on one machine
// (and, on MySQL, one shared tenant database) do not collide, and the result stays inside validDatabaseName's 51-character cap: the sanitized
// session is truncated to leave room for the prefix, the separator and the stamp. A long CLEW_SESSION once pushed the name to 53 characters and
// failed dlFreshDB with "bad database name".
func dlDatabaseNameFor(session string, stamp int64) string {
	const prefix, capLen = "bench_", 51
	var b strings.Builder
	for _, r := range strings.ToLower(session) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	who := b.String()
	digits := len(strconv.FormatInt(stamp, 10))
	maxWho := capLen - len(prefix) - 1 - digits
	if maxWho < 1 {
		maxWho = 1
	}
	if len(who) > maxWho {
		who = who[:maxWho]
	}
	if who == "" {
		who = "x"
	}
	return fmt.Sprintf("%s%s_%d", prefix, who, stamp)
}

// dlParkedSQL asks whether the run is PARKED in the store: ready, unassigned, and due more than two seconds from now. The wake-time clause is
// what tells a run that is asleep from one that is ready and DUE (a run that has never reached its wait reads ready and due now, and so does one
// already woken). It is the same predicate signal_wake_dialects_bench_test.go:300 uses.
func dlParkedSQL(d dlDialect) string {
	return `SELECT count(*) FROM ` + d.instances + ` WHERE id = ` + d.ph1 + ` AND status = 'ready' AND assigned_to IS NULL AND next_wake_at > ` + d.nowPlus2s
}

// dlPathNowSQL is dlParkedSQL without the slack: a sleep INSIDE the residency window is short, so it is due only seconds away and the two-second
// clause would never match it.
func dlPathNowSQL(d dlDialect) string {
	return `SELECT count(*) FROM ` + d.instances + ` WHERE id = ` + d.ph1 + ` AND status = 'ready' AND assigned_to IS NULL AND next_wake_at > ` + d.nowExpr
}

// dlForgetSQL deletes one run's rows in the order the foreign keys need: the history first, then the instance (event_history.workflow_id
// references workflow_instances.id ON DELETE CASCADE). Both statements are qualified: on MySQL an unqualified DELETE runs against the base
// database, which has the schema and no rows.
func dlForgetSQL(d dlDialect) []string {
	return []string{
		`DELETE FROM ` + d.events + ` WHERE workflow_id = ` + d.ph1,
		`DELETE FROM ` + d.instances + ` WHERE id = ` + d.ph1,
	}
}

// dlClearRunsSQL deletes every run row in this cell's tables, at each arm start. A parked run an earlier arm left behind is CLAIMABLE by the
// next arm's worker (the claim predicate is status ready and next_wake_at <= now), and it would consume one of the worker's --concurrency 1
// slots while it ran, so the arm would measure a machine that had another run on it.
func dlClearRunsSQL(d dlDialect) []string {
	return []string{`DELETE FROM ` + d.events, `DELETE FROM ` + d.instances}
}

// medianFloat is benchMedian for the counter's units, which are statements or batches and not durations: the `queries` row pools those figures the
// way the latency rows pool milliseconds, and it is a second implementation of one arithmetic because the type differs. Its known values are
// below, beside benchMedian's.
func medianFloat(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// dlHeaderKeysWrittenOut is the provenance a cell's raw row must carry, written out HERE rather than read from benchRequiredHeaderKeys. A test
// that built its fixture from the list could not notice an entry REMOVED from the list — and a removed entry is exactly the mutant: the fixture
// would lose the key too, the header guard would stop asking for it, and both would agree on a row that no longer says which role or which
// counter produced it.
var dlHeaderKeysWrittenOut = []string{
	"kind", "tree_sha", "trials", "reps", "ks",
	"guest", "dialect", "sql_driver", "poll", "concurrency",
	"noisy_load_threshold", "hardware", "load_at_start",
	"db_role", "rls_applied", "idle_pass_period", "claim_across_tenants", "chaos_resident_max_runs_env",
	"server_version", "image", "queries_quantity", "queries_counter",
	"known_positive_delta", "known_positive_want", "read_overhead",
	"guest_build_platform", "guest_sdk_image",
}

// benchRequiredHeaderKeys are the provenance keys every dialect cell's header must carry before the cell runs: which tree, which guest and
// toolchain, which server and image, which role, which counter. A raw row a reader cannot attribute is a number without a provenance, and the
// benchmark's rows are committed as raw JSONL precisely so someone else can read them.
var benchRequiredHeaderKeys = []string{
	"kind", "tree_sha", "trials", "reps", "ks",
	"guest", "dialect", "sql_driver", "poll", "concurrency",
	"noisy_load_threshold", "hardware", "load_at_start",
	"db_role", "rls_applied", "idle_pass_period", "claim_across_tenants", "chaos_resident_max_runs_env",
	"server_version", "image", "queries_quantity", "queries_counter",
	"known_positive_delta", "known_positive_want", "read_overhead",
	// The guest's own toolchain. Required only when the guest was built from a language toolchain rather than the checkout's Go one
	// (see benchGuestHeaderKeys): a C# row that does not name the platform that compiled it and the SDK image it was compiled in cannot
	// be attributed, which is the whole point of committing raw rows.
	"guest_build_platform", "guest_sdk_image",
}

// benchGuestHeaderKeys are required only for guest=csharp. Go and Python rows are built by the checkout's own toolchain, whose identity
// the tree_sha already names; a C# row's is a digest-pinned container image and the platform it ran for, neither of which is in the tree.
// The condition is on the guest rather than on a second list of required keys, so a Go re-run does not have to invent two "n/a" values
// to pass a guard about a toolchain it does not use.
var benchGuestHeaderKeys = []string{"guest_build_platform", "guest_sdk_image"}

// benchQueriesHeaderKeys are the provenance keys that describe the `queries` counter. They are required only when the queries row is selected:
// a cell run with CLEAT_BENCH_ROWS excluding queries has no counter to name, and a failed known-positive on a cell that does select the row lets
// the other rows run while rowQueries records the row UNMEASURED — so the header guard must not kill the cell over keys for a row it is not
// measuring.
var benchQueriesHeaderKeys = []string{"queries_quantity", "queries_counter", "known_positive_delta", "known_positive_want", "read_overhead"}

// benchHeaderMissing returns the required keys the header does not carry, an empty value counting as absent: a key set to "" is a key someone
// meant to fill in. It answers with the LIST rather than a count, so a reader is told which provenance is missing. With withQueries false the
// five keys that describe the `queries` counter are not required; with withBreakdown false the eight keys that describe the `breakdown` row are
// not required either (a CLEAT_BENCH_ROWS=signal invocation has no such windows); with guest != csharp the two keys that describe the guest's
// own toolchain are not required.
func benchHeaderMissing(h map[string]any, withQueries, withBreakdown bool) []string {
	in := func(k string, list []string) bool {
		for _, lk := range list {
			if k == lk {
				return true
			}
		}
		return false
	}
	guestKey := func(k string) bool { return in(k, benchGuestHeaderKeys) }
	var missing []string
	keys := append(append([]string(nil), benchRequiredHeaderKeys...), benchBreakdownHeaderKeys...)
	for _, k := range keys {
		if !withQueries && in(k, benchQueriesHeaderKeys) {
			continue
		}
		if !withBreakdown && in(k, benchBreakdownHeaderKeys) {
			continue
		}
		if guestKey(k) && h["guest"] != "csharp" {
			continue
		}
		v, ok := h[k]
		if !ok || v == nil {
			missing = append(missing, k)
			continue
		}
		if s, isString := v.(string); isString && strings.TrimSpace(s) == "" {
			missing = append(missing, k)
		}
	}
	return missing
}

// dlKnownDialects is the set this file can measure. PostgreSQL is not in it on purpose: its rows are TestBenchResidencyLatencyOnPostgres's, on
// CLEAT_CRASH_DB, and a CLEAT_BENCH_DIALECTS=postgres would otherwise select nothing and report a clean run of no cells.
var dlKnownDialects = map[string]bool{"mysql": true, "mssql": true}

// parseBenchDialects reads CLEAT_BENCH_DIALECTS: a comma list of the dialects to measure. UNSET means every dialect whose DSN is set. A name it
// does not know, `postgres` included, is an error rather than a quietly smaller matrix — the failure a mistyped name would otherwise produce is a
// run that measured nothing and printed no rows, which reads exactly like a run of the cells asked for.
func parseBenchDialects(get func(string) string) ([]string, error) {
	raw := strings.TrimSpace(get("CLEAT_BENCH_DIALECTS"))
	if raw == "" {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, name := range strings.Split(raw, ",") {
		name = strings.TrimSpace(name)
		if name == "postgres" {
			return nil, fmt.Errorf("CLEAT_BENCH_DIALECTS names postgres, which this file does not measure: the PostgreSQL rows are " +
				"TestBenchResidencyLatencyOnPostgres's, on CLEAT_CRASH_DB")
		}
		if !dlKnownDialects[name] {
			return nil, fmt.Errorf("CLEAT_BENCH_DIALECTS names %q, which is not a dialect this file measures (mysql, mssql)", name)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// ---- the self-tests

// A placeholder is the whole difference between a statement that runs and one that binds the wrong thing, and MySQL and SQL Server disagree about
// it. This checks the statements the rows execute, per dialect, including that the MySQL ones name the tenant database: an unqualified statement
// there runs against the base database and returns a silent zero.
//
// The placeholder check is per dialect against the OTHER dialect's placeholder, not against the literal $1: MySQL's is `?` and SQL Server's is
// `@p1`, so a MySQL statement rewritten to $1 used to pass a check that only looked for the string "$1". Each statement must bind its own and none
// of the other's, which is what the two disagreeing placeholders exist to make checkable.
func TestEveryDialectUsesItsOwnPlaceholderAndTables(t *testing.T) {
	if len(dlAll) < 2 {
		t.Fatalf("dlAll has %d dialect(s): this test compares each dialect's placeholder against the others', so it would pass by comparing nothing", len(dlAll))
	}
	for _, d := range dlAll {
		parked, pathNow := dlParkedSQL(d), dlPathNowSQL(d)
		others := map[string]string{"$1": "PostgreSQL (the rows in residency_bench_test.go)"}
		for _, o := range dlAll {
			if o.name != d.name {
				others[o.ph1] = o.name
			}
		}
		for _, q := range append([]string{parked, pathNow}, dlForgetSQL(d)...) {
			if !strings.Contains(q, d.ph1) {
				t.Errorf("%s: %q does not use its own placeholder %q", d.name, q, d.ph1)
			}
			for other, whose := range others {
				if strings.Contains(q, other) {
					t.Errorf("%s: %q binds %q, which is %s's placeholder; this dialect's is %q", d.name, q, other, whose, d.ph1)
				}
			}
			if !strings.Contains(q, d.instances) && !strings.Contains(q, d.events) {
				t.Errorf("%s: %q names neither %q nor %q", d.name, q, d.instances, d.events)
			}
		}
		if !strings.Contains(parked, d.instances) || !strings.Contains(pathNow, d.instances) {
			t.Errorf("%s: the parked probes do not name the instance table %q", d.name, d.instances)
		}
		if got, want := strings.Count(parked, d.ph1), 1; got != want {
			t.Errorf("%s: the parked probe binds %d placeholders, want %d: %q", d.name, got, want, parked)
		}
		forget := dlForgetSQL(d)
		if len(forget) != 2 || !strings.Contains(forget[0], d.events) || !strings.Contains(forget[1], d.instances) {
			t.Errorf("%s: the delete statements do not name the event table then the instance table: %q", d.name, forget)
		}
		if d.name == "mysql" {
			// One database per tenant: every name must be qualified, or the statement silently reads the empty base schema.
			for _, q := range append([]string{parked, pathNow}, dlForgetSQL(d)...) {
				if !strings.Contains(q, "`"+dlTenantDatabase+"`.") {
					t.Errorf("%s: %q is not qualified with the tenant database, so an unqualified read returns a silent zero", d.name, q)
				}
			}
		} else if strings.Contains(parked, "`") {
			t.Errorf("%s: %q is quoted with backticks, which this dialect does not use", d.name, parked)
		}
	}
}

// The 2 s slack is what tells a parked run from a ready-and-due one; the path probe must NOT have it, or a sleep inside the window never reads as
// suspended. Reusing one statement for both would pass a test that only checked the presence of a wake-time clause.
func TestTheParkedProbeKeepsTheTwoSecondSlack(t *testing.T) {
	for _, d := range dlAll {
		if !strings.Contains(dlParkedSQL(d), d.nowPlus2s) {
			t.Errorf("%s: the parked probe does not use %q: %q", d.name, d.nowPlus2s, dlParkedSQL(d))
		}
		if !strings.Contains(dlPathNowSQL(d), d.nowExpr) {
			t.Errorf("%s: the path probe does not use %q: %q", d.name, d.nowExpr, dlPathNowSQL(d))
		}
		if strings.Contains(dlPathNowSQL(d), d.nowPlus2s) {
			t.Errorf("%s: the path probe carries the 2 s slack, so a sleep inside the window never reads as suspended: %q", d.name, dlPathNowSQL(d))
		}
		if d.nowPlus2s == d.nowExpr {
			t.Errorf("%s: nowPlus2s and nowExpr are the same expression, so this test cannot tell the two probes apart", d.name)
		}
	}
}

// Every dialect must name the quantity its queries row counts, and no dialect may share another's: a blank unit would publish a number whose
// meaning is unknown, and two dialects silently sharing one quantity string would let a batches figure be read as statements.
func TestEveryDialectNamesItsQueriesQuantity(t *testing.T) {
	named := map[string]bool{}
	for _, d := range dlAll {
		if strings.TrimSpace(d.quantity) == "" || strings.TrimSpace(d.counter) == "" {
			t.Errorf("%s: quantity=%q counter=%q: the queries row must name what it counts and where it read it", d.name, d.quantity, d.counter)
		}
		if named[d.quantity] {
			t.Errorf("%s: %q is already another dialect's quantity; a shared unit lets one be read as the other", d.name, d.quantity)
		}
		named[d.quantity] = true
	}
	for name := range dlKnownDialects {
		if _, ok := dlDialectNamed(name); !ok {
			t.Errorf("%s is named as measurable but dlAll has no entry for it, so it would run with no quantity at all", name)
		}
	}
	if len(dlAll) != len(dlKnownDialects) {
		t.Errorf("dlAll has %d entries and %d dialects are known: they must agree", len(dlAll), len(dlKnownDialects))
	}
}

// The header guard has to answer with the keys that are missing, including one set to an empty string: a key nobody filled in is missing
// provenance that a count of keys would call present. The complete case is the control that keeps it from being a checker that never passes.
func TestBenchHeaderCarriesTheProvenance(t *testing.T) {
	// The list itself must carry every key the cell is required to write, and no key twice: this is the half a fixture built from the list
	// cannot check for itself.
	inList := map[string]int{}
	for _, k := range benchRequiredHeaderKeys {
		inList[k]++
	}
	for _, k := range dlHeaderKeysWrittenOut {
		if inList[k] != 1 {
			t.Errorf("benchRequiredHeaderKeys carries %q %d time(s), want exactly 1: the header guard would not ask for it", k, inList[k])
		}
	}
	if len(benchRequiredHeaderKeys) != len(dlHeaderKeysWrittenOut) {
		t.Errorf("benchRequiredHeaderKeys has %d entries and the required provenance is %d: an entry was added to one and not the other",
			len(benchRequiredHeaderKeys), len(dlHeaderKeysWrittenOut))
	}
	full := map[string]any{}
	for _, k := range dlHeaderKeysWrittenOut {
		full[k] = "x"
	}
	if missing := benchHeaderMissing(full, true, false); len(missing) != 0 {
		t.Fatalf("a header carrying every required key reports %v missing", missing)
	}
	// A cell whose rows exclude `queries` has no counter to name: its header omits the five queries keys and must pass with withQueries false,
	// while still reporting them (and every other missing key) with withQueries true.
	withoutQueries := map[string]any{}
	for k, v := range full {
		withoutQueries[k] = v
	}
	for _, qk := range benchQueriesHeaderKeys {
		delete(withoutQueries, qk)
	}
	if missing := benchHeaderMissing(withoutQueries, false, false); len(missing) != 0 {
		t.Errorf("a header without the queries keys reported %v missing with withQueries=false, want none", missing)
	}
	if missing := benchHeaderMissing(withoutQueries, true, false); len(missing) != len(benchQueriesHeaderKeys) {
		t.Errorf("a header without the queries keys reported %v missing with withQueries=true, want the five queries keys", missing)
	}
	if missing := benchHeaderMissing(withoutQueries, false, false); len(missing) != 0 {
		t.Errorf("the queries-key skip leaked into non-queries keys: %v", missing)
	}
	delete(withoutQueries, "db_role")
	if missing := benchHeaderMissing(withoutQueries, false, false); len(missing) != 1 || missing[0] != "db_role" {
		t.Errorf("with withQueries=false, dropping db_role reported %v, want [db_role]", missing)
	}
	for _, drop := range []string{"db_role", "image", "queries_counter"} {
		h := map[string]any{}
		for k, v := range full {
			h[k] = v
		}
		delete(h, drop)
		if missing := benchHeaderMissing(h, true, false); len(missing) != 1 || missing[0] != drop {
			t.Errorf("dropping %q reported %v, want [%q]", drop, missing, drop)
		}
	}
	// An empty string is a key someone meant to fill in, and a nil is a key with no value at all: both are missing provenance, and a guard
	// that only counted keys would pass them.
	for _, empty := range []any{"", "   ", nil} {
		h := map[string]any{}
		for k, v := range full {
			h[k] = v
		}
		h["server_version"] = empty
		if missing := benchHeaderMissing(h, true, false); len(missing) != 1 || missing[0] != "server_version" {
			t.Errorf("server_version=%#v reported %v, want [server_version]", empty, missing)
		}
	}
	// The guest's toolchain keys are required for a C# row and NOT for a Go or Python one. Both halves are asserted: a condition that could
	// only be seen one way would pass whether or not it existed, and the fixture built from dlHeaderKeysWrittenOut carries guest "x", which
	// is neither csharp nor a guest this harness builds.
	for _, drop := range benchGuestHeaderKeys {
		h := map[string]any{}
		for k, v := range full {
			h[k] = v
		}
		h["guest"] = "csharp"
		delete(h, drop)
		if missing := benchHeaderMissing(h, true, false); len(missing) != 1 || missing[0] != drop {
			t.Errorf("guest=csharp with %q dropped reported %v, want [%q]", drop, missing, drop)
		}
	}
	for _, guest := range []string{"go", "python"} {
		h := map[string]any{}
		for k, v := range full {
			h[k] = v
		}
		h["guest"] = guest
		for _, gk := range benchGuestHeaderKeys {
			delete(h, gk)
		}
		if missing := benchHeaderMissing(h, true, false); len(missing) != 0 {
			t.Errorf("guest=%s without the guest-toolchain keys reported %v missing, want none: a Go or Python re-run has no toolchain of its own to name", guest, missing)
		}
	}
}

// The signal-wake benchmark and this one each carry a table of the same dialects, and a divergence between them is a measurement of a different
// SQL dialect than the one the other file measured. Neither table can be derived from the other (the signal-wake file's is the older one and its
// rows are published), so this is the check that they still agree — field by field, so a drift names the field.
func TestTheBenchmarkDialectsAgreeWithTheSignalWakeFile(t *testing.T) {
	if len(dlAll) == 0 || len(swAllDialects) == 0 {
		t.Fatal("one of the tables is empty, so this test would pass by comparing nothing")
	}
	for _, d := range dlAll {
		var sw swDialect
		found := false
		for _, s := range swAllDialects {
			if s.name == d.name {
				sw, found = s, true
				break
			}
		}
		if !found {
			t.Errorf("%s is measured here but is not in swAllDialects", d.name)
			continue
		}
		if got, want := d.swDialect, sw; got != want {
			t.Errorf("%s: the latency benchmark and the signal-wake benchmark disagree about the dialect: %+v vs %+v", d.name, got, want)
		}
	}
	for _, s := range swAllDialects {
		if _, ok := dlDialectNamed(s.name); !ok {
			t.Errorf("%s is in swAllDialects but is not measured here (a dialect added to one table and not the other)", s.name)
		}
	}
}

// The dialects knob refuses what it cannot parse, and refuses postgres by name: a request for it selects nothing here.
func TestBenchDialectsKnobRefusesWhatItCannotParse(t *testing.T) {
	get := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	if got, err := parseBenchDialects(get(nil)); err != nil || got != nil {
		t.Errorf("unset: %v, %v (want every dialect whose DSN is set, i.e. no restriction)", got, err)
	}
	if got, err := parseBenchDialects(get(map[string]string{"CLEAT_BENCH_DIALECTS": " mssql , mysql "})); err != nil || len(got) != 2 || got[0] != "mssql" || got[1] != "mysql" {
		t.Errorf("a valid list: %v, %v", got, err)
	}
	if got, err := parseBenchDialects(get(map[string]string{"CLEAT_BENCH_DIALECTS": "mysql,mysql"})); err != nil || len(got) != 1 {
		t.Errorf("a repeated dialect: %v, %v (want one entry)", got, err)
	}
	for name, v := range map[string]string{
		"an unmeasured dialect": "postgres",
		"an unknown dialect":    "oracle",
		"a trailing comma":      "mysql,",
		"an empty element":      "mysql,,mssql",
	} {
		if _, err := parseBenchDialects(get(map[string]string{"CLEAT_BENCH_DIALECTS": v})); err == nil {
			t.Errorf("%s (%q) was accepted", name, v)
		}
	}
}

// The worker command line carries the poll the caller asked for, exactly once: CLEAT_BENCH_POLL is a header field, and a hardcoded --poll 500ms
// here once meant a run at 200ms could publish a header claiming 200ms over rows taken at 500ms. The caller's own flags must stay at the end
// so an arm naming --resident-max-runs wins over anything before it.
func TestWorkerArgsCarryTheCallersPoll(t *testing.T) {
	d, ok := dlDialectNamed("mysql")
	if !ok {
		t.Fatal("no mysql dialect in dlAll")
	}
	args := swWorkerArgs(d.swDialect, "dsn", "http://svc", "127.0.0.1:1", "200ms", "--resident-max-runs", "0")
	var polls []string
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--poll" {
			polls = append(polls, args[i+1])
		}
	}
	if len(polls) != 1 || polls[0] != "200ms" {
		t.Errorf("--poll occurrences = %v, want exactly [200ms]: the poll must reach the worker, not a hardcoded 500ms", polls)
	}
	if got := args[len(args)-2:]; got[0] != "--resident-max-runs" || got[1] != "0" {
		t.Errorf("the caller's flags are not at the end: %v", args)
	}
	// The signal-wake precedent asks for the product default; that value is the caller's to name, not this builder's to assume.
	def := swWorkerArgs(d.swDialect, "dsn", "http://svc", "127.0.0.1:1", "500ms")
	found := false
	for i := 0; i < len(def)-1; i++ {
		if def[i] == "--poll" && def[i+1] == "500ms" {
			found = true
		}
	}
	if !found {
		t.Errorf("swWorkerArgs(..., \"500ms\") has no --poll 500ms: %v", def)
	}
}

func TestDialectSelectionNamesWhatItCouldNotSelect(t *testing.T) {
	get := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	both := map[string]string{"CLEAT_TEST_MYSQL": "mysql-dsn", "CLEAT_TEST_MSSQL": "mssql-dsn"}
	cells, err := dlSelectCells(nil, get(both))
	if err != nil || len(cells) != 2 || cells[0].name != "mysql" || cells[1].name != "mssql" {
		t.Errorf("both DSNs set, CLEAT_BENCH_DIALECTS unset: %v, %v (want mysql and mssql)", cells, err)
	}
	cells, err = dlSelectCells([]string{"mssql"}, get(both))
	if err != nil || len(cells) != 1 || cells[0].name != "mssql" {
		t.Errorf("CLEAT_BENCH_DIALECTS=mssql with both DSNs set: %v, %v (want only mssql)", cells, err)
	}
	if _, err := dlSelectCells([]string{"mysql"}, get(map[string]string{"CLEAT_TEST_MSSQL": "mssql-dsn"})); err == nil || !strings.Contains(err.Error(), "CLEAT_BENCH_DIALECTS asked for mysql") {
		t.Errorf("a dialect asked for by name with no DSN: err = %v, want it to name CLEAT_BENCH_DIALECTS and the missing DSN", err)
	}
	if _, err := dlSelectCells(nil, get(nil)); err == nil || !strings.Contains(err.Error(), "no dialect to measure") {
		t.Errorf("no DSN set and no CLEAT_BENCH_DIALECTS: err = %v, want a refusal naming the missing DSNs", err)
	}
}

// One CLEAT_BENCH_OUT file with two selected cells would let the second cell truncate the first's rows with no error. The guard must refuse that
// pair, allow one cell, and allow several cells when no output file is named (they log and nothing is overwritten).
func TestOneOutputFileRefusesTwoCells(t *testing.T) {
	mysql, _ := dlDialectNamed("mysql")
	mssql, _ := dlDialectNamed("mssql")
	if err := dlCheckOneOut("", []dlDialect{mysql, mssql}); err != nil {
		t.Errorf("two cells with no CLEAT_BENCH_OUT were refused: %v", err)
	}
	if err := dlCheckOneOut("out.jsonl", []dlDialect{mysql}); err != nil {
		t.Errorf("one cell with CLEAT_BENCH_OUT was refused: %v", err)
	}
	err := dlCheckOneOut("out.jsonl", []dlDialect{mysql, mssql})
	if err == nil {
		t.Fatal("two cells sharing CLEAT_BENCH_OUT=out.jsonl were accepted: the second cell would truncate the first's rows")
	}
	for _, want := range []string{"CLEAT_BENCH_OUT=out.jsonl", "mysql, mssql", "CLEAT_BENCH_DIALECTS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
}

// A database name must satisfy validDatabaseName's 51-character cap for any session slug: a long CLEW_SESSION once produced a 53-character
// name and failed dlFreshDB with "bad database name" before the cell could run.
func TestDatabaseNameStaysWithinTheCap(t *testing.T) {
	stamp := int64(1797615666025375000)
	for _, session := range []string{"", "cleat-4187-dialect-latency-rows", "CLEW_SESSION", "x", strings.Repeat("a", 100)} {
		name := dlDatabaseNameFor(session, stamp)
		if !validDatabaseName.MatchString(name) {
			t.Errorf("dlDatabaseNameFor(%q) = %q (len %d), which validDatabaseName rejects", session, name, len(name))
		}
		if !strings.HasSuffix(name, fmt.Sprintf("_%d", stamp)) {
			t.Errorf("dlDatabaseNameFor(%q) = %q, want the stamp %d at the end", session, name, stamp)
		}
	}
	if a, b := dlDatabaseNameFor("session-a", stamp), dlDatabaseNameFor("session-b", stamp); a == b {
		t.Errorf("two sessions named the same database %q", a)
	}
	if !strings.HasPrefix(dlDatabaseNameFor("My-Session!", stamp), "bench_mysession_") {
		t.Errorf("the session was not sanitized to lowercase alphanumerics: %q", dlDatabaseNameFor("My-Session!", stamp))
	}
}

// medianFloat pools the queries row's units, and it is a second implementation of the median because the type differs: it has to give the same
// answers as benchMedian on the same shape, including the even-count average, or the per-wake figure and the latency figures are pooled by two
// different rules.
func TestMedianFloatPoolsTheQueriesUnits(t *testing.T) {
	for _, tc := range []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{7}, 7},
		{[]float64{5, 1, 4, 2, 3}, 3},
		{[]float64{1, 2, 3, 10}, 2.5},
		{[]float64{270, 342, 271}, 271},
	} {
		if got := medianFloat(tc.in); got != tc.want {
			t.Errorf("medianFloat(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
	// The same values through the latency rows' median: the two must agree, because the tables a reader compares are pooled by both. The pair is
	// chosen with an even sum on purpose — benchMedian averages two time.Duration values, which truncates, so an odd sum there is not a
	// disagreement between the rules but integer arithmetic on a type that has no fractions.
	in := []float64{1, 2, 4, 9}
	same := make([]time.Duration, len(in))
	for i, v := range in {
		same[i] = time.Duration(v)
	}
	if got, want := medianFloat(in), float64(benchMedian(same)); got != want {
		t.Errorf("medianFloat and benchMedian disagree on the same numbers: %v vs %v", got, want)
	}
}

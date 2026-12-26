package engine

// The MySQL half of the gate cleat#1031 asks for: a tenant-scoped table may not
// be read or written by MySQL SQL that does not say which tenant is asking.
//
// WHY MYSQL NEEDS THIS MORE THAN SQL SERVER DID. The SQL Server guard next door
// exists because dbo.fn_tenant_filter is off for any dbo.cleat_admin
// connection, so the per-query predicate is the whole of the isolation there.
// On MySQL it is not "off for one role" -- there is NO row-level security at
// all. `grep -ril "row.level security\|CREATE POLICY" migrations/mysql` returns
// nothing across every migration. So on this dialect a missing predicate has
// nothing whatever behind it, on any connection, for every tenant-scoped table.
//
// The dialect with the least backstop had the least tooling, which is the
// inversion cleat#1031 records.
//
// THE DERIVATION DIFFERS, AND SAYING SO MATTERS. MSSQL derives its
// tenant-scoped tables from fn_tenant_filter bindings -- the security mechanism
// names them. MySQL has no such mechanism, so the set has to come from the
// schema itself: every table declaring a tenant_id column. That is a weaker
// definition and it is the best available one; a table that ought to carry
// tenant_id and does not is invisible to this guard, exactly as it is to the
// database.
//
// THE SCAN IS SHARED, NOT COPIED. tenantStatementsFor is the SQL Server guard's
// own scan, and everything it learned applies here unchanged: an INSERT is
// exempt once it WRITES tenant_id but a WHERE must COMPARE it to a bind
// parameter, because a column list scopes the row created and a join condition
// correlates two tables while restricting neither. Both of those were real
// leaks that a substring check passed. A second copy of that logic would drift
// the first time either dialect learned something new, which is the defect
// cleat#1032 was an instance of.
//
// WHAT IT DOES NOT CHECK, said out loud so a pass is not read as more than it
// is: the same blind spots as the SQL Server guard. An INSERT that writes
// tenant_id may still READ another tenant's row in a subquery. SQL built by
// concatenation is invisible. It reasons about text, not about what the server
// does with it.

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// mysqlTenantPredicateAllowlist is keyed by stmtKey -- "<file base>:<enclosing
// Go function>#<digest of the normalised SQL>" -- and its reasons carry the
// same three distinct claims the SQL Server guard documents; they are not
// interchangeable.
//
// It was keyed by function until cleat#1032. Five entries covered NINE
// statements, so four statements here were exempt by inheritance from a reason
// written about a different one -- a denser instance of the shape than SQL
// Server's, on the dialect with no row-level security behind it. See
// stmtExemption.
//
// A fourth rule, learned from reading all six MSSQL entries (cleat#1031): a
// reason must describe why the statement is SAFE, not merely state something
// true about it. mssql_operations.go:updateStickyWorkerOnce carries
// "scopedByCaller" and is in fact safe because nothing in production calls the
// method at all -- a reason that is true of the code and irrelevant to its
// safety expires silently the day someone wires it up.
var mysqlTenantPredicateAllowlist = map[string]stmtExemption{
	// The three claim entries below moved from digest be91052efe90 to
	// e468197bcf08 when cleat#1090 added `started_at = COALESCE(started_at,
	// NOW(6))` to the claim's SET list (#1094).
	//
	// RE-MAKING THE CLAIM, which is what this mechanism exists to force rather
	// than a digest swap: the addition is one more assignment in a SET list. It
	// introduces no WHERE clause, references no other table, and does not change
	// which rows the statement touches -- the candidate query above it still
	// decides that, and it is still the thing doing the scoping. So the reason
	// on each entry is unchanged and still describes why the statement is safe.
	//
	// Worth recording HOW this was found, because CI could not see it. #1095
	// keyed this allowlist on the statement digest and #1094 edited the
	// statement; each was green against its own base, and the pair was red the
	// moment both were on develop. Neither PR's checks could have caught it.
	//
	// ClaimWorkflows's two entries moved again, from e468197bcf08/df24f728e6ed
	// to 49bd2f4a5509/6b3e9b9eba74, when cleat#1963's Step 4 recheck (AND
	// status IN ('ready', 'terminating') on the UPDATE) and Step 5's own
	// narrowed fetch (AND status = 'running' AND assigned_to = ?) were added.
	// ClaimStickyWorkflows was not touched by that change, so its two entries
	// below keep the old digests.
	//
	// RE-MAKING THE CLAIM: both additions are appended after the existing
	// WHERE clause, which still carries `id IN (...)` sourced from Step 1's
	// candidate query -- the same query that scopes by tenant_id. Neither
	// addition references another table or widens which rows the statement
	// can touch; both narrow it further (a row must also match status/
	// assigned_to to be affected or fetched). So the reason is unchanged and
	// still describes why the statement is safe.
	//
	// The UPDATE entries moved a third time, to 9c78961f0b33/a052e3956229,
	// when cleat#3171 added `promise_seq_at_claim = promise_seq,` to each
	// claim's SET list (mirroring the signal_seq_at_claim stamp already
	// there). The SELECT entries are untouched -- cleat#3171 only changed
	// the claiming UPDATE, not the candidate query -- so their digests stay.
	//
	// RE-MAKING THE CLAIM: the addition is one more assignment in a SET
	// list. It introduces no WHERE clause, references no other table, and
	// does not change which rows the statement touches -- the candidate
	// query above it still decides that. So the reason is unchanged and
	// still describes why the statement is safe.
	"mysql_lifecycle.go:ClaimWorkflows#9c78961f0b33": {
		SQL:    "update workflow_instances set status = 'running', signal_seq_at_claim = signal",
		Reason: mysqlScopedByCandidateQuery,
	},
	// Digest moved when cleat#4167 appended write_failure_suspends to the projection of the two fetches -- same statements, same reason, text only.
	// Digest moved again when cleat#4857 appended plugin_check_releases to the same projection -- same statements, same reason, text only.
	// Digest moved a third time when cleat#4946 appended capability_check_releases to the same projection -- same statements, same reason,
	// text only. Both counters are appended LAST and in the same order in the projections and the scans; a positional mismatch would swap
	// them silently, which is what engine/the_two_claim_counters_are_independent_test.go exists to catch.
	"mysql_lifecycle.go:ClaimWorkflows#8ac224479fa0": {
		SQL:    "select id, def_name, def_version, status, input, coalesce(assigned_to, ''), ne",
		Reason: mysqlScopedByCandidateQuery,
	},
	"mysql_lifecycle.go:ClaimStickyWorkflows#a052e3956229": {
		SQL:    "update workflow_instances set status = 'running', signal_seq_at_claim = signal",
		Reason: mysqlScopedByCandidateQuery,
	},
	"mysql_lifecycle.go:ClaimStickyWorkflows#e09adefafe05": {
		SQL:    "select id, def_name, def_version, status, input, coalesce(assigned_to, ''), ne",
		Reason: mysqlScopedByCandidateQuery,
	},
	// Digest moved when cleat#2370 added the expiry clause -- same statement,
	// same reason (mysqlMustNotScope), text only.
	// Digest moved again when cleat#3623 added key_id to the projection -- same statement, same
	// reason (mysqlMustNotScope), text only. The function is now ResolveAPIKey; ResolveTenantFromAPIKey
	// answers through it.
	// Moved again when cleat#4514 added the four act_on_behalf grant columns to the projection; same statement,
	// same reason, text only. The function is now ResolveAPIKeyGrant, which ResolveAPIKey answers through.
	"mysql_store.go:ResolveAPIKeyGrant#0655ce47ff6e": {
		SQL:    "select tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience,",
		Reason: mysqlMustNotScope,
	},

	// The three entries below were invisible to this guard before cleat#3318
	// widened the walk from engine/*.go to goFilesCarryingSQL(t) -- none of
	// these three files is under engine/.
	//
	// auth/tenant_store.go:resolveAPIKeyStmt is the same statement as
	// mysql_store.go:ResolveTenantFromAPIKey two entries up -- same table, same
	// WHERE clause, same digest (443dc681a32d) -- written independently in the
	// auth package's TenantStore path rather than shared with the engine
	// package's direct-store path (MySQLStore.ResolveTenantFromAPIKey's own
	// comment says so: "Mirrors auth.TenantStore.ResolveTenantFromAPIKey's
	// expiry clause"). Same reason, for the same cause: tenant_id is the
	// UNKNOWN this statement exists to resolve from a key hash, not something
	// already known to scope by.
	"tenant_store.go:resolveAPIKeyStmt#0655ce47ff6e": {
		SQL:    "select tenant_id, key_id, act_on_behalf, on_behalf_issuer, on_behalf_audience,",
		Reason: mysqlMustNotScope,
	},
	// apikeycount.go:liveAPIKeyCountQuery runs at worker startup, before any
	// request and therefore before any tenant is in scope, to decide whether
	// to auto-generate a startup API key (cleat#2352). The count is read by
	// nothing outside that one boolean decision and exposes no tenant's row
	// content to any other tenant -- see the function's own doc comment.
	"apikeycount.go:liveAPIKeyCountQuery#4fdf2678bced": {
		SQL:    "select count(*) from tenant_api_keys where disabled_at is null and (expires_at",
		Reason: mysqlNoTenantInScope,
	},
	// setup.go:expiredIdempotencyKeysSQL is a maintenance sweep keyed only on
	// expires_at, a column every insert already writes from the store's
	// configured TTL -- the function's own comment: "this statement, which has
	// no tenant predicate and wants none". A row past its expiry is garbage
	// for every tenant alike; the predicate that already decided that is
	// expires_at, not tenant_id.
	"setup.go:expiredIdempotencyKeysSQL#73d76cfe6f09": {
		SQL:    "delete from idempotency_keys where expires_at < now(6)",
		Reason: mysqlNoTenantInScope,
	},
}

const (
	mysqlScopedByCandidateQuery = "scoped by construction: the ids come from a candidate query " +
		"in the same function carrying AND tenant_id = ?"
	mysqlMustNotScope = "MUST NOT be scoped: it is how a request learns which tenant it is"
	// Distinct from mysqlMustNotScope: that one is about resolving an
	// identity. This is about there being no request at all -- a
	// worker-startup decision, or a maintenance sweep keyed on something
	// other than identity (e.g. expires_at) -- so there is no tenant to
	// scope by, and nothing the statement touches exposes one tenant's row
	// to another. See the comment at the site for which.
	mysqlNoTenantInScope = "deliberately cross-tenant: no tenant is in scope by design, and " +
		"nothing it touches exposes one tenant's row to another -- see the comment at the site"
)

func TestMySQLTenantScopedTablesAreQueriedWithATenantPredicate(t *testing.T) {
	tables := mysqlTenantScopedTables(t)

	// Vacuity guard, ported deliberately and before any predicate checking.
	// An empty table set makes every question below answer "nothing found",
	// which is indistinguishable from a clean tree. A throwaway version of this
	// audit reported a confident zero from exactly this, and the only reason it
	// was caught was that its author printed the intermediate count.
	if len(tables) == 0 {
		t.Fatal("no tables with a tenant_id column found in migrations/mysql -- the " +
			"parse is broken and this guard would pass no matter what the store did")
	}
	for _, want := range []string{"workflow_instances", "workflow_defs", "workflow_schedules"} {
		if !tables[want] {
			t.Fatalf("%s is not among the parsed tenant-scoped tables %v -- the migration "+
				"parse is broken, and a negative result from a broken parse is not a "+
				"negative result", want, sortedSet(tables))
		}
	}

	used := map[string]bool{}
	var scanned int
	// The same walk the MSSQL guard uses (goFilesCarryingSQL,
	// engine/mssql_uuid_projection_test.go), and for the same reason it
	// stopped globbing a single directory: a filename- or location-shaped
	// scan is a confident green over the files it does not open. See
	// cleat#3318.
	for _, path := range goFilesCarryingSQL(t) {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, st := range tenantStatementsFor(
			joinConcatenatedSQL(resolvePackageStringConsts(t, string(blankGoComments(t, src, path)))), path, tables, looksLikeMySQL) {
			scanned++
			key, ex, ok := exemptionFor(mysqlTenantPredicateAllowlist, filepath.Base(path), st)
			if ok {
				used[key] = true
				if !strings.HasPrefix(st.norm, ex.SQL) {
					t.Errorf("%s:%d (%s): allowlist entry %q carries SQL: %q, which is not a "+
						"prefix of the statement it exempts:\n\t%s", path, st.line, st.fn, key, ex.SQL, st.excerpt)
				}
				continue
			}
			t.Errorf("%s:%d (%s) reads or writes a tenant-scoped table with no WHERE, ON "+
				"or HAVING clause comparing tenant_id TO A PARAMETER:\n\t%s\n\n"+
				"MySQL has no row-level security -- not disabled for one role, absent "+
				"entirely -- so this predicate is the whole of the isolation for this "+
				"statement on this dialect.\n\n"+
				"Note what this does NOT say. The statement may well mention tenant_id: "+
				"a join condition like `d.tenant_id = w.tenant_id` does, and correlates "+
				"two tables while restricting neither to a caller. Only a comparison "+
				"against ? carries \"the tenant asking\".\n\n"+
				"If it genuinely does not need one, add\n\n    %q: {\n        SQL:    %q,\n"+
				"        Reason: <one of the constants at the top>,\n    },\n\n"+
				"to mysqlTenantPredicateAllowlist WITH A REASON THAT DESCRIBES WHY IT IS "+
				"SAFE -- not merely something true about it. The key digests this "+
				"statement's SQL, so the exemption covers THIS statement and nothing the "+
				"function grows later. See the note at the top and stmtExemption.",
				filepath.Base(path), st.line, st.fn, st.excerpt, key, firstN(st.norm, 78))
		}
	}

	// A scan that examined nothing is not a pass. Distinct from the table
	// check above: the tables can parse correctly while the Go walk finds no
	// MySQL statements at all, which would also report a clean tree.
	if scanned == 0 && len(mysqlTenantPredicateAllowlist) == 0 {
		t.Error("the scan found no MySQL statements touching a tenant-scoped table at " +
			"all, which cannot be right for a dialect with a full store implementation " +
			"-- looksLikeMySQL or the literal scan is broken")
	}

	for key := range mysqlTenantPredicateAllowlist {
		if !used[key] {
			t.Errorf("mysqlTenantPredicateAllowlist has an entry for %q but no statement "+
				"in the tree digests to it any more -- it was scoped (delete the entry) "+
				"or its SQL was edited (make the claim again about the new text)", key)
		}
	}
}

// joinConcatenatedSQL splices `...` + expr + `...` into one literal so the scan
// sees the whole statement.
//
// Without it this guard reports a FALSE POSITIVE, which is worse than a miss:
// MySQLStore.QueueDepth builds
//
//	query := `SELECT ... WHERE status = 'ready' AND task_queue IN (` +
//		clause + `) AND tenant_id = ?`
//
// and the literal scan saw only the first fragment, which ends before the
// tenant clause. The statement is scoped; the guard called it unscoped. Six
// real findings alongside one confident wrong one is not a usable report --
// the wrong one is what a reader checks first, and it is what they remember.
//
// The SQL Server guard's header names this blind spot and lives with it,
// because SQL Server's equivalents happen to be single literals. MySQL's are
// not, so the port has to close it rather than inherit it.
//
// Deliberately crude: it joins the TEXT of adjacent literals and drops the
// expression between them, so `IN (` + clause + `)` reads as `IN ()`. That is
// enough for a predicate question -- which columns are compared to what -- and
// it is not enough to parse the statement, which this guard does not do
// anyway.
// resolvePackageStringConsts splices the VALUE of a package-level backtick
// constant into a statement that concatenates one, so the scan sees the SQL the
// database receives rather than the fragments around a name.
//
// WHY THIS IS NOT THE SAME COMPROMISE joinConcatenatedSQL MAKES. That function
// drops the expression between two literals on purpose: a runtime value could be
// anything, and guessing would invent SQL. A package-level `const x = ` + "`...`" + “ is
// different in kind -- Go resolves it at compile time, so its text IS part of the
// statement, exactly and knowably.
//
// It exists because cleat#1457 moved each retention arm's predicate into a shared
// constant so a dry-run and the sweep cannot drift. Without this pass both tenant
// guards reported those statements as having no tenant predicate at all: true of
// the fragment they could see, false of the statement. A guard that cannot see a
// predicate reports a confident finding about SQL that does not exist -- the
// failure joinConcatenatedSQL's own comment calls worse than a miss.
//
// Conservative in the safe direction: an identifier it does not recognise is left
// for joinConcatenatedSQL to drop, so unresolvable expressions still produce a
// finding rather than a pass.
func resolvePackageStringConsts(t *testing.T, src string) string {
	t.Helper()
	consts := packageBacktickConsts(t)
	// `lit` + Ident + `lit`  ->  `lit<value>lit`
	re := regexp.MustCompile("`([^`]*)`\\s*\\+\\s*(\\w+)\\s*\\+\\s*`([^`]*)`")
	for i := 0; i < 12; i++ {
		next := re.ReplaceAllStringFunc(src, func(m string) string {
			g := re.FindStringSubmatch(m)
			v, ok := consts[g[2]]
			if !ok {
				return m
			}
			return "`" + g[1] + v + g[3] + "`"
		})
		if next == src {
			break
		}
		src = next
	}
	return src
}

// packageBacktickConsts maps every package-level backtick-string constant in
// this package to its value.
//
// Read from the source rather than from the running binary because the guards
// scan source: a constant is only useful here if its text can be spliced back
// into the statement that names it.
func packageBacktickConsts(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	re := regexp.MustCompile("(?m)^\\s*(\\w+)\\s*=\\s*`([^`]*)`")
	for _, path := range goFilesCarryingSQL(t) {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, m := range re.FindAllStringSubmatch(string(src), -1) {
			out[m[1]] = m[2]
		}
	}
	if len(out) == 0 {
		t.Fatal("found no package-level backtick constants at all. This package " +
			"defines several (engine/retention_predicates.go); zero means the " +
			"extractor is broken, and every statement that concatenates one would " +
			"then be scanned with its predicate missing.")
	}
	return out
}

func joinConcatenatedSQL(src string) string {
	// `lit` + <anything with no backtick> + `lit`, repeatedly.
	re := regexp.MustCompile("`([^`]*)`\\s*\\+\\s*[^`+]*\\+\\s*`([^`]*)`")
	for i := 0; i < 8; i++ { // bounded: a few splices is all any statement here needs
		next := re.ReplaceAllString(src, "`$1 $2`")
		if next == src {
			break
		}
		src = next
	}
	return src
}

// looksLikeMySQL decides whether a statement is this dialect's.
//
// The filename carries it for the store files. The markers are for SQL that
// lives elsewhere: `?` placeholders are the giveaway, but they are also what
// SQLite and others use, so a bare `?` outside a mysql_ file is not enough on
// its own and the marker set stays narrow rather than greedy. A false positive
// here reports a Postgres statement as an unscoped MySQL one, which is a
// confident wrong finding rather than a missed one.
func looksLikeMySQL(file, sql string) bool {
	if strings.HasPrefix(filepath.Base(file), "mysql_") {
		return true
	}
	for _, re := range mysqlDialectMarkers {
		if re.MatchString(sql) {
			return true
		}
	}
	return false
}

var mysqlDialectMarkers = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bON DUPLICATE KEY UPDATE\b`),
	regexp.MustCompile(`(?i)\bNOW\(6\)`),
	regexp.MustCompile(`(?i)\bSTRAIGHT_JOIN\b`),
	regexp.MustCompile("(?i)`[a-z_]+`"), // backtick-quoted identifiers
}

// mysqlTenantScopedTables reads the shipped MySQL migrations and returns every
// table declaring a tenant_id column.
//
// Derived from the schema rather than from a security mechanism, because MySQL
// has none -- see the file header. CREATE TABLE bodies only: an ALTER that adds
// tenant_id later would be missed, so the anchor check in the test is what
// stops a silent under-read becoming a clean pass.
func mysqlTenantScopedTables(t *testing.T) map[string]bool {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "migrations", "mysql", "*.sql"))
	if err != nil {
		t.Fatalf("glob migrations: %v", err)
	}
	create := regexp.MustCompile(`(?is)CREATE TABLE (?:IF NOT EXISTS )?` + "`?" + `(\w+)` + "`?" + `\s*\((.*?)\n\s*\)`)
	addCol := regexp.MustCompile("(?i)ALTER TABLE `?(\\w+)`?\\s+ADD COLUMN `?tenant_id`?")
	out := map[string]bool{}
	for _, p := range paths {
		src, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		body := string(src)
		for _, m := range create.FindAllStringSubmatch(body, -1) {
			if regexp.MustCompile("(?i)`?tenant_id`?\\s").MatchString(m[2]) {
				out[strings.ToLower(m[1])] = true
			}
		}
		for _, m := range addCol.FindAllStringSubmatch(body, -1) {
			out[strings.ToLower(m[1])] = true
		}
	}
	return out
}

// TestResolvePackageStringConstsSplicesTheValueAndLeavesTheRest is
// resolvePackageStringConsts' own control.
//
// Both directions, because each failure is silent in a different way. Failing to
// splice a known constant makes the guard report a predicate as missing when the
// database receives it -- a confident wrong finding. Splicing something that is
// NOT a compile-time constant would invent SQL and could hide a real gap, which
// is the direction that produces a false green.
//
// Verified against a real constant rather than a fixture: the guards resolve what
// this package actually declares, and a test that defines its own would pass
// while the extractor read nothing.
func TestResolvePackageStringConstsSplicesTheValueAndLeavesTheRest(t *testing.T) {
	consts := packageBacktickConsts(t)
	if _, ok := consts["pgCompletedWorkflows"]; !ok {
		t.Fatalf("pgCompletedWorkflows is not among the %d constants found. It is "+
			"declared in engine/retention_predicates.go, so the extractor is reading "+
			"the wrong files or the wrong shape.", len(consts))
	}

	// Known constant: its text must appear in the output.
	in := "q := `SELECT id` + pgCompletedWorkflows + ` ORDER BY id`"
	got := resolvePackageStringConsts(t, in)
	if !strings.Contains(got, "completed_at") {
		t.Errorf("a known constant was not spliced.\n  in:  %s\n  got: %s\n\n"+
			"The guards would then scan this statement without its predicate and "+
			"report a tenant clause as missing that the database does receive.", in, got)
	}

	// Unknown identifier: left for joinConcatenatedSQL to drop, not guessed at.
	unknown := "q := `SELECT id FROM t WHERE x IN (` + someRuntimeClause + `)`"
	if out := resolvePackageStringConsts(t, unknown); out != unknown {
		t.Errorf("an unknown identifier was substituted.\n  in:  %s\n  got: %s\n\n"+
			"Only compile-time constants may be spliced. Anything else is a runtime "+
			"value, and inventing its text could hide a genuinely unscoped statement.",
			unknown, out)
	}
}

// TestJoinConcatenatedSQLSeesTheWholeStatement is joinConcatenatedSQL's own
// known-positive and negative control, because a splice that is too eager hides
// real findings and one that is too timid reports false ones.
//
// The first case is QueueDepth's actual shape, which the guard called unscoped
// before this existed. The second is the mirror: a genuinely unscoped statement
// built the same way must still be reported, or the fix for the false positive
// would have bought silence.
func TestJoinConcatenatedSQLSeesTheWholeStatement(t *testing.T) {
	scoped := "query := `SELECT COUNT(*) FROM workflow_instances WHERE status = 'ready' " +
		"AND task_queue IN (` + clause + `) AND tenant_id = ?`"
	got := joinConcatenatedSQL(scoped)
	if !strings.Contains(got, "tenant_id = ?") || !strings.Contains(got, "SELECT COUNT(*)") {
		t.Errorf("the splice lost part of a scoped statement:\n  %s\n\n"+
			"QueueDepth is built exactly this way, and before the splice the scan saw "+
			"only the fragment before the first +, which ends before the tenant clause. "+
			"It reported a scoped statement as unscoped.", got)
	}

	// NEGATIVE CONTROL: no tenant clause anywhere, same construction. The
	// splice must not invent one, and the statement must still be visible as a
	// single scannable literal.
	unscoped := "query := `UPDATE workflow_instances SET status = 'ready' WHERE id IN (` + clause + `)`"
	got = joinConcatenatedSQL(unscoped)
	if strings.Contains(got, "tenant_id") {
		t.Errorf("the splice invented a tenant predicate: %s", got)
	}
	if !strings.Contains(got, "UPDATE workflow_instances") {
		t.Errorf("the splice lost the unscoped statement entirely, which would hide it "+
			"from the guard: %s", got)
	}
}

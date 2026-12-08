package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The per-dialect coverage table in docs/reference/multi-tenancy.md agrees with
// the migrations it describes. cleat#1777.
//
// # Why this exists
//
// That document has been wrong twice, in opposite directions, and both times a
// reader had no way to tell. In 2026-08-09 it said row-level security was
// PostgreSQL-only, which was wrong -- SQL Server has a real SECURITY POLICY. The
// correction then said SQL Server bound its predicate "on the same seven
// multi-tenant tables PostgreSQL forces RLS on", which was true when written and
// was wrong in both halves when this test was written (cleat#1777, 2026-09-17),
// with PostgreSQL forcing RLS on 16 tables and SQL Server filtering 13, and the
// sets not the same size let alone the same set.
//
// A number in prose that nobody re-derives is a number that drifts. This
// re-derives them.
//
// # What it does NOT assert
//
// That the coverage is CORRECT -- that the counts are the right ones, or that the
// PostgreSQL tenant-bearing tables without RLS (listed in multi-tenancy.md and
// derived below since cleat#4786) should be without it. Those are design
// questions and this test would be the wrong place to relitigate them. It
// asserts only that the document says what the migrations do. If someone adds a
// policy, this fails and the document gets updated; that is the whole job.
//
// # Why the migrations and not a live database
//
// engine/mssql_policy_coverage_test.go already reads sys.security_predicates
// from a real SQL Server, and is the better check for "the database matches the
// files". This one runs with no database at all, because a guard that skips
// where none is configured reports success, and the numbers in a published
// document should be checked in every job rather than in the ones with a DSN.
//
// The two agreed when this was written (2026-09-17): the catalogs on live
// PostgreSQL 16, SQL Server 2022 and MySQL 8.4 built from migrations/ to head
// returned 16, 13 and 0, which is what the patterns below extracted from the
// files. The numbers have moved since. Re-derive them with `go test -v`; do not
// read them from here.

var (
	// PostgreSQL: a table is covered when RLS is switched on for it.
	pgRLSRe = regexp.MustCompile(`(?i)ALTER TABLE\s+(?:ONLY\s+)?(?:"?(\w+)"?\.)?"?(\w+)"?\s+ENABLE ROW LEVEL SECURITY`)
	// SQL Server: the repo's own pattern, copied from
	// engine/mssql_policy_coverage_test.go so the two cannot disagree.
	msFilterRe = regexp.MustCompile(`ADD FILTER PREDICATE dbo\.fn_tenant_filter\(tenant_id\) ON dbo\.(\w+)`)
	msBlockRe  = regexp.MustCompile(`(?i)ADD BLOCK PREDICATE`)
	// The document's own table cells.
	docRowRe = regexp.MustCompile(`(?m)^\| RLS / filter predicates \| \*\*(\d+)\*\*[^|]*\| \*\*(\d+)\*\* \| \*\*(\d+)\*\* \|`)
	// A partition child, as migrations/postgres names them: <parent>_p<digits>.
	// Used to fold children into the table they are storage for -- see the
	// note beside pgTables, which explains why that folding is not cosmetic.
	partitionChildRe = regexp.MustCompile(`^(.*)_p\d+$`)
)

func repoRootForDoc(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("UNMEASURED: locating the repository root: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func readDialect(t *testing.T, root, dialect string) string {
	t.Helper()
	src, err := readDialectSrc(root, dialect)
	if err != nil {
		t.Fatalf("UNMEASURED: %v", err)
	}
	return src
}

// readDialectSrc is readDialect without the testing.T, so a caller that must
// report UNMEASURED for one derivation without losing its others can get an
// error back instead of a Fatal (cleat#4786).
func readDialectSrc(root, dialect string) (string, error) {
	dir := filepath.Join(root, "migrations", dialect)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("reading %s: %v", dir, err)
	}
	var b strings.Builder
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return "", fmt.Errorf("reading %s: %v", e.Name(), err)
		}
		// COMMENTS STRIPPED, because every scan below is a substring or regex
		// search over the whole file and cannot tell a construct from a
		// sentence about one. The failure that prompted it: this file's MySQL
		// arm counts occurrences of "ENABLE ROW LEVEL SECURITY", "CREATE POLICY"
		// and "ADD FILTER PREDICATE", and migrations/mysql/008_operator_api_keys.sql
		// documents that MySQL has NO row-level security by SAYING so ("zero
		// CREATE POLICY or ROW LEVEL SECURITY statements across
		// migrations/mysql/*.sql"). That sentence made the count 1 on a tree
		// where the answer is 0, and failed this test against a document that
		// was right. Prose documenting an ABSENCE is the prose most likely to
		// name the thing, so a comment-blind scan punishes the clearest writing
		// first.
		//
		// MEASURED before it was added, so it does not quietly move a number the
		// document asserts: migrations/postgres reads 81 constructs either way,
		// migrations/mssql 56 either way, and the only file whose count changes
		// is the one whose comment prompted this -- mysql 1 -> 0.
		//
		// stripSQLComments is mssql_uuid_projection_test.go's, shared rather
		// than duplicated: it blanks comments while PRESERVING byte offsets, so
		// a line number in any failure message stays true.
		b.WriteString(stripSQLComments(string(src)))
		b.WriteByte('\n')
		n++
	}
	// A dialect with no migration files would make every count below zero, and
	// zero is a legitimate documented value for MySQL -- so an empty read must
	// fail rather than agree.
	if n == 0 {
		return "", fmt.Errorf("no .sql files under migrations/%s, so its count would be "+
			"indistinguishable from a real zero", dialect)
	}
	return b.String(), nil
}

// pgRLSTablesFoldedByName is the N derivation: the tables the migrations enable
// RLS on, as bare lower-case names, partitions folded into their parent. It was
// inline in both tests below until cleat#4786 and is shared so the new M
// cross-check compares against the very same code. src is readDialect's output.
func pgRLSTablesFoldedByName(src string) map[string]bool {
	pgTables := map[string]bool{}
	for _, m := range pgRLSRe.FindAllStringSubmatch(src, -1) {
		pgTables[strings.ToLower(m[2])] = true
	}
	// A PARTITION IS NOT A SEPARATE TENANT-SCOPED TABLE. event_history is
	// hash-partitioned into 64 children (cleat#2059) and 001 enables RLS on
	// each of them, so counting raw names read 81 where the document says 17 --
	// and the document is the one that is right. The children are storage for
	// one table, not 64 further places a tenant's rows can live; reporting 81
	// would tell a reader there are 81 tenant-scoped tables to review.
	//
	// Folded only when the PARENT IS ITSELF COVERED, which is the falsifiable
	// half: the rule is "a partition of a covered table", not "a name ending in
	// _p<digits>". A real table called foo_p1 with no covered foo stays counted
	// as itself.
	//
	// This is the same distinction the rest of this file draws: the regex was
	// measuring a format it does not model -- physical relations, where the
	// document's claim is about logical tables -- and it moved in the direction
	// that inflated the denominator.
	unfolded := make([]string, 0, len(pgTables))
	for name := range pgTables {
		if parent := partitionChildRe.ReplaceAllString(name, "$1"); parent != name && pgTables[parent] {
			unfolded = append(unfolded, name)
		}
	}
	for _, name := range unfolded {
		delete(pgTables, name)
	}
	return pgTables
}

func TestTheDocumentedTenantCoverageIsMeasured(t *testing.T) {
	root := repoRootForDoc(t)

	pgTables := pgRLSTablesFoldedByName(readDialect(t, root, "postgres"))
	msSrc := readDialect(t, root, "mssql")
	msTables := map[string]bool{}
	for _, m := range msFilterRe.FindAllStringSubmatch(msSrc, -1) {
		msTables[strings.ToLower(m[1])] = true
	}
	msBlocks := len(msBlockRe.FindAllString(msSrc, -1))

	mySrc := readDialect(t, root, "mysql")
	myCovered := 0
	for _, pat := range []string{"ENABLE ROW LEVEL SECURITY", "CREATE POLICY", "ADD FILTER PREDICATE"} {
		myCovered += strings.Count(strings.ToUpper(mySrc), pat)
	}

	// The scanners must find something where something exists, or "the document
	// agrees with zero" is what a broken scanner also reports.
	if len(pgTables) == 0 || len(msTables) == 0 {
		t.Fatalf("UNMEASURED: the scanners found postgres=%d mssql=%d covered tables. "+
			"Both are known non-zero, so this is a failure of the check.",
			len(pgTables), len(msTables))
	}

	docPath := filepath.Join(root, "docs", "reference", "multi-tenancy.md")
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("UNMEASURED: reading %s: %v", docPath, err)
	}
	m := docRowRe.FindSubmatch(doc)
	if m == nil {
		t.Fatalf("UNMEASURED: could not find the coverage row in %s. The table was "+
			"reformatted, so this check is comparing nothing.", docPath)
	}
	docPG, _ := strconv.Atoi(string(m[1]))
	docMS, _ := strconv.Atoi(string(m[2]))
	docMY, _ := strconv.Atoi(string(m[3]))

	if docPG != len(pgTables) {
		t.Errorf("multi-tenancy.md says PostgreSQL covers %d tables; the migrations enable "+
			"RLS on %d. Update the document.", docPG, len(pgTables))
	}
	if docMS != len(msTables) {
		t.Errorf("multi-tenancy.md says SQL Server covers %d tables; the migrations bind "+
			"filter predicates to %d. Update the document.", docMS, len(msTables))
	}
	if docMY != myCovered {
		t.Errorf("multi-tenancy.md says MySQL covers %d tables; the migrations contain %d "+
			"row-level-security constructs. Update the document.", docMY, myCovered)
	}

	// The block-predicate claim is the sharpest sentence in that section, so it
	// is the one most worth pinning: if someone adds one, the prose saying there
	// are none must stop being true loudly.
	if msBlocks != 0 && strings.Contains(string(doc), "SQL Server has no `BLOCK` predicates — none.") {
		t.Errorf("multi-tenancy.md states SQL Server has no BLOCK predicates, but the "+
			"migrations now contain %d. The backstop is no longer read-side only.", msBlocks)
	}

	// M, derived from the migrations (cleat#4786). A subtest, so that an
	// UNMEASURED here cannot take the asserts above with it.
	t.Run("postgres_tenant_bearing_M", func(t *testing.T) {
		cov, problems, err := derivePGTenantCoverage(root)
		if err != nil {
			t.Fatalf("UNMEASURED: deriving M from migrations/postgres: %v", err)
		}
		for _, p := range problems {
			t.Errorf("%s", p)
		}
		rm := docTenantRowRe.FindSubmatch(doc)
		if rm == nil {
			t.Fatalf("UNMEASURED: could not find the tenant-bearing-tables row in %s.", docPath)
		}
		docM, _ := strconv.Atoi(string(rm[1]))
		if docM != cov.M {
			t.Errorf("multi-tenancy.md says PostgreSQL has %d tenant-bearing tables; the migrations "+
				"create %d (public/admin, tenant_id column, partitions not counted). Update the document.", docM, cov.M)
		}
		if docPG != len(cov.Covered) {
			t.Errorf("the RLS row says %d; the model finds %d tenant-bearing tables with RLS enabled and forced: %v",
				docPG, len(cov.Covered), cov.Covered)
		}
	})
}

// tenantCoverageRatioRe extracts PostgreSQL's "N of M" tenant-bearing-table
// ratio from a sentence, anchored on the PHRASE rather than any one file's
// wording of it -- cleat#3285. The tree asserts this fact in at least three
// different phrasings ("forces RLS on N of M tenant-bearing tables",
// "forces it on N of M tenant-bearing tables", "'s N of M is deliberate"),
// and until this test only one of them -- the table cell
// TestTheDocumentedTenantCoverageIsMeasured already checks -- was ever
// verified. Bounded to [^.]{0,80} -- one sentence, not the whole document --
// so an unrelated number elsewhere near the word "PostgreSQL" is never
// mistaken for this claim.
var tenantCoverageRatioRe = regexp.MustCompile(`(?i)PostgreSQL\b[^.]{0,80}?(\d+)\s+of\s+(\d+)`)

// mssqlFilterCountRe extracts SQL Server's filter-predicate COUNT from a
// sentence, the same way and for the same reason as tenantCoverageRatioRe --
// cleat#3285. "binds read-only FILTER predicates to N" and "filters N" are
// the two phrasings in the tree today; a third phrasing needs a third
// alternative here, which is the cost phrase-anchoring accepts in exchange
// for never needing a fourth watched FILE the next time someone writes a
// fourth document.
var mssqlFilterCountRe = regexp.MustCompile(`(?i)SQL Server\b[^.]{0,80}?(?:filters?|FILTER predicates\s+to)\s+(\d+)\b`)

// stripBlockquotes blanks every line beginning with '>' (after leading
// whitespace), preserving line count and byte layout otherwise -- cleat#3285.
// multi-tenancy.md's own "Corrected 2026-09-17" blockquote is a dated
// HISTORICAL record of what was once true (PostgreSQL forced RLS on 16
// tables when that correction was written) and must not be read as a live
// claim: rewriting it to the current number would misdate a past correction
// rather than fix a stale one. A doc-wide scan for this phrase has to carry
// this exemption, or it "fixes" a sentence that is already correct for what
// it is dated to say.
func stripBlockquotes(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), ">") {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n")
}

// TestTheTenantCoverageRatioIsConsistentEverywhereItIsCited guards cleat#3285:
// TestTheDocumentedTenantCoverageIsMeasured above checks exactly one file's
// table cells. The same PostgreSQL "N of M" ratio and SQL Server filter
// count are separately asserted in prose in SECURITY.md,
// docs/contributor/plugins/plugin-contract.md, and multi-tenancy.md's OWN
// prose (distinct from its table, which the test above already checks) --
// and nothing checked any of the three until this test. Migration 016
// (cleat#3245 Phase 3 step 1) moved PostgreSQL's ratio and only the table
// was updated automatically; the other three were fixed by hand in #3280
// because a human happened to grep for the old numbers while reviewing it,
// which is the exact failure mode this test exists to remove.
//
// Until cleat#4786 this compared only N and trusted M from the table cell. It
// now derives M from the migrations (derivePGTenantCoverage) and compares each
// citation's M too; the non-RLS set is checked by
// TestTheDocumentedNonRLSTenantTablesAreTheMigrationsOwn.
func TestTheTenantCoverageRatioIsConsistentEverywhereItIsCited(t *testing.T) {
	root := repoRootForDoc(t)

	// Live-derived truth, computed the same way and for the same reason as
	// TestTheDocumentedTenantCoverageIsMeasured above -- re-derived here
	// rather than shared via a package-level variable, so this test still
	// fails on its own if that one is ever deleted or renamed.
	pgTables := pgRLSTablesFoldedByName(readDialect(t, root, "postgres"))
	msSrc := readDialect(t, root, "mssql")
	msTables := map[string]bool{}
	for _, m := range msFilterRe.FindAllStringSubmatch(msSrc, -1) {
		msTables[strings.ToLower(m[1])] = true
	}
	if len(pgTables) == 0 || len(msTables) == 0 {
		t.Fatalf("UNMEASURED: the scanners found postgres=%d mssql=%d covered tables. "+
			"Both are known non-zero, so this is a failure of the check.",
			len(pgTables), len(msTables))
	}

	type citationDoc struct {
		path            string
		stripBlockquote bool
	}
	docs := []citationDoc{
		{filepath.Join(root, "SECURITY.md"), false},
		{filepath.Join(root, "docs", "contributor", "plugins", "plugin-contract.md"), false},
		{filepath.Join(root, "docs", "reference", "multi-tenancy.md"), true},
	}

	// M, derived from the migrations. If that cannot be established, say so and
	// skip only the M comparison: every N and SQL Server check still runs.
	cov, _, covErr := derivePGTenantCoverage(root)
	if covErr != nil {
		t.Errorf("UNMEASURED: deriving M from migrations/postgres: %v. The M comparison below is skipped; "+
			"this is a failure of the check, not a finding about the tree.", covErr)
	}

	totalPG, totalMS := 0, 0
	for _, d := range docs {
		raw, err := os.ReadFile(d.path)
		if err != nil {
			t.Fatalf("UNMEASURED: reading %s: %v", d.path, err)
		}
		text := string(raw)
		if d.stripBlockquote {
			text = stripBlockquotes(text)
		}

		for _, m := range tenantCoverageRatioRe.FindAllStringSubmatch(text, -1) {
			n, _ := strconv.Atoi(m[1])
			totalPG++
			if n != len(pgTables) {
				t.Errorf("%s cites PostgreSQL covering %d tables; the migrations enable RLS "+
					"on %d. Update the citation.", d.path, n, len(pgTables))
			}
			if covErr == nil {
				if mm, _ := strconv.Atoi(m[2]); mm != cov.M {
					t.Errorf("%s cites PostgreSQL's ratio over %d tenant-bearing tables; the migrations have %d.",
						d.path, mm, cov.M)
				}
			}
		}
		for _, m := range mssqlFilterCountRe.FindAllStringSubmatch(text, -1) {
			n, _ := strconv.Atoi(m[1])
			totalMS++
			if n != len(msTables) {
				t.Errorf("%s cites SQL Server filtering %d tables; the migrations bind filter "+
					"predicates to %d. Update the citation.", d.path, n, len(msTables))
			}
		}
	}

	// A scan that silently stops matching finds zero citations -- which
	// reads exactly like "nothing to check" and exactly like success. All
	// three documents are known, as of this test's own writing, to carry at
	// least one of each citation (that is the whole premise of cleat#3285),
	// so finding none is this test's own failure, not a clean tree.
	if totalPG == 0 {
		t.Fatalf("UNMEASURED: found zero PostgreSQL \"N of M\" citations across %d documents. "+
			"cleat#3285 was filed because these exist; a scan that cannot find any of them "+
			"has stopped matching, not run out of things to find.", len(docs))
	}
	if totalMS == 0 {
		t.Fatalf("UNMEASURED: found zero SQL Server filter-count citations across %d documents.",
			len(docs))
	}
}

// ---------------------------------------------------------------------------
// cleat#4786: the M side. The tenant-bearing tables and the ones without RLS,
// derived from migrations/postgres with no database.
//
// The universe is the one multi-tenancy.md documents: logical tables in
// `public` or `admin` with a `tenant_id` column, i.e. in the catalog
// `relkind IN ('r','p') AND NOT relispartition`. Partition children are storage
// for their parent and are not counted; the partitioned parent is.
//
// The parser models the DDL shapes the migrations use and ERRORS on shapes that
// would change the answer without being visible to it (LIKE, INHERITS, AS
// SELECT, SET SCHEMA, ...). A parse that cannot read a statement is a failure
// of the check, never a smaller number.
// ---------------------------------------------------------------------------

const (
	nonRLSDocBegin = "<!-- pg-tenant-tables-without-rls:begin -->"
	nonRLSDocEnd   = "<!-- pg-tenant-tables-without-rls:end -->"
)

var (
	docTenantRowRe  = regexp.MustCompile(`(?m)^\| tenant-bearing tables \| (\d+) \|`)
	nonRLSBulletRe  = regexp.MustCompile("^- `([a-z_][a-z0-9_]*\\.[a-z_][a-z0-9_]*)`\\s*$")
	pgMigrationName = regexp.MustCompile(`^\d{3}_[^/]+\.sql$`)

	pgStmtRe   = regexp.MustCompile(`(?i)\b(CREATE\s+(?:UNLOGGED\s+)?TABLE|ALTER\s+TABLE|DROP\s+TABLE)\s+`)
	pgNameRe   = regexp.MustCompile(`(?i)^(?:IF\s+NOT\s+EXISTS\s+|IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:"?(\w+)"?\.)?"?(\w+)"?`)
	pgOddTblRe = regexp.MustCompile(`(?i)\bCREATE\s+(?:GLOBAL\s+|LOCAL\s+)?(?:TEMP|TEMPORARY|FOREIGN)\s+TABLE\b`)

	// What a literal must not contain, because the parse could not see it.
	pgLiteralConstructRe = regexp.MustCompile(`(?i)\bCREATE\s+(?:UNLOGGED\s+)?TABLE\b|ROW\s+LEVEL\s+SECURITY|\bADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?"?tenant_id"?\b`)

	// Both readings of a tenant_id column are case-insensitive: PostgreSQL folds
	// an unquoted TENANT_ID to tenant_id, and the documented catalog query sees it.
	pgStrictColRe     = regexp.MustCompile(`(?i)^\s*"?tenant_id"?\s+[A-Za-z]`)
	pgLooseColRe      = regexp.MustCompile(`(?i)\btenant_id\b`)
	pgAddStrictRe     = regexp.MustCompile(`(?i)^ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?"?tenant_id"?\s+\w`)
	pgAddIgnoreRe     = regexp.MustCompile(`(?i)^ADD\s+(?:CONSTRAINT|PRIMARY\s+KEY|UNIQUE|FOREIGN\s+KEY|CHECK|EXCLUDE)\b`)
	pgRenameTblRe     = regexp.MustCompile(`(?i)^RENAME\s+TO\b`)
	pgRenameTenRe     = regexp.MustCompile(`(?i)^RENAME\s+(?:COLUMN\s+)?"?tenant_id"?\s+TO\b|^RENAME\s+(?:COLUMN\s+)?\S+\s+TO\s+"?tenant_id"?\s*$`)
	pgDropColRe       = regexp.MustCompile(`(?i)^DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?"?tenant_id"?\b`)
	pgMembershipRe    = regexp.MustCompile(`(?i)^(?:SET\s+SCHEMA|ATTACH\s+PARTITION|DETACH\s+PARTITION|INHERIT|NO\s+INHERIT)\b`)
	pgEnableRe        = regexp.MustCompile(`(?i)^ENABLE\s+ROW\s+LEVEL\s+SECURITY$`)
	pgDisableRe       = regexp.MustCompile(`(?i)^DISABLE\s+ROW\s+LEVEL\s+SECURITY$`)
	pgForceRe         = regexp.MustCompile(`(?i)^FORCE\s+ROW\s+LEVEL\s+SECURITY$`)
	pgNoForceRe       = regexp.MustCompile(`(?i)^NO\s+FORCE\s+ROW\s+LEVEL\s+SECURITY$`)
	pgPartitionByRe   = regexp.MustCompile(`(?i)^PARTITION\s+BY\b`)
	pgPartitionOfRe   = regexp.MustCompile(`(?i)^PARTITION\s+OF\b`)
	pgStorageParamsRe = regexp.MustCompile(`(?is)^WITH\s*\(.*\)$`)
	pgLikeElemRe      = regexp.MustCompile(`(?i)^\s*LIKE\b`)
)

// pgLooseOnlyExempt names a table whose body may mention tenant_id without
// having a tenant_id column (a REFERENCES target, for instance), with the
// reason. Empty at the head this was written on; add a reasoned entry rather
// than weakening the check.
var pgLooseOnlyExempt = map[string]string{}

// pgTenantModel is the static model of migrations/postgres the M side needs.
// Keys are lower-cased "schema.table", the schema defaulting to "public".
type pgTenantModel struct {
	TenantBearing   map[string]bool // public/admin tables with a tenant_id column (partitioned parents included)
	Partitioned     map[string]bool // tables declared PARTITION BY (any schema)
	Children        map[string]bool // every table created PARTITION OF something (any schema)
	Enabled         map[string]bool // RLS enabled at the end of the file sequence (public/admin, children removed)
	Forced          map[string]bool // RLS forced at the end of the file sequence (public/admin, children removed)
	OutsideUniverse map[string]bool // tenant_id tables in another schema (logged, not counted)
}

func pgKey(schema, name string) string {
	schema = strings.ToLower(schema)
	if schema == "" {
		schema = "public"
	}
	return schema + "." + strings.ToLower(name)
}

func pgInUniverse(key string) bool {
	return strings.HasPrefix(key, "public.") || strings.HasPrefix(key, "admin.")
}

func lineOf(s string, off int) int { return strings.Count(s[:off], "\n") + 1 }

// blankPGLiterals returns src with the CONTENTS of every '...' (” escaped) and
// $tag$...$tag$ literal replaced by spaces, offsets and newlines preserved. It
// errors when a literal contains a construct the model reads (CREATE TABLE, ROW
// LEVEL SECURITY, ADD [COLUMN] tenant_id): those would be invisible to the parse
// and must be loud instead. ALTER TABLE ... ADD CONSTRAINT inside DO $$ blocks,
// which 001_schema.sql has, is not an error. An unterminated literal is an
// error. A "$" opens a dollar tag only when it does not follow an identifier
// character.
func blankPGLiterals(src string) (string, error) {
	b := []byte(src)
	dollarRe := regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	check := func(from, to int) error {
		if m := pgLiteralConstructRe.FindString(src[from:to]); m != "" {
			return fmt.Errorf("a string literal at line %d contains %q, which the tenant-coverage parse reads; "+
				"it cannot see inside a literal, so model the shape or move the DDL out of the literal",
				lineOf(src, from), strings.Join(strings.Fields(m), " "))
		}
		return nil
	}
	blank := func(from, to int) {
		for k := from; k < to; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
	}
	isIdent := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '\'':
			j := i + 1
			for {
				if j >= len(src) {
					return "", fmt.Errorf("unterminated string literal opened at line %d", lineOf(src, i))
				}
				if src[j] == '\'' {
					if j+1 < len(src) && src[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			if err := check(i+1, j); err != nil {
				return "", err
			}
			blank(i+1, j)
			i = j + 1
		case c == '"':
			j := strings.IndexByte(src[i+1:], '"')
			if j < 0 {
				return "", fmt.Errorf("unterminated quoted identifier opened at line %d", lineOf(src, i))
			}
			i += j + 2
		case c == '$' && (i == 0 || !isIdent(src[i-1])):
			tag := dollarRe.FindString(src[i:])
			if tag == "" {
				i++
				continue
			}
			j := strings.Index(src[i+len(tag):], tag)
			if j < 0 {
				return "", fmt.Errorf("unterminated dollar-quoted literal %s opened at line %d", tag, lineOf(src, i))
			}
			from, to := i+len(tag), i+len(tag)+j
			if err := check(from, to); err != nil {
				return "", err
			}
			blank(from, to)
			i = to + len(tag)
		default:
			i++
		}
	}
	return string(b), nil
}

// matchParen returns the index of the ")" matching the "(" at s[open], or -1.
func matchParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// stmtEnd returns the index of the next ";" at paren depth 0 at or after from,
// or len(s) when there is none.
func stmtEnd(s string, from int) int {
	depth := 0
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ';':
			if depth <= 0 {
				return i
			}
		}
	}
	return len(s)
}

// splitTopLevelCommas splits s at commas outside parentheses.
func splitTopLevelCommas(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	return append(out, s[start:])
}

// parsePGTenantModel reads comment-stripped SQL (readDialect's output), blanks
// literals, then walks CREATE TABLE, ALTER TABLE and DROP TABLE statements in
// offset order. readDialect concatenates the files in migration order, so offset
// order is application order. It models only the shapes listed in the code and
// errors on the rest.
func parsePGTenantModel(src string, looseOnlyExempt map[string]string) (pgTenantModel, error) {
	m := pgTenantModel{
		TenantBearing: map[string]bool{}, Partitioned: map[string]bool{}, Children: map[string]bool{},
		Enabled: map[string]bool{}, Forced: map[string]bool{}, OutsideUniverse: map[string]bool{},
	}
	src, err := blankPGLiterals(src)
	if err != nil {
		return m, err
	}
	if loc := pgOddTblRe.FindStringIndex(src); loc != nil {
		return m, fmt.Errorf("line %d: a TEMP/FOREIGN table is a shape the tenant-coverage parse does not model", lineOf(src, loc[0]))
	}
	markTenant := func(key string) {
		if pgInUniverse(key) {
			m.TenantBearing[key] = true
		} else {
			m.OutsideUniverse[key] = true
		}
	}
	creates := 0
	pos := 0
	for pos < len(src) {
		loc := pgStmtRe.FindStringSubmatchIndex(src[pos:])
		if loc == nil {
			break
		}
		kind := strings.ToUpper(strings.Join(strings.Fields(src[pos+loc[2]:pos+loc[3]]), " "))
		restOff := pos + loc[1]
		nm := pgNameRe.FindStringSubmatchIndex(src[restOff:])
		if nm == nil {
			return m, fmt.Errorf("line %d: %s with no table name the parse can read", lineOf(src, restOff), kind)
		}
		schema := ""
		if nm[2] >= 0 {
			schema = src[restOff+nm[2] : restOff+nm[3]]
		}
		key := pgKey(schema, src[restOff+nm[4]:restOff+nm[5]])
		afterName := restOff + nm[1]
		line := lineOf(src, restOff)
		switch {
		case strings.HasPrefix(kind, "CREATE"):
			creates++
			rest := strings.TrimLeft(src[afterName:], " \t\r\n")
			restStart := len(src) - len(rest)
			end := stmtEnd(src, restStart)
			switch {
			case pgPartitionOfRe.MatchString(rest):
				m.Children[key] = true
			case strings.HasPrefix(rest, "("):
				closeIdx := matchParen(src, restStart)
				if closeIdx < 0 || closeIdx > end {
					return m, fmt.Errorf("line %d: CREATE TABLE %s has an unbalanced body", line, key)
				}
				body := src[restStart+1 : closeIdx]
				strict := false
				for _, el := range splitTopLevelCommas(body) {
					if pgLikeElemRe.MatchString(el) {
						return m, fmt.Errorf("line %d: CREATE TABLE %s uses LIKE, which copies columns the parse cannot see", line, key)
					}
					if pgStrictColRe.MatchString(el) {
						strict = true
					}
				}
				if pgLooseColRe.MatchString(body) && !strict {
					if _, ok := looseOnlyExempt[key]; !ok {
						return m, fmt.Errorf("line %d: loose reading finds tenant_id in %s but no tenant_id column was parsed; "+
							"model the shape or add a reasoned entry to pgLooseOnlyExempt", line, key)
					}
				}
				if strict {
					markTenant(key)
				}
				tail := strings.TrimSpace(src[closeIdx+1 : end])
				switch {
				case tail == "", pgStorageParamsRe.MatchString(tail):
					// WITH (fillfactor = ...) sets storage parameters and adds no column.
				case pgPartitionByRe.MatchString(tail):
					m.Partitioned[key] = true
				default:
					return m, fmt.Errorf("line %d: CREATE TABLE %s has a clause after its body (%q) that the parse does not model "+
						"(INHERITS would copy a tenant_id it cannot see)", line, key, tail)
				}
			default:
				return m, fmt.Errorf("line %d: CREATE TABLE %s has a shape that is not modelled (AS SELECT, ...): %.40q", line, key, rest)
			}
			pos = end
		case strings.HasPrefix(kind, "ALTER"):
			end := stmtEnd(src, afterName)
			for _, raw := range splitTopLevelCommas(src[afterName:end]) {
				act := strings.Join(strings.Fields(raw), " ")
				switch {
				case act == "":
				case pgAddStrictRe.MatchString(act):
					markTenant(key)
				case pgAddIgnoreRe.MatchString(act):
				case strings.HasPrefix(strings.ToUpper(act), "ADD") && pgLooseColRe.MatchString(act):
					if _, ok := looseOnlyExempt[key]; !ok {
						return m, fmt.Errorf("line %d: ALTER TABLE %s: %q mentions tenant_id but is not a tenant_id column the parse attributed; "+
							"model it or add a reasoned entry to pgLooseOnlyExempt", line, key, act)
					}
				case pgEnableRe.MatchString(act):
					m.Enabled[key] = true
				case pgDisableRe.MatchString(act):
					delete(m.Enabled, key)
				case pgForceRe.MatchString(act):
					m.Forced[key] = true
				case pgNoForceRe.MatchString(act):
					delete(m.Forced, key)
				case pgRenameTblRe.MatchString(act):
					return m, fmt.Errorf("line %d: ALTER TABLE %s RENAME TO is not modelled", line, key)
				case pgRenameTenRe.MatchString(act):
					return m, fmt.Errorf("line %d: ALTER TABLE %s: RENAME involving tenant_id is not modelled: %q", line, key, act)
				case pgDropColRe.MatchString(act):
					return m, fmt.Errorf("line %d: ALTER TABLE %s drops tenant_id, which is not modelled", line, key)
				case pgMembershipRe.MatchString(act):
					return m, fmt.Errorf("line %d: ALTER TABLE %s: %q changes membership and is not modelled", line, key, act)
				}
			}
			pos = end
		default: // DROP TABLE
			if m.TenantBearing[key] || m.Enabled[key] || m.Forced[key] {
				return m, fmt.Errorf("line %d: DROP TABLE %s drops a tenant-bearing or RLS table, which is not modelled", line, key)
			}
			pos = afterName
		}
	}
	if creates == 0 {
		return m, fmt.Errorf("no CREATE TABLE statement was found, so a zero would be a failure of the parse, not a result")
	}
	for k := range m.Children {
		delete(m.Enabled, k)
		delete(m.Forced, k)
	}
	for k := range m.Enabled {
		if !pgInUniverse(k) {
			delete(m.Enabled, k)
		}
	}
	for k := range m.Forced {
		if !pgInUniverse(k) {
			delete(m.Forced, k)
		}
	}
	return m, nil
}

// pgCoverage is the M side of the documented coverage.
type pgCoverage struct {
	M             int
	Covered       []string // TenantBearing, enabled and forced, sorted
	NonRLS        []string // TenantBearing minus Covered, sorted (may be empty: a legitimate state)
	NarrowM       int      // the relkind='r' AND NOT relispartition universe: M minus partitioned parents
	NarrowCovered int
	Outside       []string // tenant_id tables outside public/admin (logged, not counted)
}

func pgSortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func pgBareName(key string) string { return key[strings.IndexByte(key, '.')+1:] }

// comparePGCoverage is pure so the self-test can drive every branch. problems
// is empty on agreement; each one names its tables. legacyN is the existing N
// derivation (pgRLSTablesFoldedByName), keyed by bare name.
func comparePGCoverage(model pgTenantModel, legacyN map[string]bool) (c pgCoverage, problems []string) {
	covered := map[string]bool{}
	for k := range model.TenantBearing {
		if model.Enabled[k] && model.Forced[k] {
			covered[k] = true
		}
	}
	c.M = len(model.TenantBearing)
	c.Covered = pgSortedKeys(covered)
	nonRLS := map[string]bool{}
	for k := range model.TenantBearing {
		if !covered[k] {
			nonRLS[k] = true
		}
		if model.Partitioned[k] {
			continue
		}
		c.NarrowM++
		if covered[k] {
			c.NarrowCovered++
		}
	}
	c.NonRLS = pgSortedKeys(nonRLS)
	c.Outside = pgSortedKeys(model.OutsideUniverse)

	// 1. A numerator that counts something the denominator does not (the
	// cleat#4786 bug class).
	outside := map[string]bool{}
	for k := range model.Enabled {
		if !model.TenantBearing[k] {
			outside[k] = true
		}
	}
	for k := range model.Forced {
		if !model.TenantBearing[k] {
			outside[k] = true
		}
	}
	for _, k := range pgSortedKeys(outside) {
		problems = append(problems, fmt.Sprintf("RLS is enabled or forced on %s, which has no tenant_id column in public/admin; "+
			"the numerator is counting a table the denominator does not", k))
	}
	// 2. Half-switched RLS.
	for _, k := range pgSortedKeys(model.TenantBearing) {
		switch {
		case model.Enabled[k] && !model.Forced[k]:
			problems = append(problems, fmt.Sprintf("%s has RLS enabled but not forced; multi-tenancy.md says ENABLE + FORCE", k))
		case model.Forced[k] && !model.Enabled[k]:
			problems = append(problems, fmt.Sprintf("%s has RLS forced but not enabled, which does not enable RLS", k))
		}
	}
	// 3. The two N derivations must agree. Bare names, so a schema collision
	// would conflate two tables: say so rather than hide it.
	bare := map[string]bool{}
	for _, k := range c.Covered {
		if bare[pgBareName(k)] {
			problems = append(problems, fmt.Sprintf("two covered tables share the bare name %q, which the name-folded RLS scan cannot tell apart", pgBareName(k)))
		}
		bare[pgBareName(k)] = true
	}
	var onlyModel, onlyLegacy []string
	for k := range bare {
		if !legacyN[k] {
			onlyModel = append(onlyModel, k)
		}
	}
	for k := range legacyN {
		if !bare[k] {
			onlyLegacy = append(onlyLegacy, k)
		}
	}
	if len(onlyModel)+len(onlyLegacy) > 0 {
		sort.Strings(onlyModel)
		sort.Strings(onlyLegacy)
		problems = append(problems, fmt.Sprintf("the PARTITION-OF model covers %v and the name-folded RLS scan covers %v; "+
			"they differ by model-only %v, scan-only %v", pgSortedKeys(bare), pgSortedKeys(legacyN), onlyModel, onlyLegacy))
	}
	return c, problems
}

// derivePGTenantCoverage reads migrations/postgres and returns the coverage, the
// problems comparePGCoverage found, and an error when the check could not
// establish its subject (UNMEASURED). It returns an error rather than calling
// t.Fatal so the existing tests can report UNMEASURED for M without losing
// their N, SQL Server and MySQL assertions.
func derivePGTenantCoverage(root string) (pgCoverage, []string, error) {
	// The runner applies only NNN_name.sql files and sorts them numerically; this
	// reads every .sql lexically. They agree only while every name is that shape.
	dir := filepath.Join(root, "migrations", "postgres")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return pgCoverage{}, nil, fmt.Errorf("reading %s: %v", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() || !pgMigrationName.MatchString(e.Name()) {
			return pgCoverage{}, nil, fmt.Errorf("%s/%s is not a NNN_name.sql file; the runner would not apply it the way this parse reads it", dir, e.Name())
		}
	}
	src, err := readDialectSrc(root, "postgres")
	if err != nil {
		return pgCoverage{}, nil, err
	}
	model, err := parsePGTenantModel(src, pgLooseOnlyExempt)
	if err != nil {
		return pgCoverage{}, nil, err
	}
	legacyN := pgRLSTablesFoldedByName(src)
	if len(model.TenantBearing) == 0 {
		return pgCoverage{}, nil, fmt.Errorf("the parse found no tenant-bearing table, which is known to be non-zero")
	}
	if len(legacyN) == 0 {
		return pgCoverage{}, nil, fmt.Errorf("the name-folded RLS scan found no covered table, which is known to be non-zero")
	}
	c, problems := comparePGCoverage(model, legacyN)
	return c, problems, nil
}

// parseNonRLSDocSet reads the bullets between the markers in multi-tenancy.md.
// Zero bullets with both markers present is a valid (empty) set.
func parseNonRLSDocSet(doc string) (map[string]bool, error) {
	b := strings.Index(doc, nonRLSDocBegin)
	e := strings.Index(doc, nonRLSDocEnd)
	if b < 0 || e < 0 || e < b {
		return nil, fmt.Errorf("the %q / %q markers are missing or out of order", nonRLSDocBegin, nonRLSDocEnd)
	}
	set := map[string]bool{}
	for _, l := range strings.Split(doc[b+len(nonRLSDocBegin):e], "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		m := nonRLSBulletRe.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("a line between the markers is not a `schema.table` bullet: %q", l)
		}
		if set[m[1]] {
			return nil, fmt.Errorf("duplicate bullet %s", m[1])
		}
		set[m[1]] = true
	}
	return set, nil
}

// TestTheDocumentedNonRLSTenantTablesAreTheMigrationsOwn: the tables the
// document lists as tenant-bearing without RLS are exactly the ones the
// migrations leave without it (cleat#4786). Universe: public/admin,
// relkind IN ('r','p') AND NOT relispartition.
func TestTheDocumentedNonRLSTenantTablesAreTheMigrationsOwn(t *testing.T) {
	root := repoRootForDoc(t)
	cov, problems, err := derivePGTenantCoverage(root)
	if err != nil {
		t.Fatalf("UNMEASURED: %v. This is a failure of the check, not a finding about the tree.", err)
	}
	t.Logf("M=%d covered=%d non-RLS=%v", cov.M, len(cov.Covered), cov.NonRLS)
	t.Logf("relkind='r' AND NOT relispartition universe: %d tables, %d with RLS", cov.NarrowM, cov.NarrowCovered)
	t.Logf("tenant_id tables outside public/admin (not counted): %v", cov.Outside)
	for _, p := range problems {
		t.Errorf("%s", p)
	}

	docPath := filepath.Join(root, "docs", "reference", "multi-tenancy.md")
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("UNMEASURED: reading %s: %v", docPath, err)
	}
	docSet, err := parseNonRLSDocSet(string(raw))
	if err != nil {
		t.Fatalf("UNMEASURED: %s: %v", docPath, err)
	}
	derived := map[string]bool{}
	for _, k := range cov.NonRLS {
		derived[k] = true
	}
	var missing, extra []string
	for k := range derived {
		if !docSet[k] {
			missing = append(missing, k)
		}
	}
	for k := range docSet {
		if !derived[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 {
		t.Errorf("in migrations, missing from the document: %s", strings.Join(missing, ", "))
	}
	if len(extra) > 0 {
		t.Errorf("in the document, not in the migrations: %s", strings.Join(extra, ", "))
	}
}

// TestTheTenantCoverageModelReadsEveryShapeItClaims drives the parser and the
// comparison with fixtures whose answers are known, including known-positives
// for each comparison problem.
func TestTheTenantCoverageModelReadsEveryShapeItClaims(t *testing.T) {
	parse := func(sql string, exempt map[string]string) (pgTenantModel, error) {
		return parsePGTenantModel(stripSQLComments(sql), exempt)
	}
	rls := func(tbl string) string {
		return "ALTER TABLE " + tbl + " ENABLE ROW LEVEL SECURITY; ALTER TABLE " + tbl + " FORCE ROW LEVEL SECURITY;"
	}
	mustParse := func(t *testing.T, sql string) pgTenantModel {
		t.Helper()
		m, err := parse(sql, nil)
		if err != nil {
			t.Fatalf("unexpected parse error: %v", err)
		}
		return m
	}
	wantErr := func(t *testing.T, sql, substr string, exempt map[string]string) {
		t.Helper()
		_, err := parse(sql, exempt)
		if err == nil {
			t.Fatalf("expected an error containing %q, got none", substr)
		}
		if !strings.Contains(err.Error(), substr) {
			t.Fatalf("error %q does not contain %q", err, substr)
		}
	}
	hasProblem := func(t *testing.T, ps []string, substr string) {
		t.Helper()
		for _, p := range ps {
			if strings.Contains(p, substr) {
				return
			}
		}
		t.Fatalf("no problem contains %q; problems: %q", substr, ps)
	}

	t.Run("F1_commented_out_table_is_absent", func(t *testing.T) {
		m := mustParse(t, "-- CREATE TABLE ghost (tenant_id uuid);\nCREATE TABLE real (tenant_id uuid);")
		if m.TenantBearing["public.ghost"] || !m.TenantBearing["public.real"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F2_literal_holding_paren_comma_semicolon_and_empty_literal", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE IF NOT EXISTS admin.a (tenant_id uuid NOT NULL, x text DEFAULT '(,;', y text DEFAULT ''::text, z text DEFAULT 'it''s');")
		if !m.TenantBearing["admin.a"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F3_partition_parent_and_child", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE p (tenant_id uuid, id int) PARTITION BY HASH (tenant_id);"+
			"CREATE TABLE p_p0 PARTITION OF p FOR VALUES WITH (MODULUS 2, REMAINDER 0);"+rls("p")+rls("p_p0"))
		if !m.TenantBearing["public.p"] || !m.Partitioned["public.p"] || !m.Enabled["public.p"] || !m.Forced["public.p"] {
			t.Fatalf("parent: %+v", m)
		}
		if m.TenantBearing["public.p_p0"] || !m.Children["public.p_p0"] || m.Enabled["public.p_p0"] || m.Forced["public.p_p0"] {
			t.Fatalf("child must be in Children only: %+v", m)
		}
		c, _ := comparePGCoverage(m, map[string]bool{"p": true})
		if c.NarrowM != 0 || c.M != 1 {
			t.Fatalf("M=%d NarrowM=%d", c.M, c.NarrowM)
		}
	})
	t.Run("F4_loose_reading_disagrees", func(t *testing.T) {
		sql := "CREATE TABLE b (owner uuid REFERENCES t(tenant_id));"
		wantErr(t, sql, "loose reading finds tenant_id in public.b", nil)
		m, err := parse(sql, map[string]string{"public.b": "fixture"})
		if err != nil || m.TenantBearing["public.b"] {
			t.Fatalf("exempt: err=%v %v", err, m.TenantBearing)
		}
	})
	t.Run("F4c_uppercase_column_is_seen", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE u (TENANT_ID uuid);")
		if !m.TenantBearing["public.u"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F5_chained_alter_add", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE c (id int); ALTER TABLE c ADD COLUMN x int, ADD COLUMN IF NOT EXISTS tenant_id uuid;")
		if !m.TenantBearing["public.c"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F6_literal_mentioning_tenant_id_is_blanked", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE c2 (id int); ALTER TABLE c2 ADD COLUMN x int, ADD COLUMN owner_tenant_id_note text CHECK (owner_tenant_id_note <> 'tenant_id');")
		if m.TenantBearing["public.c2"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F7_like_is_an_error", func(t *testing.T) {
		wantErr(t, "CREATE TABLE d (LIKE c INCLUDING ALL);", "LIKE", nil)
	})
	t.Run("F7b_inherits_is_an_error", func(t *testing.T) {
		wantErr(t, "CREATE TABLE d (id int) INHERITS (parent);", "INHERITS", nil)
	})
	t.Run("F7c_storage_parameters_are_fine", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE w (tenant_id uuid) WITH (fillfactor='70');")
		if !m.TenantBearing["public.w"] {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F8_create_as_select_is_an_error", func(t *testing.T) {
		wantErr(t, "CREATE TABLE e AS SELECT 1;", "public.e", nil)
	})
	t.Run("F9_renames", func(t *testing.T) {
		wantErr(t, "CREATE TABLE c (id int); ALTER TABLE c RENAME TO c3;", "RENAME", nil)
		wantErr(t, "CREATE TABLE c (id int); ALTER TABLE c RENAME COLUMN x TO tenant_id;", "RENAME", nil)
		mustParse(t, "CREATE TABLE c (id int); ALTER TABLE c RENAME COLUMN x TO y;")
	})
	t.Run("F10_plain_table_absent", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE n (id int);")
		if len(m.TenantBearing) != 0 {
			t.Fatalf("got %v", m.TenantBearing)
		}
	})
	t.Run("F11_disable_makes_it_non_rls", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE f (tenant_id uuid);"+rls("f")+"ALTER TABLE f DISABLE ROW LEVEL SECURITY;")
		c, _ := comparePGCoverage(m, nil)
		if len(c.NonRLS) != 1 || c.NonRLS[0] != "public.f" {
			t.Fatalf("NonRLS %v", c.NonRLS)
		}
	})
	t.Run("F12_no_force_then_force_stays_covered", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE g (tenant_id uuid);"+rls("g")+"ALTER TABLE g NO FORCE ROW LEVEL SECURITY; ALTER TABLE g FORCE ROW LEVEL SECURITY;")
		c, ps := comparePGCoverage(m, map[string]bool{"g": true})
		if len(c.Covered) != 1 || len(ps) != 0 {
			t.Fatalf("covered %v problems %q", c.Covered, ps)
		}
	})
	t.Run("F13_enabled_not_forced", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE g (tenant_id uuid);"+rls("g")+"ALTER TABLE g NO FORCE ROW LEVEL SECURITY;")
		_, ps := comparePGCoverage(m, map[string]bool{"g": true})
		hasProblem(t, ps, "public.g has RLS enabled but not forced")
	})
	t.Run("F13b_forced_not_enabled", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE g (tenant_id uuid); ALTER TABLE g FORCE ROW LEVEL SECURITY;")
		_, ps := comparePGCoverage(m, nil)
		hasProblem(t, ps, "public.g has RLS forced but not enabled")
	})
	t.Run("F14_known_positive_numerator_outside_denominator", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE h (id int);"+rls("h"))
		_, ps := comparePGCoverage(m, map[string]bool{"h": true})
		hasProblem(t, ps, "RLS is enabled or forced on public.h, which has no tenant_id column")
	})
	t.Run("F15_known_positive_two_derivations_disagree", func(t *testing.T) {
		sql := "CREATE TABLE f (tenant_id uuid);" + rls("f") + "ALTER TABLE f DISABLE ROW LEVEL SECURITY;"
		_, ps := comparePGCoverage(mustParse(t, sql), pgRLSTablesFoldedByName(stripSQLComments(sql)))
		hasProblem(t, ps, "they differ by")
		hasProblem(t, ps, "scan-only [f]")
	})
	t.Run("F16_other_schema_is_outside_the_universe", func(t *testing.T) {
		m := mustParse(t, "CREATE TABLE library.l (tenant_id uuid); CREATE TABLE k (tenant_id uuid);")
		c, _ := comparePGCoverage(m, nil)
		if !m.OutsideUniverse["library.l"] || m.TenantBearing["library.l"] || len(c.Outside) != 1 || c.M != 1 {
			t.Fatalf("%+v %+v", m, c)
		}
	})
	t.Run("F17_construct_inside_a_literal_is_an_error", func(t *testing.T) {
		wantErr(t, "DO $$ BEGIN EXECUTE 'CREATE TABLE z (tenant_id uuid)'; END $$;", "CREATE TABLE", nil)
	})
	t.Run("F18_add_constraint_inside_do_block_is_fine", func(t *testing.T) {
		mustParse(t, "CREATE TABLE a (id int); DO $$ BEGIN ALTER TABLE ONLY admin.a ADD CONSTRAINT k UNIQUE (tenant_id); END $$;")
	})
	t.Run("F19_empty_source_is_an_error", func(t *testing.T) {
		wantErr(t, "", "no CREATE TABLE", nil)
	})
	t.Run("F19b_unterminated_literal_is_an_error", func(t *testing.T) {
		wantErr(t, "CREATE TABLE a (id int DEFAULT 'oops);", "unterminated", nil)
		wantErr(t, "DO $q$ BEGIN NULL; END", "unterminated", nil)
	})
	t.Run("F20_doc_set_parse", func(t *testing.T) {
		set, err := parseNonRLSDocSet("x\n" + nonRLSDocBegin + "\n\n" + nonRLSDocEnd + "\n")
		if err != nil || len(set) != 0 {
			t.Fatalf("empty set: %v %v", set, err)
		}
		if _, err := parseNonRLSDocSet(nonRLSDocBegin + "\n- `a.b`\n"); err == nil {
			t.Fatal("a missing end marker must be an error")
		}
		if _, err := parseNonRLSDocSet(nonRLSDocBegin + "\nstray\n" + nonRLSDocEnd); err == nil {
			t.Fatal("a stray line must be an error")
		}
		if _, err := parseNonRLSDocSet(nonRLSDocBegin + "\n- `a.b`\n- `a.b`\n" + nonRLSDocEnd); err == nil {
			t.Fatal("a duplicate bullet must be an error")
		}
	})
}

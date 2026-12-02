package engine

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// cleat#4552. query_state_version is only worth reading if EVERY statement that assigns query_state also moves it, so this reads the SQL text of every writer and fails the one that
// does not. It is the static half; TestQueryStateVersionMovesOnlyWhenTheStateChanges drives the writers on a real database and is the half that notices a bump in the wrong place
// (MySQL evaluates an UPDATE's assignments left to right, so a version assigned AFTER query_state compares the new value with itself and contains the right words all the same).
//
// What is read, and the two readings that must agree:
//
//   - STRICT: every backtick literal in a tracked, non-test .go file (paired first and filtered after: a bound applied while pairing re-phases the rest of the file), and every
//     statement of the last-listed procedure migration of each dialect, that assigns `query_state` must also contain `query_state_version`.
//   - LOOSE: every non-comment LINE of a .go file that reads `query_state = <something>`, wherever it is. It must lie inside a literal the strict reading examined. A line that does not
//     is an assignment the strict reading cannot see (SQL composed from pieces, a double-quoted string), and that is a failure to look, so it fails rather than passes.
//
// A migration that is not the last one listed for its dialect is not read: finalize_workflow_status in 003 was replaced by the listed one, and 003's text is history. The "last listed"
// rule is the one TestProcedureMigrationListsAreComplete already guards.
var queryStateAssign = regexp.MustCompile(`(?i)\bquery_state\s*=[^=]`)

func TestEveryQueryStateWriterBumpsTheVersion(t *testing.T) {
	problems, checked, _ := scanQueryStateWriters(t)

	// The denominator, stated: a guard that read nothing agrees with every tree.
	for _, want := range []string{
		"engine/store_publish_query_state.go", "engine/mysql_publish_query_state.go", "engine/mssql_publish_query_state.go",
		"engine/store_lifecycle.go", "engine/mysql_lifecycle.go", "engine/mssql_lifecycle.go", "engine/store_defer_phase_failure.go",
		"migrations/postgres", "migrations/mysql", "migrations/mssql",
	} {
		found := false
		for f := range checked {
			if strings.HasPrefix(f, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("UNMEASURED: the guard examined no query_state writer in %s, which holds one. This is a failure of the check, not a finding about the tree: the file was renamed or its SQL moved, and the list above must follow it", want)
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Errorf("%d statement(s) assign query_state without query_state_version in the same statement (cleat#4552):\n  %s\n\n"+
			"Add `query_state_version = query_state_version + (<the old value> IS DISTINCT FROM <the new value>)::int` (PostgreSQL), the IF(... <=> ...) form (MySQL, BEFORE the query_state assignment) or the\n"+
			"CASE form with a BIN2 collation (SQL Server), in the same UPDATE. See migrations/postgres/013 for the reasoning.", len(problems), strings.Join(problems, "\n  "))
	}
	total := 0
	for _, n := range checked {
		total += n
	}
	t.Logf("examined %d writer statement(s) in %d file(s)", total, len(checked))
}

// scanQueryStateWriters returns the offending statements ("file:line  excerpt") and, per file, how many writer statements it examined.
func scanQueryStateWriters(t *testing.T) (problems []string, checked map[string]int, writers []qsWriter) {
	t.Helper()
	checked = map[string]int{}

	out, err := exec.Command("git", "-C", "..", "ls-files", "*.go").Output()
	if err != nil {
		t.Fatalf("UNMEASURED: git ls-files: %v -- this guard reasons about THE REPO, so it walks tracked files; a scratch worktree is a second copy of the tree and would be scanned as if it were this one", err)
	}
	for _, f := range strings.Fields(string(out)) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		// git ls-files supplies the LIST; the content comes from the working tree, so the change under review is what is read.
		raw, err := os.ReadFile(filepath.Join("..", f))
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		src := string(raw)
		if !queryStateAssign.MatchString(src) {
			continue
		}
		// Prose about a statement is not a statement: a comment that quotes `query_state = ...` in backticks would otherwise pair as a literal. Full-line comments are
		// blanked to spaces, so every offset below still points at the same place in the file.
		scan := blankCommentLines(src)

		lits := backtickLits(scan)
		examined := map[int]bool{} // literal index -> examined
		for i, l := range lits {
			text := src[l.start:l.end]
			if !isQueryStateUpdate(text) {
				continue
			}
			examined[i] = true
			checked[f]++
			writers = append(writers, qsWriter{file: f, line: 1 + strings.Count(src[:l.start], "\n"), text: text, target: classifyQueryStateWriter(src, lits, i)})
			if !strings.Contains(text, "query_state_version") {
				problems = append(problems, f+":"+strconv.Itoa(1+strings.Count(src[:l.start], "\n"))+"  "+qsExcerpt(text))
			}
		}

		// LOOSE reading: every non-comment line that assigns query_state must sit inside an examined literal.
		off := 0
		for ln, line := range strings.Split(src, "\n") {
			lineStart := off
			off += len(line) + 1
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") || !queryStateAssign.MatchString(line) {
				continue
			}
			inside := false
			at := lineStart + queryStateAssign.FindStringIndex(line)[0]
			for i, l := range lits {
				if at >= l.start && at <= l.end {
					inside = examined[i]
					break
				}
			}
			if !inside {
				// Not inside any backtick literal the strict reading examined. Prose in a double-quoted string or a Go comment tail is the harmless way to get here; SQL is not,
				// and the two cannot be told apart by a line, so the line is reported and a person decides.
				if strings.Contains(trimmed, `"`) && !strings.Contains(strings.ToUpper(trimmed), "UPDATE") && !strings.Contains(strings.ToUpper(trimmed), " SET ") {
					continue
				}
				problems = append(problems, f+":"+strconv.Itoa(ln+1)+"  (outside any literal the guard examined) "+qsExcerpt(trimmed))
			}
		}
	}

	// The last-listed procedure migration of each dialect.
	for dialect, listed := range map[string][]string{"postgres": postgresProcedureMigrations, "mysql": mysqlProcedureMigrations, "mssql": mssqlProcedureMigrations} {
		last := listed[len(listed)-1]
		raw, err := os.ReadFile(filepath.Join("..", "migrations", dialect, last))
		if err != nil {
			t.Fatalf("read migration %s/%s: %v", dialect, last, err)
		}
		for _, stmt := range sqlStatements(stripSQLComments(string(raw))) {
			if !isQueryStateUpdate(stmt) {
				continue
			}
			checked["migrations/"+dialect+"/"+last]++
			writers = append(writers, qsWriter{file: "migrations/" + dialect + "/" + last, text: stmt, target: queryStateWriterTarget(stmt)})
			if !strings.Contains(stmt, "query_state_version") {
				problems = append(problems, "migrations/"+dialect+"/"+last+"  "+qsExcerpt(stmt))
			}
		}
	}
	return problems, checked, writers
}

// isQueryStateUpdate reports whether the text assigns query_state. It does not require the words UPDATE and SET to sit in the same literal: a statement spliced from several literals
// (`...` + deadline + `...`) carries its assignment in a later piece that has neither, and a rule that wanted both would not see it.
func isQueryStateUpdate(s string) bool {
	return queryStateAssign.MatchString(s)
}

// sqlStatements splits SQL on ';', which is enough for the procedure bodies read here (no ';' inside a string literal).
func sqlStatements(src string) []string {
	var out []string
	for _, s := range strings.Split(src, ";") {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func qsExcerpt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 110 {
		s = s[:110] + "…"
	}
	return s
}

// blankCommentLines replaces the text of every full-line // comment with spaces of the same length, so offsets are unchanged.
func blankCommentLines(src string) string {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			lines[i] = strings.Repeat(" ", len(l))
		}
	}
	return strings.Join(lines, "\n")
}

// qsLit is the byte range of a backtick literal's text, between its backticks.
type qsLit struct{ start, end int }

// backtickLits pairs the backticks of scan FIRST. Nothing is filtered while pairing: a bound applied here re-phases the rest of the file.
func backtickLits(scan string) []qsLit {
	var lits []qsLit
	for _, m := range regexp.MustCompile("`([^`]*)`").FindAllStringSubmatchIndex(scan, -1) {
		lits = append(lits, qsLit{m[2], m[3]})
	}
	return lits
}

// qsWriter is one statement that assigns query_state, with the table it writes ("" when the guard cannot tell).
type qsWriter struct {
	file   string
	line   int
	text   string
	target string
}

var queryStateTarget = regexp.MustCompile(`(?i)\bUPDATE\s+(?:\w+\.)?(workflow_\w+)`)

// queryStateWriterTarget is the table of the LAST `UPDATE <table>` in text: workflow_payloads on PostgreSQL, workflow_instances on MySQL and SQL Server. An optional schema qualifier
// (SQL Server's `dbo.`) is allowed. "" when there is none.
func queryStateWriterTarget(text string) string {
	all := queryStateTarget.FindAllStringSubmatch(text, -1)
	if len(all) == 0 {
		return ""
	}
	return strings.ToLower(all[len(all)-1][1])
}

var spliceBetween = regexp.MustCompile("^\\s*\\+[^`;{}]*\\+\\s*$")

// classifyQueryStateWriter finds the table literal i writes. A statement spliced from pieces (`UPDATE t SET a = ` + expr + `, query_state = ?`) carries its assignment in a piece that
// names no table, so when literal i names none the walk goes back through a `+ expr +` splice to the piece before it, and repeats.
func classifyQueryStateWriter(src string, lits []qsLit, i int) string {
	for {
		if target := queryStateWriterTarget(src[lits[i].start:lits[i].end]); target != "" {
			return target
		}
		if i == 0 || !spliceBetween.MatchString(src[lits[i-1].end+1:lits[i].start-1]) {
			return ""
		}
		i--
	}
}

// TestEveryPostgresQueryStateWriterWritesTheDigest (cleat#4553, slice 1b): every statement that assigns query_state on workflow_payloads also assigns query_state_digest, so a writer that
// forgets it fails here rather than costing a redundant feed row in production. DECIDED PER STATEMENT, BY THE TABLE IT WRITES, not per file: engine/store_defer_phase_failure.go holds the
// PostgreSQL statement and the MySQL and SQL Server ones, and those two keep query_state on workflow_instances and have no such column.
func TestEveryPostgresQueryStateWriterWritesTheDigest(t *testing.T) {
	// Self-test on fixtures: these cannot be unmeasured.
	for _, fx := range []struct {
		name, src string
		want      string // the target, or "problem" for a payload statement without the digest
	}{
		{"instances is exempt", "`UPDATE workflow_instances SET query_state = ?`", "workflow_instances"},
		{"a schema qualifier is allowed", "`UPDATE dbo.workflow_instances SET query_state = @p1`", "workflow_instances"},
		{"payloads without the digest", "`UPDATE workflow_payloads SET query_state = $2`", "problem"},
		{"payloads with the digest", "`UPDATE workflow_payloads SET query_state = $2, query_state_digest = $3`", "ok"},
		{"no UPDATE at all is unclassifiable", "`SET query_state = $2`", ""},
		{"a spliced statement is classified through the splice", "`UPDATE workflow_instances SET a = ` + x + `, query_state = ?`", "workflow_instances"},
	} {
		lits := backtickLits(fx.src)
		got := classifyQueryStateWriter(fx.src, lits, len(lits)-1)
		switch fx.want {
		case "problem", "ok":
			bad := got == "workflow_payloads" && !strings.Contains(fx.src, "query_state_digest")
			if got != "workflow_payloads" || bad != (fx.want == "problem") {
				t.Errorf("fixture %q: classified %q, digest missing=%v", fx.name, got, bad)
			}
		default:
			if got != fx.want {
				t.Errorf("fixture %q: classified %q, want %q", fx.name, got, fx.want)
			}
		}
	}

	_, _, writers := scanQueryStateWriters(t)
	required, exempt := map[string]int{}, map[string]int{}
	var problems []string
	for _, w := range writers {
		where := w.file + ":" + strconv.Itoa(w.line)
		switch w.target {
		case "workflow_payloads":
			required[w.file]++
			if !strings.Contains(w.text, "query_state_digest") {
				problems = append(problems, where+"  "+qsExcerpt(w.text))
			}
		case "workflow_instances":
			exempt[w.file]++
		default:
			problems = append(problems, "UNMEASURED: cannot tell which table this statement writes ("+where+"  "+qsExcerpt(w.text)+"). This is a failure of the check, not a finding about the tree")
		}
	}
	lastPG := "migrations/postgres/" + postgresProcedureMigrations[len(postgresProcedureMigrations)-1]
	for _, f := range []string{"engine/store_publish_query_state.go", "engine/store_lifecycle.go", "engine/store_defer_phase_failure.go", lastPG} {
		if required[f] == 0 {
			t.Errorf("UNMEASURED: examined no workflow_payloads writer in %s, which holds one", f)
		}
	}
	// store_defer_phase_failure.go is the known-positive: its MySQL and SQL Server statements are exempt while its PostgreSQL one is required.
	// The other dialects' procedure migrations too: SQL Server's names its table `dbo.workflow_instances`, which only a pattern with an optional qualifier classifies.
	lastMySQL := "migrations/mysql/" + mysqlProcedureMigrations[len(mysqlProcedureMigrations)-1]
	lastMSSQL := "migrations/mssql/" + mssqlProcedureMigrations[len(mssqlProcedureMigrations)-1]
	for _, f := range []string{"engine/mysql_publish_query_state.go", "engine/mssql_publish_query_state.go", "engine/store_defer_phase_failure.go", lastMySQL, lastMSSQL} {
		if exempt[f] == 0 {
			t.Errorf("UNMEASURED: examined no workflow_instances writer in %s, which holds one", f)
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		t.Errorf("%d statement(s) assign workflow_payloads.query_state without query_state_digest in the same statement (cleat#4553):\n  %s\n\n"+
			"A writer that omits the digest costs a redundant change-feed row for every write of an unchanged sealed state. See migrations/postgres/016.", len(problems), strings.Join(problems, "\n  "))
	}
	t.Logf("required (workflow_payloads): %v; exempt (workflow_instances): %v", required, exempt)
}

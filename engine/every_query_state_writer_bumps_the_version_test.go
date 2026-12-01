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
	problems, checked := scanQueryStateWriters(t)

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
func scanQueryStateWriters(t *testing.T) (problems []string, checked map[string]int) {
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

		type lit struct{ start, end int } // byte offsets of a backtick literal's text
		var lits []lit
		pair := regexp.MustCompile("`([^`]*)`")
		for _, m := range pair.FindAllStringSubmatchIndex(scan, -1) {
			lits = append(lits, lit{m[2], m[3]})
		}
		examined := map[int]bool{} // literal index -> examined
		for i, l := range lits {
			text := src[l.start:l.end]
			if !isQueryStateUpdate(text) {
				continue
			}
			examined[i] = true
			checked[f]++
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
			if !strings.Contains(stmt, "query_state_version") {
				problems = append(problems, "migrations/"+dialect+"/"+last+"  "+qsExcerpt(stmt))
			}
		}
	}
	return problems, checked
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

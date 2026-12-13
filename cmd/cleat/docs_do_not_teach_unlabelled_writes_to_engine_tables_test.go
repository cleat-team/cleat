package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	sqlDocWrite = regexp.MustCompile("(?i)\\b(?:INSERT\\s+INTO|UPDATE|DELETE\\s+FROM)\\s+(?:ONLY\\s+)?(?:IF\\s+(?:NOT\\s+)?EXISTS\\s+)?(?:[\\[`\"]?\\w+[\\]`\"]?\\s*\\.\\s*)?[\\[`\"]?(\\w+)")
	sqlDocLabel = regexp.MustCompile(`^(--|#|//)\s*(?:ILLUSTRATION|DIRECT DATABASE CHANGE):`)
)

// TestDocsDoNotTeachUnlabelledWritesToEngineTables checks fenced DML in
// tracked markdown. Contributor docs, improvement plans, reviews, changelogs
// and closed records are excluded. The matcher looks for the table adjacent
// to the write keyword, including schema-qualified names. Generic names like
// members can collide with other schemas; label or reword those examples.
func TestDocsDoNotTeachUnlabelledWritesToEngineTables(t *testing.T) {
	root := repoRootFor(t)
	tables := sqlDocEngineTables(t, root)
	var docs, fences, writes int
	for _, rel := range trackedFiles(t, root, "*.md") {
		base := filepath.Base(rel)
		if strings.Contains(rel, "docs/contributor/") || strings.HasPrefix(rel, "IMPROVEMENT-PLAN") ||
			strings.HasPrefix(base, "REVIEW-") || base == "CHANGELOG.md" || strings.HasSuffix(rel, "-CLOSED.md") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		docs++
		blocks, candidates := scanSQLDoc(string(src), tables, func(open, line int) {
			t.Errorf("%s:%d: unlabelled engine-table write at line %d; add ILLUSTRATION: or DIRECT DATABASE CHANGE: as the first non-blank line", rel, open, line)
		})
		fences += blocks
		writes += candidates
	}
	t.Logf("documents scanned: %d; fenced blocks seen: %d; blocks carrying an engine-table write seen: %d", docs, fences, writes)
	if docs < 150 || fences < 400 || writes < 10 {
		t.Fatal("SQL documentation check scanned fewer documents, fences or candidate writes than expected")
	}
}

func sqlDocEngineTables(t *testing.T, root string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "cmd/cleatctl/coretables.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	tables := make(map[string]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "coreTables" || len(spec.Values) != 1 {
			return true
		}
		list, ok := spec.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatal("SQL documentation check: expected coreTables to be a composite literal")
		}
		for _, element := range list.Elts {
			literal, ok := element.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				t.Fatal("SQL documentation check: expected a table name string in coreTables")
			}
			name, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			tables[name[strings.LastIndex(name, ".")+1:]] = true
		}
		return false
	})
	if len(tables) < 40 || !tables["workflow_instances"] || !tables["event_history"] {
		t.Fatal("SQL documentation check: coreTables inventory is incomplete")
	}
	return tables
}

// scanSQLDoc counts candidate blocks before suppressing labelled findings.
// Each block reports at most one finding, at the first matching statement.
func scanSQLDoc(src string, tables map[string]bool, report func(open, line int)) (blocks, writes int) {
	lines := strings.Split(src, "\n")
	var marker string
	var open int
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if marker == "" {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				open = i
				n := len(trimmed) - len(strings.TrimLeft(trimmed, trimmed[:1]))
				marker = trimmed[:n]
			}
			continue
		}
		if !strings.HasPrefix(trimmed, marker) || strings.Trim(trimmed, marker[:1]) != "" {
			continue
		}
		blocks++
		start := open + 1
		for start < i && strings.TrimSpace(lines[start]) == "" {
			start++
		}
		// Either marker accepts any of the three comment prefixes.
		var label []string
		if start < i {
			label = sqlDocLabel.FindStringSubmatch(strings.TrimSpace(lines[start]))
		}
		if label != nil {
			start++
			for start < i && strings.HasPrefix(strings.TrimSpace(lines[start]), label[1]) {
				start++
			}
		}
		body := strings.Join(lines[start:i], "\n")
		for _, match := range sqlDocWrite.FindAllStringSubmatchIndex(body, -1) {
			if tables[strings.ToLower(body[match[2]:match[3]])] {
				writes++
				if label == nil {
					report(open+1, start+1+strings.Count(body[:match[0]], "\n"))
				}
				break
			}
		}
		marker = ""
	}
	return blocks, writes
}

func TestDocsDoNotTeachWriteScanner(t *testing.T) {
	tables := map[string]bool{"workflow_instances": true, "event_history": true, "members": true}
	fence := func(body string) string { return "~~~sql\n" + body + "\n~~~\n" }
	write := "UPDATE workflow_instances"
	read := "SELECT * FROM workflow_instances"
	for _, tc := range []struct {
		name, src          string
		writes, open, line int
	}{
		{"update", fence(write), 1, 1, 2},
		{"illustration", fence("-- ILLUSTRATION: engine statement\n" + write), 1, 0, 0},
		{"direct", fence("-- DIRECT DATABASE CHANGE: bypasses the engine\n" + write), 1, 0, 0},
		{"plugin table", fence("INSERT INTO oauth_config"), 0, 0, 0},
		{"select", fence(read), 0, 0, 0},
		{"late marker", fence(write + "\n-- ILLUSTRATION:"), 1, 1, 2},
		{"qualified", fence("DELETE FROM dbo.workflow_instances"), 1, 1, 2},
		{"quoted", fence("DELETE FROM [dbo].[workflow_instances]"), 1, 1, 2},
		{"lowercase", fence("update workflow_instances"), 1, 1, 2},
		{"multiline", fence("UPDATE\nworkflow_instances"), 1, 1, 2},
		{"inline", "`" + write + "`", 0, 0, 0},
		{"adjacent", fence("-- ILLUSTRATION:\n"+write) + fence(write+"\n"+write), 2, 5, 6},
		{"blank", fence("\n-- ILLUSTRATION:\n" + write), 1, 0, 0},
		{"generic name", fence("UPDATE members"), 1, 1, 2},
		{"only", fence("DELETE FROM ONLY event_history"), 1, 1, 2},
		{"marker stripped", fence("-- DIRECT DATABASE CHANGE: " + write + "\n" + read), 0, 0, 0},
		{"continuation stripped", fence("-- DIRECT DATABASE CHANGE:\n-- " + write + "\n" + read), 0, 0, 0},
		{"unlabelled comment", fence("# DELETE FROM event_history"), 1, 1, 2},
		{"word boundary", fence("ROWUPDATE workflow_instances"), 0, 0, 0},
		{"mixed fences", fence("```\n" + write), 1, 1, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			_, writes := scanSQLDoc(tc.src, tables, func(open, line int) {
				count++
				if open != tc.open || line != tc.line {
					t.Errorf("reported (%d, %d), want (%d, %d)", open, line, tc.open, tc.line)
				}
			})
			wantCount := 0
			if tc.open != 0 {
				wantCount = 1
			}
			if writes != tc.writes || count != wantCount {
				t.Errorf("got %d candidates and %d findings, want %d and %d", writes, count, tc.writes, wantCount)
			}
		})
	}
}

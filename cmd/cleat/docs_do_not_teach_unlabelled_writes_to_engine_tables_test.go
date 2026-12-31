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

// TestDocsDoNotTeachUnlabelledWritesToEngineTables checks fenced and indented
// DML in tracked markdown. Contributor docs, improvement plans, reviews, changelogs
// and closed records are excluded. The matcher looks for the table adjacent
// to the write keyword, including schema-qualified names. Generic names like
// members can collide with other schemas; label or reword those examples.
func TestDocsDoNotTeachUnlabelledWritesToEngineTables(t *testing.T) {
	root := repoRootFor(t)
	tables := sqlDocEngineTables(t, root)
	var docs, fences, indented, writes int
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
		fenced, indent, candidates := scanSQLDoc(string(src), tables, func(open, line int) {
			t.Errorf("%s:%d: unlabelled engine-table write at line %d; add ILLUSTRATION: or DIRECT DATABASE CHANGE: as the first non-blank line", rel, open, line)
		})
		fences += fenced
		indented += indent
		writes += candidates
	}
	t.Logf("documents scanned: %d; fenced blocks seen: %d; indented blocks seen: %d; blocks carrying an engine-table write seen: %d", docs, fences, indented, writes)
	if docs < 150 || fences < 400 || indented < 1 || writes < 10 {
		t.Fatal("SQL documentation check scanned fewer documents, fences, indented blocks or candidate writes than expected")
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

// sqlDocListItem is a CommonMark list-item marker: up to three spaces, a bullet
// or a number with a delimiter, then whitespace.
var sqlDocListItem = regexp.MustCompile(`^\s{0,3}(?:[-*+]|\d{1,9}[.)])(?:\s|$)`)

// sqlDocListItemAny is sqlDocListItem without the three-space limit, with the
// marker and the whitespace after it captured. It is applied only in list
// context, where a nested item may be indented further than three spaces. As
// in sqlDocListItem the marker must be followed by whitespace or the end of the
// line: a column-0 line such as `---`, `**bold**` or `1.5 is` is not an item
// and must end the list.
var sqlDocListItemAny = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])(\s+|$)`)

// sqlDocWidth is a line's leading whitespace in columns, a tab advancing to the
// next multiple of four.
func sqlDocWidth(line string) int {
	width := 0
	for _, r := range line {
		switch r {
		case ' ':
			width++
		case '\t':
			width += 4 - width%4
		default:
			return width
		}
	}
	return width
}

// sqlDocContentColumn is the column where a list item's text starts: after the
// marker and one to four spaces, or one space when five or more follow or the
// line ends at the marker.
func sqlDocContentColumn(line string) int {
	m := sqlDocListItemAny.FindStringSubmatch(line)
	if m == nil {
		return 0
	}
	gap := len(m[3])
	if gap == 0 || gap > 4 || strings.TrimSpace(line[len(m[0]):]) == "" {
		gap = 1
	}
	return sqlDocWidth(m[1]) + len(m[2]) + gap
}

// scanSQLDoc counts candidate blocks before suppressing labelled findings.
// Each block reports at most one finding, at the first matching statement.
//
// A block is either FENCED (``` or ~~~) or an INDENTED code block (cleat#4985:
// the sweeper DELETEs in docs/benchmarks/change-feed-sweeper-scan.md sat in one
// and were invisible to a fenced-only scan). An indented block is a line of four
// spaces or a tab, outside any fence, that follows a blank line or the start of
// the file and is not in list context; it runs while lines are indented or
// blank. Its label is the block's first non-blank line, exactly as for a fence.
//
// List context begins at a list-item line and persists across blank, indented
// and space-led lines. It ends at a non-blank line at column 0 that is not a
// list item, or at a fence at column 0. In list context a line indented four
// columns or more past the text of the most recent list item, after a blank
// line, is a code block inside that item (CommonMark); a line indented less is
// continuation prose, not code: a recogniser that treated every indented line
// as code flagged prose at docs/design/tenant-provisioning-api.md.
//
// HOLES, stated rather than closed. The list item the threshold is measured
// from is the most recent one, not the one a line belongs to after a nested list
// ends, so a block under an outer item that follows a nested item is missed
// unless it also clears the nested item's threshold (a false negative, never a
// false positive). A fence prefixed by a blockquote marker
// (`> ` + ```sql) is not recognised; no tracked document carries a write in one
// (cleat#4982 review). A four-space block directly after a closing fence, with no
// blank line, is a CommonMark code block this does not start (it requires the
// blank line); no tracked document has one. Both are false negatives, never
// false positives.
func scanSQLDoc(src string, tables map[string]bool, report func(open, line int)) (fenced, indented, writes int) {
	lines := strings.Split(src, "\n")

	// analyse checks one block's body lines[first:end]; open is the 0-based line
	// the report names as the block's start.
	analyse := func(open, first, end int) {
		start := first
		for start < end && strings.TrimSpace(lines[start]) == "" {
			start++
		}
		// Either marker accepts any of the three comment prefixes.
		var label []string
		if start < end {
			label = sqlDocLabel.FindStringSubmatch(strings.TrimSpace(lines[start]))
		}
		if label != nil {
			start++
			for start < end && strings.HasPrefix(strings.TrimSpace(lines[start]), label[1]) {
				start++
			}
		}
		body := strings.Join(lines[start:end], "\n")
		for _, match := range sqlDocWrite.FindAllStringSubmatchIndex(body, -1) {
			if tables[strings.ToLower(body[match[2]:match[3]])] {
				writes++
				if label == nil {
					report(open+1, start+1+strings.Count(body[:match[0]], "\n"))
				}
				break
			}
		}
	}

	var marker string
	var open int
	inList := false
	listCol := 0      // the content column of the most recent list item
	prevBlank := true // the start of the file counts as a blank line
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		if marker != "" {
			if strings.HasPrefix(trimmed, marker) && strings.Trim(trimmed, marker[:1]) == "" {
				fenced++
				analyse(open, open+1, i)
				marker = ""
				prevBlank = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			open = i
			n := len(trimmed) - len(strings.TrimLeft(trimmed, trimmed[:1]))
			marker = trimmed[:n]
			if line == trimmed {
				inList = false
			}
			continue
		}
		// A line indented four columns past the text of the most recent list item
		// is that item's code block when a blank line precedes it; it is not
		// read as a nested list item.
		codeFrom := 4
		if inList {
			codeFrom = listCol + 4
		}
		switch {
		case trimmed == "":
			prevBlank = true
			continue
		case prevBlank && sqlDocWidth(line) >= codeFrom:
			// a code block line, handled below
		case sqlDocListItem.MatchString(line) || (inList && sqlDocListItemAny.MatchString(line)):
			inList = true
			listCol = sqlDocContentColumn(line)
		case line[0] != ' ' && line[0] != '\t':
			inList = false
		}
		if prevBlank && sqlDocWidth(line) >= codeFrom {
			end := i + 1
			last := i
			for end < len(lines) && (strings.TrimSpace(lines[end]) == "" || sqlDocWidth(lines[end]) >= codeFrom) {
				if strings.TrimSpace(lines[end]) != "" {
					last = end
				}
				end++
			}
			indented++
			analyse(i, i, last+1)
			i = end - 1
			prevBlank = true
			continue
		}
		prevBlank = false
	}
	return fenced, indented, writes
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
		// Indented code blocks (cleat#4985). Line numbers are 1-based.
		{"indented write", "text\n\n    " + write + "\n", 1, 3, 3},
		{"indented tab", "text\n\n\t" + write + "\n", 1, 3, 3},
		{"indented labelled", "text\n\n    -- ILLUSTRATION: quoted\n    " + write + "\n", 1, 0, 0},
		{"indented read", "text\n\n    " + read + "\n", 0, 0, 0},
		{"directly after a paragraph line", "text\n    " + write + "\n", 0, 0, 0},
		{"list continuation", "- item\n\n    " + write + "\n", 0, 0, 0},
		{"numbered list continuation prose", "1. item\n\n   more\n\n      " + write + "\n", 0, 0, 0},
		// Four columns past a list item's text is a code block inside the item.
		{"numbered list code block", "1. item\n\n   more\n\n       " + write + "\n", 1, 5, 5},
		{"bullet list code block", "- item\n\n      " + write + "\n", 1, 3, 3},
		{"bullet list code block, labelled", "- item\n\n      -- ILLUSTRATION: quoted\n      " + write + "\n", 1, 0, 0},
		{"list code block directly after prose", "- item\n      " + write + "\n", 0, 0, 0},
		{"nested list item is not code", "- item\n\n    - nested\n\n        " + write + "\n", 0, 0, 0},
		{"nested list code block", "- item\n\n    - nested\n\n          " + write + "\n", 1, 5, 5},
		{"list code block read", "- item\n\n      " + read + "\n", 0, 0, 0},
		// A marker with no whitespace after it is not a list item, so it must not
		// keep list context alive: the block below is a plain indented code block.
		{"thematic break ends the list", "- item\n\n---\n\n    " + write + "\n", 1, 5, 5},
		{"bold at column 0 ends the list", "- item\n\n**note**\n\n    " + write + "\n", 1, 5, 5},
		{"decimal at column 0 ends the list", "- item\n\n1.5 is the limit\n\n    " + write + "\n", 1, 5, 5},
		{"bare marker is still an item", "-\n\n      " + write + "\n", 1, 3, 3},
		{"list ended by a heading", "- item\n\n## H\n\n    " + write + "\n", 1, 5, 5},
		{"inside a fence", fence("    " + write), 1, 1, 2},
		{"one finding per block", "text\n\n    " + write + "\n    DELETE FROM event_history\n", 1, 3, 3},
		{"two blocks split by prose", "a\n\n    -- ILLUSTRATION: x\n    " + write + "\n\nprose\n\n    DELETE FROM event_history\n", 2, 8, 8},
		{"sweeper mirror: blank-separated statements are one block", "The sweep runs:\n\n    DELETE FROM workflow_instances\n    WHERE id IN (SELECT id FROM doomed);\n\n    DELETE FROM event_history;\n", 1, 3, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			_, _, writes := scanSQLDoc(tc.src, tables, func(open, line int) {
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

// TestDocsDoNotTeachWriteScannerCountsBlocks pins the two block counts apart: a
// fence is counted as a fence and never again as an indented block, and an
// indented block is counted once however many lines it has.
func TestDocsDoNotTeachWriteScannerCountsBlocks(t *testing.T) {
	tables := map[string]bool{"workflow_instances": true}
	src := "text\n\n~~~sql\n    SELECT 1\n~~~\n\n    SELECT 1\n\n    SELECT 2\n\nprose\n\n    SELECT 3\n"
	fenced, indented, _ := scanSQLDoc(src, tables, func(int, int) {})
	if fenced != 1 || indented != 2 {
		t.Errorf("counted %d fenced and %d indented blocks, want 1 and 2 (one fence; one indented block with a blank line inside; one after prose)", fenced, indented)
	}
}

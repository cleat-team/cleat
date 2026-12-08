package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

// docs/reference/worker-config.md ends with a table of EVERY flag cleat-worker
// registers, between two markers, generated from flag.VisitAll (cleat#4176).
//
// The handwritten '### --flag' sections above it are checked in one direction
// only by TestEveryDocumentedFlagDefaultMatchesTheCode: it compares the Default
// cell of each section that exists and says nothing about a flag that has none.
// This file closes the other direction. A flag with no row in the generated
// table fails TestEveryRegisteredFlagHasARowInTheGeneratedTable by name, and a
// table that differs from what the flags would render fails
// TestTheWorkerConfigFlagTableIsCurrent.
//
// Regenerate with scripts/gen-worker-config-table.sh. That runs this package's
// test with CLEAT_WRITE_WORKER_CONFIG_TABLE=1, which splices the block instead
// of comparing it. The generator is a test because the flags are package-level
// variables in package main: only code compiled into this package can see them.
//
// Always run with -count=1. The doc is read through "..", outside the package
// directory, and go test does not notice an edit to a file there: a cached
// "ok" can be reporting an older doc. CI passes -count=1 already.

const (
	flagTableBegin = "<!-- BEGIN GENERATED FLAG TABLE: scripts/gen-worker-config-table.sh writes this block from flag.VisitAll; do not edit by hand -->"
	flagTableEnd   = "<!-- END GENERATED FLAG TABLE -->"
	flagTableEnv   = "CLEAT_WRITE_WORKER_CONFIG_TABLE"
	// flagTableFloor is a scanner control: a renderer that drops flags must fail.
	// 155 flags were registered on 2026-12-08; re-derive with the table's own row count.
	flagTableFloor = 140
)

const flagTableHeader = "| Flag | Type | Default | Usage |"

// workerFlagList returns fs's flags in flag.VisitAll order (lexicographic),
// without the test binary's own "test.*" flags.
func workerFlagList(fs *flag.FlagSet) []*flag.Flag {
	var out []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) {
		if !strings.HasPrefix(f.Name, "test.") {
			out = append(out, f)
		}
	})
	return out
}

// flagTypeName names the flag's type in the vocabulary the handwritten tables
// use. An unknown type is an error, never a placeholder: a column that can
// silently read "value" documents nothing.
func flagTypeName(f *flag.Flag) (string, error) {
	g, ok := f.Value.(flag.Getter)
	if !ok {
		return "", fmt.Errorf("--%s: value of Go type %T is not a flag.Getter, so its type cannot be named", f.Name, f.Value)
	}
	switch g.Get().(type) {
	case time.Duration:
		return "duration", nil
	case int:
		return "int", nil
	case int64:
		return "int64", nil
	case uint:
		return "uint", nil
	case uint64:
		return "uint64", nil
	case float64:
		return "float", nil
	case bool:
		return "bool", nil
	case string:
		return "string", nil
	}
	return "", fmt.Errorf("--%s: no type name for Go type %T", f.Name, g.Get())
}

// flagDefaultCell quotes string defaults as the handwritten tables do ("" and
// "postgres") and leaves every other default bare, in one code span.
func flagDefaultCell(f *flag.Flag, typ string) (string, error) {
	if strings.ContainsAny(f.DefValue, "`\n\r") {
		return "", fmt.Errorf("--%s: default %q contains a backtick or newline and cannot be one code span", f.Name, f.DefValue)
	}
	v := strings.ReplaceAll(f.DefValue, "|", `\|`)
	if typ == "string" {
		v = `"` + v + `"`
	}
	return "`" + v + "`", nil
}

// escapeUsageCell makes a usage string one GFM table cell. It does not use
// flag.UnquoteUsage, which strips the first backquoted word: that is help-text
// syntax and would change what the table says.
func escapeUsageCell(usage string) string {
	s := strings.Join(strings.Fields(usage), " ")
	odd := strings.Count(s, "`")%2 == 1
	var b strings.Builder
	inCode := false
	for _, r := range s {
		switch {
		case r == '`' && odd:
			b.WriteString("\\`")
		case r == '`':
			inCode = !inCode
			b.WriteRune(r)
		case r == '|':
			b.WriteString(`\|`)
		case (r == '<' || r == '>') && !inCode:
			if r == '<' {
				b.WriteString("&lt;")
			} else {
				b.WriteString("&gt;")
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// renderFlagTable returns the whole block, markers included, with no trailing newline.
func renderFlagTable(fs *flag.FlagSet) (string, error) {
	var b strings.Builder
	b.WriteString(flagTableBegin + "\n")
	b.WriteString("## Every flag (generated)\n\n")
	b.WriteString("This table is generated from the flags `cleat-worker` registers. Edit the flag's usage string in\n")
	b.WriteString("`cmd/cleat-worker/config.go` and run `scripts/gen-worker-config-table.sh`; do not edit the table.\n")
	b.WriteString("The sections above carry the full description of each flag that has one.\n\n")
	b.WriteString(flagTableHeader + "\n")
	b.WriteString("|------|------|---------|-------|\n")
	for _, f := range workerFlagList(fs) {
		typ, err := flagTypeName(f)
		if err != nil {
			return "", err
		}
		def, err := flagDefaultCell(f, typ)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "| `--%s` | %s | %s | %s |\n", f.Name, typ, def, escapeUsageCell(f.Usage))
	}
	b.WriteString(flagTableEnd)
	return b.String(), nil
}

// markerSpan locates the block in doc. found is false only when neither marker is present.
func markerSpan(doc string) (start, end int, found bool, err error) {
	nb, ne := strings.Count(doc, flagTableBegin), strings.Count(doc, flagTableEnd)
	if nb == 0 && ne == 0 {
		return 0, 0, false, nil
	}
	if nb != 1 || ne != 1 {
		return 0, 0, false, fmt.Errorf("the generated flag table needs exactly one BEGIN and one END marker; found %d BEGIN and %d END", nb, ne)
	}
	start, end = strings.Index(doc, flagTableBegin), strings.Index(doc, flagTableEnd)
	if end < start {
		return 0, 0, false, fmt.Errorf("the END marker comes before the BEGIN marker")
	}
	return start, end + len(flagTableEnd), true, nil
}

// spliceFlagTable replaces the block in doc, or appends it when doc has neither marker.
func spliceFlagTable(doc, block string) (string, error) {
	start, end, found, err := markerSpan(doc)
	if err != nil {
		return "", err
	}
	if !found {
		return strings.TrimRight(doc, "\n") + "\n\n" + block + "\n", nil
	}
	return doc[:start] + block + doc[end:], nil
}

// extractFlagTable returns the committed block, BEGIN..END inclusive.
func extractFlagTable(doc string) (string, error) {
	start, end, found, err := markerSpan(doc)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("no generated flag table: neither marker is present (run scripts/gen-worker-config-table.sh)")
	}
	return doc[start:end], nil
}

// splitTableCells splits one table row on '|' that is not escaped as '\|'.
func splitTableCells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimPrefix(row, "|")
	var cells []string
	var cur strings.Builder
	for i := 0; i < len(row); i++ {
		if row[i] == '\\' && i+1 < len(row) && row[i+1] == '|' {
			cur.WriteString(`\|`)
			i++
			continue
		}
		if row[i] == '|' {
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(row[i])
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		cells = append(cells, s)
	}
	return cells
}

// flagTableRows maps each flag name in the block to its full row line.
func flagTableRows(block string) (map[string]string, error) {
	rows := map[string]string{}
	for _, line := range strings.Split(block, "\n") {
		if !strings.HasPrefix(line, "| `--") {
			continue
		}
		cells := splitTableCells(line)
		if len(cells) != 4 {
			return nil, fmt.Errorf("row has %d cells, want 4: %s", len(cells), line)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(cells[0], "`--"), "`")
		if _, dup := rows[name]; dup {
			return nil, fmt.Errorf("--%s has two rows", name)
		}
		rows[name] = line
	}
	return rows, nil
}

// diffFlagTable explains why committed differs from want, naming flags.
func diffFlagTable(committed, want string) []string {
	if committed == want {
		return nil
	}
	have, err := flagTableRows(committed)
	if err != nil {
		return []string{"committed table: " + err.Error()}
	}
	wantRows, err := flagTableRows(want)
	if err != nil {
		return []string{"generated table: " + err.Error()}
	}
	var out []string
	for _, n := range sortedRowNames(wantRows) {
		h, ok := have[n]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("--%s is registered but has no row in the generated table", n))
		case h != wantRows[n]:
			out = append(out, fmt.Sprintf("--%s: row differs:\n    committed: %s\n    generated: %s", n, h, wantRows[n]))
		}
	}
	for _, n := range sortedRowNames(have) {
		if _, ok := wantRows[n]; !ok {
			out = append(out, fmt.Sprintf("--%s has a row but no such flag is registered", n))
		}
	}
	if len(out) == 0 {
		out = append(out, "every row agrees but the block's heading, intro or marker text differs")
	}
	return out
}

func sortedRowNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestTheWorkerConfigFlagTableIsCurrent(t *testing.T) {
	want, err := renderFlagTable(flag.CommandLine)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	flags := workerFlagList(flag.CommandLine)
	if flag.CommandLine.Lookup("max-quota-events") == nil {
		t.Fatal("cleat-worker's flags are not registered on flag.CommandLine, so the code side of this check is empty")
	}
	if len(flags) < flagTableFloor {
		t.Fatalf("rendered %d flags, floor is %d -- a renderer that drops flags agrees with a table that omits them", len(flags), flagTableFloor)
	}

	src, err := os.ReadFile(workerConfigDoc)
	if err != nil {
		t.Fatalf("read %s: %v", workerConfigDoc, err)
	}

	if os.Getenv(flagTableEnv) == "1" {
		spliced, err := spliceFlagTable(string(src), want)
		if err != nil {
			t.Fatalf("splice: %v", err)
		}
		if spliced != string(src) {
			if err := os.WriteFile(workerConfigDoc, []byte(spliced), 0o644); err != nil {
				t.Fatalf("write %s: %v", workerConfigDoc, err)
			}
			t.Logf("rewrote the generated flag table in %s (%d flags)", workerConfigDoc, len(flags))
		} else {
			t.Logf("the generated flag table in %s is already current (%d flags)", workerConfigDoc, len(flags))
		}
		// Self-verify: what was written must now pass the check.
		after, err := os.ReadFile(workerConfigDoc)
		if err != nil {
			t.Fatal(err)
		}
		got, err := extractFlagTable(string(after))
		if err != nil || got != want {
			t.Fatalf("after writing, the committed block does not equal the render (err=%v)", err)
		}
		return
	}

	got, err := extractFlagTable(string(src))
	if err != nil {
		t.Fatalf("%s: %v", workerConfigDoc, err)
	}
	if diff := diffFlagTable(got, want); len(diff) > 0 {
		t.Fatalf("the generated flag table in %s is stale:\n  %s\n\nregenerate: scripts/gen-worker-config-table.sh (needs make wasmtime-archive)",
			workerConfigDoc, strings.Join(diff, "\n  "))
	}
	t.Logf("%d flags have a row in the generated table", len(flags))
}

// TestEveryRegisteredFlagHasARowInTheGeneratedTable states the requirement
// directly: the gap TestEveryDocumentedFlagDefaultMatchesTheCode leaves is a
// flag with no row, and this names it.
func TestEveryRegisteredFlagHasARowInTheGeneratedTable(t *testing.T) {
	src, err := os.ReadFile(workerConfigDoc)
	if err != nil {
		t.Fatal(err)
	}
	block, err := extractFlagTable(string(src))
	if err != nil {
		t.Fatalf("%s: %v", workerConfigDoc, err)
	}
	rows, err := flagTableRows(block)
	if err != nil {
		t.Fatal(err)
	}
	flags := workerFlagList(flag.CommandLine)
	if len(flags) < flagTableFloor {
		t.Fatalf("saw %d registered flags, floor is %d", len(flags), flagTableFloor)
	}
	var missing []string
	for _, f := range flags {
		if _, ok := rows[f.Name]; !ok {
			missing = append(missing, fmt.Sprintf("--%s is registered but has no row in the generated table", f.Name))
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%s\nregenerate: scripts/gen-worker-config-table.sh", strings.Join(missing, "\n"))
	}
}

func TestTheFlagTableRenderIsDeterministic(t *testing.T) {
	a, err := renderFlagTable(flag.CommandLine)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := renderFlagTable(flag.CommandLine)
	if a != b {
		t.Fatal("two renders of the same flags differ")
	}
	bare := "# title\n\nprose\n"
	once, err := spliceFlagTable(bare, a)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := spliceFlagTable(once, a)
	if err != nil {
		t.Fatal(err)
	}
	if once != twice {
		t.Fatal("splicing the same block twice changed the document")
	}
	if strings.Count(twice, flagTableBegin) != 1 {
		t.Fatal("splicing twice left more than one block")
	}
	if !strings.HasPrefix(once, bare+"\n"+flagTableBegin) {
		t.Fatal("the bootstrap splice must keep the prose byte-identical and put one blank line before BEGIN")
	}
}

func scratchFlags() *flag.FlagSet {
	fs := flag.NewFlagSet("scratch", flag.ContinueOnError)
	fs.Int("max-quota-events", 50000, "bound on events")
	fs.Duration("compaction-interval", 5*time.Minute, "how often")
	return fs
}

func TestTheFlagTableCheckReportsAStaleDefault(t *testing.T) {
	want, err := renderFlagTable(scratchFlags())
	if err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(want, "`50000`", "`5000`", 1)
	if stale == want {
		t.Fatal("mutation did not apply")
	}
	diff := diffFlagTable(stale, want)
	if len(diff) != 1 || !strings.Contains(diff[0], "--max-quota-events: row differs") {
		t.Fatalf("got %q, want exactly one finding naming --max-quota-events: row differs", diff)
	}
	if d := diffFlagTable(want, want); d != nil {
		t.Fatalf("identical tables reported %q", d)
	}
}

func TestTheFlagTableCheckReportsAFlagWithNoRow(t *testing.T) {
	fs := scratchFlags()
	before, _ := renderFlagTable(fs)
	fs.String("zz-new", "", "x")
	after, _ := renderFlagTable(fs)
	diff := diffFlagTable(before, after)
	if len(diff) != 1 || !strings.Contains(diff[0], "--zz-new is registered but has no row") {
		t.Fatalf("got %q", diff)
	}
	diff = diffFlagTable(after, before)
	if len(diff) != 1 || !strings.Contains(diff[0], "--zz-new has a row but no such flag is registered") {
		t.Fatalf("got %q", diff)
	}
	edited := strings.Replace(before, "## Every flag (generated)", "## Edited", 1)
	if d := diffFlagTable(edited, before); len(d) != 1 || !strings.Contains(d[0], "heading, intro or marker text differs") {
		t.Fatalf("got %q", d)
	}
}

func TestTheUsageCellEscapesWhatWouldBreakTheTable(t *testing.T) {
	usages := map[string]string{
		"pipe outside code":  "a | b",
		"angle brackets":     "serve <tenant> only",
		"odd backticks":      "use `x | y and `z",
		"pipe inside code":   "set `a|b` to c",
		"newline and spaces": "one\n   two\t three",
	}
	for _, n := range []string{"tenant-resolver", "services-file", "max-priority-magnitude"} {
		f := flag.CommandLine.Lookup(n)
		if f == nil {
			t.Fatalf("--%s is not registered", n)
		}
		usages["real --"+n] = f.Usage
	}
	for name, u := range usages {
		t.Run(name, func(t *testing.T) {
			cell := escapeUsageCell(u)
			if strings.Contains(cell, "\n") {
				t.Fatalf("cell has a newline: %q", cell)
			}
			row := "| `--x` | string | `\"\"` | " + cell + " |"
			if cells := splitTableCells(row); len(cells) != 4 {
				t.Fatalf("row split into %d cells, want 4: %q", len(cells), row)
			}
		})
	}
	if got := escapeUsageCell("serve <t>"); got != "serve &lt;t&gt;" {
		t.Errorf("got %q", got)
	}
	if got := escapeUsageCell("a `<b>` c"); got != "a `<b>` c" {
		t.Errorf("angle brackets inside a code span must stay literal, got %q", got)
	}
}

func TestTheSpliceRefusesBrokenMarkers(t *testing.T) {
	blk := flagTableBegin + "\nx\n" + flagTableEnd
	cases := map[string]struct{ doc, want string }{
		"begin only":      {"a\n" + flagTableBegin + "\n", "1 BEGIN and 0 END"},
		"end only":        {"a\n" + flagTableEnd + "\n", "0 BEGIN and 1 END"},
		"end before":      {flagTableEnd + "\n" + flagTableBegin, "END marker comes before"},
		"duplicate begin": {blk + "\n" + flagTableBegin + "\n", "2 BEGIN and 1 END"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := spliceFlagTable(c.doc, blk)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want an error containing %q", err, c.want)
			}
			if _, err := extractFlagTable(c.doc); err == nil {
				t.Fatal("extract accepted broken markers")
			}
		})
	}
}

func TestAnUnknownFlagTypeIsRefusedNotRendered(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.Func("a-func", "u", func(string) error { return nil })
	if _, err := renderFlagTable(fs); err == nil || !strings.Contains(err.Error(), "--a-func") {
		t.Fatalf("flag.Func: got %v, want an error naming --a-func", err)
	}
	fs = flag.NewFlagSet("x", flag.ContinueOnError)
	fs.Var(&oddValue{}, "odd", "u")
	if _, err := renderFlagTable(fs); err == nil || !strings.Contains(err.Error(), "--odd") {
		t.Fatalf("custom Getter: got %v, want an error naming --odd", err)
	}
}

type oddValue struct{}

func (*oddValue) String() string   { return "" }
func (*oddValue) Set(string) error { return nil }
func (*oddValue) Get() any         { return []string{} }

// The python guard runs in Lint without Go, so it carries its own copy of the
// markers. They must not drift from the ones that write the block.
func TestThePythonGuardUsesTheSameMarkers(t *testing.T) {
	src, err := os.ReadFile("../../scripts/check-worker-config-table.py")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{flagTableBegin, flagTableEnd, flagTableHeader} {
		if !strings.Contains(string(src), m) {
			t.Errorf("scripts/check-worker-config-table.py does not contain %q", m)
		}
	}
}

func TestTheDocParserIgnoresTheGeneratedTable(t *testing.T) {
	src := "### --alpha\n\nno table here\n\n" + flagTableBegin + "\n## Every flag (generated)\n\n### --delta\n\n" +
		flagTableHeader + "\n|---|---|---|---|\n| `--beta` | int | `7` | u |\n" + flagTableEnd + "\n"
	if got := parseDocumentedDefaults(src); len(got) != 0 {
		t.Fatalf("parsed %d sections from a doc whose only table is generated, want 0: %+v", len(got), got)
	}
	real, err := os.ReadFile(workerConfigDoc)
	if err != nil {
		t.Fatal(err)
	}
	n := len(parseDocumentedDefaults(string(real)))
	if n < documentedFloor {
		t.Fatalf("parsed %d hand sections from the real doc", n)
	}
	t.Logf("%d hand sections parsed from the real doc", n)
}

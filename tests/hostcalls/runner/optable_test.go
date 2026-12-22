//go:build cgo

package runner

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestOpTableMatchesTheSurface(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	surface, err := LoadSurface(context.Background(), root)
	if err != nil {
		if _, lookErr := exec.LookPath("python3"); lookErr != nil && !toolchainRequired("python") {
			t.Skip("python3 is not installed: the surface check imports scripts/sdk-host-call-coverage.py")
		}
		t.Fatal(err)
	}
	assertViolations(t, CheckOpTable(OpTable, surface))
	// Known positives, so a check that never looks cannot read clean.
	cases := []struct {
		name  string
		table map[string][]OpRow
		want  string
	}{
		{"a typo", map[string][]OpRow{"go": {{Op: "call", Method: "DurableCal"}}}, "method DurableCal (go, op call) is not in the surface scripts/sdk-host-call-coverage.py computes"},
		{"composite without the declaration", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffectRecorded"}}},
			"method SideEffectRecorded (go, op side_effect_recorded) is not in the surface; it is in COMPOSITE_ONLY_ADAPTER_FIELDS: declare composite-only"},
		{"composite typo", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffect", CompositeOnly: "SideEffectRecordd", Reason: "the lookup SideEffect makes first"}}},
			"SideEffectRecordd (go, op side_effect_recorded) is not in COMPOSITE_ONLY_ADAPTER_FIELDS"},
		{"composite on another SDK", map[string][]OpRow{"python": {{Op: "side_effect_recorded", Method: "side_effect", CompositeOnly: "SideEffectRecorded", Reason: "the lookup SideEffect makes first"}}},
			"composite-only applies only to an SDK whose surface subtracts that set (go), not python"},
		{"composite without a reason", map[string][]OpRow{"go": {{Op: "side_effect_recorded", Method: "SideEffect", CompositeOnly: "SideEffectRecorded"}}},
			"needs a reason of at least 16 characters"},
		{"an SDK the script does not measure", map[string][]OpRow{"typescript": {{Op: "call", Method: "call"}}}, "n/a: typescript is not measured by scripts/sdk-host-call-coverage.py"},
		{"a python typo", map[string][]OpRow{"python": {{Op: "call", Method: "Call"}}}, "method Call (python, op call) is not in the surface scripts/sdk-host-call-coverage.py computes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { assertViolations(t, CheckOpTable(c.table, surface), c.want) })
	}
}

// TestOpTableRowsAreTheGuestsArms: every op the table lists has an arm in the guest and every NoArm op has none, and each op is in the call table.
func TestOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + GoGuestPath + "/workflow.go")
	if err != nil {
		t.Fatal(err)
	}
	arms := string(src)
	for _, row := range OpTable["go"] {
		if !strings.Contains(arms, `"`+row.Op+`"`) || !strings.Contains(arms, "h."+row.Method+"(") {
			t.Errorf("op %s has no arm calling h.%s in the guest", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["go"] {
		if strings.Contains(arms, "case \""+op+"\"") || strings.Contains(arms, ", \""+op+"\"") {
			t.Errorf("op %s must have no arm in the Go guest (section 3.4), and the guest has one", op)
		}
	}
	rows := OpTable["go"]
	if !slices.ContainsFunc(rows, func(r OpRow) bool { return r.CompositeOnly == "SideEffectRecorded" }) {
		t.Error("side_effect_recorded must be declared composite-only")
	}
}

// TestPythonOpTableRowsAreTheGuestsArms: every python op the table lists has a dispatch arm in the python
// guest, and that arm calls the table's method with an `h.<method>(` call -- the same pattern
// scripts/sdk-host-call-coverage.py reads for Python. A row with no arm, or an arm calling another method, is a
// table that describes a guest nobody wrote.
//
// The op must be matched in the dispatch comparison (`if op == "x"` or `if op in ("x", "y")`), not anywhere in
// the file: the module docstring and the comments name every op, so a whole-file search could be satisfied by a
// sentence describing an arm rather than the arm itself.
func TestPythonOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + PythonGuestPath + "/workflow.py")
	if err != nil {
		t.Fatal(err)
	}
	arms := pythonArms(string(src))
	for _, row := range OpTable["python"] {
		body, ok := arms[row.Op]
		if !ok {
			t.Errorf("op %s has no dispatch arm in the python guest", row.Op)
			continue
		}
		if !strings.Contains(body, "h."+row.Method+"(") {
			t.Errorf("op %s's arm does not call h.%s", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["python"] {
		if _, ok := arms[op]; ok {
			t.Errorf("op %s must have no arm in the python guest (section 3.4), and the guest has one", op)
		}
	}
}

// TestPythonArmsScopesTheLastArm: the last `if op` arm ends at the end of its function, not at EOF, so a
// call in a later top-level function cannot satisfy the last arm's method check (round-2 review finding:
// the `defer` arm ran through _ok, _ok_document, _raised and run).
func TestPythonArmsScopesTheLastArm(t *testing.T) {
	src := "def _dispatch(h, op):\n" +
		"    if op == \"first\":\n" +
		"        return _ok(h.first())\n" +
		"    if op == \"last\":\n" +
		"        return _ok(h.last())\n" +
		"    return {\"kind\": \"unsupported\"}\n" +
		"\n" +
		"def _ok(value):\n" +
		"    return h.later()\n"
	arms := pythonArms(src)
	body, ok := arms["last"]
	if !ok || !strings.Contains(body, "h.last(") {
		t.Fatalf("last arm missing or without its call: %q (ok=%v)", body, ok)
	}
	if strings.Contains(body, "h.later(") || strings.Contains(body, "def _ok") {
		t.Errorf("last arm ran past the end of _dispatch into _ok: %q", body)
	}
}

// pythonArms splits the guest's dispatch on its `if op ...` comparisons, mapping each op named in one to the text
// of that arm, with comment-only lines dropped. An arm begins at a line indented inside `_dispatch` that compares
// `op` and ends at the next one, so a method search inside an arm body cannot be satisfied by a call in another
// arm, and dropping comment lines stops a commented-out call from satisfying it either.
func pythonArms(src string) map[string]string {
	const armStart = "    if op " // `if op ==` and `if op in`; `op.strip()` has no space after op and is not an arm
	lines := strings.SplitAfter(src, "\n")
	var (
		arms  = map[string]string{}
		start = -1
		ops   []string
	)
	flush := func(end int) {
		if start < 0 {
			return
		}
		var code strings.Builder
		for _, line := range lines[start:end] {
			if strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			code.WriteString(line)
		}
		for _, op := range ops {
			arms[op] = code.String()
		}
		start, ops = -1, nil
	}
	for i, line := range lines {
		if !strings.HasPrefix(line, armStart) {
			// An arm ends at the end of `_dispatch` too: the first non-blank line that is not
			// indented (the next top-level `def`). Without this the last arm ran to EOF and its
			// body held every later function (the round-2 review's one SHOULD_FIX).
			if start >= 0 && strings.TrimSpace(line) != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
				flush(i)
			}
			continue
		}
		flush(i)
		start = i
		// The op names are the double-quoted strings of the comparison itself.
		rest := line
		for {
			a := strings.IndexByte(rest, '"')
			if a < 0 {
				break
			}
			rest = rest[a+1:]
			b := strings.IndexByte(rest, '"')
			if b < 0 {
				break
			}
			ops = append(ops, rest[:b])
			rest = rest[b+1:]
		}
	}
	flush(len(lines))
	return arms
}

// TestFetchArmIsPythonsAlone (cleat#5166): the `fetch` op is Python's `host_fetch` (the WIT import), not `fetch()`, which routes through
// call("http", "fetch") and is the durable-call row's op; and Go has no fetch row and no arm, so its `core:cleat_fetch` tuples report `unsupported`
// against the `permanent:` record. A Go arm calling a fetch method would dispatch cleat_call, a wrong identity inside the step's brackets.
func TestFetchArmIsPythonsAlone(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(OpTable["python"], OpRow{Op: "fetch", Method: "host_fetch"}) {
		t.Errorf("python's fetch row is not host_fetch: %v", OpTable["python"])
	}
	if slices.ContainsFunc(OpTable["go"], func(r OpRow) bool { return r.Op == "fetch" }) {
		t.Error("go has a fetch row: its Fetch* methods map to cleat_call, so an arm would dispatch the wrong identity")
	}
	src, err := os.ReadFile(root + "/" + GoGuestPath + "/workflow.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), `case "fetch"`) {
		t.Error("the Go guest has a fetch arm")
	}
}

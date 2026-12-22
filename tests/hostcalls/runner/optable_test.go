//go:build cgo

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// TestOpTableRowsAreTheCSharpGuestsArms: every C# op the table lists has a `case "<op>":` arm in the C# guest, and that arm calls the table's method with
// an `h.<Method>(` call -- the pattern scripts/sdk-host-call-coverage.py reads for C#. The two `ContinueAsNew` rows are one method name, so the call's
// arity is what tells them apart: the versioned arm's call carries a top-level comma and the plain one does not, and a table that names the same
// method twice could otherwise be satisfied by one arm calling the 1-argument overload for both.
func TestOpTableRowsAreTheCSharpGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(root, "packages", "cleat-csharp", "conformance", "ConformanceScript*.cs"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no ConformanceScript*.cs in packages/cleat-csharp/conformance (err=%v): the C# guest is not there", err)
	}
	slices.Sort(files)
	var all strings.Builder
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(src)
		all.WriteString("\n")
	}
	arms := csharpArms(all.String())
	for _, row := range OpTable["csharp"] {
		body, ok := arms[row.Op]
		if !ok {
			t.Errorf("op %s has no `case %q:` arm in the C# guest", row.Op, row.Op)
			continue
		}
		if !strings.Contains(body, "h."+row.Method+"(") {
			t.Errorf("op %s's arm does not call h.%s", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["csharp"] {
		if _, ok := arms[op]; ok {
			t.Errorf("op %s must have no arm in the C# guest (section 3.4), and the guest has one", op)
		}
	}
	plain, versioned := arms["continue_as_new"], arms["continue_as_new_versioned"]
	if n := csharpCallArity(plain, "h.ContinueAsNew("); n != 1 {
		t.Errorf("the continue_as_new arm calls h.ContinueAsNew with %d top-level argument(s), want 1 (the plain overload)", n)
	}
	if n := csharpCallArity(versioned, "h.ContinueAsNew("); n != 2 {
		t.Errorf("the continue_as_new_versioned arm calls h.ContinueAsNew with %d top-level argument(s), want 2 (the versioned overload)", n)
	}
}

// TestLastCSharpArmStopsAtSwitchEnd: the last `case` ends at the close of its switch, not at the end of the file, so a call after the switch cannot
// satisfy the last arm's method check (the python arm scanner's round-2 lesson, for C#).
func TestLastCSharpArmStopsAtSwitchEnd(t *testing.T) {
	src := "        switch (op)\n" +
		"        {\n" +
		"            case \"first\":\n" +
		"                return Ok(h.First());\n" +
		"            // case \"commented\": h.Nope();\n" +
		"            case \"last\":\n" +
		"                return Ok(h.Last(1, 2));\n" +
		"        }\n" +
		"        return Later(h.Later());\n"
	arms := csharpArms(src)
	body, ok := arms["last"]
	if !ok || !strings.Contains(body, "h.Last(") {
		t.Fatalf("last arm missing or without its call: %q (ok=%v)", body, ok)
	}
	if strings.Contains(body, "h.Later(") {
		t.Errorf("last arm ran past the end of its switch: %q", body)
	}
	if strings.Contains(arms["first"], "h.Nope(") {
		t.Errorf("a commented-out case's call satisfied the previous arm: %q", arms["first"])
	}
	if n := csharpCallArity(body, "h.Last("); n != 2 {
		t.Errorf("csharpCallArity(h.Last(1, 2)) = %d, want 2", n)
	}
	if n := csharpCallArity("h.F(a(b, c), \"x,y\")", "h.F("); n != 2 {
		t.Errorf("csharpCallArity ignored nesting or a string: got %d, want 2", n)
	}
}

var csharpCaseLabel = regexp.MustCompile(`^\s*case "([A-Za-z0-9_]+)":`)

// csharpArms splits the guest's dispatch switch on its `case "<op>":` labels, mapping each op to the text of its arm with comment-only lines dropped.
// An arm runs to the next label, to `default:`, or to the line that closes the switch (the first line at eight spaces of indent that is a bare `}`),
// so a method search inside an arm cannot be satisfied by a call in another arm, after the switch, or in a comment.
func csharpArms(src string) map[string]string {
	arms := map[string]string{}
	var (
		op   string
		body strings.Builder
	)
	flush := func() {
		if op != "" {
			arms[op] = body.String()
		}
		op = ""
		body.Reset()
	}
	for _, line := range strings.SplitAfter(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if m := csharpCaseLabel.FindStringSubmatch(line); m != nil {
			flush()
			op = m[1]
			continue
		}
		if op == "" {
			continue
		}
		if trimmed == "default:" || strings.TrimRight(line, "\r\n") == "        }" {
			flush()
			continue
		}
		body.WriteString(line)
	}
	flush()
	return arms
}

// csharpCallArity counts the top-level arguments of the first call to prefix (which ends in its open paren) in body, ignoring commas inside nested
// parentheses, brackets, braces and string literals. 0 means no such call.
func csharpCallArity(body, prefix string) int {
	i := strings.Index(body, prefix)
	if i < 0 {
		return 0
	}
	depth, args, inString, seen := 1, 1, false, false
	for _, r := range body[i+len(prefix):] {
		switch {
		case inString:
			if r == '"' {
				inString = false
			}
		case r == '"':
			inString, seen = true, true
		case r == '(' || r == '[' || r == '{':
			depth++
			seen = true
		case r == ')' || r == ']' || r == '}':
			depth--
			if depth == 0 {
				if !seen {
					return 0
				}
				return args
			}
		case r == ',' && depth == 1:
			args++
		case r != ' ' && r != '\n' && r != '\t':
			seen = true
		}
	}
	return 0
}

// TestRustOpTableRowsAreTheGuestsArms: every rust op the table lists has a `"<op>" =>` arm in the guest's `dispatch`, and THAT arm calls the table's method with
// an `h.<method>(` call -- the pattern scripts/sdk-host-call-coverage.py reads for Rust. The arm is scoped, not searched for in the file: the module comment and
// `bracket()` name or call methods too (`h.cleat_log(` is called by both the `log` arm and the bracket helper), so a whole-file search would pass an arm that
// calls nothing.
func TestRustOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + RustGuestPath + "/src/lib.rs")
	if err != nil {
		t.Fatal(err)
	}
	arms := rustArms(string(src))
	if len(arms) == 0 {
		t.Fatal("no `\"<op>\" =>` arm found in the Rust guest's dispatch: the splitter reads nothing, so every row below would pass or fail on an empty map")
	}
	for _, row := range OpTable["rust"] {
		body, ok := arms[row.Op]
		if !ok {
			t.Errorf("op %s has no dispatch arm in the rust guest", row.Op)
			continue
		}
		if !strings.Contains(body, "h."+row.Method+"(") {
			t.Errorf("op %s's arm does not call h.%s", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["rust"] {
		if _, ok := arms[op]; ok {
			t.Errorf("op %s must have no arm in the rust guest (section 3.4), and the guest has one", op)
		}
	}
}

// TestRustArmsScopesTheLastArm: the last arm ends at the end of `dispatch` (or at the `_ =>` arm), not at EOF, so a call in a later function cannot satisfy
// it; and a comment-only line cannot satisfy an arm either. Each rule has its own fixture, because the wildcard rule alone would hide a missing end-of-function
// rule (a fixture whose last arm is followed by `_ =>` never reaches it).
func TestRustArmsScopesTheLastArm(t *testing.T) {
	withWildcard := "fn dispatch(h: &HostCalls) -> Value {\n" +
		"    match op {\n" +
		"        \"first\" => {\n" +
		"            // h.commented(\n" +
		"            ok(h.first())\n" +
		"        }\n" +
		"        \"last\" => ok(h.last()),\n" +
		"        _ => unsupported(),\n" +
		"    }\n" +
		"}\n" +
		"\n" +
		"fn ok() -> Value {\n" +
		"    h.later()\n" +
		"}\n"
	arms := rustArms(withWildcard)
	if body := arms["first"]; !strings.Contains(body, "h.first(") || strings.Contains(body, "h.commented(") {
		t.Errorf("arm first lost its call or read a comment: %q", body)
	}
	if body := arms["last"]; !strings.Contains(body, "h.last(") || strings.Contains(body, "unsupported") || strings.Contains(body, "h.later(") {
		t.Errorf("arm last ran past the `_ =>` arm: %q", body)
	}
	noWildcard := "fn dispatch(h: &HostCalls) -> Value {\n" +
		"    match op {\n" +
		"        \"last\" => {\n" +
		"            ok(h.last())\n" +
		"        }\n" +
		"    }\n" +
		"}\n" +
		"\n" +
		"fn ok() -> Value {\n" +
		"    h.later()\n" +
		"}\n"
	body, ok := rustArms(noWildcard)["last"]
	if !ok || !strings.Contains(body, "h.last(") {
		t.Fatalf("last arm missing or without its call: %q (ok=%v)", body, ok)
	}
	if strings.Contains(body, "h.later(") || strings.Contains(body, "fn ok") {
		t.Errorf("last arm ran past the end of dispatch into a later function: %q", body)
	}
}

// rustArms splits the guest's `fn dispatch` on its `"<op>" =>` arms, mapping each op to the text of its arm with comment-only lines dropped. An arm opens at a line
// at the match-arm indent (8 spaces, as rustfmt writes it) that starts with one or more `|`-joined quoted ops and `=>`; it ends at the next such line, at the `_ =>`
// arm, or at the first line of the function's closing brace at column 0, so a method search inside an arm cannot be satisfied by a call in another arm or in a
// function after `dispatch`.
func rustArms(src string) map[string]string {
	armStart := regexp.MustCompile(`^ {8}("[a-z_]+"(?: \| "[a-z_]+")*) =>`)
	op := regexp.MustCompile(`"([a-z_]+)"`)
	var (
		arms       = map[string]string{}
		ops        []string
		body       strings.Builder
		inDispatch bool
	)
	flush := func() {
		for _, o := range ops {
			arms[o] = body.String()
		}
		ops = nil
		body.Reset()
	}
	for _, line := range strings.SplitAfter(src, "\n") {
		trimmed := strings.TrimRight(line, "\r\n")
		if !inDispatch {
			inDispatch = strings.HasPrefix(trimmed, "fn dispatch(")
			continue
		}
		switch {
		case trimmed == "}":
			flush()
			return arms
		case strings.HasPrefix(trimmed, "        _ =>"):
			flush()
		case armStart.MatchString(trimmed):
			flush()
			for _, m := range op.FindAllStringSubmatch(armStart.FindStringSubmatch(trimmed)[1], -1) {
				ops = append(ops, m[1])
			}
			body.WriteString(line)
		case ops != nil:
			if strings.HasPrefix(strings.TrimSpace(trimmed), "//") {
				continue
			}
			body.WriteString(line)
		}
	}
	flush()
	return arms
}

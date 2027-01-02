//go:build cgo

package runner

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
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
	// An SDK the script does not measure is reported `n/a` by name, and the table is clean apart from those lines. The n/a lines are partitioned out
	// rather than allowed by a fixed list: every one must name an OpTable key the script's SDKS does not measure, so a sibling that adds another
	// unmeasured key (csharp, say) does not turn this red, while a measured SDK reporting n/a would. TypeScript must be among them, which is the
	// known-positive that the partition itself looks at something.
	var rest, na []string
	for _, v := range CheckOpTable(OpTable, surface) {
		if strings.HasPrefix(v, "n/a: ") {
			na = append(na, v)
		} else {
			rest = append(rest, v)
		}
	}
	assertViolations(t, rest)
	for _, v := range na {
		sdk, _, _ := strings.Cut(strings.TrimPrefix(v, "n/a: "), " ")
		if _, measured := surface.Methods[sdk]; measured {
			t.Errorf("%q: %s is measured by scripts/sdk-host-call-coverage.py and must not be reported n/a", v, sdk)
		}
		if _, listed := OpTable[sdk]; !listed {
			t.Errorf("%q names %s, which is not an OpTable key", v, sdk)
		}
	}
	if !slices.ContainsFunc(na, func(v string) bool { return strings.HasPrefix(v, "n/a: typescript ") }) {
		t.Errorf("typescript has an OpTable key and the script does not measure it, so it must be reported n/a; got %v", na)
	}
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

// TestFetchRowIsEachSDKsOwnFetchBinding (cleat#5166, #5223, #5233, #5240): the `fetch` op is Python's `host_fetch` (the WIT import), not `fetch()`,
// which routes through call("http", "fetch") and is the durable-call row's op. Rust, Java, C# and TypeScript each dispatch cleat_fetch through their
// own typed binding, and the arm re-serialises that into the worker's document. Go has no fetch row and no arm, so its `core:cleat_fetch` tuples
// report `unsupported` against the `permanent:` record. A Go arm calling a fetch method would dispatch cleat_call, a wrong identity inside the
// step's brackets.
func TestFetchRowIsEachSDKsOwnFetchBinding(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for sdk, method := range map[string]string{"python": "host_fetch", "rust": "cleat_fetch", "java": "cleatFetch", "csharp": "Fetch", "typescript": "fetch"} {
		if !slices.Contains(OpTable[sdk], OpRow{Op: "fetch", Method: method}) {
			t.Errorf("%s's fetch row is not %s: %v", sdk, method, OpTable[sdk])
		}
		if slices.Contains(NoArm[sdk], "fetch") {
			t.Errorf("%s lists fetch in NoArm although it has a fetch row", sdk)
		}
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

// TestOpTableTypeScriptRowsAreTheGuestsArms: scripts/sdk-host-call-coverage.py does not measure TypeScript, so this reads the guest and the SDK's own
// `Ctx` interfaces. Every row's op has a `case` in the guest's `dispatch` whose arm calls `ctx.<Method>(`, every NoArm op has none, every Method is a
// member declared by an interface the SDK exports, and `index.ts` declares exactly the two Error subclasses the guest's classifier knows about.
//
// The op is matched at its `case` label inside `dispatch`, not anywhere in the file: the header comment names every op, so a whole-file search could be
// satisfied by a sentence describing an arm rather than the arm itself. The members are read from the interface blocks by member line, not by a
// whole-file search, for the same reason: a method name appears in prose all over index.ts.
func TestOpTableTypeScriptRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + TypeScriptGuestPath + "/workflow.ts")
	if err != nil {
		t.Fatal(err)
	}
	arms := tsArms(string(src))
	if len(arms) == 0 {
		t.Fatal("the guest's dispatch has no case arms: tsArms read nothing")
	}
	members := tsCtxMembers(t, root)
	for _, row := range OpTable["typescript"] {
		body, ok := arms[row.Op]
		if !ok {
			t.Errorf("op %s has no case in the typescript guest's dispatch", row.Op)
			continue
		}
		if !strings.Contains(body, "ctx."+row.Method+"(") {
			t.Errorf("op %s's arm does not call ctx.%s", row.Op, row.Method)
		}
		if !members[row.Method] {
			t.Errorf("op %s names method %s, which no exported Ctx interface of packages/cleat-ts declares", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["typescript"] {
		if _, ok := arms[op]; ok {
			t.Errorf("op %s must have no arm in the typescript guest (section 3.4), and the guest has one", op)
		}
	}
	// The classifier rethrows every Error subclass but the SDK's CleatError. A third subclass would be swallowed as `raised` without any test noticing,
	// because only a host drain produces the one that exists (see the guest's header), so the count is pinned here.
	index, err := os.ReadFile(root + "/packages/cleat-ts/index.ts")
	if err != nil {
		t.Fatal(err)
	}
	var classes []string
	for _, line := range strings.Split(string(index), "\n") {
		if m := tsErrorClass.FindStringSubmatch(line); m != nil {
			classes = append(classes, m[1])
		}
	}
	if !slices.Equal(classes, []string{"CleatError", "SuspendSignal"}) {
		t.Errorf("packages/cleat-ts/index.ts declares Error subclasses %v, want exactly [CleatError SuspendSignal]: the guest's classifier (runStep) must be re-read for the new one", classes)
	}
}

var (
	tsErrorClass = regexp.MustCompile(`^(?:export )?class (\w+) extends Error\b`)
	tsCaseLabel  = regexp.MustCompile(`^    case "([a-z_]+)":\s*(?:\{\s*)?$`)
	tsCtxHeader  = regexp.MustCompile(`^export interface (?:Ctx|\w+Ctx)\b.*\{\s*$`)
)

// tsCtxMembers is the set of member names declared by `export interface Ctx` in index.ts and every `export interface <Name>Ctx` in groups/*.ts. A member is a
// line inside such a block that begins with its name followed by `(` or `<`; a doc-comment line begins with `*` and cannot match.
func tsCtxMembers(t *testing.T, root string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(root + "/packages/cleat-ts/groups/*.ts")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, root+"/packages/cleat-ts/index.ts")
	member := regexp.MustCompile(`^\s+(\w+)[<(]`)
	out := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		in := false
		for _, line := range strings.Split(string(data), "\n") {
			switch {
			case tsCtxHeader.MatchString(line):
				in = true
			case in && line == "}":
				in = false
			case in:
				if m := member.FindStringSubmatch(line); m != nil {
					out[m[1]] = true
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatal("no Ctx interface members were read from packages/cleat-ts")
	}
	return out
}

// tsArms maps each op named by a `    case "<op>":` label inside `async function dispatch` to the text of its arm, comment-only lines dropped. Labels that
// follow one another with no code between them share one arm (`call` and `service`). The function ends at the first line that is exactly `}`, so the last
// arm cannot run on into a later function.
func tsArms(src string) map[string]string {
	lines := strings.Split(src, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "async function dispatch(") })
	if start < 0 {
		return nil
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if lines[i] == "}" {
			end = i
			break
		}
	}
	arms := map[string]string{}
	var ops []string
	var body strings.Builder
	flush := func() {
		for _, op := range ops {
			arms[op] = body.String()
		}
		ops = nil
		body.Reset()
	}
	for _, line := range lines[start+1 : end] {
		if strings.HasPrefix(strings.TrimSpace(line), "//") {
			continue
		}
		if m := tsCaseLabel.FindStringSubmatch(line); m != nil {
			if strings.TrimSpace(body.String()) != "" {
				flush()
			}
			ops = append(ops, m[1])
			continue
		}
		body.WriteString(line + "\n")
	}
	flush()
	return arms
}

// TestTSArmsScopesTheLastArm: the last arm ends at the end of `dispatch`, not at EOF, and a call named only in a comment is not an arm's call, so neither a
// later function nor a comment can satisfy a row's method check. Grouped labels share their arm.
func TestTSArmsScopesTheLastArm(t *testing.T) {
	src := "async function dispatch(ctx, op) {\n" +
		"  switch (op) {\n" +
		"    case \"first\":\n" +
		"    case \"second\":\n" +
		"      return ok(await ctx.shared());\n" +
		"    case \"last\":\n" +
		"      // ctx.commented()\n" +
		"      return ok(await ctx.last());\n" +
		"  }\n" +
		"}\n" +
		"\n" +
		"function later() {\n" +
		"  return ctx.later();\n" +
		"}\n"
	arms := tsArms(src)
	for _, op := range []string{"first", "second"} {
		if !strings.Contains(arms[op], "ctx.shared(") {
			t.Errorf("grouped label %s does not share its arm: %q", op, arms[op])
		}
	}
	last := arms["last"]
	if !strings.Contains(last, "ctx.last(") {
		t.Fatalf("last arm missing its call: %q", last)
	}
	if strings.Contains(last, "ctx.later(") || strings.Contains(last, "ctx.commented(") || strings.Contains(arms["first"], "ctx.last(") {
		t.Errorf("an arm ran past its end or kept a comment: last=%q first=%q", last, arms["first"])
	}
}

// TestArmImportsDropsExactlyTheNoArmIdentities: the identities of the TypeScript NoArm ops leave the import set and nothing else does, and an SDK with
// no NoArm entry gets its set back unchanged.
func TestArmImportsDropsExactlyTheNoArmIdentities(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	tree, err := guard.LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]bool{"cleat_log": true, "cleat_uuid": true, "plugin_call": true, "cleat_random": true, "cleat_side_effect": true}
	for _, id := range []string{"cleat_child_workflow", "cleat_await_child", "cleat_poll_update", "cleat_complete_update", "cleat_interrupt_requested", "cleat_defer_phase"} {
		all[id] = true
	}
	got := ArmImports(tree, "typescript", all)
	// `cleat_random` and `cleat_side_effect` stay: the guest has an arm for each since cleat#5219 and #5243.
	want := map[string]bool{"cleat_log": true, "cleat_uuid": true, "plugin_call": true, "cleat_random": true, "cleat_side_effect": true}
	if !maps.Equal(got, want) {
		t.Errorf("ArmImports(typescript) = %v, want %v", got, want)
	}
	if !all["cleat_child_workflow"] {
		t.Error("ArmImports changed its argument")
	}
	// Java's only NoArm entries are the two plain waits (a permanent departure, cleat#5424), and none of cleat_wait_for_event is in this input; since
	// cleat#5210 gave it an arm for interrupt_requested (and cleat#5242 and #5243 for defer_phase and side_effect) nothing else is listed, so its
	// import set comes back unchanged, cleat_interrupt_requested included.
	in := map[string]bool{"cleat_log": true, "cleat_defer_phase": true, "cleat_side_effect": true, "cleat_interrupt_requested": true}
	if got := ArmImports(tree, "java", in); !maps.Equal(got, in) {
		t.Errorf("ArmImports(java) = %v, want its input unchanged (%v)", got, in)
	}
	// Rust has no NoArm entry either: its import set comes back unchanged, cleat_defer_phase included.
	if got := ArmImports(tree, "rust", in); !maps.Equal(got, in) {
		t.Errorf("ArmImports(rust) = %v, want its input unchanged (%v)", got, in)
	}
	if got := ArmImports(tree, "no-such-sdk", all); !maps.Equal(got, all) {
		t.Errorf("an SDK with no NoArm entry must keep every import, got %v", got)
	}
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
	// `side_effect_recorded` and `side_effect` are two ops over two overloads of one method name, and the `h.SideEffect(` check above cannot tell them
	// apart: the recorded arm passes a lambda (the Func<string> overload, which asks the host's lookup first) and the direct write passes the string.
	if body := arms["side_effect"]; strings.Contains(body, "=>") {
		t.Errorf("the side_effect arm passes a lambda to h.SideEffect, which is the Func<string> overload (side_effect_recorded's); the direct write takes the string")
	}
	if body := arms["side_effect_recorded"]; !strings.Contains(body, "=>") {
		t.Errorf("the side_effect_recorded arm passes no lambda to h.SideEffect, so it is not the Func<string> overload that asks the host's lookup first")
	}
	// `defer_phase`'s argument is the case's `on`: the case file's V.on is `n/a` (the leg does not read the argument the arm passed), so a constant
	// in the arm would pass the leg and be wrong, and only this reads it (cleat#5206).
	if body := arms["defer_phase"]; !strings.Contains(body, `"on"`) {
		t.Errorf("the defer_phase arm does not read the step's \"on\" argument, so it passes a constant to h.DeferPhase")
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

// TestJavaOpTableRowsAreTheGuestsArms: every java op the table lists has a `case "<op>":` arm in ScriptGuest.dispatch, and that arm calls the table's method with an
// `h.<method>(` call -- the same pattern scripts/sdk-host-call-coverage.py reads for Java. A row with no arm, or an arm calling another method, is a table that describes
// a guest nobody wrote. The arm is matched on its case label, not anywhere in the file: the class comment names every op, so a whole-file search could be satisfied by a
// sentence describing an arm rather than the arm itself.
func TestJavaOpTableRowsAreTheGuestsArms(t *testing.T) {
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(root + "/" + JavaGuestPath + "/src/main/java/com/cleat/hostcalls/ScriptGuest.java")
	if err != nil {
		t.Fatal(err)
	}
	arms := javaArms(string(src))
	if len(arms) == 0 {
		t.Fatal("no `case \"<op>\":` arm found in ScriptGuest.dispatch: the splitter reads nothing, so every row below would pass or fail on an empty map")
	}
	for _, row := range OpTable["java"] {
		body, ok := arms[row.Op]
		if !ok {
			t.Errorf("op %s has no dispatch arm in the java guest", row.Op)
			continue
		}
		if !strings.Contains(body, "h."+row.Method+"(") {
			t.Errorf("op %s's arm does not call h.%s", row.Op, row.Method)
		}
	}
	for _, op := range NoArm["java"] {
		if _, ok := arms[op]; ok {
			t.Errorf("op %s must have no arm in the java guest (section 3.4), and the guest has one", op)
		}
	}
}

// TestJavaArmsScopesTheLastArm: the last arm ends at the end of the switch, not at a later method, so a call in a helper below `dispatch` cannot satisfy the last arm's
// method check; and a comment-only line, or a label shared by two ops, is read as the arms it is.
func TestJavaArmsScopesTheLastArm(t *testing.T) {
	src := "    private static Map dispatch(HostCalls h, String op) {\n" +
		"        switch (op) {\n" +
		"            case \"first\":\n" +
		"            case \"second\":\n" +
		"                // h.commented()\n" +
		"                return ok(h.first());\n" +
		"            case \"last\": {\n" +
		"                return ok(h.last());\n" +
		"            }\n" +
		"            default:\n" +
		"                break;\n" +
		"        }\n" +
		"        return null;\n" +
		"    }\n" +
		"\n" +
		"    private static Map ok(Object value) {\n" +
		"        return h.later();\n" +
		"    }\n"
	arms := javaArms(src)
	for _, op := range []string{"first", "second"} {
		if body, ok := arms[op]; !ok || !strings.Contains(body, "h.first(") || strings.Contains(body, "h.commented(") {
			t.Errorf("arm %s missing, without its call, or reading a comment: %q (ok=%v)", op, body, ok)
		}
	}
	body, ok := arms["last"]
	if !ok || !strings.Contains(body, "h.last(") {
		t.Fatalf("last arm missing or without its call: %q (ok=%v)", body, ok)
	}
	if strings.Contains(body, "h.later(") || strings.Contains(body, "private static Map ok") {
		t.Errorf("last arm ran past the end of dispatch into a later method: %q", body)
	}
}

// javaArms splits ScriptGuest.dispatch on its `case "<op>":` labels, mapping each op to the text of its arm with comment-only lines dropped. A label at the arm indent
// (12 spaces) opens an arm, and consecutive labels share one; the arm ends at the next label that follows code, at `default:`, or at the switch's closing brace at the
// indent below, so a method search inside an arm body cannot be satisfied by a call in another arm or in a method after the switch.
func javaArms(src string) map[string]string {
	const (
		armIndent  = "            "
		caseOpen   = armIndent + "case \""
		switchEnd  = "        }"
		defaultArm = armIndent + "default:"
	)
	lines := strings.SplitAfter(src, "\n")
	var (
		arms    = map[string]string{}
		ops     []string
		body    strings.Builder
		inArm   bool
		inBody  bool
		inTable bool
	)
	flush := func() {
		for _, op := range ops {
			arms[op] = body.String()
		}
		ops, inArm, inBody = nil, false, false
		body.Reset()
	}
	for _, line := range lines {
		trimmed := strings.TrimRight(line, "\r\n")
		if !inTable {
			inTable = strings.HasPrefix(trimmed, "        switch (op) {")
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, caseOpen):
			if inBody {
				flush()
			}
			rest := strings.TrimPrefix(trimmed, caseOpen)
			ops = append(ops, rest[:strings.IndexByte(rest, '"')])
			inArm = true
		case strings.HasPrefix(trimmed, defaultArm) || trimmed == switchEnd:
			// `default:` or the switch's closing brace ends the arms; nothing after either is an op's arm.
			flush()
			return arms
		case inArm:
			if strings.HasPrefix(strings.TrimSpace(trimmed), "//") {
				continue
			}
			inBody = true
			body.WriteString(line)
		}
	}
	flush()
	return arms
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

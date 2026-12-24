package typescript

// Every TypeScript test package, and the node harness tests, run in EVERY dialect job, enabled, with a missing toolchain or
// DSN a failure and not a skip (cleat#4181, coverage half).
//
// History. Until cleat#4181 the MySQL and SQL Server jobs in typescript-tier2.yml ran the database-backed tests BY NAME
// (`-run '^(A|B)$'`), and this file derived that set from the source and compared it with the two lists in the workflow. A
// by-name list has the failure every by-name list has: a test added later is absent from it and runs on PostgreSQL alone,
// and cleat#3998 added exactly such a test and neither job listed it. Tier 1 needs a language to pass on every dialect with
// a skip counted as a failure, so the jobs now run the WHOLE package, and this file no longer compares names. With nothing
// selected by name there is nothing to derive, and every shape that used to need a planted fixture (a direct call, a
// function value, a table of literals, a method helper) is covered by construction.
//
// WHAT IT CHECKS, per job whose id starts with `typescript-tier2` (the predicates are in checkTypeScriptJobs):
//   - the workflow's `on:` block (checkTypeScriptTriggers): `pull_request` present with the expected branches,
//     `types` including `edited`, and no `paths:`/`paths-ignore:`/`branches-ignore:` filter; `merge_group:` present
//     (without it the queue waits forever and nothing merges); `push` on `branches: [main]` only (`develop` stays
//     off it, which scripts/check-develop-push-was-queued.py relies on);
//   - exactly one job per dialect (postgres, mysql, mssql), none disabled by an `if`, `needs` or `continue-on-error`;
//   - step 0 is the `Path classifier` (id ci_paths, CI_PATH_GROUP typescript, no `if`, no continue-on-error, no
//     working-directory), and its run text reads scripts/ci-path-groups.py from the base commit (BASE_SHA, cleat#5254) and invokes `classify`
//     with --github-output. Nothing else may be named `Path classifier`;
//   - the steps it names (Tests, node, skip budget, bootstrap) are gated on
//     `steps.ci_paths.outputs.run != 'false'`, the Read step on `always() && that`, and NO step after the
//     classifier may carry any other `if:`: the classifier verdict is the only condition under which the suite
//     may be skipped, which is what lets these be required contexts. An EMPTY `if:` is permitted here on purpose;
//     `scripts/ci-path-groups.py --check` is the guard that refuses one in the tree, for every step at once;
//   - the Tests step runs `go test` over every Go package that holds TypeScript tests, with no filter (-run, -skip, -short
//     and the rest) and only flags this file knows the arity of;
//   - the effective environment at that step declares `typescript`, `python` and the job's own dialect in
//     CLEAT_REQUIRE_TOOLCHAINS, and sets that dialect's DSN. Without a token a missing toolchain or DSN is a SKIP;
//   - no `run:` writes one of those variables (an inline prefix, export, unset, GITHUB_ENV), and GOFLAGS is never set;
//   - the Read step is `if: always() && the gate`, lists with the same pattern as the Tests step, and keeps its
//     `top >= listed` floor;
//   - the node harness step runs every tracked *.test.ts file outside the exclusions, unconditionally and unfiltered;
//   - the skip budget is checked under the job's own id.
//
// WHAT IT GIVES UP.
//   - It proves the suite is SELECTED, and its job ENABLED, on every dialect WHEN THE CLASSIFIER SAYS THE CHANGE IS
//     RELEVANT. One classifier step is the only way out, which is deliberate and is the reason these jobs can be
//     required contexts at all (a job-level or workflow-level filter would report `skipped`, and a skipped required
//     context beside a success twin on the same SHA leaves the PR un-mergeable -- cleat#3958).
//   - It does not prove the classifier's TABLE is right, that the base copy actually ran (scripts/ci-path-groups.py --self-test executes the step text for that), or that the
//     tests pass: scripts/ci-path-groups.py --check holds the step byte for byte and the table's own self-test covers
//     the rules, and CI proves the pass.
//   - A Go TypeScript test package outside tests/typescript/ is out of scope by construction;
//     scripts/check-typescript-tier.py refuses a TestTypeScript* function elsewhere.
//   - A node test registered dynamically is the existing `declared`-grep limitation of the workflow.
//   - A `uses:` composite action or reusable workflow in place of a `run:` step is not modelled: the steps the guard needs
//     must hold `run:` text, so one replaced that way reads as missing (fails closed). An action injected BETWEEN steps that
//     edits the tree is not seen.
//   - A `go test` or `node --test` inside quotes is not read as a command (that is what keeps the Read step's quoted
//     `echo "TIMED OUT (go test -timeout ...)"` from counting), so `x="$(go test -run X)"` is invisible. It fails closed where
//     a command is required, and is unseen only where one is merely forbidden.
//   - The report file is not followed: the guard does not check that the Tests step's `tee` target is the file the Read step
//     and the skip budget read.
//   - Control flow is refused only in the Tests and node steps, by line shape (a line starting with if, for, while, exit ...),
//     and the commands there must start their own line. Separately, an `exit` or `return` command anywhere before the go test
//     or node --test is refused, whatever its place on the line (`[ -z "$X" ] && exit 0`). A shell trick that is none of these
//     is not seen.
//   - A Go test package under a `_`/`.`/vendor path component or a nested go.mod is reported, because `./...` never enters it;
//     the nested-module list comes from `git ls-files`, so an untracked go.mod is not seen.
//   - Flags are an ALLOWLIST, so a harmless new flag (-race, -cover) is refused until it is added to goTestFlags here. That
//     is deliberate: an unmodelled flag may take the next word as its value, and then the guard cannot tell it from a package.
//   - It proves a test is SELECTED, and its job ENABLED, on every dialect. It does not prove the test passes there: CI does.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// ---------------------------------------------------------------------------------------------------------------------
// The workflow, as far as the guard reads it.

type tsStep struct {
	Name string `yaml:"name"`
	Uses string `yaml:"uses"`
	ID   string `yaml:"id"`
	Run  string `yaml:"run"`
	If   string `yaml:"if"`
	// yaml.v3 decodes an unquoted `true` into a string field as "true"; planted case 23 proves it.
	ContinueOnError string            `yaml:"continue-on-error"`
	WorkingDir      string            `yaml:"working-directory"`
	Env             map[string]string `yaml:"env"`
}

type tsDefaults struct {
	Run struct {
		WorkingDir string `yaml:"working-directory"`
	} `yaml:"run"`
}

type tsJob struct {
	If              string            `yaml:"if"`
	ContinueOnError string            `yaml:"continue-on-error"`
	Needs           yaml.Node         `yaml:"needs"` // a string or a list: any value at all is a finding
	Defaults        tsDefaults        `yaml:"defaults"`
	Env             map[string]string `yaml:"env"`
	Steps           []tsStep          `yaml:"steps"`
}

type tsTrigger struct {
	Branches       []string  `yaml:"branches"`
	BranchesIgnore yaml.Node `yaml:"branches-ignore"`
	Paths          yaml.Node `yaml:"paths"`
	PathsIgnore    yaml.Node `yaml:"paths-ignore"`
	Types          []string  `yaml:"types"`
}

type tsOn struct {
	Push        *tsTrigger `yaml:"push"`
	PullRequest *tsTrigger `yaml:"pull_request"`
	MergeGroup  yaml.Node  `yaml:"merge_group"`
}

type tsWorkflow struct {
	On       tsOn              `yaml:"on"`
	Env      map[string]string `yaml:"env"`
	Defaults tsDefaults        `yaml:"defaults"`
	Jobs     map[string]tsJob  `yaml:"jobs"`
}

// dialectDSN is the DSN variable per dialect. activeDialect in typescript_dialect_test.go is the runtime twin of this map.
var dialectDSN = map[string]string{"postgres": "CLEAT_TEST_POSTGRES", "mysql": "CLEAT_TEST_MYSQL", "mssql": "CLEAT_TEST_MSSQL"}

// The classifier gate, as `condition` normalises it: the ONLY condition any step after the classifier may carry.
// classifierAlways is the one variant permitted, on the two steps that must still run when the suite failed.
const (
	classifierGate   = "steps.ci_paths.outputs.run != 'false'"
	classifierAlways = "always() && steps.ci_paths.outputs.run != 'false'"
)

// protectedNames are read from env: by the guard, so no run: may write them. GOFLAGS applies to every go test.
var protectedNames = []string{"CLEAT_REQUIRE_TOOLCHAINS", "CLEAT_TS_DIALECT", "CLEAT_TEST_POSTGRES", "CLEAT_TEST_MYSQL", "CLEAT_TEST_MSSQL", "GOFLAGS"}

// ---------------------------------------------------------------------------------------------------------------------
// What must be covered, derived from the tree.

// goTestPackages: the directories (slash form) under tests/typescript/ that hold a tracked *_test.go, minus testdata.
func goTestPackages(t *testing.T, root string) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "tests/typescript/*_test.go").Output()
	if err != nil {
		t.Fatalf("git ls-files for the Go test packages failed (%v): the guard cannot say what to cover, so it fails", err)
	}
	seen := map[string]bool{}
	var dirs []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f == "" || strings.Contains(f, "/testdata/") {
			continue
		}
		if d := filepath.ToSlash(filepath.Dir(f)); !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return dirs
}

// nestedModuleDirs: directories under tests/typescript/ (slash form) with their own tracked go.mod. `go test
// ./tests/typescript/...` run from the root module does not enter them.
func nestedModuleDirs(t *testing.T, root string) []string {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "tests/typescript/*go.mod").Output()
	if err != nil {
		t.Fatalf("git ls-files for nested modules failed (%v): the guard cannot say what ./... reaches, so it fails", err)
	}
	var dirs []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" && filepath.Base(f) == "go.mod" {
			dirs = append(dirs, filepath.ToSlash(filepath.Dir(f)))
		}
	}
	return dirs
}

// unreachable says why `go test ./tests/typescript/...` would not enter dir, or "" if it would: a path component starting
// with `_` or `.` or named vendor is skipped by the go tool, and a nested go.mod makes a separate module.
func unreachable(dir string, modDirs []string) string {
	for _, c := range strings.Split(strings.TrimPrefix(dir, "tests/typescript"), "/") {
		if strings.HasPrefix(c, "_") || strings.HasPrefix(c, ".") || c == "vendor" {
			return fmt.Sprintf("its path component %q is skipped by `./...`", c)
		}
	}
	for _, m := range modDirs {
		if m != "tests/typescript" && (dir == m || strings.HasPrefix(dir, m+"/")) {
			return fmt.Sprintf("%s is a nested module, which the root module's `./...` does not enter", m)
		}
	}
	return ""
}

// exitsBefore returns the exit/return commands that precede the first command target accepts: an early exit makes the step
// succeed without running it, and `cond && exit 0` hides it from a first-word scan.
func exitsBefore(cmds []command, target func(command) bool) []string {
	var out []string
	for _, c := range cmds {
		if target(c) {
			break
		}
		if len(c.Argv) > 0 && (c.Argv[0] == "exit" || c.Argv[0] == "return") {
			out = append(out, strings.Join(c.Argv, " "))
		}
	}
	return out
}

// nodeTestExclusions are *.test.ts files that are not the TypeScript guest's tests. A new *.test.ts anywhere else is IN
// scope, so it fails closed until the node step runs it.
var nodeTestExclusions = []struct {
	re  *regexp.Regexp
	why string
}{
	{regexp.MustCompile(`^web/`), "the Svelte admin dashboard's tests, not the TypeScript guest's"},
	{regexp.MustCompile(`^examples/[^/]+-dbos-port/`), "DBOS-runtime ports, run by ci.yml's dbos-pair scenario jobs"},
}

// nodeTestFiles returns the tracked *.test.ts files that are in scope, and the exclusions that matched nothing (stale).
func nodeTestFiles(t *testing.T, root string) (files, stale []string) {
	t.Helper()
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "*.test.ts").Output()
	if err != nil {
		t.Fatalf("git ls-files for the node test files failed (%v): the guard cannot say what to cover, so it fails", err)
	}
	hit := make([]bool, len(nodeTestExclusions))
nextFile:
	for _, f := range strings.Split(string(out), "\x00") {
		if f == "" {
			continue
		}
		for i, ex := range nodeTestExclusions {
			if ex.re.MatchString(f) {
				hit[i] = true
				continue nextFile
			}
		}
		files = append(files, f)
	}
	for i, ex := range nodeTestExclusions {
		if !hit[i] {
			stale = append(stale, ex.re.String())
		}
	}
	return
}

// ---------------------------------------------------------------------------------------------------------------------
// A small shell reader: enough to tell a command from text that looks like one.

// shellLines joins `\`-newline continuations and drops lines that are comments.
func shellLines(run string) []string {
	var out []string
	var acc string
	for _, l := range strings.Split(run, "\n") {
		if strings.HasSuffix(l, "\\") {
			acc += strings.TrimSuffix(l, "\\") + " "
			continue
		}
		l = acc + l
		acc = ""
		if s := strings.TrimSpace(l); s != "" && !strings.HasPrefix(s, "#") {
			out = append(out, s)
		}
	}
	if s := strings.TrimSpace(acc); s != "" && !strings.HasPrefix(s, "#") {
		out = append(out, s)
	}
	return out
}

// shellTok is one token. Op is true for an operator; Quoted is true when any part of the word came from a quoted region.
type shellTok struct {
	Text       string
	Op, Quoted bool
}

var digitsRE = regexp.MustCompile(`^[0-9]+$`)

// shellWords tokenises one joined line. Quoted text is part of a word and never an operator, so
// `echo "TIMED OUT (go test -timeout ...)"` is the word echo and one quoted word. An unterminated quote, a backtick and a
// heredoc are errors: the caller reports them as problems (fail closed).
func shellWords(line string) ([]shellTok, error) {
	var toks []shellTok
	var cur strings.Builder
	inWord, quoted := false, false
	flush := func() {
		if inWord {
			text := cur.String()
			if !quoted && (text == "{" || text == "}") {
				toks = append(toks, shellTok{Text: text, Op: true})
			} else {
				toks = append(toks, shellTok{Text: text, Quoted: quoted})
			}
		}
		cur.Reset()
		inWord, quoted = false, false
	}
	rs := []rune(line)
	at := func(i int) rune {
		if i < len(rs) {
			return rs[i]
		}
		return 0
	}
	for i := 0; i < len(rs); {
		c := rs[i]
		switch {
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, fmt.Errorf("unterminated single quote in %q", line)
			}
			cur.WriteString(string(rs[i+1 : j]))
			inWord, quoted = true, true
			i = j + 1
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && (at(j+1) == '"' || at(j+1) == '\\') {
					cur.WriteRune(rs[j+1])
					j += 2
					continue
				}
				cur.WriteRune(rs[j])
				j++
			}
			if j >= len(rs) {
				return nil, fmt.Errorf("unterminated double quote in %q", line)
			}
			inWord, quoted = true, true
			i = j + 1
		case c == '`':
			return nil, fmt.Errorf("an unquoted backtick in %q is not modelled", line)
		case c == ' ' || c == '\t':
			flush()
			i++
		case c == '#' && !inWord:
			flush()
			return toks, nil
		case c == '$' && at(i+1) == '(':
			flush()
			toks = append(toks, shellTok{Text: "$(", Op: true})
			i += 2
		case c == '<' && at(i+1) == '<':
			return nil, fmt.Errorf("a heredoc in %q is not modelled", line)
		case c == '<' || c == '>' || (c == '&' && at(i+1) == '>'):
			// A redirection. A run of digits immediately before it belongs to it (2>&1).
			op := ""
			if inWord && !quoted && digitsRE.MatchString(cur.String()) {
				op = cur.String()
				cur.Reset()
				inWord = false
			}
			flush()
			if c == '&' {
				op += "&"
				i++
				c = rs[i]
			}
			op += string(c)
			i++
			if c == '>' && at(i) == '>' {
				op += ">"
				i++
			}
			if c == '>' && at(i) == '&' {
				op += "&"
				i++
				for at(i) == '-' || (at(i) >= '0' && at(i) <= '9') {
					op += string(rs[i])
					i++
				}
			}
			toks = append(toks, shellTok{Text: op, Op: true})
		case c == '|' || c == '&' || c == ';' || c == '(' || c == ')':
			flush()
			op := string(c)
			if (c == '|' || c == '&') && at(i+1) == c {
				op += string(c)
				i++
			}
			toks = append(toks, shellTok{Text: op, Op: true})
			i++
		default:
			cur.WriteRune(c)
			inWord = true
			i++
		}
	}
	flush()
	return toks, nil
}

// command is one simple command at COMMAND POSITION: its leading NAME=value words, then its argv up to the next operator.
// First is true when nothing precedes it on its line (no operator, no `then`, no `&&`).
type command struct {
	Assigns, Argv []string
	First         bool
}

var (
	assignRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// leadKeywords may stand before a command; they are dropped from Argv and cost it First.
	leadKeywords = map[string]bool{"then": true, "do": true, "else": true, "elif": true, "if": true, "while": true, "until": true, "!": true, "time": true}
)

// isRedirect: an operator that is a redirection. It is complete when it ends in a digit or '-' (2>&1), and otherwise takes
// the next word as its target.
func isRedirect(op string) (redirect, takesTarget bool) {
	if !strings.ContainsAny(op, "<>") {
		return false, false
	}
	last := op[len(op)-1]
	return true, !(last >= '0' && last <= '9') && last != '-'
}

// commands returns every simple command in a run: block.
func commands(run string) ([]command, error) {
	var out []command
	for _, line := range shellLines(run) {
		toks, err := shellWords(line)
		if err != nil {
			return nil, err
		}
		var cur *command
		closeCur := func() {
			if cur != nil {
				for len(cur.Argv) > 0 && leadKeywords[cur.Argv[0]] {
					cur.Argv, cur.First = cur.Argv[1:], false
				}
				out = append(out, *cur)
				cur = nil
			}
		}
		cmdpos, first, skipTarget := true, true, false
		for _, tk := range toks {
			if tk.Op {
				if redir, target := isRedirect(tk.Text); redir {
					skipTarget = target
					continue
				}
				closeCur()
				cmdpos, first = true, false
				continue
			}
			if skipTarget {
				skipTarget = false
				continue
			}
			if cmdpos {
				if cur == nil {
					cur = &command{First: first}
				}
				if len(cur.Argv) == 0 && assignRE.MatchString(tk.Text) {
					cur.Assigns = append(cur.Assigns, tk.Text)
					continue
				}
				cmdpos = false
			}
			cur.Argv = append(cur.Argv, tk.Text)
		}
		closeCur()
	}
	return out, nil
}

// subcommand returns the commands whose Argv starts with the given words.
func subcommand(cmds []command, words ...string) []command {
	var out []command
next:
	for _, c := range cmds {
		if len(c.Argv) < len(words) {
			continue
		}
		for i, w := range words {
			if c.Argv[i] != w {
				continue next
			}
		}
		out = append(out, c)
	}
	return out
}

// nodeTests returns the commands that are `node` with `--test` among their arguments.
func nodeTests(cmds []command) []command {
	var out []command
	for _, c := range subcommand(cmds, "node") {
		for _, a := range c.Argv[1:] {
			if a == "--test" {
				out = append(out, c)
				break
			}
		}
	}
	return out
}

// goTestFlags is the allowlist of flags a `go test` command may carry and the guard can read past. takesValue says the
// flag consumes the next word when written without '='.
var goTestFlags = map[string]bool{"count": true, "timeout": true, "json": false, "v": false}

// goTestFilters are flags that select tests, named so the message can say what they do.
var goTestFilters = map[string]bool{"run": true, "skip": true, "short": true, "failfast": true, "shuffle": true, "list": true}

// goArgs splits the words after `go test` into flag values, filters, unknown flags, and package operands. A flag is a word
// starting with '-'; its name is the text before any '=' without the dashes or a `test.` prefix. An unknown flag with no '='
// is assumed to take the next word as its value, so `-coverpkg ./tests/typescript/...` can never supply an operand. A
// boolean flag the guard does not model (-race) is refused too: it cannot know the arity, so it fails closed.
func goArgs(argv []string, allowList bool) (flags map[string]string, filters, unknown, operands []string) {
	flags = map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			operands = append(operands, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		name = strings.TrimPrefix(name, "test.")
		takes := false
		switch {
		case name == "list" && allowList:
			takes = true
		case goTestFilters[name]:
			filters = append(filters, name)
			takes = name == "run" || name == "skip" || name == "list"
		case name == "count" || name == "timeout":
			takes = true
		case name == "json" || name == "v":
		default:
			unknown = append(unknown, name)
			takes = true
		}
		if takes && !hasVal && i+1 < len(argv) {
			i++
			val = argv[i]
		}
		if !(name == "list" && !allowList) {
			flags[name] = val
		}
	}
	return
}

// covers: does the package operand name dir? `./a/...` covers a and everything below it, on a path boundary; `./a` and
// `./a/` cover only a. An operand that does not start with `./` or contains `$` covers nothing.
func covers(operand, dir string) bool {
	if !strings.HasPrefix(operand, "./") || strings.Contains(operand, "$") {
		return false
	}
	p := strings.TrimPrefix(operand, "./")
	if base, ok := strings.CutSuffix(p, "/..."); ok {
		return dir == base || strings.HasPrefix(dir, base+"/")
	}
	return dir == strings.TrimSuffix(p, "/")
}

// condition normalises an `if:` value: trims, strips one ${{ }} wrapper, collapses spaces.
func condition(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "${{") && strings.HasSuffix(s, "}}") {
		s = strings.TrimSpace(s[3 : len(s)-2])
	}
	return strings.Join(strings.Fields(s), " ")
}

// controlFlowFirst are first words that put a command under a condition or an early exit.
var controlFlowFirst = map[string]bool{"if": true, "then": true, "else": true, "elif": true, "fi": true, "case": true, "esac": true,
	"for": true, "while": true, "until": true, "do": true, "done": true, "select": true, "exit": true, "return": true, "function": true, "!": true}

// controlFlowLines names lines of a run: block that start with control flow.
func controlFlowLines(run string) []string {
	var out []string
	for _, l := range shellLines(run) {
		if f := strings.Fields(l); len(f) > 0 && controlFlowFirst[f[0]] {
			out = append(out, l)
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------------------------------
// The check.

// expectedPRBranches is the branch filter `pull_request` must keep: the declared required contexts have to report on
// every PR targeting these branches. A branch removed here leaves those PRs un-mergeable with nothing red to read --
// a context that never registered is not pending.
var expectedPRBranches = []string{"main", "develop", "release/**"}

// expectedPushBranches is the push branch filter: `develop` left it when the merge queue took over (see the workflow
// header), and scripts/check-develop-push-was-queued.py relies on the merge_group run being the one on a develop commit.
var expectedPushBranches = []string{"main"}

// checkTypeScriptTriggers polices the workflow's `on:` block, the other half of what makes the three declared contexts
// report at all. A `paths:` filter under `pull_request` or a missing `merge_group:` never fails a check -- the workflow
// simply never starts -- so nothing else in the repo can catch it, and every other guard reads only `jobs:`.
func checkTypeScriptTriggers(on tsOn) []string {
	var problems []string
	add := func(format string, a ...any) {
		problems = append(problems, "the workflow's `on:` block: "+fmt.Sprintf(format, a...))
	}
	sameSet := func(got, want []string) bool {
		g := append([]string(nil), got...)
		w := append([]string(nil), want...)
		sort.Strings(g)
		sort.Strings(w)
		return strings.Join(g, ",") == strings.Join(w, ",")
	}
	if on.PullRequest == nil {
		add("no `pull_request` trigger: the three declared required contexts would never report on a PR")
	} else {
		if !on.PullRequest.Paths.IsZero() {
			add("`pull_request` carries a `paths:` filter: a required context on a workflow that never starts stays Expected forever and the PR cannot merge, with nothing red to read (the relevance gate is the `Path classifier` step in each job)")
		}
		if !on.PullRequest.PathsIgnore.IsZero() {
			add("`pull_request` carries a `paths-ignore:` filter: a required context on a workflow that never starts stays Expected forever and the PR cannot merge, with nothing red to read")
		}
		if !on.PullRequest.BranchesIgnore.IsZero() {
			add("`pull_request` carries a `branches-ignore:` filter: it can silently exclude a branch the required contexts must report on")
		}
		if !sameSet(on.PullRequest.Branches, expectedPRBranches) {
			add("`pull_request.branches` is %v, want %v: a branch removed here would leave PRs targeting it un-mergeable with nothing red to read", on.PullRequest.Branches, expectedPRBranches)
		}
		if !contains(on.PullRequest.Types, "edited") {
			add("`pull_request.types` is %v and does not include `edited`: a PR retargeted onto this branch filter would never trigger the workflow (scripts/check-workflow-pr-triggers.sh asserts the same thing)", on.PullRequest.Types)
		}
	}
	if on.MergeGroup.IsZero() {
		add("no `merge_group` trigger: in the merge queue the workflow never starts, the queue waits for a status that cannot arrive, and nothing merges -- with no check going red")
	}
	if on.Push == nil {
		add("no `push` trigger: the main-push run is gone")
	} else if !sameSet(on.Push.Branches, expectedPushBranches) {
		add("`push.branches` is %v, want %v: `develop` must stay off the push trigger (scripts/check-develop-push-was-queued.py relies on the merge_group run being the one on a develop commit)", on.Push.Branches, expectedPushBranches)
	}
	return problems
}

// checkTypeScriptJobs is the pure check: one human-readable problem per finding, each naming the job (and step).
func checkTypeScriptJobs(wf tsWorkflow, goPkgs, nodeFiles, modDirs []string) []string {
	problems := checkTypeScriptTriggers(wf.On)
	add := func(job, format string, a ...any) {
		problems = append(problems, fmt.Sprintf("job %s: %s", job, fmt.Sprintf(format, a...)))
	}
	failsClosed := func(s string) bool { return s == "" || s == "false" }
	byPrefix := func(j tsJob, prefix string) (idx []int) {
		for i, s := range j.Steps {
			if strings.HasPrefix(s.Name, prefix) {
				idx = append(idx, i)
			}
		}
		return
	}
	// stepGate checks the common conditions on a step the guard depends on, and that it carries EXACTLY the
	// classifier gate. A step that does not is one a condition can skip, whatever else is right about it.
	stepGate := func(job, what string, s tsStep) {
		if condition(s.If) != classifierGate {
			add(job, "the %s step %q is not gated on `%s` (its `if` is %q): a condition can skip it, and the check goes with it", what, s.Name, classifierGate, s.If)
		}
		if !failsClosed(s.ContinueOnError) {
			add(job, "the %s step %q sets continue-on-error: %s, so its failure no longer fails the job", what, s.Name, s.ContinueOnError)
		}
		if s.WorkingDir != "" {
			add(job, "the %s step %q sets working-directory %q, so its relative paths no longer mean the repository's", what, s.Name, s.WorkingDir)
		}
	}

	// 1. The job set.
	dialects := map[string][]string{}
	var ids []string
	for id := range wf.Jobs {
		if strings.HasPrefix(id, "typescript-tier2") {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	envAt := func(j tsJob, s *tsStep, k string) string {
		if s != nil {
			if v, ok := s.Env[k]; ok {
				return v
			}
		}
		if v, ok := j.Env[k]; ok {
			return v
		}
		return wf.Env[k]
	}
	dialectOf := func(j tsJob, s *tsStep) string {
		if d := envAt(j, s, "CLEAT_TS_DIALECT"); d != "" {
			return d
		}
		return "postgres"
	}
	for _, id := range ids {
		j := wf.Jobs[id]
		var tests *tsStep
		if idx := byPrefix(j, "Tests ("); len(idx) == 1 {
			tests = &j.Steps[idx[0]]
		}
		d := dialectOf(j, tests)
		dialects[d] = append(dialects[d], id)
	}
	if len(ids) == 0 {
		problems = append(problems, "the workflow has no job whose id starts with typescript-tier2: the guard has nothing to check")
	}
	for d := range dialectDSN {
		switch n := len(dialects[d]); {
		case n == 0:
			problems = append(problems, fmt.Sprintf("missing dialect %s: no typescript-tier2 job runs the package on it", d))
		case n > 1:
			problems = append(problems, fmt.Sprintf("dialect %s is claimed by %d jobs (%s): one job per dialect", d, n, strings.Join(dialects[d], ", ")))
		}
	}
	for _, p := range goPkgs {
		if why := unreachable(p, modDirs); why != "" {
			problems = append(problems, fmt.Sprintf("the Go test package %s is never run by ./tests/typescript/...: %s, so no dialect job reaches it", p, why))
		}
	}
	for d, js := range dialects {
		if _, ok := dialectDSN[d]; !ok {
			problems = append(problems, fmt.Sprintf("jobs %s name the dialect %q, which is not postgres, mysql or mssql", strings.Join(js, ", "), d))
		}
	}

	for _, id := range ids {
		j := wf.Jobs[id]

		// 2. The job is enabled and its failure counts.
		if j.If != "" {
			add(id, "the job has an `if` (%q): a condition can disable the whole job, and its own runtime checks go with it", j.If)
		}
		if !failsClosed(j.ContinueOnError) {
			add(id, "the job sets continue-on-error: %s, so its failure does not fail the run", j.ContinueOnError)
		}
		if !j.Needs.IsZero() {
			add(id, "the job has `needs`: a skipped dependency skips this job")
		}
		if j.Defaults.Run.WorkingDir != "" || wf.Defaults.Run.WorkingDir != "" {
			add(id, "a defaults.run.working-directory is set, so ./tests/typescript/... resolves elsewhere")
		}

		// 2b. The classifier, at step 0, writing the output every later step is gated on.
		//
		// The containment checks run over the WHOLE `run:` text, not line by line, because the canonical text
		// (scripts/ci-path-groups.py:CLASSIFIER_RUN) invokes `classify` on one line and passes --github-output on the
		// NEXT, joined by a trailing backslash: anything that asks a question about both on one line reads the
		// canonical step as missing (the tool-applied-to-a-format-it-does-not-model trap this repo keeps meeting).
		// --check owns byte equality; these three substrings only have to hold on the text the shell would run.
		var classified []int
		for i, s := range j.Steps {
			if s.Name == "Path classifier" {
				classified = append(classified, i)
			}
		}
		switch len(classified) {
		case 0:
			add(id, "no step is named `Path classifier`: it must be step 0, and it writes the output every later step is gated on")
		case 1:
			idx := classified[0]
			s := j.Steps[idx]
			if idx != 0 {
				add(id, "the `Path classifier` step is at index %d, not step 0: scripts/ci-path-groups.py --check accepts it only at step 0 (or at step 1 behind an edit-gate sentinel, which this job has none of), and every step before it runs ungated", idx)
			}
			if s.ID != "ci_paths" {
				add(id, "the `Path classifier` step has id %q, not `ci_paths`: every later step's `if:` reads steps.ci_paths.outputs.run, so an id that differs leaves them all reading an unset output", s.ID)
			}
			if s.Env["CI_PATH_GROUP"] != "typescript" {
				add(id, "the `Path classifier` step sets CI_PATH_GROUP to %q, not `typescript`: it would classify for another job's group", s.Env["CI_PATH_GROUP"])
			}
			if s.Env["BASE_SHA"] != "${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}" {
				add(id, "the `Path classifier` step sets BASE_SHA to %q, not the pull_request/merge_group base expression: the classifier script is read from that commit, and any other value (github.sha is the PR's own commit) lets a PR choose its own verdict (cleat#5254)", s.Env["BASE_SHA"])
			}
			if s.If != "" {
				add(id, "the `Path classifier` step carries an `if` (%q): it must run first and unconditionally, or the gate it writes is unset and every step below reads the same unset value", s.If)
			}
			if !failsClosed(s.ContinueOnError) {
				add(id, "the `Path classifier` step sets continue-on-error: %s, so a crash can be hidden", s.ContinueOnError)
			}
			if s.WorkingDir != "" {
				add(id, "the `Path classifier` step sets working-directory %q, so its $RUNNER_TEMP paths may not be the runner's", s.WorkingDir)
			}
			for _, want := range []string{
				`show "$BASE_SHA:scripts/ci-path-groups.py"`,
				"classify",
				`--github-output "$GITHUB_OUTPUT"`,
			} {
				if !strings.Contains(s.Run, want) {
					// %s, not %q: the wanted text can itself contain quotes (`--github-output "$GITHUB_OUTPUT"`),
					// and %q would escape them, so a planted case asserting on the message could not match it.
					add(id, "the `Path classifier` step's run text does not contain `%s`: it must read scripts/ci-path-groups.py from the base commit (BASE_SHA, never the PR's own commit: cleat#5254), run `classify`, and write --github-output $GITHUB_OUTPUT (the canonical text is scripts/ci-path-groups.py:CLASSIFIER_RUN, which --check compares byte for byte)", want)
				}
			}
		default:
			add(id, "%d steps are named `Path classifier` (%v): the guard cannot tell which one writes the gate", len(classified), classified)
		}

		// 2c. No other condition anywhere past the classifier. The universal pass is what makes the per-step checks
		// above sufficient: without it, a step the guard does not nominate could carry any `if:` at all.
		for _, s := range j.Steps {
			if s.Name == "Path classifier" {
				continue
			}
			switch c := condition(s.If); c {
			case "", classifierGate, classifierAlways:
			default:
				add(id, "step %q carries an `if` this guard does not permit (%q): past the classifier every condition is the gate or always() && the gate, because the classifier verdict is the only way this suite may be skipped", s.Name, c)
			}
		}

		// 4. The Tests step is found first: the effective environment is read AT it.
		testIdx := byPrefix(j, "Tests (")
		var tests *tsStep
		switch len(testIdx) {
		case 0:
			add(id, "no step is named `Tests (...)`: the guard is blind to what runs, so it fails")
		case 1:
			tests = &j.Steps[testIdx[0]]
		default:
			add(id, "%d steps are named `Tests (...)`: the guard cannot tell which one is the suite", len(testIdx))
		}

		// 3. Effective environment.
		dialect := dialectOf(j, tests)
		if tests != nil {
			declared := map[string]bool{}
			for _, tok := range strings.Split(envAt(j, tests, "CLEAT_REQUIRE_TOOLCHAINS"), ",") {
				declared[strings.TrimSpace(tok)] = true
			}
			for _, need := range []string{"typescript", "python", dialect} {
				if !declared[need] {
					add(id, "CLEAT_REQUIRE_TOOLCHAINS does not declare %q at the Tests step: without it a missing toolchain or database is a SKIP here, not a failure", need)
				}
			}
			if dsn, ok := dialectDSN[dialect]; ok && envAt(j, tests, dsn) == "" {
				add(id, "%s is not set at the Tests step: this job would have no %s database", dsn, dialect)
			}
		}
		for name := range wf.Env {
			if name == "GOFLAGS" {
				add(id, "GOFLAGS is set at workflow level: it applies to every go test the guard reads, so it is refused whatever its value")
			}
		}
		if _, ok := j.Env["GOFLAGS"]; ok {
			add(id, "GOFLAGS is set at job level: it applies to every go test the guard reads, so it is refused whatever its value")
		}
		for _, s := range j.Steps {
			if _, ok := s.Env["GOFLAGS"]; ok {
				add(id, "GOFLAGS is set on step %q: it applies to the go test the guard reads, so it is refused whatever its value", s.Name)
			}
			if s.Run == "" {
				continue
			}
			if strings.Contains(s.Run, "GITHUB_ENV") {
				add(id, "step %q mentions GITHUB_ENV: a later step could inherit a changed declaration the guard cannot see", s.Name)
			}
			cmds, err := commands(s.Run)
			if err != nil {
				add(id, "step %q cannot be read (%v): the guard fails closed on what it cannot parse", s.Name, err)
				continue
			}
			for _, c := range cmds {
				for _, a := range c.Assigns {
					if n, _, _ := strings.Cut(a, "="); isProtected(n) {
						add(id, "step %q assigns %s in a run: block (%s): the guard reads that variable from env:, so a write changes what it checked", s.Name, n, a)
					}
				}
				for i, w := range c.Argv {
					switch w {
					case "export", "unset", "env", "declare", "typeset", "readonly":
						for _, a := range c.Argv[i+1:] {
							if n, _, _ := strings.Cut(a, "="); isProtected(n) {
								add(id, "step %q uses `%s` on %s: the guard reads that variable from env:, so a write changes what it checked", s.Name, w, n)
							}
						}
					}
				}
			}
		}

		// 4. The Tests step.
		var testsGo []string // the package operands of the Tests command
		if tests != nil {
			stepGate(id, "Tests", *tests)
			for _, l := range controlFlowLines(tests.Run) {
				add(id, "the Tests step %q has control flow or an early exit (%q): the go test beneath it may not run", tests.Name, l)
			}
			cmds, err := commands(tests.Run)
			gt := subcommand(cmds, "go", "test")
			for _, x := range exitsBefore(cmds, func(c command) bool { return len(c.Argv) > 1 && c.Argv[0] == "go" && c.Argv[1] == "test" }) {
				add(id, "the Tests step %q runs `%s` before go test: the step can succeed without running it", tests.Name, x)
			}
			switch {
			case err != nil:
			case len(gt) != 1:
				add(id, "the Tests step %q holds %d visible `go test` commands, and the guard needs exactly one", tests.Name, len(gt))
			default:
				if !gt[0].First {
					add(id, "the Tests step's `go test` does not start its own line, so a preceding && / || / then may skip it")
				}
				_, filters, unknown, operands := goArgs(gt[0].Argv[2:], false)
				for _, f := range filters {
					add(id, "the Tests step passes -%s: a filter selects by name, so a test added later runs on no dialect", f)
				}
				for _, u := range unknown {
					add(id, "the Tests step passes -%s: the guard cannot know whether it takes the next word, so the package operands cannot be read (add it to goTestFlags if it is harmless)", u)
				}
				for _, o := range operands {
					if !strings.HasPrefix(o, "./") || strings.Contains(o, "$") {
						add(id, "the Tests step's operand %q is not a literal ./path: the guard cannot read what it covers", o)
					}
				}
				for _, p := range goPkgs {
					if !anyCovers(operands, p) {
						add(id, "the Tests step does not cover the Go package %s: its tests would run on no dialect through this job", p)
					}
				}
				testsGo = operands
			}
		}

		// 5. The Read step.
		switch idx := byPrefix(j, "Read the result"); len(idx) {
		case 0:
			add(id, "no step is named `Read the result ...`: the failure counts and the listed-versus-passed floor are missing")
		case 1:
			s := j.Steps[idx[0]]
			if condition(s.If) != classifierAlways {
				add(id, "the Read step %q is not `if: %s` (it is %q): a failing test would hide its own name (cleat#3826), and without the gate it would also run on a PR the classifier skipped, where its report does not exist", s.Name, classifierAlways, s.If)
			}
			if !failsClosed(s.ContinueOnError) {
				add(id, "the Read step %q sets continue-on-error: %s", s.Name, s.ContinueOnError)
			}
			cmds, err := commands(s.Run)
			if err != nil {
				break
			}
			gt := subcommand(cmds, "go", "test")
			if len(gt) != 1 {
				add(id, "the Read step holds %d visible `go test` commands (the -list), and the guard needs exactly one", len(gt))
			} else {
				flags, filters, unknown, operands := goArgs(gt[0].Argv[2:], true)
				if flags["list"] != "^Test" {
					add(id, "the Read step's -list pattern is %q, not ^Test: a narrower pattern lowers `listed` and weakens the top >= listed floor", flags["list"])
				}
				for _, f := range filters {
					if f != "list" {
						add(id, "the Read step passes -%s", f)
					}
				}
				for _, u := range unknown {
					add(id, "the Read step passes -%s, which the guard cannot read past", u)
				}
				for _, p := range goPkgs {
					if !anyCovers(operands, p) {
						add(id, "the Read step's -list does not cover the Go package %s, so `listed` would not count it", p)
					}
				}
				if testsGo != nil && strings.Join(operands, " ") != strings.Join(testsGo, " ") {
					add(id, "the Read step lists %v but the Tests step runs %v: `listed` and `top` would measure different packages", operands, testsGo)
				}
			}
			if !strings.Contains(s.Run, `[ "$top" -ge "$listed" ]`) {
				add(id, "the Read step lost its floor `[ \"$top\" -ge \"$listed\" ]`: a test that stopped running would no longer fail the job")
			}
		default:
			add(id, "%d steps are named `Read the result ...`", len(idx))
		}

		// 6. The node step.
		var nodeStepIdx []int
		for i, s := range j.Steps {
			if cmds, err := commands(s.Run); err == nil && len(nodeTests(cmds)) > 0 {
				nodeStepIdx = append(nodeStepIdx, i)
			}
		}
		switch len(nodeStepIdx) {
		case 0:
			add(id, "no node step: nothing runs `node --test`, so the harness tests run on no dialect through this job")
		case 1:
			s := j.Steps[nodeStepIdx[0]]
			stepGate(id, "node", s)
			for _, l := range controlFlowLines(s.Run) {
				add(id, "the node step %q has control flow or an early exit (%q): the node --test beneath it may not run", s.Name, l)
			}
			cmds, _ := commands(s.Run)
			nt := nodeTests(cmds)
			isNode := func(c command) bool { return len(nodeTests([]command{c})) == 1 }
			for _, x := range exitsBefore(cmds, isNode) {
				add(id, "the node step %q runs `%s` before node --test: the step can succeed without running the harness", s.Name, x)
			}
			if len(nt) != 1 {
				add(id, "the node step %q holds %d `node --test` commands, and the guard needs exactly one", s.Name, len(nt))
				break
			}
			if !nt[0].First {
				add(id, "the node step's `node --test` does not start its own line, so a preceding && / || / then may skip it")
			}
			words := map[string]bool{}
			for _, a := range nt[0].Argv[1:] {
				if strings.HasPrefix(a, "-") && a != "--test" {
					add(id, "the node step passes %s: that is a filter, and a test it skips runs on no dialect", a)
				}
				words[a] = true
			}
			declaredWords := map[string]bool{}
			var declaredSeen bool
			for _, l := range shellLines(s.Run) {
				if strings.HasPrefix(l, "declared=") {
					declaredSeen = true
					toks, _ := shellWords(l)
					for _, tk := range toks {
						declaredWords[tk.Text] = true
					}
				}
			}
			if !declaredSeen {
				add(id, "the node step has no `declared=` line: the count of harness tests that must pass is missing")
			}
			for _, f := range nodeFiles {
				if !words[f] {
					add(id, "the node step does not run %s: that test would run on no dialect through this job", f)
				}
				if declaredSeen && !declaredWords[f] {
					add(id, "the node step's `declared=` line does not count %s, so the passed-count floor ignores it", f)
				}
			}
		default:
			var names []string
			for _, i := range nodeStepIdx {
				names = append(names, fmt.Sprintf("%q", j.Steps[i].Name))
			}
			add(id, "ambiguous: %d steps run node --test (%s)", len(nodeStepIdx), strings.Join(names, ", "))
		}

		// 7. The skip budget, 8. order.
		var budget []int
		for i, s := range j.Steps {
			if strings.Contains(s.Run, "scripts/check-skip-budget.sh") {
				budget = append(budget, i)
			}
		}
		if len(budget) == 0 {
			add(id, "no step runs scripts/check-skip-budget.sh: a skip would no longer fail the job")
		}
		for _, i := range budget {
			s := j.Steps[i]
			stepGate(id, "skip budget", s)
			cmds, _ := commands(s.Run)
			ok := false
			for _, c := range subcommand(cmds, "scripts/check-skip-budget.sh") {
				ok = ok || (len(c.Argv) > 1 && c.Argv[1] == id)
			}
			if !ok {
				add(id, "the skip budget step %q is not invoked with the job id %q as its first argument", s.Name, id)
			}
		}
		boot := -1
		for i, s := range j.Steps {
			if strings.TrimSpace(s.Run) == "packages/cleat-ts/bootstrap.sh" {
				boot = i
				// Gate-equality, not "no `if` at all": the bootstrap step is behind the classifier like every other
				// step, so the only condition it may carry is the gate.
				stepGate(id, "bootstrap", s)
			}
		}
		if boot < 0 {
			add(id, "no step runs packages/cleat-ts/bootstrap.sh with no arguments: the toolchain is not installed")
		}
		for _, i := range append(append(testIdx, nodeStepIdx...), budget...) {
			if boot >= 0 && i < boot {
				add(id, "step %q runs before the toolchain bootstrap", j.Steps[i].Name)
			}
		}
	}
	return problems
}

func isProtected(name string) bool {
	for _, p := range protectedNames {
		if p == name {
			return true
		}
	}
	return false
}

func anyCovers(operands []string, dir string) bool {
	for _, o := range operands {
		if covers(o, dir) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------------------------------------------------
// Tests.

func TestTypeScriptEveryJobRunsTheWholeSuiteOnItsDialect(t *testing.T) {
	root := repoRoot(t)
	goPkgs := goTestPackages(t, root)
	modDirs := nestedModuleDirs(t, root)
	nodeFiles, stale := nodeTestFiles(t, root)
	if len(stale) > 0 {
		t.Fatalf("these node test exclusions match no tracked file, so they hide nothing and should go: %v", stale)
	}

	// KNOWN-POSITIVES for the derivations: an empty one would make every check below pass.
	if !contains(goPkgs, "tests/typescript") {
		t.Fatalf("the Go package derivation found %v, which lacks tests/typescript: it is not reading the tree", goPkgs)
	}
	for _, want := range []string{"packages/cleat-ts/testing.test.ts", "examples/ts-workflow/workflow.test.ts"} {
		if !contains(nodeFiles, want) {
			t.Fatalf("the node derivation found %v, which lacks %s: it is not reading the tree", nodeFiles, want)
		}
	}
	for _, f := range nodeFiles {
		if strings.HasPrefix(f, "web/") {
			t.Fatalf("the node derivation includes %s, which belongs to the dashboard", f)
		}
	}

	raw, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "typescript-tier2.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf tsWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("parsing typescript-tier2.yml: %v", err)
	}
	if problems := checkTypeScriptJobs(wf, goPkgs, nodeFiles, modDirs); len(problems) > 0 {
		t.Fatalf("the TypeScript tier-2 jobs do not each run the whole suite on their dialect:\n  - %s\n\n"+
			"First run the change on that dialect: this guard proves a test is selected and its job enabled, not that it passes.",
			strings.Join(problems, "\n  - "))
	}
	for id, j := range wf.Jobs {
		if strings.HasPrefix(id, "typescript-tier2") {
			t.Logf("%s: dialect %s, Go packages %v, node files %v, toolchains declared %q",
				id, dialectOfJob(wf, j), goPkgs, nodeFiles, firstNonEmpty(j.Env["CLEAT_REQUIRE_TOOLCHAINS"], wf.Env["CLEAT_REQUIRE_TOOLCHAINS"]))
		}
	}
}

func dialectOfJob(wf tsWorkflow, j tsJob) string {
	return firstNonEmpty(j.Env["CLEAT_TS_DIALECT"], wf.Env["CLEAT_TS_DIALECT"], "postgres")
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// fixtureClassifier is the classifier step. In the real file scripts/ci-path-groups.py --check compares this text byte
// for byte with CLASSIFIER_RUN; here only what the guard reads is needed, but the SHAPE is the same on purpose: the
// `classify` invocation is line-continued, so a guard that asked a question about `classify` and --github-output on
// ONE line would fail the canonical step rather than accept it.
const fixtureClassifier = `      - name: Path classifier
        id: ci_paths
        env:
          CI_PATH_GROUP: typescript
          BASE_SHA: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}
        run: |
          # the canonical text is in scripts/ci-path-groups.py
          d="$RUNNER_TEMP/ci-path-classifier"
          git init -q "$d" \
            && git -C "$d" show "$BASE_SHA:scripts/ci-path-groups.py" > "$d.py" \
            && python3 "$d.py" classify --repo "$d" --rev "$GITHUB_SHA" \
                 --github-output "$GITHUB_OUTPUT" \
            || echo "::warning::path classifier exited $? -- every step below runs"
`

// fixtureJob renders one passing job. postgres inherits its declaration and DSN from the workflow level, as the real file
// does. Every step but the classifier carries the gate, which is what a passing job looks like now.
func fixtureJob(id, dialect string) string {
	env := ""
	if dialect != "postgres" {
		env = fmt.Sprintf("    env:\n      CLEAT_REQUIRE_TOOLCHAINS: typescript,python,%s\n      CLEAT_TS_DIALECT: %s\n      %s: dsn\n", dialect, dialect, dialectDSN[dialect])
	}
	return strings.NewReplacer("ID", id, "DIALECT", dialect, "ENV", env,
		"CLASSIFIER", fixtureClassifier, "GATE", classifierGate, "ALWAYS", classifierAlways).Replace(`  ID:
    name: ID
ENV    steps:
CLASSIFIER      - name: Install the pinned toolchain
        if: GATE
        run: packages/cleat-ts/bootstrap.sh
      - name: Tests (the suite, on DIALECT)
        if: GATE
        run: |
          set -o pipefail
          go test -count=1 -timeout 25m -json ./tests/typescript/... | tee ID-report.json > /dev/null
      - name: The test harness runs a built module
        if: GATE
        run: |
          set -o pipefail
          node --test a.test.ts b.test.ts | tee node-report.txt
          declared=$({ grep -hcE '^test\(' a.test.ts b.test.ts || true; } | awk '{s += $1} END {print s + 0}')
      - name: Read the result (failures)
        if: ALWAYS
        run: |
          f=ID-report.json
          echo "TIMED OUT (go test -timeout, not a test failure):" >&2
          listed=$(go test -list '^Test' ./tests/typescript/... | grep -c '^Test' || true)
          [ "$top" -ge "$listed" ] || { echo "only $top of $listed passed" >&2; exit 1; }
      - name: "Skip budget (zero)"
        if: GATE
        run: scripts/check-skip-budget.sh ID ID-report.json
`)
}

const fixtureHead = `name: fixture
on:
  push:
    branches: [main]
    paths:
      - "packages/cleat-ts/**"
  pull_request:
    branches: [main, develop, "release/**"]
    types: [opened, synchronize, reopened, edited]
  merge_group:
env:
  CLEAT_REQUIRE_TOOLCHAINS: typescript,postgres,python
  CLEAT_TEST_POSTGRES: dsn
jobs:
`

func fixtureBase() string {
	return fixtureHead + fixtureJob("typescript-tier2", "postgres") + fixtureJob("typescript-tier2-mysql", "mysql") + fixtureJob("typescript-tier2-mssql", "mssql")
}

// TestTypeScriptJobGuardSeesEveryPlantedShape holds the guard to a case for each way a job could stop running the suite,
// each against a passing base. A guard that has only run on a tree where it passes has not been shown able to fail.
func TestTypeScriptJobGuardSeesEveryPlantedShape(t *testing.T) {
	goPkgs := []string{"tests/typescript", "tests/typescript/sub"}
	nodeFiles := []string{"a.test.ts", "b.test.ts"}
	var modDirs []string
	const (
		pg    = "typescript-tier2"
		mysql = "typescript-tier2-mysql"
		mssql = "typescript-tier2-mssql"
	)
	goLine := "go test -count=1 -timeout 25m -json ./tests/typescript/... |"
	testsStep := "      - name: Tests ("

	// A step's NAME line plus its gate line is unique inside a job block; the bare gate line is NOT, because every step
	// carries it and plantIn replaces the FIRST match without failing on several. Anchored on the gate alone, a plant
	// lands on the bootstrap step -- the first step of every fixture job -- and the case goes red for the wrong reason.
	off := func(step string) string { return "      - name: " + step + "\n" }
	gateOf := func(step string) string { return off(step) + "        if: " + classifierGate + "\n" }
	readGate := off("Read the result (failures)") + "        if: " + classifierAlways + "\n"

	type plant struct {
		name, job, old, new string
		want                []string // every one must appear in the problems; none = a negative control
	}
	cases := []plant{
		{"0 base (negative control)", "", "", "", nil},
		{"1 today's by-name list", mysql, goLine, "go test -count=1 -timeout 25m -json -run '^(TestA|TestB)$' ./tests/typescript/... |", []string{mysql, "-run"}},
		{"2 -run on a continuation line", mysql, goLine, "go test -count=1 -timeout 25m -json \\\n            -run X ./tests/typescript/... |", []string{"-run"}},
		{"3 -skip", mssql, "-json ./tests", "-json -skip TestA ./tests", []string{"-skip"}},
		{"4 -short", pg, "-json ./tests", "-json -short ./tests", []string{"-short"}},
		{"5 a package operand without /...", pg, "./tests/typescript/... |", "./tests/typescript/ |", []string{"tests/typescript/sub"}},
		{"6 a commented-out filter (negative control)", pg, "          set -o pipefail\n          go test", "          set -o pipefail\n          # go test -run X ./tests/typescript/...\n          go test", nil},
		{"7 mssql declares today's list", mssql, "typescript,python,mssql", "typescript,mssql", []string{"python"}},
		{"8 mysql declares the wrong dialect", mysql, "typescript,python,mysql", "typescript,python,postgres", []string{"mysql"}},
		{"9 mysql without its DSN", mysql, "      CLEAT_TEST_MYSQL: dsn\n", "", []string{"CLEAT_TEST_MYSQL"}},
		{"10 mssql claims mysql's dialect", mssql, "CLEAT_TS_DIALECT: mssql", "CLEAT_TS_DIALECT: mysql", []string{"missing dialect mssql"}},
		{"11 node line without b.test.ts", mysql, "node --test a.test.ts b.test.ts", "node --test a.test.ts", []string{"b.test.ts"}},
		{"12 declared line without b.test.ts", mysql, "grep -hcE '^test\\(' a.test.ts b.test.ts", "grep -hcE '^test\\(' a.test.ts", []string{"b.test.ts", "declared"}},
		{"13 no node step", mssql, "node --test a.test.ts b.test.ts", "echo a.test.ts b.test.ts", []string{"no node step"}},
		{"14 Read -list narrower than Tests", pg, "-list '^Test' ./tests/typescript/...", "-list '^Test' ./tests/typescript/", []string{"-list"}},
		{"15 Read without its floor", mysql, `[ "$top" -ge "$listed" ] ||`, `[ "$top" -ge 0 ] ||`, []string{"floor"}},
		{"16 Tests step renamed", mysql, testsStep, "      - name: Run (", []string{"Tests ("}},
		{"17 skip budget under another id", mysql, "check-skip-budget.sh typescript-tier2-mysql", "check-skip-budget.sh typescript-tier2", []string{"skip budget"}},
		{"19 job disabled by if", mysql, "    name: typescript-tier2-mysql\n", "    name: x\n    if: ${{ false }}\n", []string{mysql, "`if`"}},
		{"20 job disabled by a condition", mssql, "    name: typescript-tier2-mssql\n", "    name: x\n    if: github.event_name == 'nope'\n", []string{"`if`"}},
		{"21 node step disabled", mssql, gateOf("The test harness runs a built module"), off("The test harness runs a built module") + "        if: ${{ false }}\n", []string{"node step", "`if`"}},
		{"22 Tests step disabled", pg, gateOf("Tests (the suite, on postgres)"), off("Tests (the suite, on postgres)") + "        if: false\n", []string{"Tests", "`if`"}},
		{"23 Tests step continue-on-error", pg, "      - name: Tests (the suite, on postgres)\n", "      - name: Tests (the suite, on postgres)\n        continue-on-error: true\n", []string{"continue-on-error"}},
		{"24 job continue-on-error", mysql, "    name: typescript-tier2-mysql\n", "    name: x\n    continue-on-error: true\n", []string{"continue-on-error"}},
		{"25 Read step loses always()", mysql, readGate, off("Read the result (failures)") + "        if: " + classifierGate + "\n", []string{"always()"}},
		{"26 Read step gate wrapped in ${{ }} (negative control)", mysql, readGate, off("Read the result (failures)") + "        if: ${{ " + classifierAlways + " }}\n", nil},
		{"27 job GOFLAGS", mysql, "    steps:\n", "      GOFLAGS: -run=TestA\n    steps:\n", []string{"GOFLAGS"}},
		{"28 Tests step env overrides the declaration", mysql, "      - name: Tests (the suite, on mysql)\n", "      - name: Tests (the suite, on mysql)\n        env:\n          CLEAT_REQUIRE_TOOLCHAINS: typescript,mysql\n", []string{"python"}},
		{"29 needs", mssql, "    name: typescript-tier2-mssql\n", "    name: x\n    needs: [other]\n", []string{"`needs`"}},
		{"30 skip budget disabled", mysql, gateOf(`"Skip budget (zero)"`), off(`"Skip budget (zero)"`) + "        if: false\n", []string{"skip budget", "`if`"}},
		{"31 workflow working-directory", "", "jobs:\n", "defaults:\n  run:\n    working-directory: sub\njobs:\n", []string{"working-directory"}},
		{"32 -coverpkg supplies the operand", mysql, goLine, "go test -count=1 -timeout 25m -json ./tests/typescript -coverpkg ./tests/typescript/... |", []string{"-coverpkg", "tests/typescript/sub", mysql}},
		{"33 --run double dash", mssql, "-json ./tests", "-json --run=TestA ./tests", []string{"-run"}},
		{"34 Read -list narrowed", pg, "-list '^Test'", "-list '^TestTypeScriptLabel'", []string{"^Test"}},
		{"35 inline prefix assignment", mysql, "          go test -count=1", "          CLEAT_REQUIRE_TOOLCHAINS=typescript go test -count=1", []string{"CLEAT_REQUIRE_TOOLCHAINS", "assigns"}},
		{"36 export GOFLAGS", mssql, "          go test -count=1", "          export GOFLAGS=-run=TestA\n          go test -count=1", []string{"GOFLAGS", "export"}},
		{"37 GITHUB_ENV", pg, testsStep + "the suite, on postgres)", "      - name: Sneak\n        run: echo \"CLEAT_REQUIRE_TOOLCHAINS=typescript\" >> \"$GITHUB_ENV\"\n" + testsStep + "the suite, on postgres)", []string{"GITHUB_ENV"}},
		{"38 a second node --test step", mysql, "      - name: Read the result (failures)\n", "      - name: Extra\n        run: node --test a.test.ts\n      - name: Read the result (failures)\n", []string{"ambiguous", "node --test"}},
		{"39 an unterminated quote", mssql, "set -o pipefail\n          go test", "set -o pipefail\n          echo \"oops\n          go test", []string{"Tests (the suite, on mssql)", "quote"}},
		{"40 node filter", pg, "node --test a.test.ts", "node --test --test-name-pattern=X a.test.ts", []string{"--test-name-pattern"}},
		{"41 node behind &&", mysql, "          node --test a.test.ts b.test.ts", "          false && node --test a.test.ts b.test.ts", []string{"does not start its own line"}},
		{"42 node under an if", mssql, "          node --test a.test.ts b.test.ts", "          if false; then\n          node --test a.test.ts b.test.ts\n          fi", []string{"control flow"}},
		{"43 an early exit before node", pg, "          node --test a.test.ts b.test.ts", "          exit 0\n          node --test a.test.ts b.test.ts", []string{"control flow"}},
		{"44 exit behind && before node", pg, "          node --test a.test.ts b.test.ts", "          [ -z \"${RUN_HARNESS:-}\" ] && exit 0\n          node --test a.test.ts b.test.ts", []string{"before node --test"}},
		{"45 exit behind || before go test", mysql, "          go test -count=1", "          [ -n \"$X\" ] || exit 0\n          go test -count=1", []string{"before go test"}},
		{"46 exit after node (negative control)", pg, "node --test a.test.ts b.test.ts | tee node-report.txt", "node --test a.test.ts b.test.ts | tee node-report.txt || { echo bad >&2; exit 1; }", nil},

		// 47-63 exercise the classifier gate. Each asserts on the TEXT of the finding, not only that one exists: a
		// second predicate supplies "some problem" for most of these, so a status-only case would certify a guard that
		// had lost the check it is named after.
		{"47 the classifier step is deleted", mysql, fixtureClassifier, "", []string{"Path classifier", "step 0"}},
		{"48 the classifier names another group", pg, "          CI_PATH_GROUP: typescript", "          CI_PATH_GROUP: multidb", []string{"CI_PATH_GROUP"}},
		{"49 the classifier's id is misspelt", pg, "        id: ci_paths", "        id: cipaths", []string{"ci_paths"}},
		{"50 the Tests step is gated on another condition", pg, gateOf("Tests (the suite, on postgres)"), off("Tests (the suite, on postgres)") + "        if: github.event_name == 'pull_request'\n", []string{"Tests", "github.event_name == 'pull_request'"}},
		{"51 the Tests step loses its gate", pg, gateOf("Tests (the suite, on postgres)"), off("Tests (the suite, on postgres)"), []string{"Tests", classifierGate}},
		{"52 the Tests step is gated on always() alone", pg, gateOf("Tests (the suite, on postgres)"), off("Tests (the suite, on postgres)") + "        if: always()\n", []string{"Tests", "always()"}},
		{"53 the node step loses its gate", mysql, gateOf("The test harness runs a built module"), off("The test harness runs a built module"), []string{"node step", classifierGate}},
		{"54 the skip-budget step loses its gate", mysql, gateOf(`"Skip budget (zero)"`), off(`"Skip budget (zero)"`), []string{"Skip budget", classifierGate}},
		{"55 the Read step loses the gate but keeps always()", mysql, readGate, off("Read the result (failures)") + "        if: always()\n", []string{"Read the result", classifierGate}},
		{"56 the Read step is gated on something else", mssql, readGate, off("Read the result (failures)") + "        if: always() && github.event_name != 'merge_group'\n", []string{"Read the result", "github.event_name != 'merge_group'"}},
		{"57 a toolchain step gains an if", pg, gateOf("Install the pinned toolchain"), off("Install the pinned toolchain") + "        if: ${{ !cancelled() }}\n", []string{"Install the pinned toolchain", "does not permit"}},
		{"58 a step is inserted before the classifier", mssql, fixtureClassifier, "      - name: Ahead of it\n        run: echo hi\n" + fixtureClassifier, []string{"step 0"}},
		{"59 the classifier sets continue-on-error", mssql, "        id: ci_paths\n", "        id: ci_paths\n        continue-on-error: true\n", []string{"continue-on-error"}},
		{"60 the classifier no longer extracts the script", pg, `show "$BASE_SHA:scripts/ci-path-groups.py"`, `show "$BASE_SHA:ci-path-groups.py"`, []string{`show "$BASE_SHA:scripts/ci-path-groups.py"`, "does not contain"}},
		{"61 the classifier no longer writes the gate's output", pg, `--github-output "$GITHUB_OUTPUT"`, `--github-output "$OUT"`, []string{`--github-output "$GITHUB_OUTPUT"`, "does not contain"}},
		{"62a the classifier reads the PR's own commit again", pg, `show "$BASE_SHA:scripts/ci-path-groups.py"`, `show FETCH_HEAD:scripts/ci-path-groups.py`, []string{`show "$BASE_SHA:scripts/ci-path-groups.py"`, "does not contain"}},
		{"62b the classifier's BASE_SHA is the PR's own commit", pg, "          BASE_SHA: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}", "          BASE_SHA: ${{ github.sha }}", []string{"BASE_SHA", "github.sha", "cleat#5254"}},
		{"62c the classifier has no BASE_SHA", pg, "          BASE_SHA: ${{ github.event.pull_request.base.sha || github.event.merge_group.base_sha }}\n", "", []string{"BASE_SHA", "cleat#5254"}},
		{"62 the classifier carries an if", mysql, "        id: ci_paths\n", "        id: ci_paths\n        if: always()\n", []string{"Path classifier", "`if`"}},
		{"63 the classifier sets working-directory", mysql, "        id: ci_paths\n", "        id: ci_paths\n        working-directory: sub\n", []string{"Path classifier", "working-directory"}},

		// 64-71 pin the `on:` block. A workflow that never starts fails nothing; the declared required contexts only
		// report if pull_request fires unrestricted and merge_group fires in the queue. Each asserts the finding's text,
		// not only that one exists.
		{"64 pull_request re-adds a paths filter", "", "  pull_request:\n    branches: [main, develop, \"release/**\"]\n", "  pull_request:\n    paths:\n      - \"packages/cleat-ts/**\"\n    branches: [main, develop, \"release/**\"]\n", []string{"pull_request", "paths"}},
		{"65 pull_request gains paths-ignore", "", "  pull_request:\n    branches: [main, develop, \"release/**\"]\n", "  pull_request:\n    paths-ignore:\n      - \"docs/**\"\n    branches: [main, develop, \"release/**\"]\n", []string{"pull_request", "paths-ignore"}},
		{"66 pull_request gains branches-ignore", "", "  pull_request:\n    branches: [main, develop, \"release/**\"]\n", "  pull_request:\n    branches-ignore: [develop]\n    branches: [main, develop, \"release/**\"]\n", []string{"pull_request", "branches-ignore"}},
		{"67 merge_group is removed", "", "  merge_group:\n", "", []string{"merge_group"}},
		{"68 pull_request is removed", "", "  pull_request:\n    branches: [main, develop, \"release/**\"]\n    types: [opened, synchronize, reopened, edited]\n", "", []string{"pull_request"}},
		{"69 pull_request loses develop from its branches", "", "    branches: [main, develop, \"release/**\"]\n", "    branches: [main, \"release/**\"]\n", []string{"pull_request", "develop"}},
		{"70 pull_request loses edited", "", "    types: [opened, synchronize, reopened, edited]\n", "    types: [opened, synchronize, reopened]\n", []string{"edited"}},
		{"71 push re-adds develop", "", "  push:\n    branches: [main]\n", "  push:\n    branches: [main, develop]\n", []string{"push", "develop"}},
		{"72 push trigger is removed", "", "  push:\n    branches: [main]\n    paths:\n      - \"packages/cleat-ts/**\"\n", "", []string{"push"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text := fixtureBase()
			if c.old != "" {
				text = plantIn(t, text, c.job, c.old, c.new)
			}
			var wf tsWorkflow
			if err := yaml.Unmarshal([]byte(text), &wf); err != nil {
				t.Fatalf("the planted fixture does not parse: %v\n%s", err, text)
			}
			problems := strings.Join(checkTypeScriptJobs(wf, goPkgs, nodeFiles, modDirs), "\n")
			if c.want == nil {
				if problems != "" {
					t.Fatalf("a negative control produced problems:\n%s", problems)
				}
				return
			}
			for _, w := range c.want {
				if !strings.Contains(problems, w) {
					t.Errorf("want %q in the problems, got:\n%s", w, problems)
				}
			}
		})
	}

	t.Run("the base fixture declares three jobs", func(t *testing.T) {
		if got := fixtureBase(); strings.Count(got, "typescript-tier2") < 6 {
			t.Fatalf("the base fixture is malformed:\n%s", got)
		}
	})

	t.Run("shellWords", func(t *testing.T) {
		toks, err := shellWords(`echo "a go test -run X" | tee f`)
		if err != nil || len(toks) != 5 || toks[1].Text != "a go test -run X" || !toks[1].Quoted || !toks[2].Op || toks[2].Text != "|" {
			t.Fatalf("got %+v, %v", toks, err)
		}
		cmds, err := commands(`listed=$(go test -list '^Test' ./a/... | grep -c '^Test' || true)`)
		if err != nil || len(subcommand(cmds, "go", "test")) != 1 || subcommand(cmds, "go", "test")[0].First {
			t.Fatalf("the $( form: %+v, %v", cmds, err)
		}
		cmds, _ = commands(`echo "TIMED OUT (go test -timeout, not a test failure):" >&2`)
		if len(subcommand(cmds, "go", "test")) != 0 {
			t.Fatalf("a go test inside quotes was read as a command: %+v", cmds)
		}
		cmds, _ = commands(`go test -json ./a 2>&1 | tee r.json > /dev/null`)
		if g := subcommand(cmds, "go", "test"); len(g) != 1 || len(g[0].Argv) != 4 || !g[0].First || len(subcommand(cmds, "tee")) != 1 {
			t.Fatalf("redirections: %+v", cmds)
		}
	})

	t.Run("goArgs", func(t *testing.T) {
		_, f, u, ops := goArgs([]string{"-count=1", "-timeout", "20m", "-json", "./tests/typescript/..."}, false)
		if len(f) != 0 || len(u) != 0 || len(ops) != 1 || ops[0] != "./tests/typescript/..." {
			t.Fatalf("plain: filters=%v unknown=%v operands=%v", f, u, ops)
		}
		_, _, u, ops = goArgs([]string{"-coverpkg", "./a/...", "./b"}, false)
		if len(u) != 1 || u[0] != "coverpkg" || len(ops) != 1 || ops[0] != "./b" {
			t.Fatalf("-coverpkg: unknown=%v operands=%v (the consumed word must not be an operand)", u, ops)
		}
		// Fail closed by design: a boolean flag the guard does not model is refused, because it cannot know the arity.
		_, _, u, ops = goArgs([]string{"-race", "./a/..."}, false)
		if len(u) != 1 || u[0] != "race" || len(ops) != 0 {
			t.Fatalf("-race: unknown=%v operands=%v", u, ops)
		}
	})

	t.Run("unreachable packages", func(t *testing.T) {
		for _, c := range []struct {
			dir  string
			mods []string
			want string
		}{
			{"tests/typescript", nil, ""},
			{"tests/typescript/sub", nil, ""},
			{"tests/typescript/_extra", nil, "_extra"},
			{"tests/typescript/a/.hid", nil, ".hid"},
			{"tests/typescript/vendor", nil, "vendor"},
			{"tests/typescript/nested", []string{"tests/typescript/nested"}, "nested module"},
			{"tests/typescript/nested/deep", []string{"tests/typescript/nested"}, "nested module"},
			{"tests/typescript", []string{"tests/typescript"}, ""},
		} {
			got := unreachable(c.dir, c.mods)
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("unreachable(%q, %v) = %q, want mention of %q", c.dir, c.mods, got, c.want)
			}
		}
		wf := fixtureBase()
		var w tsWorkflow
		if err := yaml.Unmarshal([]byte(wf), &w); err != nil {
			t.Fatal(err)
		}
		got := strings.Join(checkTypeScriptJobs(w, []string{"tests/typescript", "tests/typescript/_extra", "tests/typescript/nest"}, nodeFiles, []string{"tests/typescript/nest"}), "\n")
		for _, want := range []string{"_extra", "nested module"} {
			if !strings.Contains(got, want) {
				t.Errorf("want %q in the problems, got:\n%s", want, got)
			}
		}
	})

	t.Run("covers", func(t *testing.T) {
		for _, c := range []struct {
			op, dir string
			want    bool
		}{
			{"./tests/typescript/...", "tests/typescript/sub", true},
			{"./tests/typescript/...", "tests/typescript", true},
			{"./tests/typescript/...", "tests/typescriptx", false},
			{"./tests/typescript", "tests/typescript/sub", false},
			{"./tests/typescript/", "tests/typescript", true},
			{"tests/typescript/...", "tests/typescript", false},
			{"./tests/$X/...", "tests/typescript", false},
		} {
			if got := covers(c.op, c.dir); got != c.want {
				t.Errorf("covers(%q, %q) = %v, want %v", c.op, c.dir, got, c.want)
			}
		}
	})
}

// plantIn applies one replacement inside the named job's block (or anywhere when job is empty) and FAILS if it changed
// nothing: a replacement that matches nothing would otherwise leave the base in place and every case would pass vacuously.
func plantIn(t *testing.T, text, job, old, new string) string {
	t.Helper()
	lo, hi := 0, len(text)
	if job != "" {
		lo = strings.Index(text, "\n  "+job+":\n")
		if lo < 0 {
			t.Fatalf("the fixture has no job %s", job)
		}
		lo++
		if next := strings.Index(text[lo+1:], "\n  typescript-tier2"); next >= 0 {
			hi = lo + 1 + next + 1
		}
	}
	seg := text[lo:hi]
	if !strings.Contains(seg, old) {
		t.Fatalf("the fixture did not change: %q does not occur in job %q", old, job)
	}
	return text[:lo] + strings.Replace(seg, old, new, 1) + text[hi:]
}

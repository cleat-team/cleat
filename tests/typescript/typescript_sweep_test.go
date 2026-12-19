// This file runs untagged in the TypeScript tier-2 jobs (cleat#4184): the differential sweep is part of the suite, not a
// tag-gated experiment. Every difference it finds is disposed of in one place that this file checks -- a pin in the tables
// below whose DIVERGENCES.md row has Kind loud, a block's sweepFixes/sweepWrappers entry, or a sweepVendorReported entry for
// a conversion the guest cannot intercept -- so an area with an unlisted difference still fails the job, and a case that
// starts to agree fails as a stale pin. Those jobs carry a skip budget of zero, and under their CLEAT_REQUIRE_TOOLCHAINS
// declaration no test here can skip for a missing Node or npm: the sweep tests fail instead (needNodeAtLeast, sweepNPMInstall).

package typescript

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The differential sweep (cleat#4184): one case list, run in the guest and in Node, compared line by line. A difference is
// disposed only by a pin below (loud, with its DIVERGENCES.md row) or by a block that fixes or throws it, and every area that
// still has an unpinned one fails as "unlisted" by design. The surface is not closed: what the corpus does not reach is listed
// in DIVERGENCES.md's "What the sweep does not cover".

const sweepCorpus = "tests/typescript/testdata/conformance/sweep_builtins.ts"

// sweepAreas maps the corpus export to its area name. The guest takes the ABI (snake_case) name of the export. `prelude` holds the
// per-block tamper controls and `errors` the shape of every patched method; both agree with Node by construction.
var sweepAreas = []string{"intl", "number", "date", "regex", "string", "json", "binary", "web", "prelude", "errors"}

// sweepRequiredAreas are the surfaces TASK.md names. TablesAreConsistent requires each to be in sweepAreas with a non-empty core, so
// an area cannot be dropped by deleting its entry.
var sweepRequiredAreas = []string{"intl", "number", "date", "regex", "string", "json", "binary", "web"}

func sweepExport(area string) string { return "sweep" + strings.ToUpper(area[:1]) + area[1:] }
func sweepABI(area string) string    { return "sweep_" + area }

// ---- the tables ------------------------------------------------------------------------------------------------------------
//
// Every table is an empty literal filled from init() through a register helper, which panics on a duplicate key: with several
// init() files (one per block, plus the native pins) no order can make a last writer win.

// sweepPair pins a difference that is LOUD (the guest throws). Row is the case label as it appears in backticks in a
// packages/cleat-ts/DIVERGENCES.md row. pendingFinish is the harness's "row not written yet" marker: checkPins reports such an
// entry as an unfinished note instead of an error, and refuses one the moment a row names its label. NodeByMajor is for a
// version-split case only: Node major -> its exact outcome, and Node is then empty.
type sweepPair struct {
	Row, Guest, Node string
	NodeByMajor      map[int]string
}

// sweepAccepted is keyed by the full line label.
var sweepAccepted = map[string]sweepPair{}

// sweepVendor is a difference the guest cannot intercept because the operation has no call site in its own code (a conversion
// QuickJS does in C). It is reported, never silently listed: Guest != Node, and Site names the vendored function that does it.
type sweepVendor struct {
	Row, Guest, Node string
	NodeByMajor      map[int]string
	Site             string // "crates/cleat-js-plugin/vendor/rquickjs-sys/quickjs/<file>.c:<function>"
	Op               string // the operation the guest cannot intercept
	Why              string // only "no-call-site"
}

var sweepVendorReported = map[string]sweepVendor{}

// npmLoadFailure is a core package the guest cannot load at all. Guest is exactly "init-throws:<ctor>/<name>" or
// "build-refused:<name>"; Node is the evidence that Node builds and runs the same source: its first case line.
type npmLoadFailure struct{ Row, Guest, Node string }

var sweepNPMLoadFailures = map[string]npmLoadFailure{}

// sweepNPMPackages are the core packages the guest loads and agrees with Node on; sweepNPMLoadFailures holds the rest. Every
// sweepCoreNPM package is in exactly one.
var sweepNPMPackages = []string{"zod", "date_fns", "lodash_es", "uuid"}

// sweepNeedsGuestPins holds the guest's exact outcome for each case that needs a global some Node lacks. UNMEASURED until the first
// run fills it: an unpinned `needs` case is an error that prints the value to pin.
var sweepNeedsGuestPins = map[string]string{}

// fixSpec describes one fix- block. Kind is "post" (a default-shape fix only) or "post+throw" (a fix plus the owner-decision
// throws on the same methods, one Proxy per method). Throws are the labels of the loud cases the block makes throw: each exists,
// starts `throws:RangeError` and has a sweepAccepted pin.
type fixSpec struct {
	Kind       string
	BroadClass string
	Seeded     []string // label prefixes of the seeded families: <prefix>#<nnnn>, at least sweepSeededFloor members, all agreeing
	Controls   []string // agreeing inputs inside the broad class that the guard must NOT match
	Fixed      []string // the cases the block fixes (red-before names one)
	Throws     []string
}

// sweepFixes is keyed by a fix- block of packages/cleat-ts/builtins.ts.
var sweepFixes = map[string]fixSpec{}

// wrapperSpec describes one loud- block: a pure throw wrapper with no fix.
type wrapperSpec struct {
	BroadClass          string
	Controls, Divergent []string
}

// sweepWrappers is keyed by a loud- block of packages/cleat-ts/builtins.ts.
var sweepWrappers = map[string]wrapperSpec{}

// sweepPresencePin is what a patched method reports about itself: its toString text (it must still contain "[native code]") and
// the trap log of one call made with a logging Proxy as its options argument, which is whatever the same call logs with the block
// off.
type sweepPresencePin struct {
	Native string
	Traps  []string
}

// sweepGuestPresence is keyed by PATCHED METHOD, never by block: "Number.prototype.toLocaleString", "RegExp", ...
var sweepGuestPresence = map[string]sweepPresencePin{}

func registerOnce[V any](table string, m map[string]V, key string, v V) {
	if _, dup := m[key]; dup {
		panic(fmt.Sprintf("sweep: %s already has an entry for %q (a table entry is registered once)", table, key))
	}
	m[key] = v
}

func registerAccepted(label string, p sweepPair) {
	registerOnce("sweepAccepted", sweepAccepted, label, p)
}
func registerVendor(label string, v sweepVendor) {
	registerOnce("sweepVendorReported", sweepVendorReported, label, v)
}
func registerNeedsPin(label, guest string) {
	registerOnce("sweepNeedsGuestPins", sweepNeedsGuestPins, label, guest)
}
func registerFix(block string, s fixSpec) { registerOnce("sweepFixes", sweepFixes, block, s) }
func registerWrapper(block string, s wrapperSpec) {
	registerOnce("sweepWrappers", sweepWrappers, block, s)
}
func registerPresence(method string, p sweepPresencePin) {
	registerOnce("sweepGuestPresence", sweepGuestPresence, method, p)
}
func registerNPMLoadFailure(pkg string, f npmLoadFailure) {
	registerOnce("sweepNPMLoadFailures", sweepNPMLoadFailures, pkg, f)
}

// sweepSeededFloor is the smallest seeded family a post fix may rest on (plan rule P4). The family is generated by the corpus, so
// the count is read from the run: a member is a line labelled <prefix>#<nnnn>.
const sweepSeededFloor = 2000

const pendingFinish = "pending-finish"

// ---- the row filter and the run's shared state ------------------------------------------------------------------------------

// sweepRun is shared by every compareSweep call of one test process, so the filter's zero-match failure, the stale-entry pass and
// the seeded counts see the whole run and not the one area in front of them.
var sweepRun = struct {
	selected int                  // lines the filter let through
	ran      int                  // compareSweep calls
	lines    map[string]sweepLine // every label of the run, unfiltered
	areas    map[string]int       // compareSweep calls per area
}{lines: map[string]sweepLine{}, areas: map[string]int{}}

type sweepLine struct{ Guest, Node string }

// sweepFilterValue is CLEAT_SWEEP_ROWS, a regexp over the line label.
func sweepFilterValue() string { return os.Getenv("CLEAT_SWEEP_ROWS") }

func sweepFilter(t *testing.T) *regexp.Regexp {
	t.Helper()
	v := sweepFilterValue()
	if v == "" {
		return nil
	}
	re, err := regexp.Compile(v)
	if err != nil {
		t.Fatalf("CLEAT_SWEEP_ROWS=%q is not a regexp: %v", v, err)
	}
	return re
}

// TestMain turns a filter that selected zero lines into a failure. It runs after every test, so it sees the builtins run and the
// npm run together; a per-test check cannot, because a filter may select rows of only one of them. With no filter, or when no
// sweep test ran, it does nothing.
func TestMain(m *testing.M) {
	code := m.Run()
	if v := sweepFilterValue(); v != "" && sweepRun.ran > 0 && sweepRun.selected == 0 && code == 0 {
		fmt.Fprintf(os.Stderr, "FAIL: CLEAT_SWEEP_ROWS=%q selected zero of the %d lines the sweep ran: a filter that matches nothing compared nothing, and that is a harness failure, not a pass\n", v, len(sweepRun.lines))
		code = 1
	}
	os.Exit(code)
}

// ---- running the corpus ---------------------------------------------------------------------------------------------------

// nodeSweep bundles the corpus with the guest's own esbuild flags and runs one export in Node, with the locale and zone the guest
// has (en-US, UTC). Nothing under test is skipped: a failure here is the harness's.
func nodeSweep(t *testing.T, root, src, export string) []string {
	t.Helper()
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.mjs")
	esbuild := filepath.Join(root, "packages", "cleat-ts", "node_modules", ".bin", "esbuild")
	if out, err := exec.Command(esbuild, filepath.Join(root, src), "--bundle", "--format=esm", "--target=es2020",
		"--outfile="+bundle, "--log-level=warning").CombinedOutput(); err != nil {
		t.Fatalf("bundling %s for Node: %v\n%s", src, err, out)
	}
	runner := "globalThis.__cleat_sweep_oracle = true;\nglobalThis.__cleat_result = (s) => process.stdout.write(s);\n" +
		"const m = await import(\"./bundle.mjs\");\nm[process.argv[2]]();\n"
	if err := os.WriteFile(filepath.Join(dir, "runner.mjs"), []byte(runner), 0o644); err != nil {
		t.Fatal(err)
	}
	locale := os.Getenv("CLEAT_SWEEP_ORACLE_LOCALE")
	if locale == "" {
		locale = "en_US.UTF-8"
	}
	env := append(os.Environ(), "TZ=UTC", "LC_ALL="+locale, "LANG="+locale)
	pre := exec.Command("node", "-p", "const o=Intl.DateTimeFormat().resolvedOptions(); o.locale+' '+o.timeZone")
	pre.Env = env
	if out, err := pre.Output(); err != nil || strings.TrimSpace(string(out)) != "en-US UTC" {
		t.Fatalf("the oracle must run as en-US/UTC (the guest's locale and zone); it reports %q (err %v)", strings.TrimSpace(string(out)), err)
	}
	cmd := exec.Command("node", filepath.Join(dir, "runner.mjs"), export)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running %s in Node: %v\n%s", export, err, out)
	}
	var lines []string
	if err := json.Unmarshal(out, &lines); err != nil {
		t.Fatalf("Node printed something that is not a JSON array of strings: %v\n%.300s", err, out)
	}
	return lines
}

// splitSweepLine splits "<label> => <outcome>" at the first " => ": runCases refuses a case name containing one, so the first
// is always the separator, whatever the outcome text holds.
func splitSweepLine(l string) (label, outcome string, ok bool) {
	i := strings.Index(l, " => ")
	if i < 0 {
		return "", "", false
	}
	outcome = l[i+4:]
	for _, p := range []string{"v:", "throws:", "n/a", "render-error:"} {
		if strings.HasPrefix(outcome, p) {
			return l[:i], outcome, true
		}
	}
	return "", "", false
}

// sweepVerdict is what one line of the run amounts to.
type sweepVerdict string

const (
	verdictAgree       sweepVerdict = "agree"
	verdictTolerated   sweepVerdict = "tolerated"
	verdictVendor      sweepVerdict = "V vendor-reported"
	verdictUnlisted    sweepVerdict = "unlisted"
	verdictPairChanged sweepVerdict = "pair changed"
	verdictPinAgrees   sweepVerdict = "stale pin"
	verdictNoMajor     sweepVerdict = "no recorded Node outcome"
)

// expectedNode is the Node outcome an entry records for the running major: NodeByMajor[major] when the case is version-split,
// else Node.
func expectedNode(node string, byMajor map[int]string, major int) (string, bool) {
	if byMajor == nil {
		return node, true
	}
	v, ok := byMajor[major]
	return v, ok
}

// classifySweepLine decides one line against the three tables. It is pure so each arm can be fed a temporary entry.
func classifySweepLine(label, guest, node string, major int) (sweepVerdict, string) {
	if p, ok := sweepAccepted[label]; ok {
		want, have := expectedNode(p.Node, p.NodeByMajor, major)
		switch {
		case !have:
			return verdictNoMajor, fmt.Sprintf("version-split case %q has no recorded Node %d outcome: UNMEASURED on this Node", label, major)
		case guest == node:
			return verdictPinAgrees, fmt.Sprintf("pinned as guest %s / node %s but the case now agrees (%s): remove the pin", p.Guest, want, guest)
		case guest == p.Guest && node == want && strings.HasPrefix(guest, "throws:"):
			return verdictTolerated, ""
		}
		return verdictPairChanged, fmt.Sprintf("pinned as guest %s / node %s", p.Guest, want)
	}
	if v, ok := sweepVendorReported[label]; ok {
		want, have := expectedNode(v.Node, v.NodeByMajor, major)
		switch {
		case !have:
			return verdictNoMajor, fmt.Sprintf("version-split case %q has no recorded Node %d outcome: UNMEASURED on this Node", label, major)
		case guest == node:
			return verdictPinAgrees, fmt.Sprintf("reported as vendored (%s) with guest %s / node %s but the case now agrees (%s): remove the entry", v.Site, v.Guest, want, guest)
		case guest == v.Guest && node == want:
			return verdictVendor, ""
		}
		return verdictPairChanged, fmt.Sprintf("reported as vendored (%s) with guest %s / node %s", v.Site, v.Guest, want)
	}
	if guest == node {
		return verdictAgree, ""
	}
	return verdictUnlisted, ""
}

var needsLabel = regexp.MustCompile(` \[needs [^\]]+\]`)

// checkNeedsPin compares the guest's outcome of a `needs` case with its pin. A case with no pin is an error that prints the value
// to pin, so a Node that lacks the global (n/a) never leaves the guest side unmeasured.
func checkNeedsPin(label, guest string) string {
	if !needsLabel.MatchString(label) {
		return ""
	}
	pin, ok := sweepNeedsGuestPins[label]
	switch {
	case !ok:
		return fmt.Sprintf("needs case %q has no guest pin (guest %s): add it to sweepNeedsGuestPins", label, guest)
	case pin != guest:
		return fmt.Sprintf("needs pin changed for %q: pinned %s, guest %s", label, pin, guest)
	}
	return ""
}

// compareSweep reports every difference: a harness failure is fatal, a difference is an error unless it is a pinned loud pair.
func compareSweep(t *testing.T, area string, guest, node []string) {
	t.Helper()
	// These read the UNFILTERED lines, so a filter that selects one area cannot make another area's run look empty.
	if len(node) == 0 {
		t.Fatalf("%s: no cases ran, so nothing was compared", area)
	}
	if len(guest) != len(node) {
		t.Fatalf("%s: the guest printed %d cases and Node %d, so they ran different code", area, len(guest), len(node))
	}
	filter := sweepFilter(t)
	nv, major := nodeVersion(t)
	type diff struct{ Label, Guest, Node, Kind, Detail string }
	var diffs []diff
	seen := map[string]bool{}
	agree, tolerated, vendored, considered := 0, 0, 0, 0
	var unavailable []diff
	for i := range node {
		gl, go_, gok := splitSweepLine(guest[i])
		nl, no, nok := splitSweepLine(node[i])
		if !gok || !nok {
			t.Fatalf("%s: malformed line %q / %q", area, guest[i], node[i])
		}
		if gl != nl {
			t.Fatalf("%s: line %d is a different case on each side: %q vs %q", area, i, gl, nl)
		}
		if seen[gl] {
			t.Fatalf("%s: duplicate label %q", area, gl)
		}
		seen[gl] = true
		sweepRun.lines[gl] = sweepLine{go_, no}
		// Harness failures first: a guest renderer failure must not hide behind a Node-side n/a.
		if strings.HasPrefix(go_, "render-error:") || strings.HasPrefix(no, "render-error:") || (go_ == "n/a" && no != "n/a") {
			t.Fatalf("%s: harness failure at %q: guest %s, node %s", area, gl, go_, no)
		}
		if filter != nil && !filter.MatchString(gl) {
			continue // neither compared nor counted
		}
		considered++
		sweepRun.selected++
		if msg := checkNeedsPin(gl, go_); msg != "" {
			diffs = append(diffs, diff{gl, go_, no, "needs pin", msg})
		}
		if no == "n/a" {
			// A case marked `needs` that this Node lacks: nothing to compare against, so it is neither agreement nor a difference.
			// Its guest outcome was checked against its pin above, and is logged and written to the report.
			unavailable = append(unavailable, diff{gl, go_, no, "", ""})
			t.Logf("%s: not compared on this Node: %q, guest %s", area, gl, go_)
			continue
		}
		v, detail := classifySweepLine(gl, go_, no, major)
		switch v {
		case verdictNoMajor:
			t.Fatalf("%s: %s", area, detail)
		case verdictAgree:
			agree++
		case verdictTolerated:
			tolerated++
		case verdictVendor:
			vendored++
		default:
			diffs = append(diffs, diff{gl, go_, no, string(v), detail})
		}
	}
	sweepRun.ran++
	sweepRun.areas[area]++
	t.Logf("%s: %d cases, %d selected, %d agree, %d tolerated, %d vendor-reported, %d not available on this Node, %d differ, on Node %s",
		area, len(node), considered, agree, tolerated, vendored, len(unavailable), len(diffs), nv)
	if dir := os.Getenv("CLEAT_SWEEP_REPORT"); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		b, _ := json.MarshalIndent(diffs, "", " ")
		_ = os.WriteFile(filepath.Join(dir, area+".json"), b, 0o644)
		ub, _ := json.MarshalIndent(unavailable, "", " ")
		_ = os.WriteFile(filepath.Join(dir, area+".unavailable.json"), ub, 0o644)
	}
	if len(diffs) > 0 {
		sort.Slice(diffs, func(i, j int) bool { return diffs[i].Label < diffs[j].Label })
		var sb strings.Builder
		for i, d := range diffs {
			if i == 60 {
				break
			}
			fmt.Fprintf(&sb, "  %s: %s\n    guest: %s\n    node:  %s\n", d.Kind, d.Label, d.Guest, d.Node)
			if d.Detail != "" {
				fmt.Fprintf(&sb, "    %s\n", d.Detail)
			}
		}
		t.Errorf("%s: %d of %d cases differ from Node and are not pinned (or a pin no longer holds):\n%s", area, len(diffs), len(node), sb.String())
	}
}

// labelArea is the part of a label before its first "/": the area, or the npm package.
func labelArea(label string) string {
	if i := strings.Index(label, "/"); i >= 0 {
		return label[:i]
	}
	return label
}

// staleEntries names every entry of the label-keyed tables whose case did not appear in the run, ignoring those outside the
// filter and those of an area this process did not run. ran is the set of areas to judge; lines is every label seen.
func staleEntries(filter *regexp.Regexp, ran map[string]bool, lines map[string]sweepLine) []string {
	var out []string
	check := func(table, label string) {
		if !ran[labelArea(label)] {
			return
		}
		if filter != nil && !filter.MatchString(label) {
			return
		}
		if _, ok := lines[label]; !ok {
			out = append(out, fmt.Sprintf("%s has an entry for %q, and no case of that label ran: the case was renamed or removed", table, label))
		}
	}
	for l := range sweepAccepted {
		check("sweepAccepted", l)
	}
	for l := range sweepNeedsGuestPins {
		check("sweepNeedsGuestPins", l)
	}
	for l := range sweepVendorReported {
		check("sweepVendorReported", l)
	}
	sort.Strings(out)
	return out
}

// seededStats counts the members of one seeded family (<prefix>#<nnnn>) and how many of them disagree with Node.
func seededStats(lines map[string]sweepLine, prefix string) (members, disagree int) {
	re := regexp.MustCompile("^" + regexp.QuoteMeta(prefix) + "#[0-9]{4}")
	for label, l := range lines {
		if re.MatchString(label) {
			members++
			if l.Guest != l.Node {
				disagree++
			}
		}
	}
	return
}

// checkSeededFamily is the floor and the all-agree rule of plan P4 over one family.
func checkSeededFamily(prefix string, members, disagree int) error {
	if members < sweepSeededFloor {
		return fmt.Errorf("seeded family %q has %d members, below the floor of %d", prefix, members, sweepSeededFloor)
	}
	if disagree > 0 {
		return fmt.Errorf("seeded family %q has %d of %d members that disagree with Node", prefix, disagree, members)
	}
	return nil
}

// checkRunSpecs is the run-time half of the fix and wrapper specs, over the labels of the run: every Controls label that belongs to
// an area this process ran exists and agrees, every Divergent label exists, and every Seeded family meets the floor. A failure
// names the block.
func checkRunSpecs(filter *regexp.Regexp, ran map[string]bool, lines map[string]sweepLine) []string {
	var out []string
	inScope := func(label string) bool { return ran[labelArea(label)] && (filter == nil || filter.MatchString(label)) }
	control := func(block, kind, label string) {
		if !inScope(label) {
			return
		}
		l, ok := lines[label]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s: %s %q does not exist in the run", block, kind, label))
		case l.Guest != l.Node:
			out = append(out, fmt.Sprintf("%s: %s %q does not agree with Node (guest %s, node %s)", block, kind, label, l.Guest, l.Node))
		}
	}
	for block, f := range sweepFixes {
		for _, c := range f.Controls {
			control(block, "control", c)
		}
		for _, c := range f.Fixed {
			control(block, "fixed case", c)
		}
		for _, th := range f.Throws {
			if inScope(th) {
				if _, ok := lines[th]; !ok {
					out = append(out, fmt.Sprintf("%s: throw case %q does not exist in the run", block, th))
				}
			}
		}
		for _, prefix := range f.Seeded {
			if !inScope(prefix + "#0000") {
				continue
			}
			m, d := seededStats(lines, prefix)
			if err := checkSeededFamily(prefix, m, d); err != nil {
				out = append(out, block+": "+err.Error())
			}
		}
	}
	for block, w := range sweepWrappers {
		for _, c := range w.Controls {
			control(block, "control", c)
		}
		for _, d := range w.Divergent {
			if inScope(d) {
				if _, ok := lines[d]; !ok {
					out = append(out, fmt.Sprintf("%s: divergent case %q does not exist in the run", block, d))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// sweepStart snapshots which areas have run, so sweepEnd judges only the areas its own test ran (two tests share one process).
func sweepStart() map[string]int {
	s := map[string]int{}
	for a, n := range sweepRun.areas {
		s[a] = n
	}
	return s
}

// sweepEnd is run once after every compareSweep call of a test: the stale pass and the spec checks need the whole run's labels, and
// compareSweep sees one area. An area this test did not run is not judged, so `-run .../web` does not call every other pin stale.
func sweepEnd(t *testing.T, start map[string]int) {
	t.Helper()
	filter := sweepFilter(t)
	ran := map[string]bool{}
	for a, n := range sweepRun.areas {
		if n > start[a] {
			ran[a] = true
		}
	}
	for _, m := range staleEntries(filter, ran, sweepRun.lines) {
		t.Error(m)
	}
	for _, m := range checkRunSpecs(filter, ran, sweepRun.lines) {
		t.Error(m)
	}
}

// buildAllSweepEntries is the comma-separated ABI entry list of the corpus module: one build serves every area and the presence
// reporter.
func buildAllSweepEntries() string {
	var e []string
	for _, a := range sweepAreas {
		e = append(e, sweepABI(a))
	}
	return strings.Join(append(e, "sweep_presence"), ",")
}

// TestTypeScriptSweepBuiltinsAgreeWithNode runs every area's case list in the guest and in Node (24 or newer), from ONE guest build.
func TestTypeScriptSweepBuiltinsAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	if v := sweepFilterValue(); v != "" {
		t.Logf("CLEAT_SWEEP_ROWS=%q: only the lines whose label matches are compared and counted", v)
	}
	start := sweepStart()
	wasm := buildModule(t, root, sweepCorpus, buildAllSweepEntries())
	for _, area := range sweepAreas {
		t.Run(area, func(t *testing.T) {
			g, _ := guestEntry(t, wasm, sweepCorpus, sweepABI(area))
			compareSweep(t, area, g, nodeSweep(t, root, sweepCorpus, sweepExport(area)))
		})
	}
	sweepEnd(t, start)
}

// The npm packages (cleat#4184): workflow code's most-used libraries, each from a test-only dependency directory with an exact
// lockfile that the test installs with `npm ci --ignore-scripts`. Both bundlers resolve a bare import by walking up from the
// source file, so both find testdata/sweep_npm/node_modules, and no workflow outside that directory can.
var sweepCoreNPM = []string{"zod", "date_fns", "lodash_es", "uuid"}

const sweepNPMDir = "tests/typescript/testdata/sweep_npm"

// sweepLockfile returns the lockfile the audit judges and its path. CLEAT_SWEEP_LOCKFILE names another file to audit instead (a
// test hook: the audit's refusals cannot otherwise be exercised without editing the real lockfile). The override is logged, and
// sweepNPMInstall refuses to install when it passes the audit yet differs from the real lockfile, so the hook can only refuse.
func sweepLockfile(t *testing.T, root string) (path string, b []byte) {
	t.Helper()
	path = filepath.Join(root, sweepNPMDir, "package-lock.json")
	if o := os.Getenv("CLEAT_SWEEP_LOCKFILE"); o != "" {
		t.Logf("CLEAT_SWEEP_LOCKFILE=%s: auditing this file instead of %s", o, path)
		path = o
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, b
}

// auditSweepLockfile is the audit: every package resolves under the npm registry, carries an integrity hash, is not a link, and has
// no install script.
func auditSweepLockfile(lock []byte) error {
	var l struct {
		Packages map[string]struct {
			Resolved, Integrity string
			HasInstallScript    bool
			Link                bool
		}
	}
	if err := json.Unmarshal(lock, &l); err != nil {
		return fmt.Errorf("package-lock.json: %v", err)
	}
	if len(l.Packages) == 0 {
		return errors.New("package-lock.json lists no packages, so the audit judged nothing")
	}
	names := make([]string, 0, len(l.Packages))
	for n := range l.Packages {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == "" {
			continue
		}
		p := l.Packages[name]
		if !strings.HasPrefix(p.Resolved, "https://registry.npmjs.org/") || p.Integrity == "" || p.HasInstallScript || p.Link {
			return fmt.Errorf("sweep_npm lockfile audit refused %q: resolved %q, integrity %q, install script %v, link %v", name, p.Resolved, p.Integrity, p.HasInstallScript, p.Link)
		}
	}
	return nil
}

// sweepNPMInstall installs the audited lockfile. The order is the point: read the lockfile, audit it, and only then consult the
// marker (the sha256 of the audited bytes, written after a good install), so an install the marker vouches for is never exempt
// from the audit, and a refusal never skips.
func sweepNPMInstall(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, sweepNPMDir)
	path, lock := sweepLockfile(t, root)
	if err := auditSweepLockfile(lock); err != nil {
		t.Fatalf("%v", err)
	}
	real, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(real) != string(lock) {
		t.Fatalf("%s passes the audit but is not the lockfile npm would install (%s/package-lock.json): CLEAT_SWEEP_LOCKFILE can refuse, never substitute", path, sweepNPMDir)
	}
	sum := sha256.Sum256(lock)
	want := hex.EncodeToString(sum[:])
	marker := filepath.Join(dir, "node_modules", ".cleat-sweep-lock-sha256")
	if got, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(got)) == want {
		t.Logf("sweep_npm: node_modules was installed from this audited lockfile (marker %s), not running npm ci", want[:12])
		return
	}
	if _, err := exec.LookPath("npm"); err != nil {
		if toolchainRequired("typescript") {
			t.Fatalf("npm is missing but %s declares typescript", requireToolchainEnv)
		}
		t.Skip("npm is not installed")
	}
	// `npm ci` deletes node_modules and installs exactly the audited lockfile, so a dependency tree left by an earlier lock is never
	// reused: the presence of npm's hidden lockfile says nothing about which versions it describes.
	t.Logf("sweep_npm: running npm ci --ignore-scripts for lockfile sha256 %s", want[:12])
	cmd := exec.Command("npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("npm ci in sweep_npm: %v\n%s", err, out)
	}
	if err := os.WriteFile(marker, []byte(want+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTypeScriptSweepNPMPackagesAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	sweepNPMInstall(t, root)
	start := sweepStart()
	for _, pkg := range sweepNPMPackages {
		t.Run(pkg, func(t *testing.T) {
			src := sweepNPMDir + "/" + pkg + ".ts"
			compareSweep(t, pkg, guestResult(t, root, src, "sweep_npm"), nodeSweep(t, root, src, "sweepNpm"))
		})
	}
	sweepEnd(t, start)
}

// ---- TablesAreConsistent: the structural checks (no toolchain) ---------------------------------------------------------------
//
// Every check is a pure function over a sweepTables value and a repository root, so a self-test can hand it a temporary tree and a
// temporary entry. Each is a no-op on empty tables and on a tree with no blocks.

type sweepTables struct {
	Areas           []string
	Accepted        map[string]sweepPair
	Vendor          map[string]sweepVendor
	Needs           map[string]string
	Fixes           map[string]fixSpec
	Wrappers        map[string]wrapperSpec
	NPMPackages     []string
	NPMLoadFailures map[string]npmLoadFailure
	Presence        map[string]sweepPresencePin
}

func liveSweepTables() sweepTables {
	return sweepTables{sweepAreas, sweepAccepted, sweepVendorReported, sweepNeedsGuestPins, sweepFixes, sweepWrappers,
		sweepNPMPackages, sweepNPMLoadFailures, sweepGuestPresence}
}

type sweepProblems struct{ errs, notes []string }

func (p *sweepProblems) errf(format string, a ...any) {
	p.errs = append(p.errs, fmt.Sprintf(format, a...))
}
func (p *sweepProblems) notef(format string, a ...any) {
	p.notes = append(p.notes, fmt.Sprintf(format, a...))
}

const (
	sweepCorpusDir  = "tests/typescript/testdata/conformance/sweep"
	builtinsTS      = "packages/cleat-ts/builtins.ts"
	divergencesMD   = "packages/cleat-ts/DIVERGENCES.md"
	vendoredQuickJS = "crates/cleat-js-plugin/vendor/rquickjs-sys/quickjs"
)

func readIfExists(root, rel string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// divRow is one row of a DIVERGENCES.md table: its cells and the Kind its third cell declares.
type divRow struct {
	Cells []string
	Kind  string // "loud", "silent" or ""
	Text  string // the whole row
}

// parseDivergences reads every table row with at least five cells. A pipe inside backticks is not a cell separator.
func parseDivergences(md string) []divRow {
	var rows []divRow
	for _, line := range strings.Split(md, "\n") {
		if !strings.HasPrefix(line, "|") || strings.HasPrefix(line, "|--") || strings.HasPrefix(line, "| ---") {
			continue
		}
		var cells []string
		var cur strings.Builder
		in := false
		for _, r := range strings.TrimPrefix(line, "|") {
			switch {
			case r == '`':
				in = !in
				cur.WriteRune(r)
			case r == '|' && !in:
				cells = append(cells, strings.TrimSpace(cur.String()))
				cur.Reset()
			default:
				cur.WriteRune(r)
			}
		}
		if s := strings.TrimSpace(cur.String()); s != "" {
			cells = append(cells, s)
		}
		if len(cells) < 5 {
			continue
		}
		kind := ""
		switch k := strings.ToLower(cells[2]); {
		case strings.Contains(k, "silent"):
			kind = "silent"
		case strings.Contains(k, "loud"):
			kind = "loud"
		}
		rows = append(rows, divRow{cells, kind, line})
	}
	return rows
}

func rowsNaming(rows []divRow, text string) []divRow {
	var out []divRow
	for _, r := range rows {
		if strings.Contains(r.Text, "`"+text+"`") {
			out = append(out, r)
		}
	}
	return out
}

var labelShape = regexp.MustCompile(`^([a-z_0-9]+)/(.+?)(?: \[needs [^\]]+\])?(?: \{(?:icu|ucd)\})?$`)

// corpusHasCase reports whether a label names a case written in its corpus source: a line-anchored `{ name: "<name>"` in
// sweep/<area>.ts (or the npm package's source). A generated label (<name>#<nnnn>) has no line of its own and is not looked up.
func corpusHasCase(root string, tb sweepTables, label string) (found bool, why string) {
	m := labelShape.FindStringSubmatch(label)
	if m == nil {
		return false, "is not shaped <area>/<case name>"
	}
	area, name := m[1], m[2]
	var rel string
	switch {
	case contains(tb.Areas, area):
		rel = sweepCorpusDir + "/" + area + ".ts"
	case contains(sweepCoreNPM, area):
		rel = sweepNPMDir + "/" + area + ".ts"
	default:
		return false, fmt.Sprintf("names the area %q, which is neither a sweep area nor an npm package", area)
	}
	src, ok := readIfExists(root, rel)
	if !ok {
		return false, "its corpus source " + rel + " does not exist"
	}
	if regexp.MustCompile(`#[0-9]{4}`).MatchString(name) {
		return true, ""
	}
	q := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name)
	re := regexp.MustCompile(`(?m)^\s*\{\s*name:\s*"` + regexp.QuoteMeta(q) + `"`)
	if !re.MatchString(src) {
		return false, fmt.Sprintf("is not a line-anchored case `{ name: %q` in %s", q, rel)
	}
	return true, ""
}

var coreExport = regexp.MustCompile(`(?m)^export const core\b[^\n=]*=\s*\[`)

// coreBody returns the text of an area file's exported `core` array literal: from after its `[` to the first line that is exactly
// `];`.
func coreBody(src string) (body string, start int, ok bool) {
	loc := coreExport.FindStringIndex(src)
	if loc == nil {
		return "", 0, false
	}
	end := strings.Index(src[loc[1]:], "\n];")
	if end < 0 {
		return "", 0, false
	}
	return src[loc[1] : loc[1]+end], loc[1], true
}

// checkCoverage is the coverage floor: every required area is in sweepAreas, with a corpus file that exports a non-empty `core` and
// a runner in sweep_builtins.ts, and `prelude` and `errors` are areas too.
func checkCoverage(root string, tb sweepTables, p *sweepProblems) {
	for _, a := range append(append([]string{}, sweepRequiredAreas...), "prelude", "errors") {
		if !contains(tb.Areas, a) {
			p.errf("coverage floor: the area %q is not in sweepAreas", a)
		}
	}
	corpus, ok := readIfExists(root, sweepCorpus)
	if !ok {
		p.errf("coverage floor: %s does not exist", sweepCorpus)
	}
	for _, a := range tb.Areas {
		rel := sweepCorpusDir + "/" + a + ".ts"
		src, ok := readIfExists(root, rel)
		if !ok {
			p.errf("coverage floor: the area %q has no corpus file %s", a, rel)
			continue
		}
		body, _, ok := coreBody(src)
		if !ok {
			p.errf("coverage floor: %s does not export `const core = [ ... ];` (the closing `];` on its own line)", rel)
		} else if !strings.Contains(body, "name:") {
			p.errf("coverage floor: %s exports an empty `core`: an area with no cases compared nothing", rel)
		}
		if ok && !strings.Contains(corpus, fmt.Sprintf("runCases(%q, %s.core)", a, a)) {
			p.errf("coverage floor: %s does not run the area %q (`runCases(%q, %s.core)`)", sweepCorpus, a, a, a)
		}
		if !strings.Contains(corpus, "export function "+sweepExport(a)+"(") {
			p.errf("coverage floor: %s does not export %s", sweepCorpus, sweepExport(a))
		}
	}
	if ok && !strings.Contains(corpus, "export function sweepPresence(") {
		p.errf("coverage floor: %s does not export sweepPresence", sweepCorpus)
	}
}

// checkPins is the pin tables' shape and their link to the corpus and to DIVERGENCES.md.
func checkPins(root string, tb sweepTables, p *sweepProblems) {
	md, _ := readIfExists(root, divergencesMD)
	rows := parseDivergences(md)
	for _, label := range sortedKeys(tb.Accepted) {
		e := tb.Accepted[label]
		if !strings.HasPrefix(e.Guest, "throws:") {
			p.errf("sweepAccepted[%q]: the guest side %q is not a throw: only a LOUD difference is pinned (rule L)", label, e.Guest)
		}
		if e.NodeByMajor == nil && (e.Node == "" || strings.HasPrefix(e.Node, "render-error:") || e.Node == "n/a") {
			p.errf("sweepAccepted[%q]: the Node side %q is not an outcome", label, e.Node)
		}
		if _, both := tb.Vendor[label]; both {
			p.errf("%q is in both sweepAccepted and sweepVendorReported", label)
		}
		if ok, why := corpusHasCase(root, tb, label); !ok {
			p.errf("sweepAccepted[%q]: the label %s", label, why)
		}
		if e.Row == pendingFinish {
			if len(rowsNaming(rows, label)) > 0 {
				p.errf("sweepAccepted[%q]: Row is %q but DIVERGENCES.md already has a row naming it: set Row to the case label", label, pendingFinish)
			}
			p.notef("sweepAccepted[%q] is pending-finish: its DIVERGENCES.md row has not been written", label)
			continue
		}
		named := rowsNaming(rows, e.Row)
		if len(named) == 0 {
			p.errf("sweepAccepted[%q]: no DIVERGENCES.md row names `%s`", label, e.Row)
			continue
		}
		linked := false
		for _, r := range named {
			if strings.Contains(r.Text, "`"+label+"`") {
				linked = true
				if r.Kind != "loud" {
					p.errf("sweepAccepted[%q]: its DIVERGENCES.md row has Kind %q, not loud", label, r.Kind)
				}
			}
		}
		if !linked {
			p.errf("sweepAccepted[%q]: the row named `%s` does not contain the case in backticks", label, e.Row)
		}
	}
	for _, label := range sortedKeys(tb.Needs) {
		if ok, why := corpusHasCase(root, tb, label); !ok {
			p.errf("sweepNeedsGuestPins[%q]: the label %s", label, why)
		}
		if !needsLabel.MatchString(label) {
			p.errf("sweepNeedsGuestPins[%q]: the label carries no `[needs ...]`", label)
		}
	}
}

var (
	fixBlockRe  = regexp.MustCompile(`(?m)^\s*if \(on\("(fix-[a-z0-9-]+)"\)\)`)
	loudBlockRe = regexp.MustCompile(`(?m)^\s*if \(on\("(loud-[a-z0-9-]+)"\)\)`)
	anyBlockRe  = regexp.MustCompile(`(?m)^\s*if \(on\("[^"]*"\)\)`)
	tamperSetRe = regexp.MustCompile(`(?m)//\s*tamper set:\s*(.+)$`)
)

// builtinsBlock is one `if (on("<name>"))` block of builtins.ts: its name and its text, which includes the comment lines directly
// above the `if` and everything up to the next block, so a `// tamper set:` line may sit in either.
type builtinsBlock struct{ Name, Text string }

func parseBlocks(src string, re *regexp.Regexp) []builtinsBlock {
	lines := strings.Split(src, "\n")
	starts := []int{}
	for i, l := range lines {
		if anyBlockRe.MatchString(l) {
			starts = append(starts, i)
		}
	}
	var out []builtinsBlock
	for k, i := range starts {
		m := re.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		end := len(lines)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		from := i
		for from > 0 {
			tl := strings.TrimSpace(lines[from-1])
			if k > 0 && from-1 <= starts[k-1] {
				break
			}
			if strings.HasPrefix(tl, "//") || strings.HasPrefix(tl, "*") || strings.HasPrefix(tl, "/*") || strings.HasSuffix(tl, "*/") {
				from--
				continue
			}
			break
		}
		out = append(out, builtinsBlock{m[1], strings.Join(lines[from:end], "\n")})
	}
	return out
}

// checkBlocks is the key-equality of sweepFixes and sweepWrappers with the blocks of builtins.ts, by prefix and separately; with no
// builtins.ts, both maps must be empty. It returns the blocks it found for the tamper check.
func checkBlocks(root string, tb sweepTables, p *sweepProblems) (fix, loud []builtinsBlock) {
	for _, k := range sortedKeys(tb.Fixes) {
		if !strings.HasPrefix(k, "fix-") {
			p.errf("sweepFixes[%q]: a key must be a fix- block; a loud- block belongs in sweepWrappers", k)
		}
	}
	for _, k := range sortedKeys(tb.Wrappers) {
		if !strings.HasPrefix(k, "loud-") {
			p.errf("sweepWrappers[%q]: a key must be a loud- block; a fix- block belongs in sweepFixes", k)
		}
	}
	src, ok := readIfExists(root, builtinsTS)
	if !ok {
		if len(tb.Fixes)+len(tb.Wrappers) > 0 {
			p.errf("%s does not exist but sweepFixes/sweepWrappers have entries", builtinsTS)
		}
		return nil, nil
	}
	fix, loud = parseBlocks(src, fixBlockRe), parseBlocks(src, loudBlockRe)
	cmp := func(kind string, blocks []builtinsBlock, keys []string) {
		have := map[string]bool{}
		for _, b := range blocks {
			have[b.Name] = true
			if !contains(keys, b.Name) {
				p.errf("%s has the block %q and no %s entry names it", builtinsTS, b.Name, kind)
			}
		}
		for _, k := range keys {
			if !have[k] {
				p.errf("%s[%q] names no block of %s", kind, k, builtinsTS)
			}
		}
	}
	cmp("sweepFixes", fix, sortedKeys(tb.Fixes))
	cmp("sweepWrappers", loud, sortedKeys(tb.Wrappers))
	return fix, loud
}

// checkSpecs is the per-entry shape of sweepFixes and sweepWrappers. The >=2,000-member seeded floor cannot be read from source,
// because the corpus generates the family: it is enforced where the family exists, in checkRunSpecs, on every run.
func checkSpecs(root string, tb sweepTables, p *sweepProblems) {
	pinnedThrow := func(label string) bool {
		e, ok := tb.Accepted[label]
		return ok && strings.HasPrefix(e.Guest, "throws:")
	}
	exists := func(block, what, label string) {
		if ok, why := corpusHasCase(root, tb, label); !ok {
			p.errf("%s: %s %q %s", block, what, label, why)
		}
	}
	for _, block := range sortedKeys(tb.Fixes) {
		f := tb.Fixes[block]
		switch f.Kind {
		case "post":
			if len(f.Throws) > 0 {
				p.errf("%s: Kind post has Throws; a block that throws is post+throw", block)
			}
		case "post+throw":
			if len(f.Throws) == 0 {
				p.errf("%s: Kind post+throw has no Throws", block)
			}
		default:
			p.errf("%s: Kind %q is neither post nor post+throw", block, f.Kind)
		}
		if f.BroadClass == "" {
			p.errf("%s: no BroadClass", block)
		}
		if len(f.Seeded) == 0 {
			p.errf("%s: no Seeded family (the floor of %d members is read from the run)", block, sweepSeededFloor)
		}
		for _, s := range f.Seeded {
			if !contains(tb.Areas, labelArea(s)) {
				p.errf("%s: Seeded prefix %q does not start with a sweep area", block, s)
			}
		}
		if len(f.Controls) == 0 {
			p.errf("%s: no Controls: an agreeing input inside the broad class that the guard must not match", block)
		}
		// Controls and Fixed are checked in the run (checkRunSpecs), not against the corpus text: the corpus
		// generates some of them with `+` concatenation (sweep/intl.ts builds "number/toLocaleString() on " + n),
		// so there is no literal `{ name: ... }` line for corpusHasCase to find. Throws and Divergent are literal.
		for _, th := range f.Throws {
			exists(block, "throw case", th)
			e, ok := tb.Accepted[th]
			switch {
			case !ok:
				p.errf("%s: throw case %q has no sweepAccepted pin", block, th)
			case !strings.HasPrefix(e.Guest, "throws:RangeError"):
				p.errf("%s: throw case %q is pinned %q, not a throws:RangeError", block, th, e.Guest)
			}
		}
	}
	for _, block := range sortedKeys(tb.Wrappers) {
		w := tb.Wrappers[block]
		if w.BroadClass == "" {
			p.errf("%s: no BroadClass", block)
		}
		if len(w.Controls) == 0 {
			p.errf("%s: no Controls", block)
		}
		if len(w.Divergent) == 0 {
			p.errf("%s: no Divergent case: the nearest case the wrapper makes throw", block)
		}
		for _, c := range w.Controls {
			exists(block, "control", c)
		}
		for _, d := range w.Divergent {
			exists(block, "divergent case", d)
			if !pinnedThrow(d) {
				p.errf("%s: divergent case %q is not pinned as a throw in sweepAccepted", block, d)
			}
		}
	}
}

// tamperNames are the bindings every block's tamper control replaces whatever the block's own set is.
var tamperAlways = []string{"Reflect.apply", "Function.prototype.call", "Function.prototype.apply"}

// checkTamper is G9: every fix- and loud- block has a `prelude/tamper/<block>` case in sweep/prelude.ts, between that block's region
// markers inside `core`, which calls tamper("<name>") for Reflect.apply, Function.prototype.call, Function.prototype.apply and every
// name of the block's `// tamper set:` comment, and restores in `finally`.
func checkTamper(root string, blocks []builtinsBlock, p *sweepProblems) {
	if len(blocks) == 0 {
		return
	}
	src, ok := readIfExists(root, sweepCorpusDir+"/prelude.ts")
	if !ok {
		p.errf("G9: %s/prelude.ts does not exist, and %s has blocks", sweepCorpusDir, builtinsTS)
		return
	}
	body, bodyStart, coreOK := coreBody(src)
	for _, b := range blocks {
		set := tamperSetRe.FindStringSubmatch(b.Text)
		if set == nil {
			p.errf("G9: the block %q has no `// tamper set: a, b, c` comment, directly above it or inside it", b.Name)
			continue
		}
		names := append([]string{}, tamperAlways...)
		for _, n := range strings.Split(set[1], ",") {
			if n = strings.TrimSpace(n); n != "" && !contains(names, n) {
				names = append(names, n)
			}
		}
		open, closeM := "// <region "+b.Name+">", "// </region "+b.Name+">"
		i, j := strings.Index(src, open), strings.Index(src, closeM)
		if i < 0 || j < i {
			p.errf("G9: sweep/prelude.ts has no region %q ... %q for the block %q", open, closeM, b.Name)
			continue
		}
		if !coreOK || i < bodyStart || j > bodyStart+len(body) {
			p.errf("G9: the region of %q is not inside `core`'s array literal, so its case is never run", b.Name)
			continue
		}
		region := src[i:j]
		if !strings.Contains(region, fmt.Sprintf(`name: "tamper/%s"`, b.Name)) {
			p.errf("G9: the region of %q holds no case named `tamper/%s`", b.Name, b.Name)
		}
		for _, n := range names {
			if !strings.Contains(region, fmt.Sprintf(`tamper(%q)`, n)) {
				p.errf("G9: the tamper case of %q never calls tamper(%q)", b.Name, n)
			}
		}
		if !strings.Contains(region, "finally") {
			p.errf("G9: the tamper case of %q does not restore in a `finally`", b.Name)
		}
	}
}

// checkNodeByMajor holds a version-split entry to what makes it a disposition: the label carries {icu} or {ucd}, at least two
// Node majors are recorded, including 24, Node is then empty, and the guest side differs from every recorded outcome.
func checkNodeByMajor(label, guest, node string, by map[int]string) error {
	if by == nil {
		return nil
	}
	if !strings.Contains(label, "{icu}") && !strings.Contains(label, "{ucd}") {
		return fmt.Errorf("%q is version-split but its label carries neither {icu} nor {ucd}: only a data-dependent case may differ between Node majors", label)
	}
	if len(by) < 2 {
		return fmt.Errorf("%q records %d Node major(s); a version split needs at least two", label, len(by))
	}
	if _, ok := by[24]; !ok {
		return fmt.Errorf("%q records no Node 24 outcome", label)
	}
	if node != "" {
		return fmt.Errorf("%q has both Node (%q) and NodeByMajor", label, node)
	}
	for m, o := range by {
		if o == guest {
			return fmt.Errorf("%q: the guest outcome equals Node %d's, so the entry is a version-keyed agreement, not a disposition", label, m)
		}
	}
	return nil
}

func stripC(src string) string {
	var out strings.Builder
	for i := 0; i < len(src); {
		switch c := src[i]; {
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				return out.String()
			}
			for _, r := range src[i : i+2+j+2] {
				if r == '\n' {
					out.WriteByte('\n')
				}
			}
			out.WriteByte(' ')
			i += 2 + j + 2
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '"' || c == '\'':
			out.WriteByte(c)
			i++
			for i < len(src) && src[i] != c && src[i] != '\n' {
				if src[i] == '\\' && i+1 < len(src) {
					out.WriteByte(src[i])
					i++
				}
				out.WriteByte(src[i])
				i++
			}
			if i < len(src) {
				out.WriteByte(src[i])
				i++
			}
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

var cKeyword = map[string]bool{"if": true, "while": true, "for": true, "switch": true, "return": true, "else": true, "do": true}

// cDefines reports whether stripped C source DEFINES fn: a declarator at column 0 whose parameter list holds no `;`, `{` or `}`,
// followed by `{`. A prototype, a call and a comment mention cannot match.
func cDefines(stripped, fn string) (line string, ok bool) {
	re := regexp.MustCompile(`(?m)^((?:static\s+|inline\s+|__exception\s+)*[A-Za-z_][A-Za-z0-9_]*(?:[\s\*]+[A-Za-z_][A-Za-z0-9_]*)*[\s\*]+` +
		regexp.QuoteMeta(fn) + `\s*\(([^;{}]*)\)\s*\{)`)
	for _, m := range re.FindAllString(stripped, -1) {
		first := regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`).FindString(m)
		if !cKeyword[first] {
			return strings.SplitN(m, "\n", 2)[0], true
		}
	}
	return "", false
}

var fnName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// checkVendorSite is the containment and definition check of one sweepVendorReported entry's Site.
func checkVendorSite(root, site string) error {
	i := strings.LastIndex(site, ":")
	if i < 0 {
		return fmt.Errorf("Site %q is not <path>:<function>", site)
	}
	path, fn := site[:i], site[i+1:]
	if !fnName.MatchString(fn) {
		return fmt.Errorf("Site %q: %q is not a C identifier", site, fn)
	}
	if path == "" || filepath.IsAbs(path) || strings.HasPrefix(path, "/") {
		return fmt.Errorf("Site %q: the path is empty or absolute", site)
	}
	for _, el := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if el == ".." {
			return fmt.Errorf("Site %q: the path has a .. element", site)
		}
	}
	base, err := filepath.EvalSymlinks(filepath.Join(root, vendoredQuickJS))
	if err != nil {
		return fmt.Errorf("Site %q: the vendored QuickJS directory %s cannot be resolved: %v", site, vendoredQuickJS, err)
	}
	// The Site's path is relative to the repository root and must land under the vendored QuickJS directory.
	file, err := filepath.EvalSymlinks(filepath.Join(root, path))
	if err != nil {
		return fmt.Errorf("Site %q: %v", site, err)
	}
	rel, err := filepath.Rel(base, file)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("Site %q resolves to %s, which is not a file under %s", site, file, vendoredQuickJS)
	}
	if fi, err := os.Lstat(filepath.Join(root, path)); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("Site %q is not a regular file (a symlink or a directory)", site)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("Site %q: %v", site, err)
	}
	if _, ok := cDefines(stripC(string(b)), fn); !ok {
		return fmt.Errorf("Site %q: no definition of %s(...) { in %s (a call, a prototype and a comment are not a definition)", site, fn, path)
	}
	return nil
}

var vendorPhrases = []string{"vendored-QuickJS", "cannot be intercepted", "reported in cleat#4184"}

// checkVendor holds each sweepVendorReported entry to plan rule V: the guest returns a plausible value (not a throw) where Node
// differs, the operation has no call site, the site is a real definition in the vendored QuickJS, and the doc row says so.
func checkVendor(root string, tb sweepTables, p *sweepProblems) {
	md, _ := readIfExists(root, divergencesMD)
	rows := parseDivergences(md)
	for _, label := range sortedKeys(tb.Vendor) {
		v := tb.Vendor[label]
		if v.NodeByMajor == nil && v.Guest == v.Node {
			p.errf("sweepVendorReported[%q]: Guest equals Node, so it is not a difference", label)
		}
		if strings.HasPrefix(v.Guest, "throws:") {
			p.errf("sweepVendorReported[%q]: the guest throws; a loud difference is a sweepAccepted pin, not a V entry", label)
		}
		if v.Why != "no-call-site" {
			p.errf("sweepVendorReported[%q]: Why is %q; only no-call-site qualifies", label, v.Why)
		}
		if v.Op == "" {
			p.errf("sweepVendorReported[%q]: no Op names the operation the guest cannot intercept", label)
		}
		if err := checkVendorSite(root, v.Site); err != nil {
			p.errf("sweepVendorReported[%q]: %v", label, err)
		}
		if err := checkNodeByMajor(label, v.Guest, v.Node, v.NodeByMajor); err != nil {
			p.errf("sweepVendorReported: %v", err)
		}
		if ok, why := corpusHasCase(root, tb, label); !ok {
			p.errf("sweepVendorReported[%q]: the label %s", label, why)
		}
		named := rowsNaming(rows, v.Row)
		if len(named) == 0 {
			p.errf("sweepVendorReported[%q]: no DIVERGENCES.md row names `%s`", label, v.Row)
			continue
		}
		for _, r := range named {
			if r.Kind != "silent" {
				p.errf("sweepVendorReported[%q]: its DIVERGENCES.md row has Kind %q, not silent", label, r.Kind)
			}
			for _, ph := range vendorPhrases {
				if !strings.Contains(r.Text, ph) {
					p.errf("sweepVendorReported[%q]: its DIVERGENCES.md row lacks the phrase %q", label, ph)
				}
			}
		}
	}
}

var npmLoadShape = regexp.MustCompile(`^(init-throws:[^/]+/.+|build-refused:.+)$`)

// checkNPM: every core package is in exactly one of sweepNPMPackages and sweepNPMLoadFailures, every key of both is a core package,
// and each load failure carries the evidence and the row the plan asks for.
func checkNPM(root string, tb sweepTables, lock []byte, p *sweepProblems) {
	md, _ := readIfExists(root, divergencesMD)
	rows := parseDivergences(md)
	for _, pkg := range sweepCoreNPM {
		in := contains(tb.NPMPackages, pkg)
		_, failed := tb.NPMLoadFailures[pkg]
		switch {
		case in && failed:
			p.errf("npm: %q is in both sweepNPMPackages and sweepNPMLoadFailures", pkg)
		case !in && !failed:
			p.errf("npm: the core package %q is in neither sweepNPMPackages nor sweepNPMLoadFailures", pkg)
		}
	}
	for _, pkg := range tb.NPMPackages {
		if !contains(sweepCoreNPM, pkg) {
			p.errf("npm: sweepNPMPackages has %q, which is not a core package", pkg)
		}
	}
	for _, pkg := range sortedKeys(tb.NPMLoadFailures) {
		f := tb.NPMLoadFailures[pkg]
		if !contains(sweepCoreNPM, pkg) {
			p.errf("npm: sweepNPMLoadFailures has %q, which is not a core package", pkg)
		}
		if !npmLoadShape.MatchString(f.Guest) {
			p.errf("sweepNPMLoadFailures[%q]: Guest %q is not init-throws:<ctor>/<name> or build-refused:<name>", pkg, f.Guest)
		}
		if f.Node == "" || strings.HasPrefix(f.Node, "throws:") || strings.HasPrefix(f.Node, "render-error:") || strings.HasPrefix(f.Node, "n/a") {
			p.errf("sweepNPMLoadFailures[%q]: Node %q is not the first case line Node printed", pkg, f.Node)
		}
		ok := false
		for _, r := range rowsNaming(rows, f.Row) {
			if r.Kind == "loud" && strings.Contains(r.Text, pkg) {
				ok = true
			}
		}
		if !ok {
			p.errf("sweepNPMLoadFailures[%q]: no loud DIVERGENCES.md row names `%s` and the package", pkg, f.Row)
		}
	}
	if err := auditSweepLockfile(lock); err != nil {
		p.errf("npm lockfile: %v", err)
	}
}

// checkAll runs every structural check.
func checkAll(root string, tb sweepTables, lock []byte) *sweepProblems {
	p := &sweepProblems{}
	checkCoverage(root, tb, p)
	checkPins(root, tb, p)
	fix, loud := checkBlocks(root, tb, p)
	checkSpecs(root, tb, p)
	checkTamper(root, append(append([]builtinsBlock{}, fix...), loud...), p)
	checkVendor(root, tb, p)
	for _, label := range sortedKeys(tb.Accepted) {
		e := tb.Accepted[label]
		if err := checkNodeByMajor(label, e.Guest, e.Node, e.NodeByMajor); err != nil {
			p.errf("sweepAccepted: %v", err)
		}
	}
	checkNPM(root, tb, lock, p)
	return p
}

// TestTypeScriptSweepTablesAreConsistent needs no toolchain: it reads the pin tables, the corpus sources, builtins.ts (when it
// exists), DIVERGENCES.md and the lockfile, and fails on anything that does not agree.
func TestTypeScriptSweepTablesAreConsistent(t *testing.T) {
	root := repoRoot(t)
	_, lock := sweepLockfile(t, root)
	p := checkAll(root, liveSweepTables(), lock)
	for _, n := range p.notes {
		t.Log(n)
	}
	for _, e := range p.errs {
		t.Error(e)
	}
}

// ---- toolchain tests: guest feature presence and npm load failures -------------------------------------------------------------

// presenceLine is one reporter's line of sweepPresence(): the method it reports on, the toString text of the method as the guest
// sees it, and the trap log of one call made with a logging Proxy as its options argument.
type presenceLine struct {
	Method string   `json:"method"`
	Native string   `json:"native"`
	Traps  []string `json:"traps"`
}

// comparePresence compares what the guest reports with sweepGuestPresence key by key, both ways. A patched method the corpus does
// not report, a pin for a method the guest does not report, a toString that no longer says [native code], and a trap log that is
// not the pinned one each fail.
func comparePresence(reported []presenceLine, pins map[string]sweepPresencePin) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range reported {
		if seen[r.Method] {
			out = append(out, fmt.Sprintf("the guest reports %q twice", r.Method))
			continue
		}
		seen[r.Method] = true
		pin, ok := pins[r.Method]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("the guest reports the patched method %q and sweepGuestPresence has no pin for it", r.Method))
			continue
		case !strings.Contains(r.Native, "[native code]"):
			out = append(out, fmt.Sprintf("%s: toString() no longer says [native code]: %q (a patched method must look native)", r.Method, r.Native))
		case r.Native != pin.Native:
			out = append(out, fmt.Sprintf("%s: toString() is %q, pinned %q", r.Method, r.Native, pin.Native))
		}
		if strings.Join(r.Traps, "\x00") != strings.Join(pin.Traps, "\x00") || len(r.Traps) != len(pin.Traps) {
			out = append(out, fmt.Sprintf("%s: the trap log is %q, pinned %q (the pin is the log the same call makes with the block off)", r.Method, r.Traps, pin.Traps))
		}
	}
	for _, m := range sortedKeys(pins) {
		if !seen[m] {
			out = append(out, fmt.Sprintf("sweepGuestPresence pins %q and the guest does not report it: the block was removed or the reporter was not written", m))
		}
	}
	for _, m := range sortedKeys(pins) {
		if !strings.Contains(pins[m].Native, "[native code]") {
			out = append(out, fmt.Sprintf("sweepGuestPresence[%q].Native %q does not contain [native code]", m, pins[m].Native))
		}
	}
	sort.Strings(out)
	return out
}

func parsePresence(lines []string) ([]presenceLine, error) {
	var out []presenceLine
	for _, l := range lines {
		var p presenceLine
		if err := json.Unmarshal([]byte(l), &p); err != nil || p.Method == "" {
			return nil, fmt.Errorf("sweepPresence printed %q, which is not a {method,native,traps} line: %v", l, err)
		}
		out = append(out, p)
	}
	return out, nil
}

// TestTypeScriptSweepGuestFeaturePresence runs sweepPresence() in the guest only and compares it with sweepGuestPresence both ways.
// With no patched method on either side it logs and passes: empty against empty is the state before any block lands.
func TestTypeScriptSweepGuestFeaturePresence(t *testing.T) {
	root := needToolchain(t)
	lines, _ := guestEntry(t, buildModule(t, root, sweepCorpus, "sweep_presence"), sweepCorpus, "sweep_presence")
	rep, err := parsePresence(lines)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep) == 0 && len(sweepGuestPresence) == 0 {
		t.Log("no patched methods are reported or pinned: nothing is patched yet")
	}
	for _, m := range comparePresence(rep, sweepGuestPresence) {
		t.Error(m)
	}
}

// guestLoadOutcome says how the guest fails to load a package's source. A build the static check or esbuild refuses is
// "build-refused:<first line of the refusal>". A module that builds and then fails during its own initialisation surfaces as a
// wasm trap, because the engine's error does not carry the JavaScript exception's class (measured 2026-12-17: a top-level
// `throw new TypeError(...)` reports only "wasm `unreachable` instruction executed"), so the outcome is
// "init-throws:RuntimeError/unreachable". A source that loads is "" and the caller treats that as a harness failure.
func guestLoadOutcome(t *testing.T, root, src, entry string) string {
	t.Helper()
	res := build(t, root, src, entry)
	if res.exit != 0 {
		first := ""
		for _, l := range strings.Split(strings.TrimSpace(res.output), "\n") {
			if strings.TrimSpace(l) != "" {
				first = strings.TrimSpace(l)
				break
			}
		}
		return "build-refused:" + first
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return guestInitOutcome(t, wasm, entry)
}

func guestInitOutcome(t *testing.T, wasm []byte, entry string) string {
	t.Helper()
	e, closeRT := newBenchEngine(t)
	defer closeRT()
	_, _, _, _, _, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(`{}`))
	switch {
	case err == nil:
		return ""
	case strings.Contains(err.Error(), "`unreachable` instruction"):
		return "init-throws:RuntimeError/unreachable"
	}
	return "init-throws:Error/" + strings.SplitN(err.Error(), "\n", 2)[0]
}

// TestTypeScriptSweepNPMLoadFailuresStayLoud: a package the guest cannot load is pinned with exactly how it fails, and Node must
// build and run the same source with the same flags and print the pinned first line. With no entries it logs and passes (it never
// skips), because the four core packages load.
func TestTypeScriptSweepNPMLoadFailuresStayLoud(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	if len(sweepNPMLoadFailures) == 0 {
		t.Log("no load failures pinned")
		return
	}
	sweepNPMInstall(t, root)
	for _, pkg := range sortedKeys(sweepNPMLoadFailures) {
		f := sweepNPMLoadFailures[pkg]
		t.Run(pkg, func(t *testing.T) {
			src := sweepNPMDir + "/" + pkg + ".ts"
			if got := guestLoadOutcome(t, root, src, "sweep_npm"); got != f.Guest {
				t.Errorf("the guest's load of %s is %q, pinned %q", pkg, got, f.Guest)
			}
			node := nodeSweep(t, root, src, "sweepNpm")
			if len(node) == 0 || node[0] != f.Node {
				first := "(no lines)"
				if len(node) > 0 {
					first = node[0]
				}
				t.Errorf("Node's first line for %s is %q, pinned as the evidence %q", pkg, first, f.Node)
			}
		})
	}
}

// ---- the harness checks, each with a case it must refuse ------------------------------------------------------------------
//
// TablesAreConsistent is a no-op on today's tables, so its checks cannot be seen to work there. Each is therefore fed a case already
// known to be broken, and the assertion is on the TEXT of the refusal: a check that refused for another reason would pass a bare
// "it failed". Each has a known-good counterpart that it must accept.

func wantProblem(t *testing.T, what string, got []string, fragment string) {
	t.Helper()
	for _, g := range got {
		if strings.Contains(g, fragment) {
			return
		}
	}
	t.Errorf("%s: expected a refusal containing %q, got %q", what, fragment, got)
}

func wantClean(t *testing.T, what string, got []string) {
	t.Helper()
	if len(got) > 0 {
		t.Errorf("%s: expected no refusal, got %q", what, got)
	}
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const goodBuiltins = `// tamper set: strIndexOf, objectIs
if (on("fix-demo")) {
  // body
}
if (on("loud-demo")) {
  // tamper set: apply
}
`

const goodPrelude = `export const core: Case[] = [
  { name: "realm intact", run: () => 1 },
  // <region fix-demo>
  { name: "tamper/fix-demo", run: () => { const r = tamperBegin(); try { tamper("Reflect.apply"); tamper("Function.prototype.call"); tamper("Function.prototype.apply"); tamper("strIndexOf"); tamper("objectIs"); return 1; } finally { r(); } } },
  // </region fix-demo>
  // <region loud-demo>
  { name: "tamper/loud-demo", run: () => { const r = tamperBegin(); try { tamper("Reflect.apply"); tamper("Function.prototype.call"); tamper("Function.prototype.apply"); tamper("apply"); return 1; } finally { r(); } } },
  // </region loud-demo>
];
`

func TestTypeScriptSweepHarnessChecksRefuseWhatTheyAreFor(t *testing.T) {
	t.Run("generated control and fixed labels are judged in the run, not against corpus text", func(t *testing.T) {
		const control0, fixed999 = "intl/number/toLocaleString() on 0 {icu}", "intl/number/toLocaleString() on 999 {icu}"
		tb := sweepTables{Areas: []string{"number", "intl"},
			Fixes: map[string]fixSpec{"fix-gen": {Kind: "post", BroadClass: "number", Seeded: []string{"number/fam"},
				Controls: []string{control0}, Fixed: []string{fixed999}}}}
		root := writeTree(t, map[string]string{sweepCorpusDir + "/intl.ts": `export const core: Case[] = [
  ...([["0", 0], ["999", 999]] as [string, number][]).map(([n, v]): Case => ({ name: "number/toLocaleString() on " + n, run: () => v.toLocaleString(), dep: "icu" })),
];
`})
		var p sweepProblems
		checkSpecs(root, tb, &p)
		wantClean(t, "generated labels in the structural check", p.errs)

		// The fixture stands in for "the tables", so the REAL entries are set aside for the duration: checkRunSpecs reads the
		// package-level sweepFixes, and a shipped block whose Controls live in the same area as the fixture's (any intl-area
		// block) would otherwise be judged against a run that deliberately holds only the fixture's two labels.
		saved := sweepFixes
		sweepFixes = map[string]fixSpec{"fix-gen": {BroadClass: "number", Controls: []string{control0}, Fixed: []string{fixed999}}}
		defer func() { sweepFixes = saved }()
		ran := map[string]bool{"intl": true}
		ok := map[string]sweepLine{control0: {"v:1", "v:1"}, fixed999: {"v:2", "v:2"}}
		wantClean(t, "generated labels run and agree", checkRunSpecs(nil, ran, ok))
		wantProblem(t, "a generated fixed label absent from the run", checkRunSpecs(nil, ran, map[string]sweepLine{control0: {"v:1", "v:1"}}),
			`fixed case "`+fixed999+`" does not exist in the run`)
		wantProblem(t, "a generated fixed label disagreeing with Node", checkRunSpecs(nil, ran, map[string]sweepLine{control0: {"v:1", "v:1"}, fixed999: {"v:1", "v:2"}}),
			`fixed case "`+fixed999+`" does not agree with Node`)
	})
	t.Run("block keys, by prefix and separately", func(t *testing.T) {
		root := writeTree(t, map[string]string{builtinsTS: goodBuiltins})
		var p sweepProblems
		checkBlocks(root, sweepTables{Fixes: map[string]fixSpec{"fix-demo": {}}, Wrappers: map[string]wrapperSpec{"loud-demo": {}}}, &p)
		wantClean(t, "matching keys", p.errs)
		p = sweepProblems{}
		checkBlocks(root, sweepTables{Fixes: map[string]fixSpec{}, Wrappers: map[string]wrapperSpec{"loud-demo": {}}}, &p)
		wantProblem(t, "a fix- block with no entry", p.errs, `the block "fix-demo" and no sweepFixes entry names it`)
		p = sweepProblems{}
		checkBlocks(root, sweepTables{Fixes: map[string]fixSpec{"fix-demo": {}, "loud-demo": {}}, Wrappers: map[string]wrapperSpec{"loud-demo": {}}}, &p)
		wantProblem(t, "a loud- key in sweepFixes", p.errs, `sweepFixes["loud-demo"]: a key must be a fix- block`)
		p = sweepProblems{}
		checkBlocks(root, sweepTables{Fixes: map[string]fixSpec{"fix-demo": {}}, Wrappers: map[string]wrapperSpec{"loud-demo": {}, "fix-demo": {}}}, &p)
		wantProblem(t, "a fix- key in sweepWrappers", p.errs, `sweepWrappers["fix-demo"]: a key must be a loud- block`)
		p = sweepProblems{}
		checkBlocks(writeTree(t, nil), sweepTables{Fixes: map[string]fixSpec{"fix-demo": {}}}, &p)
		wantProblem(t, "entries with no builtins.ts", p.errs, "does not exist but sweepFixes/sweepWrappers have entries")
		p = sweepProblems{}
		checkBlocks(writeTree(t, nil), sweepTables{}, &p)
		wantClean(t, "no builtins.ts, no entries", p.errs)
	})
	t.Run("tamper control (G9)", func(t *testing.T) {
		root := writeTree(t, map[string]string{builtinsTS: goodBuiltins, sweepCorpusDir + "/prelude.ts": goodPrelude})
		blocks := parseBlocks(goodBuiltins, regexp.MustCompile(`(?m)^\s*if \(on\("((?:fix|loud)-[a-z0-9-]+)"\)\)`))
		var p sweepProblems
		checkTamper(root, blocks, &p)
		wantClean(t, "a complete tamper case", p.errs)
		mut := func(old, new string) *sweepProblems {
			r := writeTree(t, map[string]string{sweepCorpusDir + "/prelude.ts": strings.Replace(goodPrelude, old, new, 1)})
			q := &sweepProblems{}
			checkTamper(r, blocks, q)
			return q
		}
		wantProblem(t, "the block's own name missing", mut(`tamper("objectIs"); `, "").errs, `never calls tamper("objectIs")`)
		wantProblem(t, "Reflect.apply missing", mut(`tamper("Reflect.apply"); `, "").errs, `never calls tamper("Reflect.apply")`)
		wantProblem(t, "no finally", mut("finally { r(); }", "").errs, "does not restore in a `finally`")
		wantProblem(t, "no case at all", mut(`name: "tamper/fix-demo"`, `name: "other"`).errs, "holds no case named `tamper/fix-demo`")
		wantProblem(t, "no region", mut("// <region loud-demo>", "").errs, `no region`)
		moved := goodPrelude + "// <region fix-demo>\n// </region fix-demo>\n"
		r := writeTree(t, map[string]string{sweepCorpusDir + "/prelude.ts": strings.Replace(strings.Replace(moved, "  // <region fix-demo>\n", "", 1), "  // </region fix-demo>\n", "", 1)})
		q := &sweepProblems{}
		checkTamper(r, blocks[:1], q)
		wantProblem(t, "a region outside core", q.errs, "not inside `core`")
		nb := parseBlocks("if (on(\"fix-demo\")) {\n}\n", regexp.MustCompile(`(?m)^\s*if \(on\("(fix-[a-z0-9-]+)"\)\)`))
		q = &sweepProblems{}
		checkTamper(root, nb, q)
		wantProblem(t, "a block with no tamper set comment", q.errs, "no `// tamper set:")
	})
	t.Run("vendor site containment and definition", func(t *testing.T) {
		root := writeTree(t, map[string]string{
			vendoredQuickJS + "/q.c": "/* static void ghost(int x) {\n}\n*/\nstatic int declared(int);\nint caller(void) { return declared(1); }\nstatic JSValue js_def(JSContext *ctx,\n   int argc)\n{\n  return 0;\n}\n",
			"src/shims.js":           "function x() {}\n",
		})
		if err := os.Symlink("../../../../../src/shims.js", filepath.Join(root, vendoredQuickJS, "link.c")); err != nil {
			t.Fatal(err)
		}
		ok := func(site string) error { return checkVendorSite(root, site) }
		if err := ok(vendoredQuickJS + "/q.c:js_def"); err != nil {
			t.Errorf("a defined function is refused: %v", err)
		}
		for _, c := range []struct{ site, frag string }{
			{"src/shims.js:x", "not a file under"},
			{vendoredQuickJS + "/../../../../../../src/shims.js:x", "has a .. element"},
			{"/etc/passwd:x", "empty or absolute"},
			{vendoredQuickJS + "/q.c:declared", "no definition of declared"},
			{vendoredQuickJS + "/q.c:caller", ""}, // defined (a function that calls): positive control below
			{vendoredQuickJS + "/q.c:ghost", "no definition of ghost"},
			{vendoredQuickJS + "/q.c:no space", "not a C identifier"},
			{vendoredQuickJS + "/link.c:x", "not a file under"},
			{vendoredQuickJS + "/missing.c:x", "no such file"},
			{"nofunction", "not <path>:<function>"},
		} {
			err := ok(c.site)
			if c.frag == "" {
				if err != nil {
					t.Errorf("%s: %v", c.site, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), c.frag) {
				t.Errorf("%s: expected a refusal containing %q, got %v", c.site, c.frag, err)
			}
		}
	})
	t.Run("version-split entries", func(t *testing.T) {
		g := "v:1"
		good := map[int]string{24: "v:2", 26: "v:3"}
		if err := checkNodeByMajor("intl/x {icu}", g, "", good); err != nil {
			t.Errorf("a valid split is refused: %v", err)
		}
		for _, c := range []struct {
			label, node, frag string
			by                map[int]string
		}{
			{"intl/x", "", "neither {icu} nor {ucd}", good},
			{"intl/x {icu}", "", "at least two", map[int]string{24: "v:2"}},
			{"intl/x {icu}", "", "no Node 24 outcome", map[int]string{25: "v:2", 26: "v:3"}},
			{"intl/x {icu}", "v:9", "both Node", good},
			{"intl/x {ucd}", "", "version-keyed agreement", map[int]string{24: "v:2", 26: g}},
		} {
			err := checkNodeByMajor(c.label, g, c.node, c.by)
			if err == nil || !strings.Contains(err.Error(), c.frag) {
				t.Errorf("%q: expected a refusal containing %q, got %v", c.label, c.frag, err)
			}
		}
	})
	t.Run("seeded family floor", func(t *testing.T) {
		mk := func(n, bad int) map[string]sweepLine {
			m := map[string]sweepLine{}
			for i := 0; i < n; i++ {
				l := sweepLine{"v:1", "v:1"}
				if i < bad {
					l.Node = "v:2"
				}
				m[fmt.Sprintf("number/fam#%04d", i)] = l
			}
			m["number/other#0001"] = sweepLine{"v:1", "v:2"} // another family, disagreeing: must not count
			return m
		}
		for _, c := range []struct {
			n, bad  int
			wantErr string
		}{{2000, 0, ""}, {1999, 0, "below the floor"}, {0, 0, "below the floor"}, {2000, 1, "1 of 2000 members that disagree"}} {
			m, d := seededStats(mk(c.n, c.bad), "number/fam")
			err := checkSeededFamily("number/fam", m, d)
			if (c.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("%d members, %d disagreeing: got %v, want %q", c.n, c.bad, err, c.wantErr)
			}
		}
	})
	t.Run("lockfile audit", func(t *testing.T) {
		pkg := func(extra string) []byte {
			return []byte(`{"packages":{"":{},"node_modules/a":{"resolved":"https://registry.npmjs.org/a/-/a-1.tgz","integrity":"sha512-x"` + extra + `}}}`)
		}
		if err := auditSweepLockfile(pkg("")); err != nil {
			t.Errorf("a good lockfile is refused: %v", err)
		}
		for _, c := range []struct {
			name string
			lock []byte
		}{
			{"an install script", pkg(`,"hasInstallScript":true`)},
			{"a link", pkg(`,"link":true`)},
			{"a foreign registry", []byte(`{"packages":{"node_modules/a":{"resolved":"https://evil.example/a.tgz","integrity":"sha512-x"}}}`)},
			{"no integrity", []byte(`{"packages":{"node_modules/a":{"resolved":"https://registry.npmjs.org/a.tgz"}}}`)},
			{"no packages", []byte(`{"packages":{}}`)},
			{"not JSON", []byte(`nope`)},
		} {
			if err := auditSweepLockfile(c.lock); err == nil {
				t.Errorf("%s: the audit accepted it", c.name)
			}
		}
	})
	t.Run("registration refuses a duplicate", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil || !strings.Contains(fmt.Sprint(r), `already has an entry for "k"`) {
				t.Errorf("a duplicate registration did not panic naming the key: %v", r)
			}
		}()
		m := map[string]int{}
		registerOnce("demo", m, "k", 1)
		registerOnce("demo", m, "k", 2)
	})
	t.Run("a line is classified against the tables", func(t *testing.T) {
		sweepAccepted["zz/pin"] = sweepPair{Row: "zz/pin", Guest: "throws:RangeError/RangeError", Node: "v:1"}
		sweepAccepted["zz/split {icu}"] = sweepPair{Row: "zz/split {icu}", Guest: "throws:RangeError/RangeError", NodeByMajor: map[int]string{24: "v:1", 26: "v:2"}}
		sweepVendorReported["zz/vend"] = sweepVendor{Guest: "v:7", Node: "v:8"}
		defer func() {
			delete(sweepAccepted, "zz/pin")
			delete(sweepAccepted, "zz/split {icu}")
			delete(sweepVendorReported, "zz/vend")
		}()
		T := "throws:RangeError/RangeError"
		for _, c := range []struct {
			label, g, n string
			major       int
			want        sweepVerdict
		}{
			{"zz/none", "v:1", "v:1", 26, verdictAgree},
			{"zz/none", "v:1", "v:2", 26, verdictUnlisted},
			{"zz/pin", T, "v:1", 26, verdictTolerated},
			{"zz/pin", "v:5", "v:1", 26, verdictPairChanged},
			{"zz/pin", T, "v:9", 26, verdictPairChanged},
			{"zz/pin", "v:1", "v:1", 26, verdictPinAgrees},
			{"zz/split {icu}", T, "v:2", 26, verdictTolerated},
			{"zz/split {icu}", T, "v:1", 24, verdictTolerated},
			{"zz/split {icu}", T, "v:2", 24, verdictPairChanged},
			{"zz/split {icu}", T, "v:1", 25, verdictNoMajor},
			{"zz/vend", "v:7", "v:8", 26, verdictVendor},
			{"zz/vend", "v:6", "v:8", 26, verdictPairChanged},
			{"zz/vend", "v:7", "v:9", 26, verdictPairChanged},
			{"zz/vend", "v:7", "v:7", 26, verdictPinAgrees},
		} {
			if got, _ := classifySweepLine(c.label, c.g, c.n, c.major); got != c.want {
				t.Errorf("%s guest %s node %s on Node %d: %s, want %s", c.label, c.g, c.n, c.major, got, c.want)
			}
		}
	})
	t.Run("stale entries respect the filter and the areas run", func(t *testing.T) {
		sweepAccepted["zz/gone"] = sweepPair{}
		sweepAccepted["yy/gone"] = sweepPair{}
		defer func() { delete(sweepAccepted, "zz/gone"); delete(sweepAccepted, "yy/gone") }()
		ran := map[string]bool{"zz": true}
		if got := staleEntries(nil, ran, map[string]sweepLine{}); len(got) != 1 || !strings.Contains(got[0], `"zz/gone"`) {
			t.Errorf("a pin whose case did not run in a run area: %q", got)
		}
		if got := staleEntries(regexp.MustCompile(`^other/`), ran, map[string]sweepLine{}); len(got) != 0 {
			t.Errorf("a pin outside the filter was judged: %q", got)
		}
		if got := staleEntries(nil, ran, map[string]sweepLine{"zz/gone": {}}); len(got) != 0 {
			t.Errorf("a pin whose case ran was called stale: %q", got)
		}
	})
	t.Run("a needs case is pinned", func(t *testing.T) {
		l := "zz/f [needs Float16Array]"
		if msg := checkNeedsPin(l, "v:1"); !strings.Contains(msg, "no guest pin") || !strings.Contains(msg, "v:1") {
			t.Errorf("an unpinned needs case: %q", msg)
		}
		sweepNeedsGuestPins[l] = "v:1"
		defer delete(sweepNeedsGuestPins, l)
		if msg := checkNeedsPin(l, "v:1"); msg != "" {
			t.Errorf("a pinned needs case: %q", msg)
		}
		if msg := checkNeedsPin(l, "v:2"); !strings.Contains(msg, "pin changed") {
			t.Errorf("a changed needs outcome: %q", msg)
		}
		if msg := checkNeedsPin("zz/plain", "v:2"); msg != "" {
			t.Errorf("a case with no needs: %q", msg)
		}
	})
	t.Run("presence is compared both ways", func(t *testing.T) {
		pin := map[string]sweepPresencePin{"A.b": {Native: "function b() { [native code] }", Traps: []string{"get:x"}}}
		rep := []presenceLine{{"A.b", "function b() { [native code] }", []string{"get:x"}}}
		wantClean(t, "an agreeing report", comparePresence(rep, pin))
		wantProblem(t, "a method with no pin", comparePresence(rep, nil), "no pin for it")
		wantProblem(t, "a pin the guest does not report", comparePresence(nil, pin), "does not report it")
		wantProblem(t, "a toString that lost [native code]", comparePresence([]presenceLine{{"A.b", "function b() {}", []string{"get:x"}}}, pin), "no longer says [native code]")
		wantProblem(t, "a different trap log", comparePresence([]presenceLine{{"A.b", "function b() { [native code] }", nil}}, pin), "the trap log is")
	})
	t.Run("the corpus and the docs are read by their shape", func(t *testing.T) {
		rows := parseDivergences("| # | D | Kind | Status | Held |\n|---|---|---|---|---|\n| 9 | text with `a|b` pipe and `web/x` | loud (`Err`) | by design | `T` |\n| 10 | s | **silent** | s | t |\n| 11 | short | loud |\n")
		if len(rows) != 3 {
			t.Fatalf("parsed %d rows, want 3 (header, two data rows; the 3-cell row is no row)", len(rows))
		}
		if len(rowsNaming(rows, "web/x")) != 1 || rows[1].Kind != "loud" || rows[2].Kind != "silent" || len(rows[1].Cells) != 5 {
			t.Errorf("rows parsed wrongly: %+v", rows)
		}
		root := writeTree(t, map[string]string{sweepCorpusDir + "/web.ts": "export const core: Case[] = [\n  { name: \"atob \\\"q\\\"\", run: () => 1 },\n  // { name: \"commented\", run: () => 1 },\n];\n"})
		tb := sweepTables{Areas: []string{"web"}}
		if ok, why := corpusHasCase(root, tb, `web/atob "q"`); !ok {
			t.Errorf("a case with a quote: %s", why)
		}
		if ok, _ := corpusHasCase(root, tb, "web/commented"); ok {
			t.Error("a commented-out case was found")
		}
		if ok, _ := corpusHasCase(root, tb, "web/missing"); ok {
			t.Error("a case that does not exist was found")
		}
	})
}

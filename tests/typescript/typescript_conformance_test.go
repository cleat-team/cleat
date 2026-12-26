package typescript

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Conformance with Node (cleat#3829). The guest's JavaScript engine is QuickJS; where it differs from Node the answer is not
// an error but a plausible wrong value. Each test here runs ONE source in both places and compares what each prints, so the
// oracle is Node itself and not a belief about Node.
//
// The source is plain JavaScript in a .ts file (testdata/conformance/*.ts): the guest runs the module build.sh makes of it, and
// Node runs the same source bundled by esbuild with TZ=UTC (the guest has no time zone, so its local time is UTC).

// nodeOracle bundles src for Node and returns the string array the entry point passes to __cleat_result.
func nodeOracle(t *testing.T, root, src, entry string) []string {
	t.Helper()
	dir := t.TempDir()
	bundle := filepath.Join(dir, "bundle.js")
	esbuild := filepath.Join(root, "packages", "cleat-ts", "node_modules", ".bin", "esbuild")
	if out, err := exec.Command(esbuild, filepath.Join(root, src), "--bundle", "--format=cjs", "--platform=node",
		"--outfile="+bundle, "--log-level=warning").CombinedOutput(); err != nil {
		t.Fatalf("bundling %s for Node: %v\n%s", src, err, out)
	}
	cmd := exec.Command("node", "-e",
		"globalThis.__cleat_result = (s) => process.stdout.write(s); require(process.argv[1])."+entry+"()", bundle)
	cmd.Env = append(os.Environ(), "TZ=UTC")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running %s in Node: %v\n%s", src, err, out)
	}
	var lines []string
	if err := json.Unmarshal(out, &lines); err != nil {
		t.Fatalf("Node printed something that is not a JSON array of strings: %v\n%.300s", err, out)
	}
	return lines
}

// guestResult builds src with build.sh, runs the entry in the same in-process engine the numbers test uses, and returns the string
// array it passes to __cleat_result.
func guestResult(t *testing.T, root, src, entry string, env ...string) []string {
	t.Helper()
	lines, _ := guestResultTimed(t, root, src, entry, env...)
	return lines
}

// guestResultTimed is guestResult, and also returns how long `Execute` alone took. The build is not part of it: the guest's 30s
// wall-clock budget limits execution, so that is the only span a margin against it can be read from.
func guestResultTimed(t *testing.T, root, src, entry string, env ...string) ([]string, time.Duration) {
	t.Helper()
	return guestEntry(t, buildModule(t, root, src, entry, env...), src, entry)
}

// buildModule builds src with build.sh for the comma-separated ABI entries and returns the module's bytes. A build that does not
// succeed fails the test: the toolchain is declared, so a refusal here is the source's or the setup's, and never a skip.
func buildModule(t *testing.T, root, src, entries string, env ...string) []byte {
	t.Helper()
	res := build(t, root, src, entries, env...)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

// guestEntry runs one ABI entry of a module buildModule made, in the same in-process engine the numbers test uses, and returns the
// string array it passes to __cleat_result and how long Execute took. what names the source in a failure.
func guestEntry(t *testing.T, wasm []byte, what, entry string) ([]string, time.Duration) {
	t.Helper()
	e, closeRT := newBenchEngine(t)
	defer closeRT()
	start := time.Now()
	result, _, susp, _, _, err := e.Execute(context.Background(), wasm, entry, json.RawMessage(`{}`))
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("running %s (%s) in the guest: %v", what, entry, err)
	}
	if susp != nil {
		t.Fatalf("%s (%s) suspended (%s); a conformance case must not wait for anything", what, entry, susp.Reason)
	}
	var lines []string
	if err := json.Unmarshal([]byte(result), &lines); err != nil {
		t.Fatalf("the guest returned something that is not a JSON array of strings: %v\n%.300s", err, result)
	}
	return lines, elapsed
}

// compareLines fails with the number of differing cases and the first few, each shown as the guest's line and Node's.
func compareLines(t *testing.T, what string, guest, node []string) {
	t.Helper()
	if len(guest) != len(node) {
		t.Fatalf("%s: the guest printed %d cases and Node %d, so they ran different code", what, len(guest), len(node))
	}
	if len(node) == 0 {
		t.Fatalf("%s: no cases ran, so nothing was compared", what)
	}
	var diffs []string
	for i := range node {
		if guest[i] != node[i] {
			diffs = append(diffs, fmt.Sprintf("  guest: %s\n  node:  %s", guest[i], node[i]))
		}
	}
	if len(diffs) > 0 {
		shown := diffs
		if len(shown) > 6 {
			shown = shown[:6]
		}
		t.Errorf("%s: %d of %d cases differ from Node (first %d):\n%s", what, len(diffs), len(node), len(shown), strings.Join(shown, "\n"))
	}
}

// TestTypeScriptDateSettersAgreeWithNode is the first silent divergence: QuickJS answers NaN to a Date setter given a
// non-finite argument but leaves the date unchanged, where the specification makes it an Invalid Date. date-fns builds its dates
// with setUTCFullYear, so `isValid(parseISO("nope"))` was true in the guest. Every setter, over non-finite, out-of-range and valid
// arguments, on a valid, an epoch and an already-invalid receiver, and with several arguments.
func TestTypeScriptDateSettersAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/dates.ts"
	compareLines(t, "Date setters", guestResult(t, root, src, "dates"), nodeOracle(t, root, src, "dates"))
}

// needNodeAtLeast fails, not skips, when the oracle is older than the corpus was written against: the toolchain is declared, so a
// missing capability is a failure of the setup. Node 20's URL parser predates two changes to the specification (it leaves "^"
// unencoded in a path, and it drops the root slash of a non-special URL whose path ".." climbs above the root), so against it the
// corpus reports differences that are the oracle's age and not the shim's.
func needNodeAtLeast(t *testing.T, major int) {
	t.Helper()
	v, got := nodeVersion(t)
	if got < major {
		t.Fatalf("this corpus needs Node %d or newer as its oracle; this is Node %s", major, v)
	}
}

// nodeVersion returns the oracle's exact version and its major.
func nodeVersion(t *testing.T) (string, int) {
	t.Helper()
	out, err := exec.Command("node", "-p", "process.versions.node").Output()
	if err != nil {
		t.Fatalf("node is needed as the oracle: %v", err)
	}
	v := strings.TrimSpace(string(out))
	got, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	if err != nil {
		t.Fatalf("cannot read the Node version %q", v)
	}
	return v, got
}

// TestTypeScriptURLAgreesWithNode is the second silent divergence: QuickJS has no URL, so `new URL(x)` was a ReferenceError and
// zod's z.url(), which calls it inside a try/catch, reported every URL invalid. The shim is the WHATWG algorithm for what can be
// done exactly. Every getter of every result, over absolute inputs, a relative-resolution grid against twelve bases, the `search`
// and `hash` setters, and the way zod decides. The other eight setters are TestTypeScriptURLSettersAgreeWithNode.
func TestTypeScriptURLAgreesWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls.ts"
	compareLines(t, "URL", guestResult(t, root, src, "urls"), nodeOracle(t, root, src, "urls"))
}

// TestTypeScriptURLOpaquePathSpaceAgreesWithNode holds cleat#4021: a trailing space in an opaque path is percent-encoded when a query
// or fragment follows it (`foo:a #x` is `foo:a%20#x`), at parse time, so clearing the hash afterwards leaves `foo:a%20`. Node 24 and
// 26 answered the same on every input measured (2026-12-09).
func TestTypeScriptURLOpaquePathSpaceAgreesWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls_opaque.ts"
	compareLines(t, "opaque-path space", guestResult(t, root, src, "urls_opaque"), nodeOracle(t, root, src, "urlsOpaque"))
}

// TestTypeScriptURLSearchParamsAgreeWithNode covers every constructor form, every method, iteration (including mutation during
// it), invalid UTF-8 in percent-escapes, and the sort.
func TestTypeScriptURLSearchParamsAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/searchparams.ts"
	compareLines(t, "URLSearchParams", guestResult(t, root, src, "search_params"), nodeOracle(t, root, src, "searchParams")) // the guest takes the ABI name, Node calls the function
}

// TestTypeScriptURLSettersAgreeWithNode holds cleat#4016: the shim threw for `href`, `protocol`, `username`, `password`, `host`,
// `hostname`, `port` and `pathname`, where Node accepts a valid value and silently ignores an invalid one. Every value of every
// setter, applied to every receiver (special, non-special, file, opaque, with and without credentials and a port), compared on
// every getter afterwards, plus the accessor shapes and `searchParams` following `href`. The values the shim refuses on purpose
// are not here; they are TestTypeScriptURLRefusesWhatItCannotAnswer's.
func TestTypeScriptURLSettersAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls_setters.ts"
	compareLines(t, "URL setters", guestResult(t, root, src, "urls_setters"), nodeOracle(t, root, src, "urlsSetters"))
}

// TestTypeScriptURLRefusesWhatItCannotAnswer is the other half of the contract. The shim does not guess: an input or an operation
// outside what it can do exactly must throw its own error, never return a value, because a plausible wrong value is the failure
// the shim exists to remove. Node answers all of these, so only the guest runs it, and every line must read "loud".
func TestTypeScriptURLRefusesWhatItCannotAnswer(t *testing.T) {
	root := needToolchain(t)
	lines := guestResult(t, root, "tests/typescript/testdata/conformance/urls_loud.ts", "urls_loud")
	if len(lines) == 0 {
		t.Fatal("no cases ran, so nothing was checked")
	}
	for _, l := range lines {
		if !strings.HasPrefix(l, "loud: ") {
			t.Errorf("%s", l)
		}
	}
}

// TestTypeScriptURLFileURLsAgreeWithNode holds the file: rules: the empty host and localhost folding, a Windows drive letter
// kept in the path and normalised from "|" to ":", ".." never removing it, a relative path inheriting a file base's drive
// letter, and backslash separators. cleat-review's probe on the first version of the handler found nineteen silent wrong
// answers, every one of them a shape in this matrix (cleat#3898).
func TestTypeScriptURLFileURLsAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls_file.ts"
	compareLines(t, "file: URLs", guestResult(t, root, src, "urls_file"), nodeOracle(t, root, src, "urlsFile"))
}

// TestTypeScriptURLFileSpecShortening pins the one file: rule where Node's own versions disagree, so the corpus cannot be
// its arbiter: shortening a path whose only segment starts with a drive letter but is longer than two code points. The
// specification pops `C:x`; Node 24 (which CI pins) agrees, Node 26 keeps it. The expected strings are literals, not
// Node's answers, and DIVERGENCES.md row 2 records why (cleat#3898).
func TestTypeScriptURLFileSpecShortening(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/urls_file.ts"
	got := guestResult(t, root, src, "urls_file_spec")
	want := []string{
		"file:///C:x/.. -> file:///",
		"file:///C:x/../y -> file:///y",
		"file:///h:1/.. -> file:///",
		"file:///a:/.. -> file:///a:/",
		"file:///C:/.. -> file:///C:/",
		"file:///C:/a/.. -> file:///C:/",
	}
	if len(got) != len(want) {
		t.Fatalf("the guest answered %d cases, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("case %d: guest %q, want %q", i, got[i], want[i])
		}
	}
}

// parseRanges reads the sweep's compact range list ("9-a,d,21-24") into pairs.
func parseRanges(t *testing.T, s string) [][2]int {
	t.Helper()
	if s == "" {
		return nil
	}
	var out [][2]int
	for _, r := range strings.Split(s, ",") {
		a, b, ok := strings.Cut(r, "-")
		if !ok {
			b = a
		}
		lo, err := strconv.ParseInt(a, 16, 32)
		if err != nil {
			t.Fatalf("range %q: %v", r, err)
		}
		hi, err := strconv.ParseInt(b, 16, 32)
		if err != nil {
			t.Fatalf("range %q: %v", r, err)
		}
		out = append(out, [2]int{int(lo), int(hi)})
	}
	return out
}

func inRanges(rs [][2]int, c int) bool {
	lo, hi := 0, len(rs)-1
	for lo <= hi {
		m := (lo + hi) / 2
		if c < rs[m][0] {
			hi = m - 1
		} else if c > rs[m][1] {
			lo = m + 1
		} else {
			return true
		}
	}
	return false
}

// sweepSamples is the code-point set urls_sweep.ts measures: the BMP, then every 61st code point above it. Above the BMP
// only a sample is measured, because the whole range takes longer than one guest execution is allowed.
func sweepSamples() []int {
	var cp []int
	for c := 0; c <= 0xffff; c++ {
		cp = append(cp, c)
	}
	for c := 0x10000; c < 0x110000; c += 61 {
		cp = append(cp, c)
	}
	return cp
}

// TestTypeScriptURLHostCodePointSweep holds the IDNA claim of DIVERGENCES.md row 2 at code-point level. It asks, for every
// sampled code point placed in a host label (raw and already Punycode-encoded), whether the guest and Node accept it. A
// code point the guest ACCEPTS where Node refuses is a silent divergence and fails, because a catch-all such as zod's
// z.url() would report an invalid URL as valid. A code point the guest REFUSES where Node accepts is loud: it is reported,
// with a ceiling, but it does not fail.
func TestTypeScriptURLHostCodePointSweep(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls_sweep.ts"
	// Run each part in its own guest invocation to fit the production execution budget on slower CI runners.
	samples := sweepSamples()
	// A sanity bound, not an expectation. The loud count is a function of the Node version: the guest refuses a Punycode
	// label Node accepts, and Node 26.4.0 accepts far fewer of them than Node 24. Measured 2026-11-17: 23 code points on
	// 26.4.0 and 28,179 on 24.22.3 (the version CI pins, which accepts malformed `xn--` payloads). A census here would
	// encode one runner's Node, so the bound only catches the degenerate case where the guest refuses nearly everything;
	// the blocking assertion is silent == 0 below.
	const loudCeiling = 40000
	gv := guestResult(t, root, src, "urls_sweep_values")
	nv := nodeOracle(t, root, src, "urlsSweepValues")
	if len(gv) != len(nv) || len(gv) == 0 {
		t.Fatalf("the value sample has %d guest entries and %d Node entries", len(gv), len(nv))
	}
	// Each entry is `cp:innerHost:initialHost`, with "!" for a refusal. A host BOTH sides accept and encode DIFFERENTLY is
	// a silent divergence -- the accept/refuse sweep cannot see it. The guest refusing where Node accepts is loud.
	var valSilent, valLoud []string
	for i := range nv {
		gp, np := strings.SplitN(gv[i], ":", 3), strings.SplitN(nv[i], ":", 3)
		if len(gp) != 3 || len(np) != 3 {
			t.Fatalf("malformed value entry: guest %q node %q", gv[i], nv[i])
		}
		for f := 1; f <= 2; f++ {
			gh, nh := gp[f], np[f]
			switch {
			case gh != "!" && nh != "!" && gh != nh:
				if len(valSilent) < 400 {
					valSilent = append(valSilent, gp[0]+" "+[]string{"inner", "initial"}[f-1]+": guest "+gh+", Node "+nh)
				}
			case gh == "!" && nh != "!":
				if len(valLoud) < 20 {
					valLoud = append(valLoud, gp[0]+" "+[]string{"inner", "initial"}[f-1])
				}
			}
		}
	}
	if len(valSilent) > 0 {
		t.Errorf("host values differ where both sides accept (%d shown): %v", len(valSilent), valSilent)
	}
	t.Logf("value sample: %d code points, %d silent value differences, %d loud refusals", len(nv), len(valSilent), len(valLoud))
	for _, sweep := range []struct{ form, guestEntry, nodeEntry string }{
		{"raw", "urls_sweep_raw", "urlsSweepRaw"},
		{"xn--", "urls_sweep_punycode", "urlsSweepPunycode"},
	} {
		form := sweep.form
		guest := guestResult(t, root, src, sweep.guestEntry)
		node := nodeOracle(t, root, src, sweep.nodeEntry)
		if len(guest) != 2 || len(node) != 2 {
			t.Fatalf("%s: expected ranges and sample count, got %d guest and %d Node elements", form, len(guest), len(node))
		}
		if guest[1] != node[1] || guest[1] != strconv.Itoa(len(samples)) {
			t.Fatalf("%s: swept %s guest and %s Node code points, want %d each", form, guest[1], node[1], len(samples))
		}
		gr, nr := parseRanges(t, guest[0]), parseRanges(t, node[0])
		var silent, loud []int
		for _, cp := range samples {
			if cp >= 0xd800 && cp <= 0xdfff {
				continue
			}
			a, b := inRanges(gr, cp), inRanges(nr, cp)
			if a && !b {
				if len(silent) < 20 {
					silent = append(silent, cp)
				}
			} else if b && !a {
				loud = append(loud, cp)
			}
		}
		if len(silent) > 0 {
			t.Errorf("%s: the guest accepts %d code point(s) Node refuses (showing up to 20): %v -- a silent divergence", form, len(silent), silent)
		}
		if len(loud) > loudCeiling {
			t.Errorf("%s: the guest refuses %d code points Node accepts, over the ceiling of %d: %v", form, len(loud), loudCeiling, loud[:20])
		}
		t.Logf("%s: %d silent, %d loud (ceiling %d): %v", form, len(silent), len(loud), loudCeiling, loud)
	}
}

// contextLoud is, per Node major, the set of contextual probes (urls_context.ts) the guest REFUSES and that version of Node
// ACCEPTS. A loud probe is the safe direction and is allowed, but the set is pinned, so it can only change on purpose: a probe
// the guest starts refusing fails as new, and one it stops refusing fails as stale. Measured 2026-12-09 on Node 24.21.0 and
// 26.4.0 (the version CI pins is 24, and `node-version: "24"` floats within it). What is in it, and why:
//   - the Arabic-Indic digit class (bidi AN) is refused whole by the shim, because Node's two versions disagree about it
//     (`foldRefused` in shims.js): `RTL arabic digit`, `AN digits only`, `extended digits only`, `RTL arabic extended digit`;
//   - `RTL starts digit` is refused by the shim's RFC 5893 rule 1 and accepted by Node, which does not apply it;
//   - the Latin letter Node skips as transparent inside an Arabic label (`arabic Latin ZWNJ`) trips the shim's bidi rule, not
//     its joiner rule;
//   - on Node 24 only, an xn-- label is never checked by Node (it accepts `xn--ab-j1t`), so every joiner or bidi refusal the shim
//     makes of a decoded xn-- label reads as loud there.
var contextLoud = map[int][]string{
	24: {
		"AN digits only (xn--)",
		"RTL EN and AN (xn--)",
		"RTL arabic digit (raw)",
		"RTL arabic digit (xn--)",
		"RTL arabic extended digit (raw)",
		"RTL arabic extended digit (xn--)",
		"RTL starts digit (xn--)",
		"RTL with Latin (xn--)",
		"ZWNJ ZWNJ between arabic (raw)",
		"ZWNJ ZWNJ between arabic (xn--)",
		"adlam ZWNJ (xn--)",
		"arabic Latin ZWNJ (raw)",
		"arabic Latin ZWNJ (xn--)",
		"arabic ZWJ after letter (xn--)",
		"arabic alef ZWNJ (xn--)",
		"arabic dual ZWJ (xn--)",
		"arabic nonjoin ZWNJ (xn--)",
		"brahmi no virama ZWNJ (xn--)",
		"devanagari no virama ZWJ (xn--)",
		"devanagari no virama ZWNJ (xn--)",
		"extended digits only (raw)",
		"extended digits only (xn--)",
		"latin ZWNJ (xn--)",
		"leading ZWJ (xn--)",
		"leading ZWNJ (xn--)",
		"lone ZWNJ (xn--)",
		"syriac ZWNJ (xn--)",
		"virama ZWJ ZWNJ (raw)",
		"virama ZWJ ZWNJ (xn--)",
		"virama ZWNJ ZWJ (raw)",
		"virama ZWNJ ZWJ (xn--)",
	},
	26: {
		"AN digits only (raw)",
		"AN digits only (xn--)",
		"RTL arabic digit (raw)",
		"RTL arabic digit (xn--)",
		"RTL arabic extended digit (raw)",
		"RTL arabic extended digit (xn--)",
		"RTL starts digit (raw)",
		"RTL starts digit (xn--)",
		"ZWNJ ZWNJ between arabic (raw)",
		"ZWNJ ZWNJ between arabic (xn--)",
		"arabic Latin ZWNJ (raw)",
		"arabic Latin ZWNJ (xn--)",
		"extended digits only (raw)",
		"extended digits only (xn--)",
		"virama ZWJ ZWNJ (raw)",
		"virama ZWJ ZWNJ (xn--)",
		"virama ZWNJ ZWJ (raw)",
		"virama ZWNJ ZWJ (xn--)",
	},
}

// TestTypeScriptURLContextualRules covers what a single-code-point sweep cannot see: UTS46's CheckJoiners and CheckBidi.
// Each case is a whole host, answered by both sides, so the comparison is about the rule. The guest ACCEPTING a host Node
// refuses, or accepting it as a different host, is a silent divergence and fails. The guest refusing one Node accepts is loud,
// and is allowed only for the probes pinned in contextLoud for this Node major (cleat#4020).
func TestTypeScriptURLContextualRules(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	src := "tests/typescript/testdata/conformance/urls_context.ts"
	guest := guestResult(t, root, src, "urls_context")
	node := nodeOracle(t, root, src, "urlsContext")
	if len(guest) != len(node) {
		t.Fatalf("the guest answered %d cases and Node %d", len(guest), len(node))
	}
	if len(guest) == 0 {
		t.Fatal("no cases ran, so nothing was compared")
	}
	// Each line is `name -> refuse` or `name -> accept <hostname>`.
	verdict := func(l string) (name, v string, accepted bool) {
		i := strings.LastIndex(l, " -> ")
		if i < 0 {
			t.Fatalf("malformed contextual line %q", l)
		}
		name, v = l[:i], l[i+4:]
		return name, v, strings.HasPrefix(v, "accept ")
	}
	var silent, loud []string
	for i := range guest {
		gn, gv, g := verdict(guest[i])
		nn, nv, n := verdict(node[i])
		if gn != nn {
			t.Fatalf("line %d is a different probe on each side: %q and %q", i, gn, nn)
		}
		switch {
		case g && !n:
			silent = append(silent, guest[i])
		case g && n && gv != nv:
			silent = append(silent, gn+": guest "+gv+", Node "+nv)
		case n && !g:
			loud = append(loud, gn)
		}
	}
	if len(silent) > 0 {
		t.Errorf("the guest accepts %d host(s) Node refuses, or accepts them as another host: %v -- a silent divergence", len(silent), silent)
	}
	exact, major := nodeVersion(t)
	t.Logf("%d contextual probes on Node %s: %d silent, %d loud: %v", len(guest), exact, len(silent), len(loud), loud)
	sort.Strings(loud)
	want, ok := contextLoud[major]
	if !ok {
		// A Node major nobody has measured: the loud set must at least stay inside what some version was measured to have.
		known := map[string]bool{}
		for _, set := range contextLoud {
			for _, name := range set {
				known[name] = true
			}
		}
		for _, name := range loud {
			if !known[name] {
				t.Errorf("no loud set is recorded for Node %s (major %d) and %q is loud in none that is: measure it and add it to contextLoud", exact, major, name)
			}
		}
		return
	}
	wantSet, gotSet := map[string]bool{}, map[string]bool{}
	for _, name := range want {
		wantSet[name] = true
	}
	for _, name := range loud {
		gotSet[name] = true
		if !wantSet[name] {
			t.Errorf("%q is loud on Node %s and is not in contextLoud[%d]: the guest started refusing something new. contextLoud[%d] was measured on the version in its comment; if this change touches no URL code, the cause is the Node version CI installed, so re-measure on Node %s and update contextLoud", name, exact, major, major, exact)
		}
	}
	for _, name := range want {
		if !gotSet[name] {
			t.Errorf("%q is in contextLoud[%d] and is no longer loud on Node %s: a stale entry. If this change touches no URL code, the cause is the Node version CI installed, so re-measure on Node %s and update contextLoud", name, major, exact, exact)
		}
	}
}

// joinerKnownLoud is the joiner-specific loud code points, per sweep shape, that the shim refuses and Node accepts even though the
// shape without the joiner is accepted. Measured 2026-12-09 on Node 24.21.0 and 26.4.0 (the two agree). It is a literal so it can
// only change on purpose, and it is empty where the tables are exact.
var joinerKnownLoud = map[string][]int{
	// Another ZWNJ beside the ZWNJ: Node skips it as transparent, the shim stops at a joiner and refuses.
	"skipLeft": {0x200c},
	// The same. (U+A872, the Phags-pa letter that used to be listed here, is skipped by the right scan like every code point that is
	// not in URL_JOIN_RIGHT, so the shim now agrees with Node on it.)
	"skipRight": {0x200c},
}

// TestTypeScriptURLJoinerContextSweep holds the CheckJoiners TABLES of shims.js (URL_VIRAMA, URL_JOIN_LEFT, URL_JOIN_RIGHT,
// URL_JOINING) at code-point level, which the whole-host probes of TestTypeScriptURLContextualRules cannot (cleat#4020). For
// every sampled code point placed in each position a joiner cares about (urls_joiners.ts), the guest ACCEPTING a host Node
// refuses, or accepting it as another host, is a silent divergence and fails. The guest refusing a host Node accepts is loud, and
// fails only when it is a joiner refusal: the host without the joiner is accepted, so the table is what refused it, and the code
// point is not in joinerKnownLoud. A refusal whose control is refused too is a bidi rule or an allow-table gap, not this check.
//
// The sweep is the BMP in full and every 61st code point above it; the tables were generated over the whole range, and the
// supplementary cases are held by the Brahmi and Adlam probes in urls_context.ts, so a table truncated to the BMP is red there and
// not here.
func TestTypeScriptURLJoinerContextSweep(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	// One entry per shape, and two halves of the sample list for each skip shape, because they do not fit one guest execution (30s
	// wall-clock): two shapes together timed out on the CI runner. part/parts name the same contiguous slice urls_joiners.ts takes.
	for i, part := range []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"} {
		k, n := 0, 1
		if i >= 6 {
			k, n = (i-6)%2, 2
		}
		joinerSweep(t, root, "urls_joiners_"+strings.ToLower(part), "urlsJoiners"+part, k, n)
	}
}

func joinerSweep(t *testing.T, root, guestEntry, nodeEntry string, part, parts int) {
	t.Helper()
	src := "tests/typescript/testdata/conformance/urls_joiners.ts"
	guest, took := guestResultTimed(t, root, src, guestEntry)
	// The guest's budget is 30s wall-clock for EXECUTION; say how much of it an entry used (the build is not counted), so a creeping
	// sweep is seen before it times out.
	t.Logf("%s: guest execution took %s of the 30s budget", guestEntry, took.Round(100*time.Millisecond))
	node := nodeOracle(t, root, src, nodeEntry)
	if len(guest) != len(node) || len(guest) < 3 || (len(guest)-2)%3 != 0 {
		t.Fatalf("expected a count, a value list and three elements per shape, got %d (guest) and %d (Node)", len(guest), len(node))
	}
	all := sweepSamples()
	samples := all[part*len(all)/parts : (part+1)*len(all)/parts]
	if guest[0] != node[0] || guest[0] != strconv.Itoa(len(samples)) {
		t.Fatalf("the sweeps covered %s (guest) and %s (Node) code points, this test expects %d", guest[0], node[0], len(samples))
	}
	// Values: `shape:cp:hostname` for a sample both sides accepted, compared where both are present.
	nodeVal := map[string]string{}
	var nv, gv []string
	if err := json.Unmarshal([]byte(node[1]), &nv); err != nil {
		t.Fatalf("Node value sample is not a JSON array: %v", err)
	}
	if err := json.Unmarshal([]byte(guest[1]), &gv); err != nil {
		t.Fatalf("guest value sample is not a JSON array: %v", err)
	}
	for _, e := range nv {
		i := strings.LastIndex(e, ":")
		nodeVal[e[:i]] = e[i+1:]
	}
	var valSilent []string
	for _, e := range gv {
		i := strings.LastIndex(e, ":")
		if want, ok := nodeVal[e[:i]]; ok && want != e[i+1:] {
			valSilent = append(valSilent, e[:i]+": guest "+e[i+1:]+", Node "+want)
		}
	}
	if len(valSilent) > 0 {
		t.Errorf("hosts both sides accept as different hosts (%d, first 10): %v", len(valSilent), valSilent[:min(10, len(valSilent))])
	}
	for s := 2; s < len(guest); s += 3 {
		name := guest[s]
		if node[s] != name {
			t.Fatalf("shape %d is %q in the guest and %q in Node", (s-2)/3, name, node[s])
		}
		gj, nj := parseRanges(t, guest[s+1]), parseRanges(t, node[s+1])
		gc := parseRanges(t, guest[s+2])
		known := map[int]bool{}
		for _, cp := range joinerKnownLoud[name] {
			known[cp] = true
		}
		var silent, loud, loudOther, stale []int
		for _, cp := range samples {
			if cp >= 0xd800 && cp <= 0xdfff {
				continue
			}
			g, n := inRanges(gj, cp), inRanges(nj, cp)
			switch {
			case g && !n:
				silent = append(silent, cp)
			case n && !g && inRanges(gc, cp) && !known[cp]:
				loud = append(loud, cp)
			case n && !g && !inRanges(gc, cp):
				loudOther = append(loudOther, cp)
			case known[cp] && (g || !n):
				stale = append(stale, cp)
			}
		}
		if len(silent) > 0 {
			t.Errorf("%s: the guest accepts %d code point(s) Node refuses (first 20): %v -- a silent divergence", name, len(silent), silent[:min(20, len(silent))])
		}
		if len(loud) > 0 {
			t.Errorf("%s: the guest refuses %d code point(s) Node accepts although the label without the joiner is accepted (first 20): %x -- a joiner table is wrong, or add them to joinerKnownLoud", name, len(loud), loud[:min(20, len(loud))])
		}
		if len(stale) > 0 {
			t.Errorf("%s: joinerKnownLoud lists %v, which are no longer loud", name, stale)
		}
		t.Logf("%s: %d silent, %d joiner-loud, %d loud for another reason (the control is refused too)", name, len(silent), len(loud), len(loudOther))
	}
}

// TestTypeScriptURLIDNASpecRefusesMalformedLabels pins the IDNA rule where Node's own versions disagree: a malformed
// `xn--` label. Node 26 refuses it and Node 24 accepts it, so the corpus excludes these inputs and the expected answers
// are literals here. Refusing is the stricter of the two -- exact against Node 26, loud against Node 24 -- and is what
// the flip's no-silent-divergence condition asks for (DIVERGENCES.md row 2, cleat#3898).
func TestTypeScriptURLIDNASpecRefusesMalformedLabels(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/urls_idna_spec.ts"
	got := guestResult(t, root, src, "urls_idna_spec")
	want := []string{
		"http://a.xn--/ -> refuse", "http://xn--a.com/ -> refuse", "http://xn--0.com/ -> refuse",
		"http://xn--.com/ -> refuse", "http://xn----.com/ -> refuse", "http://xn---.com/ -> refuse",
		"http://xn--a-.com/ -> refuse", "http://xn--ab-.com/ -> refuse", "http://xn--1ug.com/ -> refuse",
		"http://xn---a.com/ -> refuse", "http://xn--a-xbb.com/ -> refuse", "http://xn--kkg.com/ -> refuse",
		"http://xn--kba.com/ -> refuse", "http://xn--ab-1ca.com/ -> refuse", "http://xn--ab-l13a.com/ -> refuse",
		"http://xn--tvg.com/ -> refuse", "http://xn--ib9b.com/ -> refuse",
		"http://xn--mnchen-3ya.de/ -> accept", "http://xn--zca/ -> accept", "http://xn--fa-hia.de/ -> accept",
		"http://münchen.de/ -> accept", "http://例え.テスト/ -> accept",
	}
	if len(got) != len(want) {
		t.Fatalf("the guest answered %d cases, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("case %d: guest %q, want %q", i, got[i], want[i])
		}
	}
}

// TestTypeScriptURLIDNAContextRules pins the rules that need a preceding code point: the capital-sigma fold, the
// combining-mark order after lowercasing, and the Arabic-Indic digit class, which Node 24 refuses only as a raw label made of
// nothing else (measured 2026-12-09; every case below is one). Found by
// cleat-review's pairs probe, which the single-code-point sweep cannot replace (cleat#3898).
func TestTypeScriptURLIDNAContextRules(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/urls_idna_context.ts"
	got := guestResult(t, root, src, "urls_idna_context")
	want := []string{
		"http://ΕΛΛΑΣ.gr/ -> host xn--mxahsa5b.gr",
		"http://ΑΘΗΝΑΣ.gr/ -> host xn--mxaard0a1b.gr",
		"http://ΒΌΛΟΣ.com/ -> host xn--nxasmq6b.com",
		"http://Σ.gr/ -> host xn--4xa.gr",
		"http://ΣΣ.gr/ -> host xn--4xaa.gr",
		"http://ασ.gr/ -> host xn--mxa0b.gr",
		"http://ά.gr/ -> host xn--hxa.gr",
		"http://İ़.com/ -> host xn--i-9bb088b.com",
		"http://İ.com/ -> host xn--i-9bb.com",
		"http://١.com/ -> refuse",
		"http://٠١.com/ -> refuse",
		"http://a١b.com/ -> refuse",
		"http://١٢٣.gr/ -> refuse",
		"http://\U00010D30.com/ -> refuse",
		"http://\U00010E60.com/ -> refuse",
		"http://a\U00010D30b.com/ -> refuse",
	}
	if len(got) != len(want) {
		t.Fatalf("the guest answered %d cases, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("case %d: guest %q, want %q", i, got[i], want[i])
		}
	}
}

// TestTypeScriptTextCodecAgreesWithNode is DIVERGENCES row 3 (cleat#3829): the guest had no TextEncoder or TextDecoder at
// all, so a library that used one failed with a ReferenceError. With the shim, every value is compared against Node's --
// byte sequences, lone surrogates encoded as U+FFFD, BOM handling, fatal, streaming across a split sequence, and encodeInto's
// read/written counts -- because the failure mode once the globals exist is a plausible wrong STRING, not an error.
func TestTypeScriptTextCodecAgreesWithNode(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/textcodec.ts"
	compareLines(t, "TextEncoder/TextDecoder", guestResult(t, root, src, "textcodec"), nodeOracle(t, root, src, "textcodec"))
}

// TestTypeScriptTextCodecKeepsStreamsAbsentAndNamesItsRefusals is the guest-only half: Node defines the Streams classes and
// words a bad label its own way, so neither can be an oracle here. Both facts are asserted as literals.
func TestTypeScriptTextCodecKeepsStreamsAbsentAndNamesItsRefusals(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/textcodec_guest.ts"
	lines := guestResult(t, root, src, "textcodec_guest")
	if len(lines) == 0 {
		t.Fatalf("the guest printed no cases, so nothing was checked")
	}
	joined := strings.Join(lines, "\n")
	for _, want := range []string{
		"typeof TextDecoderStream = undefined",
		"typeof TextEncoderStream = undefined",
		// A valid WHATWG label for an encoding this guest does not implement says so, and names the issue.
		"utf-16le -> RangeError: cleat: the encoding label 'utf-16le' names an encoding this guest does not implement (cleat#3829)",
		"windows-1252 -> RangeError: cleat: the encoding label 'windows-1252' names an encoding this guest does not implement (cleat#3829)",
		// A label WHATWG does not have at all is a typo, worded like Node's own refusal.
		"bogus -> RangeError: The encoding label provided ('bogus') is invalid.",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the guest did not report %q; it printed:\n%s", want, joined)
		}
	}
}

//go:build sweepwip

// This file is compiled only with `-tags sweepwip`. The measured differences are escalated and undisposed (cleat#4184), so with
// none of them pinned a registered sweep would turn the TypeScript job red for a reason no change in the tree can cure, and a
// skip-gate is not available: the typescript-tier2 jobs carry a skip budget of zero. Remove the tag, and add the skip-ledger
// accounting the sweep needs, when the dispositions land.

package typescript

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The differential sweep (cleat#4184): one case list, run in the guest and in Node, compared line by line. WORK IN PROGRESS: this
// is the harness and the Stage 1 corpus; no difference is yet disposed (see the escalation), so every area that has a difference
// fails as "unlisted" by design. Nothing here is a claim that the surface agrees with Node.

const sweepCorpus = "tests/typescript/testdata/conformance/sweep_builtins.ts"

// sweepAreas maps the corpus export to its area name. The guest takes the ABI (snake_case) name of the export.
var sweepAreas = []string{"intl", "number", "date", "regex", "string", "json", "binary", "web"}

func sweepExport(area string) string { return "sweep" + strings.ToUpper(area[:1]) + area[1:] }
func sweepABI(area string) string    { return "sweep_" + area }

// sweepAccepted pins a difference that is LOUD (the guest throws). Key: the full line label. Empty: nothing is disposed yet.
var sweepAccepted = map[string]struct{ Row, Guest, Node string }{}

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

// compareSweep reports every difference: a harness failure is fatal, a difference is an error unless it is a pinned loud pair.
func compareSweep(t *testing.T, area string, guest, node []string) {
	t.Helper()
	if len(node) == 0 {
		t.Fatalf("%s: no cases ran, so nothing was compared", area)
	}
	if len(guest) != len(node) {
		t.Fatalf("%s: the guest printed %d cases and Node %d, so they ran different code", area, len(guest), len(node))
	}
	type diff struct{ Label, Guest, Node string }
	var diffs []diff
	seen := map[string]bool{}
	agree, tolerated := 0, 0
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
		// Harness failures first: a guest renderer failure must not hide behind a Node-side n/a.
		if strings.HasPrefix(go_, "render-error:") || strings.HasPrefix(no, "render-error:") || (go_ == "n/a" && no != "n/a") {
			t.Fatalf("%s: harness failure at %q: guest %s, node %s", area, gl, go_, no)
		}
		if no == "n/a" {
			// A case marked `needs` that this Node lacks: nothing to compare against, so it is neither agreement nor a difference.
			// Its label and guest outcome are kept (logged and written to the report), not dropped.
			unavailable = append(unavailable, diff{gl, go_, no})
			t.Logf("%s: not compared on this Node: %q, guest %s", area, gl, go_)
			continue
		}
		if go_ == no {
			agree++
			continue
		}
		if p, ok := sweepAccepted[gl]; ok && p.Guest == go_ && p.Node == no && strings.HasPrefix(go_, "throws:") {
			tolerated++
			continue
		}
		diffs = append(diffs, diff{gl, go_, no})
	}
	nv, _ := nodeVersion(t)
	t.Logf("%s: %d cases, %d agree, %d tolerated, %d not available on this Node, %d differ, on Node %s", area, len(node), agree, tolerated, len(unavailable), len(diffs), nv)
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
			fmt.Fprintf(&sb, "  unlisted: %s\n    guest: %s\n    node:  %s\n", d.Label, d.Guest, d.Node)
		}
		t.Errorf("%s: %d of %d cases differ from Node and are not pinned:\n%s", area, len(diffs), len(node), sb.String())
	}
}

// TestTypeScriptSweepBuiltinsAgreeWithNode runs every area's case list in the guest and in Node (24 or newer).
func TestTypeScriptSweepBuiltinsAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	for _, area := range sweepAreas {
		t.Run(area, func(t *testing.T) {
			compareSweep(t, area, guestResult(t, root, sweepCorpus, sweepABI(area)), nodeSweep(t, root, sweepCorpus, sweepExport(area)))
		})
	}
}

// The npm packages (cleat#4184): workflow code's most-used libraries, each from a test-only dependency directory with an exact
// lockfile that the test installs with `npm ci --ignore-scripts`. Both bundlers resolve a bare import by walking up from the
// source file, so both find testdata/sweep_npm/node_modules, and no workflow outside that directory can.
var sweepCoreNPM = []string{"zod", "date_fns", "lodash_es", "uuid"}

func sweepNPMInstall(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "tests", "typescript", "testdata", "sweep_npm")
	lock, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	// The audit: every package resolves under the npm registry, carries an integrity hash and has no install script.
	var l struct {
		Packages map[string]struct {
			Resolved, Integrity string
			HasInstallScript    bool
		}
	}
	if err := json.Unmarshal(lock, &l); err != nil {
		t.Fatalf("package-lock.json: %v", err)
	}
	for name, p := range l.Packages {
		if name == "" {
			continue
		}
		if !strings.HasPrefix(p.Resolved, "https://registry.npmjs.org/") || p.Integrity == "" || p.HasInstallScript {
			t.Fatalf("sweep_npm lockfile audit refused %q: resolved %q, integrity %q, install script %v", name, p.Resolved, p.Integrity, p.HasInstallScript)
		}
	}
	if _, err := exec.LookPath("npm"); err != nil {
		if toolchainRequired("typescript") {
			t.Fatalf("npm is missing but %s declares typescript", requireToolchainEnv)
		}
		t.Skip("npm is not installed")
	}
	// `npm ci` deletes node_modules and installs exactly the audited lockfile, so a dependency tree left by an earlier lock is never
	// reused: the presence of npm's hidden lockfile says nothing about which versions it describes.
	cmd := exec.Command("npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("npm ci in sweep_npm: %v\n%s", err, out)
	}
}

func TestTypeScriptSweepNPMPackagesAgreeWithNode(t *testing.T) {
	root := needToolchain(t)
	needNodeAtLeast(t, 24)
	sweepNPMInstall(t, root)
	for _, pkg := range sweepCoreNPM {
		t.Run(pkg, func(t *testing.T) {
			src := "tests/typescript/testdata/sweep_npm/" + pkg + ".ts"
			compareSweep(t, pkg, guestResult(t, root, src, "sweep_npm"), nodeSweep(t, root, src, "sweepNpm"))
		})
	}
}

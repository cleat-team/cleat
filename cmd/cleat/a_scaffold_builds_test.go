package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// cleat#1888. Every Go template produced a project that did not build, and
// every scaffold test passed, because the tests asserted that files existed
// and contained expected strings. None of them built the output.
//
// That gap hid three independent defects at once, which is the argument for
// this test existing rather than for any one of the fixes:
//
//   - workflow and fullstack pinned `github.com/cleat-team/cleat v0.0.0`, a
//     tag that has never existed;
//   - after that was corrected to a stamped version, the require still named
//     the PARENT module while the generated code imports
//     github.com/cleat-team/cleat/cleat -- a separate module (cleat/go.mod)
//     which was untagged AT THE TIME (cleat/v0.3.1 and cleat/v0.3.2 were cut
//     on 2026-09-27, after this), so no version string could work and the
//     build failed on a missing go.sum entry;
//   - and underneath both, workflow and fullstack declared `func main() {}`
//     plus a raw //go:wasmexport directive, which collide with the stub
//     `cleat build` generates ("other declaration of main", "symbol process
//     redeclared") and which Go's toolchain rejects for these parameter types.
//
// A reader could not have found any of them from the templates; only running
// the documented command does. So this runs the documented command.
//
// THIS REPLACES TestScaffoldedProjectsActuallyBuild, which cleat#1891 added
// and which ran `go vet` rather than `cleat build`. Its reasoning is worth
// repeating because the misstep is easy to make again: `go build` on a basic
// or agent scaffold fails at the LINK step ("function main is undeclared"),
// since those templates deliberately have no main, so it reached for a
// command that would pass. But the answer to that is `cleat build` -- which
// generates the missing main -- not a weaker command. Redefining the defect
// as "does the module graph resolve" rather than "does the documented command
// work" is what let it stay green over all three defects above.
//
// One observation from it is kept because it is load-bearing and was
// verified rather than assumed: `sdkReplaceDir` (wasm/build.go), which finds
// this repo's own cleat/ by walking up from a project directory, is called
// only by `cleat build`'s pipeline and never by `cleat init`. A scaffold
// created in t.TempDir() therefore resolves the SDK from the real module
// proxy exactly as an external user's would, nowhere near this checkout.
//
// NOT GUARDED ON NETWORK AVAILABILITY. `go mod tidy` in the scaffold needs the
// module proxy, and that is a real dependency of the thing under test rather
// than an optional resource: a scaffold that cannot resolve its own SDK is
// exactly the failure this test exists to catch. Skipping when the network is
// absent would make the test report clean in the one situation where it has
// measured nothing -- the shape scripts/check-skips.sh calls case (b).
func TestEveryGoTemplateScaffoldsIntoAProjectThatBuilds(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}

	// agent-python is deliberately absent: its documented first step is
	// `pip install -r requirements.txt` and its checker needs Python >= 3.10,
	// so building it here would test the environment, not the template.
	//
	// Every template now writes a cleat.yaml carrying the project's own
	// actual name (cleat#2692) -- workflow and fullstack via
	// writeScaffoldTemplate, basic and agent via writeYAML. writeYAML wrote
	// `project:` until this same change, a key wasmOutputName never read,
	// so every agent scaffold built to the same workflow.wasm regardless of
	// what the user called it -- the identical collision cleat#2692 exists
	// to prevent, reachable through the one scaffold the fix had not yet
	// reached. So the wanted artifact is always the project's own name,
	// computed below rather than pinned here as a fixed string: a fixed
	// string would silently stop testing the rule the moment any
	// scaffold's own source layout changed.
	//
	// wantEntry is the entry-point name each template's exported function gets
	// (cleat#4531). It is written out by hand, from the rule the quick start
	// states, and NOT computed with wasm.ToSnakeCase: the test would otherwise
	// be the product checking itself. basic, agent-workflow and workflow come
	// out the same under "lower-case the function name" as under snake case,
	// so only agent and fullstack tell the two rules apart.
	for _, tc := range []struct{ template, fn, wantEntry string }{
		{"basic", "Hello", "hello"},
		{"agent", "ResearchAgent", "research_agent"},
		{"agent-workflow", "Agent", "agent"},
		{"workflow", "Process", "process"},
		{"fullstack", "SubmitOrder", "submit_order"},
	} {
		template := tc.template
		t.Run(template, func(t *testing.T) {
			root := t.TempDir()
			name := "p_" + template
			wantArtifact := name + ".wasm"

			initOut, err := runCleatIn(t, root, "init", "--template", template, name)
			if err != nil {
				t.Fatalf("cleat init --template %s failed: %v\n%s", template, err, initOut)
			}

			// A successful init says nothing about dependencies: the closing warning
			// (cleat#3533) is only for a tidy that failed. When it did fail, and the cause is a
			// transient network error, the tidy is re-run here (up to scaffoldTidyRetries times) and the build below proceeds
			// (cleat#3659, D61 option 3): the product does not retry, but a template's build is
			// not what a flaky checksum database is meant to fail. Any other warning is an error.
			proj := filepath.Join(root, name)
			if err := resolveAfterATransientInitWarning(t, initOut, proj, goModTidy, scaffoldTidyPause); err != nil {
				t.Errorf("%v", err)
			}
			out, err := runCleatIn(t, proj, "build", "-o", "./out", ".")
			if err != nil {
				// init's own output is printed here too (cleat#3533). init exits 0 even when
				// the `go mod tidy` it runs in the scaffold fails, and says so only in a
				// warning, so on a failed build that warning is the likeliest explanation and
				// used to be discarded with the rest of a successful init's output. Printing it
				// changes no behaviour: tidyScaffold stays non-fatal.
				t.Fatalf("a scaffolded %s project does not build.\n"+
					"This is the first command its own README tells a new user to run.\n%v\n%s\n"+
					"--- the output of the `cleat init` that made it (it exited 0):\n%s",
					template, err, out, initOut)
			}

			// An exit code of 0 is not the claim -- an artifact is. `cleat
			// build` has previously printed its analysis and emitted nothing.
			art := filepath.Join(proj, "out", wantArtifact)
			if _, statErr := os.Stat(art); statErr != nil {
				listing, _ := os.ReadDir(filepath.Join(proj, "out"))
				var names []string
				for _, e := range listing {
					names = append(names, e.Name())
				}
				t.Errorf("build succeeded but %s was not emitted; out/ contains %v", wantArtifact, names)
			}

			assertScaffoldNamesItsEntryPointAfterItsFunction(t, proj, art, tc.fn, tc.wantEntry)
			if template == "basic" {
				assertQuickStartShowsTheScaffold(t, proj, tc.fn, tc.wantEntry)
			}
		})
	}
}

// assertScaffoldNamesItsEntryPointAfterItsFunction is cleat#4531. No comment
// names a Go entry point: cleat build names it after the exported function
// (cmd/cleat/main.go's checkEntryPointsManifest says so), yet the scaffolds
// used to write `// @cleatEntry(name="...")` above it, which suggested
// otherwise. Four checks, each of which can fail on its own.
func assertScaffoldNamesItsEntryPointAfterItsFunction(t *testing.T, proj, artifact, fn, want string) {
	t.Helper()

	// 1. No unread comment anywhere in the scaffold.
	_ = filepath.WalkDir(proj, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "web" || d.Name() == "out") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		b, _ := os.ReadFile(path)
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "@cleatEntry") {
				t.Errorf("%s:%d writes a @cleatEntry comment, which cleat build does not read: "+
					"the exported function name names the entry point (cleat#4531)", path, i+1)
			}
		}
		return nil
	})

	// 2. The source declares exactly the function the table names. An empty
	// set would make checks 3 and 4 vacuous, so it is a failure of the check.
	fset := token.NewFileSet()
	ents, err := os.ReadDir(proj)
	if err != nil {
		t.Fatalf("UNMEASURED: listing the scaffold: %v", err)
	}
	var found []string
	for _, e := range ents {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") ||
			strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "gen_") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(proj, name), nil, 0)
		if err != nil {
			t.Fatalf("UNMEASURED: parsing the scaffold's Go source: %v", err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !fd.Name.IsExported() || len(fd.Type.Params.List) == 0 {
				continue
			}
			if sel, ok := fd.Type.Params.List[0].Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "HostCalls" {
				found = append(found, fd.Name.Name)
			}
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		t.Fatalf("UNMEASURED: no exported function taking cleat.HostCalls was found in %s", proj)
	}
	if strings.Join(found, ",") != fn {
		t.Errorf("the scaffold declares entry-point functions %v, want only %q", found, fn)
	}

	// 3. cleat.yaml lists the name the docs give.
	yb, err := os.ReadFile(filepath.Join(proj, "cleat.yaml"))
	if err != nil {
		t.Fatalf("UNMEASURED: reading cleat.yaml: %v", err)
	}
	var cfg struct {
		EntryPoints []string `yaml:"entry_points"`
	}
	if err := yaml.Unmarshal(yb, &cfg); err != nil {
		t.Fatalf("UNMEASURED: parsing cleat.yaml: %v", err)
	}
	if len(cfg.EntryPoints) != 1 || cfg.EntryPoints[0] != want {
		t.Errorf("cleat.yaml entry_points = %v, want [%s] (the snake-case name of %s)", cfg.EntryPoints, want, fn)
	}

	// 4. The built module exports it under that name, which is the name a
	// caller starting a run uses.
	wb, err := os.ReadFile(artifact)
	if err != nil {
		t.Errorf("reading the built artifact: %v", err)
		return
	}
	exports := wasmFuncExportNames(wb)
	if !exports[want] {
		var names []string
		for n := range exports {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Errorf("the built module does not export %q; it exports %v", want, names)
	}
}

// assertQuickStartShowsTheScaffold ties docs/tutorials/quick-start.md to what
// `cleat init` writes: the one Go block on the page equals main.go, and the
// sentence naming the entry point carries the pair the build produced.
func assertQuickStartShowsTheScaffold(t *testing.T, proj, fn, want string) {
	t.Helper()
	page, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "tutorials", "quick-start.md"))
	if err != nil {
		t.Fatalf("UNMEASURED: reading the quick start: %v", err)
	}
	blocks := regexp.MustCompile("(?s)```go\n(.*?)```").FindAllSubmatch(page, -1)
	if len(blocks) != 1 {
		t.Fatalf("UNMEASURED: the quick start has %d go blocks, want 1", len(blocks))
	}
	gen, err := os.ReadFile(filepath.Join(proj, "main.go"))
	if err != nil {
		t.Fatalf("UNMEASURED: reading main.go: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(blocks[0][1]), bytes.TrimSpace(gen)) {
		t.Errorf("the quick start's Go block differs from the main.go cleat init wrote.\nquick start:\n%s\ngenerated:\n%s", blocks[0][1], gen)
	}
	pair := "`" + fn + "` is `" + want + "`"
	if !strings.Contains(string(page), pair) {
		t.Errorf("the quick start does not say %s", pair)
	}
}

func runCleatIn(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(cleatBinary, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// resolveScaffoldAgainstThisCheckout WAS HERE, and went in cleat#3083.
//
// It rewrote each scaffolded project's go.mod with `replace` directives so the
// SDK resolved from this checkout rather than the proxy. That existed for one
// reason, recorded in its own comment: the SDK submodule had never been tagged,
// so a scaffold's `@latest` was a pseudo-version of the DEFAULT BRANCH -- which
// made the version a scaffold resolved to whatever the pushed head said, so a
// pull request could not validate that path at all (cleat#2452).
//
// The submodule was tagged on 2026-09-27 (cleat/v0.3.1, cleat/v0.3.2), and the
// helper's own comment predicted what would follow: "once it is tagged ... the
// network path becomes testable again; this helper can then go". Measured on
// 2026-10-04 before removing it, with every call site disabled:
//
//	the eight scaffold/template/tutorial suites  ->  8 PASS, GO_TEST_RC=0
//	the snippet guard, its scratch module given
//	`go get ...@latest` instead of the helper    ->  passes, and its
//	                                                  known-positive still
//	                                                  fires for its recorded
//	                                                  reason
//
// WHAT THIS COSTS, and it is MORE than "no longer caught here", which is what
// this note said first and why it was corrected during review.
//
// These tests now build against the PUBLISHED release rather than this
// checkout's SDK. And because every source file under templates/ carries
// `//go:build ignore` -- seven of them, nothing enables the tag, and `go list
// ./cmd/cleat/templates/...` matches no packages -- THESE SUITES WERE THE ONLY
// IN-REPO COMPILATION OF THE TEMPLATE SOURCE AGAINST THE TREE. After this there
// is none, so an SDK change that breaks a template is green in its own PR and
// lands at the next tag, on an unrelated commit. That is the cleat#2452 shape
// ("the introducing PR stayed green") reproduced for a new property, and it is
// a worse outcome than losing a check -- losing THIS check is what makes it
// land far from its cause.
//
// IT MAY NOT NEED TO BE A TRADE. A check on the template SOURCE rather than on
// a scaffolded project holds both: copy a template's .go file to a scratch
// module, strip the `//go:build ignore` line, add `replace ... => <checkout>/cleat`,
// and `go vet ./...` compiles it against the tree with no generated files and no
// `cleat build`. Measured to return rc=0 with no output while genuinely naming
// cleat.HostCalls. That is a separate change and is not made here; it is
// recorded because this note would otherwise read as though the property were
// gone, and it is available.
//
// What is bought is the property the helper's own comment said was given up --
// these tests prove a user's scaffold resolves over the network.
// TestTheRootRequireNamesAPublishedVersion still guards the version the
// template names, which is a different property.

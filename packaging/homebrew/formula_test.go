// Package homebrew holds the Homebrew formula TEMPLATE for cleat and the
// guards that keep it internally consistent.
//
// The formula is a source build rather than a repackaging of the release
// archives, because there is no macOS cleat-worker in those archives to
// repackage: the worker needs CGO for the wasmtime backend, and .goreleaser.yml
// builds it for linux only since the release job cannot link a CGO darwin
// binary on ubuntu. See IMPROVEMENT-PLAN.md 3.54. Building from source moves
// the CGO link to the install machine, where the Xcode Command Line Tools that
// Homebrew already requires guarantee a C toolchain.
//
// cleat#2068: Formula/cleat.rb.tmpl is not itself installable -- its url and
// sha256 are placeholder tokens. The installable formula lives at
// cleat-team/homebrew-tap, generated from this template by
// scripts/render-homebrew-formula.sh, and pushed there by
// .github/workflows/release.yml's homebrew-bump job after each GitHub
// Release. That is what replaced the old hand-maintained bump (see
// docs/project/release-process.md) and what makes a stale url/sha256 pair
// structurally impossible here: this file never carries real values to get
// out of step.
package homebrew

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func formulaSource(t *testing.T) string {
	t.Helper()
	const path = "Formula/cleat.rb.tmpl"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v\n\n"+
			"If the template moved, point this test at the new path rather than "+
			"deleting it -- an unreadable template makes every assertion below "+
			"vacuous.", path, err)
	}
	return string(raw)
}

var (
	urlRe    = regexp.MustCompile(`(?m)^\s*url\s+"([^"]+)"`)
	sha256Re = regexp.MustCompile(`(?m)^\s*sha256\s+"([^"]+)"`)
)

// TestFormulaTemplatePlaceholdersAreWellFormed checks the parts of the
// render substitution that can be got wrong silently.
//
// This template carries no real url or sha256 -- see the package doc --
// so what it can check is narrower than before cleat#2068: that the two
// placeholder tokens scripts/render-homebrew-formula.sh depends on are
// exactly where that script expects them. A typo in either token (here or
// in the script) would make the substitution silently match nothing, which
// TestRenderProducesAPinnedTaggedFormula below is what actually catches --
// this test only confirms the template's half of that contract.
func TestFormulaTemplatePlaceholdersAreWellFormed(t *testing.T) {
	src := formulaSource(t)

	url := urlRe.FindStringSubmatch(src)
	if url == nil {
		t.Fatal("the template declares no url. Rendering cannot produce an " +
			"installable formula, and every other assertion in this file is " +
			"about one that does not install.")
	}
	if url[1] != "https://github.com/cleat-team/cleat/archive/refs/tags/__CLEAT_TAG__.tar.gz" {
		t.Errorf("url %q does not carry the __CLEAT_TAG__ placeholder in the "+
			"expected shape.\n\nscripts/render-homebrew-formula.sh substitutes "+
			"__CLEAT_TAG__ literally into this line; a hand-edited or reshaped "+
			"url here would make that substitution a no-op that still exits 0.", url[1])
	}

	sha := sha256Re.FindStringSubmatch(src)
	if sha == nil {
		t.Fatal("the template declares no sha256 field at all.")
	}
	if sha[1] != "__CLEAT_SHA256__" {
		t.Errorf("sha256 %q is not the __CLEAT_SHA256__ placeholder.\n\n"+
			"A real-looking 64-hex value here would be silently stale forever -- "+
			"this template is never installed directly, so nothing would ever "+
			"notice it stopped matching a real tarball.", sha[1])
	}

	// The `head` line intentionally points at a branch and must never be
	// mistaken for the release URL.
	if strings.Contains(url[1], "develop") {
		t.Errorf("url %q points at a branch, not a release tag", url[1])
	}
}

// TestRenderProducesAPinnedTaggedFormula is the known-positive dry run for
// cleat#2068: it runs the actual script the release job runs, against a
// fake tag and a dummy sha256, and checks the OUTPUT -- not just that the
// script exits 0. A script that silently failed to substitute (say, because
// the template's placeholder text drifted from what the script's sed
// expects) would still exit 0 and produce a formula that is byte-identical
// to the template, which is precisely what this test would catch and a
// bare exit-code check would not.
func TestRenderProducesAPinnedTaggedFormula(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	// The script resolves its default template path relative to the repo
	// root (packaging/homebrew/Formula/cleat.rb.tmpl), so it must run from
	// there, not from this package's directory.
	repoRoot := strings.TrimSuffix(root, "/packaging/homebrew")
	if repoRoot == root {
		t.Fatalf("expected to be running from .../packaging/homebrew, got %q", root)
	}

	const fakeTag = "v9.9.9"
	const fakeSHA = "1111111111111111111111111111111111111111111111111111111111111111" // 64 hex chars

	cmd := exec.Command("scripts/render-homebrew-formula.sh", fakeTag, fakeSHA)
	cmd.Dir = repoRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render-homebrew-formula.sh %s %s: %v\n\n%s", fakeTag, fakeSHA, err, out)
	}
	rendered := string(out)

	if strings.Contains(rendered, "__CLEAT_TAG__") || strings.Contains(rendered, "__CLEAT_SHA256__") {
		t.Fatalf("rendered output still contains a placeholder token:\n%s", rendered)
	}

	wantURL := "url \"https://github.com/cleat-team/cleat/archive/refs/tags/" + fakeTag + ".tar.gz\""
	if !strings.Contains(rendered, wantURL) {
		t.Errorf("rendered output does not contain %q", wantURL)
	}
	wantSHA := "sha256 \"" + fakeSHA + "\""
	if !strings.Contains(rendered, wantSHA) {
		t.Errorf("rendered output does not contain %q", wantSHA)
	}

	// The render must not corrupt the structural parts the tests below
	// check on the template -- confirm they survive on the rendered output
	// too, since that is what actually gets pushed to the tap.
	if !strings.Contains(rendered, `CGO_ENABLED: "1"`) {
		t.Error("rendered formula lost its CGO_ENABLED=1 block")
	}
	if !strings.Contains(rendered, "verify-backend: OK") {
		t.Error("rendered formula lost its --verify-backend assertion")
	}
}

// TestRenderRejectsAMalformedTagOrSHA is the negative control for the test
// above: the render script must refuse, not silently produce a broken
// formula, when given input that cannot be a real release.
func TestRenderRejectsAMalformedTagOrSHA(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	repoRoot := strings.TrimSuffix(root, "/packaging/homebrew")

	const validSHA = "1111111111111111111111111111111111111111111111111111111111111111" // 64 hex chars

	cases := []struct {
		name string
		tag  string
		sha  string
	}{
		{"tag missing leading v", "9.9.9", validSHA},
		{"tag names a branch", "develop", validSHA},
		{"sha too short", "v9.9.9", "deadbeef"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command("scripts/render-homebrew-formula.sh", c.tag, c.sha)
			cmd.Dir = repoRoot
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("render-homebrew-formula.sh %s %s: expected a non-zero exit, got 0\n%s",
					c.tag, c.sha, out)
			}
		})
	}
}

// TestFormulaBuildsTheWorkerWithCGO is the assertion the whole formula exists
// for.
//
// A cleat-worker built without CGO cannot construct the wasmtime backend --
// wasmtime is the only WASM backend cleat has -- and exits 1 during startup
// before it reads a flag. That is precisely the binary the release archives
// shipped until IMPROVEMENT-PLAN.md 3.54, and a Homebrew formula that omitted
// CGO_ENABLED=1 would reproduce it on macOS while looking like a fix.
func TestFormulaBuildsTheWorkerWithCGO(t *testing.T) {
	src := formulaSource(t)

	if !strings.Contains(src, `CGO_ENABLED: "1"`) {
		t.Error("the formula never sets CGO_ENABLED=1.\n\n" +
			"cleat-worker built without CGO exits 1 at startup: wasmtime is the only " +
			"WASM backend, and the no-cgo stub returns ErrWasmtimeCGOUnavailable. " +
			"Installing that on macOS would look like a fix and deliver a worker that " +
			"does not run.")
	}

	// The worker must be inside the CGO_ENABLED=1 block, not merely mentioned
	// somewhere in the file. Take the text from the CGO=1 marker to the next
	// with_env and require the worker build to appear in it.
	i := strings.Index(src, `CGO_ENABLED: "1"`)
	rest := src[i:]
	if j := strings.Index(rest, "with_env(CGO_ENABLED: \"0\")"); j >= 0 {
		rest = rest[:j]
	}
	if !strings.Contains(rest, "./cmd/cleat-worker") {
		t.Error("cleat-worker is not built inside the CGO_ENABLED=1 block.\n\n" +
			"The formula sets CGO_ENABLED=1 somewhere, but not around the build that " +
			"needs it, which is the same defect wearing a different shape.")
	}
}

// TestFormulaTestBlockExecutesTheWorker guards the guard.
//
// Setting CGO_ENABLED=1 is a claim about a build flag. Whether the resulting
// binary can actually construct the backend is a different question -- a
// broken wasmtime-go release or a toolchain problem would satisfy the
// assertion above and still install a worker that exits 1.
//
// `brew test` runs the test block, and --verify-backend constructs the backend
// for real, so this is what turns the flag into evidence.
func TestFormulaTestBlockExecutesTheWorker(t *testing.T) {
	src := formulaSource(t)

	i := strings.Index(src, "test do")
	if i < 0 {
		t.Fatal("the formula has no test block.\n\n" +
			"Nothing then executes the installed worker, and a formula that builds " +
			"a dead binary installs cleanly.")
	}
	block := src[i:]

	if !strings.Contains(block, "--verify-backend") {
		t.Error("the test block never runs cleat-worker --verify-backend.\n\n" +
			"That is the only step that constructs the wasmtime backend for real. " +
			"Without it the formula can install a worker that exits 1 at startup.")
	}
	if !strings.Contains(block, "verify-backend: OK") {
		t.Error("the test block does not assert on --verify-backend's output.\n\n" +
			"Exit status alone is weaker than it looks here: assert the OK line so " +
			"the check cannot pass by matching some other command's success.")
	}
}

// pinsAssets reads scripts/wasmtime-archive.pins: the release version and every `archive <platform> <sha256> <asset>` line, keyed by asset name.
func pinsAssets(t *testing.T) (version string, shaByAsset map[string]string) {
	t.Helper()
	raw, err := os.ReadFile("../../scripts/wasmtime-archive.pins")
	if err != nil {
		t.Fatalf("reading scripts/wasmtime-archive.pins: %v", err)
	}
	shaByAsset = map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 2 && f[0] == "version":
			version = f[1]
		case len(f) == 4 && f[0] == "archive":
			shaByAsset[f[3]] = f[2]
		}
	}
	if version == "" || len(shaByAsset) == 0 {
		t.Fatalf("scripts/wasmtime-archive.pins yielded version %q and %d archives; the parse here no longer matches the file", version, len(shaByAsset))
	}
	return version, shaByAsset
}

// TestFormulaResourcesMatchTheWasmtimeArchivePins: the formula declares the official wasmtime c-api archives as a resource, and scripts/wasmtime-archive.sh
// (which the formula runs) checks the one it is handed against scripts/wasmtime-archive.pins. A formula whose url or sha256 drifted from the pins would still
// build, and fail at install on every user's machine with a digest mismatch, so the two must say the same thing about every platform: same release, same
// asset, same sha256, and no platform on either side that the other lacks.
func TestFormulaResourcesMatchTheWasmtimeArchivePins(t *testing.T) {
	version, pins := pinsAssets(t)
	src := formulaSource(t)
	i := strings.Index(src, `resource "wasmtime-c-api" do`)
	if i < 0 {
		t.Fatal(`the formula has no resource "wasmtime-c-api"; without it the build links the library the wasmtime-go module ships, which Go 1.27.4 and newer refuse (cleat#3701)`)
	}
	block := src[i:]
	if j := strings.Index(block, "\n  def install"); j >= 0 {
		block = block[:j]
	}
	urls := urlRe.FindAllStringSubmatch(block, -1)
	shas := sha256Re.FindAllStringSubmatch(block, -1)
	if len(urls) != len(shas) || len(urls) == 0 {
		t.Fatalf("the resource has %d url line(s) and %d sha256 line(s); each platform needs one of each", len(urls), len(shas))
	}
	got := map[string]string{}
	prefix := "https://github.com/bytecodealliance/wasmtime/releases/download/v" + version + "/"
	for k, u := range urls {
		if !strings.HasPrefix(u[1], prefix) {
			t.Errorf("resource url %q is not under %q: the formula and the pins name different releases", u[1], prefix)
			continue
		}
		got[strings.TrimPrefix(u[1], prefix)] = shas[k][1]
	}
	for asset, sha := range pins {
		if g, ok := got[asset]; !ok {
			t.Errorf("the pins list %s and the formula's resource does not", asset)
		} else if g != sha {
			t.Errorf("%s: the formula says sha256 %s, the pins say %s", asset, g, sha)
		}
	}
	for asset := range got {
		if _, ok := pins[asset]; !ok {
			t.Errorf("the formula's resource lists %s and the pins do not", asset)
		}
	}
}

// TestFormulaPreparesTheLibraryBeforeAnyGoCommand: go cannot load a package that imports the wasmtime-go module while the prepared directory the tarball's
// go.work points at is missing, with CGO on or off, so the prepare step has to come before the FIRST go command in install, and it has to be handed the
// pre-fetched archive (--cache) rather than reaching for the network. The tools it needs are declared as build dependencies.
func TestFormulaPreparesTheLibraryBeforeAnyGoCommand(t *testing.T) {
	src := formulaSource(t)
	i := strings.Index(src, "  def install")
	if i < 0 {
		t.Fatal("the formula has no install method")
	}
	body := src[i:]
	prep := strings.Index(body, `"scripts/wasmtime-archive.sh", "prepare"`)
	if prep < 0 {
		t.Fatal(`install never runs scripts/wasmtime-archive.sh prepare: the tarball's go.work replaces the wasmtime-go module with a directory only that script creates, so every go command below it fails with "reading .wasmtime/wasmtime-go/go.mod"`)
	}
	if first := strings.Index(body, `system "go"`); first < 0 || first < prep {
		t.Errorf(`a go command (offset %d) comes before the prepare step (offset %d)`, first, prep)
	}
	if line := body[prep:]; !strings.Contains(line[:strings.Index(line, "\n")], `"--cache"`) {
		t.Error("the prepare step is not given --cache: without the pre-fetched archive the script downloads it itself, which a Homebrew build should not")
	}
	// Found in review (cleat#4603): llvm's bin directory first on PATH puts its clang ahead of the superenv shim for the cgo build of the worker. The script
	// takes its objcopy from WASMTIME_ARCHIVE_OBJCOPY, so it is given for that one command instead.
	if strings.Contains(body, "prepend_path") {
		t.Error("install changes PATH (prepend_path): that puts llvm's clang ahead of Homebrew's compiler shim for the worker's cgo build; give the objcopy to the script with WASMTIME_ARCHIVE_OBJCOPY around the prepare command instead")
	}
	if !strings.Contains(body, `"WASMTIME_ARCHIVE_OBJCOPY"`) {
		t.Error("install never sets WASMTIME_ARCHIVE_OBJCOPY, so on macOS, which has no objcopy of its own, the prepare step has none to strip with")
	}
	for _, want := range []string{`depends_on "xz" => :build`, `depends_on "llvm" => :build`, `depends_on "binutils" => :build`} {
		if !strings.Contains(src, want) {
			t.Errorf("the formula does not declare %s, which scripts/wasmtime-archive.sh needs on that platform", want)
		}
	}
}

// cleat#4609. The brew-installed cleat has to carry the wasmtime library, or `cleat setup-wasmtime` exits 2 for every Homebrew user. That takes three things in
// the formula, in order: the library packed AFTER prepare and BEFORE the cleat build, the build tag on the cleat build only (not the worker, which links the
// library for real), and a test-block assertion that fails when the library is missing.
func TestFormulaEmbedsTheLibraryInCleat(t *testing.T) {
	src := formulaSource(t)
	i := strings.Index(src, "  def install")
	j := strings.Index(src, "  test do")
	if i < 0 || j < i {
		t.Fatal("the formula has no install method followed by a test block")
	}
	install, test := src[i:j], src[j:]
	prep := strings.Index(install, `"scripts/wasmtime-archive.sh", "prepare"`)
	embed := strings.Index(install, `"scripts/wasmtime-archive.sh", "embed"`)
	cleatBuild := strings.Index(install, `output: bin/"cleat"), "-tags", "cleat_embed_wasmtime"`)
	switch {
	case embed < 0:
		t.Error("install never packs the library (scripts/wasmtime-archive.sh embed): the tagged build below would fail to compile, or embed nothing")
	case prep < 0 || embed < prep:
		t.Errorf("embed (offset %d) does not come after prepare (offset %d): there is no prepared library to pack yet", embed, prep)
	}
	if cleatBuild < 0 {
		t.Error(`the cleat build does not pass "-tags", "cleat_embed_wasmtime": the installed cleat would carry no library and setup-wasmtime would exit 2`)
	} else if embed >= 0 && cleatBuild < embed {
		t.Errorf("the tagged cleat build (offset %d) comes before the pack step (offset %d): the embedded files would not exist yet", cleatBuild, embed)
	}
	for _, other := range []string{`output: bin/"cleat-worker")`, `output: bin/"cleat-gen")`} {
		k := strings.Index(install, other)
		if k >= 0 && strings.Contains(install[k:k+strings.Index(install[k:], "\n")], "cleat_embed_wasmtime") {
			t.Errorf("the tag is on the line building %s: only the cleat CLI embeds the library", other)
		}
	}
	// the embed step needs the same objcopy hook as prepare: it counts sections with the objdump that sits beside it
	if w := strings.Index(install, "with_env(objcopy_env) do"); w < 0 {
		t.Error("install has no with_env(objcopy_env) block")
	} else if end := strings.Index(install[w:], "\n    end\n"); end < 0 || !strings.Contains(install[w:w+end], `"embed"`) {
		t.Error("the embed step is outside the with_env(objcopy_env) block that gives the script llvm's objcopy on macOS")
	}
	// `setup-wasmtime --check` runs `go list -m` even for a project that has nothing to set up, so the test block needs go at TEST time, not only build time.
	if !strings.Contains(src, `depends_on "go" => [:build, :test]`) {
		t.Error(`go is not a :test dependency: brew test runs cleat setup-wasmtime --check, which calls go list -m, so a bottled install tested on a machine without go would fail`)
	}
	if !strings.Contains(test, `"#{bin}/cleat setup-wasmtime --check --dir #{testpath}"`) || !strings.Contains(test, `"nothing to set up"`) {
		t.Error("the test block does not run cleat setup-wasmtime --check and assert on 'nothing to set up': a cleat built without the library would pass brew test")
	}
}

// The install block must never call .fetch on a resource. Homebrew downloads and verifies resources BEFORE install runs; Resource#fetch takes a download lock under
// HOMEBREW_LOCKS, and the macOS install sandbox denies that directory for read and write, so the lock code's mkpath raises Errno::EEXIST and the install dies before
// its first build step. Found by the owner's macOS brew run of the 0.6.1 candidate; a Linux brew install has no such sandbox by default and passed, so nothing in CI
// could show it. cached_download is the same file with no lock. A test over the formula's text is the guard that exists here: it cannot show the sandbox behaviour.
func TestFormulaInstallNeverFetchesAResource(t *testing.T) {
	src := formulaSource(t)
	i := strings.Index(src, "  def install")
	j := strings.Index(src, "  test do")
	if i < 0 || j < i {
		t.Fatal("the formula has no install method followed by a test block")
	}
	var code []string
	for _, line := range strings.Split(src[i:j], "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue // comments may name .fetch to explain why it is absent
		}
		code = append(code, line)
	}
	body := strings.Join(code, "\n")
	if loc := regexp.MustCompile(`\.fetch\b`).FindStringIndex(body); loc != nil {
		t.Errorf("install calls .fetch (%q): Resource#fetch takes a lock under HOMEBREW_LOCKS, which the macOS install sandbox denies, so the install raises Errno::EEXIST; use .cached_download", strings.TrimSpace(body[loc[0]:min(len(body), loc[0]+40)]))
	}
	if !strings.Contains(body, `resource("wasmtime-c-api")`) || !strings.Contains(body, ".cached_download") {
		t.Error("install no longer reads the pre-fetched wasmtime archive with .cached_download: the check above would pass because the use is gone, not because it is safe")
	}
}

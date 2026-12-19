package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// cleat#4609, cleat#4928. `cleat setup-wasmtime` only checks since cleat#4928: it reports whether a project's go.work points
// at the library a release cleat carries, and a run without --check is refused. These tests run the command against a
// synthetic project and a synthetic "embedded" library, with the cache, HOME and the module under the test's own temp
// directory, and the real `go` for go.work. The end-to-end job, a fresh `cleat init` project whose `go test` passes with
// no setup and that the command leaves untouched, needs a release build and is scripts/e2e-setup-wasmtime.sh; what is
// pinned here is every decision the command makes on the way.

func swTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(files[n])), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(files[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// swLib builds an embeddedLib for the running platform with the given tar entries, and installs it for the test.
func swLib(t *testing.T, files map[string]string) *embeddedLib {
	t.Helper()
	plat := wasmtimePlatform()
	if plat == "" {
		t.Skipf("no wasmtime library exists for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	tb := swTarball(t, files)
	lib := files["build/"+plat+"/libwasmtime.a"]
	l := &embeddedLib{
		platform: plat,
		tarball:  tb,
		manifest: "release 9.9.9\nplatform " + plat + "\nlibrary_sha256 " + sha256Hex([]byte(lib)) + "\ntarball_sha256 " + sha256Hex(tb) + "\n",
	}
	old := embeddedWasmtime
	embeddedWasmtime = l
	t.Cleanup(func() { embeddedWasmtime = old })
	return l
}

// swProject makes a project whose go.mod requires the wasmtime-go module this cleat carries, resolved by a replace to a
// synthetic module directory, so `go list -m` finds a Dir without a network or a module cache.
func swProject(t *testing.T) (proj, mod string) {
	t.Helper()
	return swProjectFor(t, wasmtimeGoModule, "v51.0.0")
}

// swProjectFor makes a project on the given wasmtime-go module path and version, resolved by a replace to a synthetic
// module directory. The module path's major is the caller's so a test can put the project on another major.
func swProjectFor(t *testing.T, modPath, modVer string) (proj, mod string) {
	t.Helper()
	// Not t.TempDir: go leaves a read-only module cache here, and on macOS the removal of a tree can race with the system adding
	// metadata files, which makes t.TempDir's own cleanup fail ("directory not empty") one run in three. A test of this command
	// must not fail on how its scratch directory is removed, so the removal is best-effort.
	root, err := os.MkdirTemp("", "setup-wasmtime-test-")
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	for _, d := range []string{home, filepath.Join(root, "proj"), filepath.Join(root, "mod", "build", "include", "wasmtime")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// go makes the module cache read-only, and t.TempDir cannot remove a read-only tree.
	t.Cleanup(func() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		_ = os.RemoveAll(root)
	})
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPATH", filepath.Join(root, "gopath"))
	os.Unsetenv("GOWORK")
	mod = filepath.Join(root, "mod")
	proj = filepath.Join(root, "proj")
	w := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w(filepath.Join(mod, "go.mod"), "module "+modPath+"\n\ngo 1.21\n")
	w(filepath.Join(mod, "ffi.go"), "package wasmtime\n")
	w(filepath.Join(mod, "ffi_test.go"), "package wasmtime\n")
	w(filepath.Join(mod, "build", "include", "empty.go"), "package include\n")
	w(filepath.Join(mod, "build", "include", "wasmtime.h"), "#define WASMTIME_VERSION \"OLD\"\n")
	w(filepath.Join(mod, "build", "include", "wasmtime", "old-only.h"), "/* old */\n")
	w(filepath.Join(mod, "build", "include", "wasm.hh"), "// c++\n")
	w(filepath.Join(mod, "build", wasmtimePlatform()+"x"), "") // a non-library path that must still be copied
	os.Remove(filepath.Join(mod, "build", wasmtimePlatform()+"x"))
	if err := os.MkdirAll(filepath.Join(mod, "build", wasmtimePlatform()), 0o755); err != nil {
		t.Fatal(err)
	}
	w(filepath.Join(mod, "build", wasmtimePlatform(), "empty.go"), "package x\n")
	w(filepath.Join(mod, "build", wasmtimePlatform(), "libwasmtime.a"), "UNSTRIPPED OLD LIBRARY")
	w(filepath.Join(proj, "go.mod"), "module example.com/p\n\ngo 1.21\n\nrequire "+modPath+" "+modVer+"\n\nreplace "+modPath+" => "+mod+"\n")
	return proj, mod
}

func swFiles() map[string]string {
	p := wasmtimePlatform()
	return map[string]string{
		"build/" + p + "/libwasmtime.a": "STRIPPED NEW LIBRARY",
		"build/include/wasmtime.h":      "#define WASMTIME_VERSION \"9.9.9\"\n",
		"build/include/wasmtime/x.h":    "/* nested */\n",
	}
}

func swRun(args ...string) (int, string, string) {
	var o, e bytes.Buffer
	rc := runSetupWasmtime(args, &o, &e)
	return rc, o.String(), e.String()
}

func swDest(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cache, "cleat", "wasmtime", "9.9.9", wasmtimePlatform(), "v51.0.0", "wasmtime-go")
}

func swRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// swCleatCache is the per-user cache directory the command used to write to, as the test's HOME and XDG_CACHE_HOME set it.
func swCleatCache(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cache, "cleat")
}

// swListing is every path under root, sorted, with each file's bytes: what "the project is unchanged" means.
func swListing(t *testing.T, root string) string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			out = append(out, rel+"/")
			return nil
		}
		out = append(out, rel+" "+sha256Hex([]byte(swRead(t, p))))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func TestSetupWasmtimeInADevBuildExitsTwoAndWritesNothing(t *testing.T) {
	proj, _ := swProject(t)
	old := embeddedWasmtime
	embeddedWasmtime = nil
	t.Cleanup(func() { embeddedWasmtime = old })

	rc, _, stderr := swRun("--dir", proj, "--check")
	if rc != 2 || !strings.Contains(stderr, "built without the wasmtime library") || !strings.Contains(stderr, "UNMEASURED") {
		t.Errorf("--check: rc=%d stderr=%q, want exit 2 with the dev-build message", rc, stderr)
	}
	if strings.Contains(stderr, "go1.27.3") {
		t.Errorf("the dev-build message still advises the old toolchain: %q", stderr)
	}
	// A bare run is refused before the library is looked at, so a dev build says the same thing a release build does.
	rc, _, stderr = swRun("--dir", proj)
	if rc != 2 || !strings.Contains(stderr, "--check") || !strings.Contains(stderr, "no longer writes") {
		t.Errorf("a bare run: rc=%d stderr=%q, want exit 2 naming --check", rc, stderr)
	}
	if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
		t.Error("a dev build wrote a go.work")
	}
}

// cleat#4928. The command used to write a go.work, a .gitignore and a library into the user's cache on a bare run. It
// must now change nothing, in a project that depends on wasmtime-go, which is the case the old write path acted on.
func TestSetupWasmtimeBareRunDoesNotModifyAProjectThatUsesWasmtime(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if err := os.WriteFile(filepath.Join(proj, "go.sum"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	mod0, sum0, listing0 := swRead(t, filepath.Join(proj, "go.mod")), swRead(t, filepath.Join(proj, "go.sum")), swListing(t, proj)
	for _, args := range [][]string{{"--dir", proj}, {"--dir", proj, "--force"}} {
		rc, stdout, stderr := swRun(args...)
		if rc != 2 {
			t.Errorf("%v: rc=%d stdout=%q stderr=%q, want exit 2 (a bare run is refused)", args, rc, stdout, stderr)
		}
		if len(args) == 2 && (!strings.Contains(stderr, "--check") || !strings.Contains(stderr, "no longer writes")) {
			t.Errorf("%v: stderr=%q, want the refusal to name --check and say it no longer writes", args, stderr)
		}
		if swRead(t, filepath.Join(proj, "go.mod")) != mod0 || swRead(t, filepath.Join(proj, "go.sum")) != sum0 {
			t.Errorf("%v: go.mod or go.sum changed", args)
		}
		if got := swListing(t, proj); got != listing0 {
			t.Errorf("%v: the project changed:\nbefore:\n%s\nafter:\n%s", args, listing0, got)
		}
		for _, n := range []string{"go.work", ".gitignore"} {
			if _, err := os.Stat(filepath.Join(proj, n)); err == nil {
				t.Errorf("%v: wrote %s", args, n)
			}
		}
		if _, err := os.Stat(swCleatCache(t)); err == nil {
			t.Errorf("%v: wrote into the per-user cache %s", args, swCleatCache(t))
		}
	}
}

// The ok: branch is reached only by a project an earlier cleat set up, and nothing writes that state now, so the test
// builds it by hand: the stamp and library the old write path made, and the go.work replace that pointed at them.
func TestSetupWasmtimeCheckSaysOkForAProjectAnEarlierCleatSetUp(t *testing.T) {
	lib := swLib(t, swFiles())
	proj, _ := swProject(t)
	plat := wasmtimePlatform()
	dest := swDest(t)
	libPath := filepath.Join(dest, "build", plat, "libwasmtime.a")
	if err := os.MkdirAll(filepath.Dir(libPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libPath, []byte("STRIPPED NEW LIBRARY"), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := stampFor(parseWasmtimeManifest(lib.manifest), "v51.0.0") + "\n"
	if err := os.WriteFile(filepath.Join(dest, preparedStampName), []byte(stamp), 0o644); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(proj, "go.work")
	writeWork := func(replaceDir string) {
		t.Helper()
		if err := os.WriteFile(work, []byte("go 1.21\n\nuse .\n\nreplace "+wasmtimeGoModule+" => "+replaceDir+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeWork(dest)
	work0 := swRead(t, work)

	rc, stdout, stderr := swRun("--dir", proj, "--check")
	if rc != 0 || !strings.HasPrefix(stdout, "ok:") {
		t.Fatalf("a set-up project: rc=%d stdout=%q stderr=%q, want exit 0 and ok:", rc, stdout, stderr)
	}

	if err := os.WriteFile(libPath, []byte("TAMPERED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, stdout, _ := swRun("--dir", proj, "--check"); rc != 1 || strings.HasPrefix(stdout, "ok:") {
		t.Errorf("a changed library: rc=%d stdout=%q, want exit 1", rc, stdout)
	}
	if err := os.WriteFile(libPath, []byte("STRIPPED NEW LIBRARY"), 0o644); err != nil {
		t.Fatal(err)
	}

	other := filepath.Join(filepath.Dir(dest), "elsewhere")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	writeWork(other)
	work1 := swRead(t, work)
	if rc, stdout, _ := swRun("--dir", proj, "--check"); rc != 1 || strings.HasPrefix(stdout, "ok:") {
		t.Errorf("a replace pointing elsewhere: rc=%d stdout=%q, want exit 1", rc, stdout)
	}
	if swRead(t, work) != work1 || work0 == work1 {
		t.Error("--check changed go.work (or the test did not change the replace)")
	}
}

// A project that uses wasmtime-go and does not link the library this cleat carries is exit 1, and the message no
// longer tells the reader to run the command that used to write it.
func TestSetupWasmtimeCheckExitsOneForAProjectThatDoesNotLinkTheLibrary(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	rc, stdout, stderr := swRun("--dir", proj, "--check")
	if rc != 1 || !strings.Contains(stdout, "not set up") {
		t.Fatalf("rc=%d stdout=%q stderr=%q, want exit 1 and 'not set up'", rc, stdout, stderr)
	}
	if strings.Contains(stdout, "run `cleat setup-wasmtime`") || strings.Contains(stdout, "go1.27.3") {
		t.Errorf("--check still gives the old instruction: %q", stdout)
	}
	if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
		t.Error("--check wrote go.work")
	}
}

func TestSetupWasmtimeRefusesWhatItCannotTrust(t *testing.T) {
	cases := []struct {
		name   string
		break_ func(l *embeddedLib)
		want   string
	}{
		{"a damaged tarball", func(l *embeddedLib) {
			l.tarball = append([]byte(nil), l.tarball...)
			l.tarball[len(l.tarball)/2] ^= 0xff
		}, "this binary is damaged"},
		{"a manifest for another platform", func(l *embeddedLib) {
			l.manifest = strings.Replace(l.manifest, "platform "+l.platform, "platform nowhere", 1)
		}, "does not describe this platform"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := swLib(t, swFiles())
			proj, _ := swProject(t)
			c.break_(l)
			rc, _, stderr := swRun("--dir", proj, "--check")
			if rc != 2 || !strings.Contains(stderr, c.want) {
				t.Errorf("rc=%d stderr=%q, want exit 2 mentioning %q", rc, stderr, c.want)
			}
			if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
				t.Error("a refused run wrote go.work")
			}
			if _, err := os.Stat(swDest(t)); err == nil {
				t.Error("a refused run wrote the prepared directory")
			}
		})
	}
}

func TestSetupWasmtimeNeedsAProjectAndRejectsArguments(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if rc, _, e := swRun("--dir", t.TempDir(), "--check"); rc != 2 || !strings.Contains(e, "no go.mod") {
		t.Errorf("no go.mod: rc=%d %q, want exit 2", rc, e)
	}
	if rc, _, e := swRun("--dir", proj, "--check", "surplus"); rc != 2 || !strings.Contains(e, "takes no arguments") {
		t.Errorf("a positional argument: rc=%d %q, want exit 2", rc, e)
	}
}

// --force went with the write path; the flag package refuses a flag it does not know, with exit 2.
func TestSetupWasmtimeNoLongerKnowsForce(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	rc, _, stderr := swRun("--dir", proj, "--check", "--force")
	if rc != 2 || !strings.Contains(stderr, "force") {
		t.Errorf("rc=%d stderr=%q, want exit 2 naming the unknown flag", rc, stderr)
	}
}

// GOWORK=off hides go.work, the file the check reads, so it cannot be answered. t.Setenv comes AFTER swProject, which
// unsets GOWORK.
func TestSetupWasmtimeCheckRefusesGOWORKOff(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	t.Setenv("GOWORK", "off")
	rc, _, stderr := swRun("--dir", proj, "--check")
	if rc != 2 || !strings.Contains(stderr, "GOWORK=off") || !strings.Contains(stderr, "this check reads") {
		t.Errorf("rc=%d stderr=%q, want exit 2 naming GOWORK=off and the file this check reads", rc, stderr)
	}
}

// Found in review of #4620: every error of `go list -m` was read as "this project does not depend on the module", so a
// broken go.mod and a go line newer than the toolchain both exited 0 with "nothing to set up".
func TestSetupWasmtimeDoesNotReadABrokenProjectAsHavingNothingToDo(t *testing.T) {
	swLib(t, swFiles())
	for name, gomod := range map[string]string{
		"an unterminated require":            "module example.com/p\n\ngo 1.21\n\nrequire (\n\t" + wasmtimeGoModule + " v51.0.0\n",
		"a go line newer than the toolchain": "module example.com/p\n\ngo 1.99\n\nrequire " + wasmtimeGoModule + " v51.0.0\n",
	} {
		proj, _ := swProject(t)
		if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte(gomod), 0o644); err != nil {
			t.Fatal(err)
		}
		rc, stdout, stderr := swRun("--dir", proj, "--check")
		if rc != 2 || strings.Contains(stdout, "nothing to set up") || !strings.Contains(stderr, "UNMEASURED") || !strings.Contains(stderr, "go could not read") {
			t.Errorf("%s: rc=%d stdout=%q stderr=%q, want exit 2 with go's own message", name, rc, stdout, stderr)
		}
	}
}

func TestSetupWasmtimeSaysNothingToDoOnlyForAProjectWithoutTheDependency(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte("module example.com/p\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, stdout, stderr := swRun("--dir", proj, "--check")
	if rc != 0 || !strings.Contains(stdout, "nothing to set up") {
		t.Errorf("rc=%d stdout=%q stderr=%q, want exit 0 and 'nothing to set up'", rc, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
		t.Error("wrote go.work for a project that does not use the module")
	}
}

// cleat#4384. A project whose graph selects a different wasmtime-go major (the published SDK still resolves to /v48)
// does link wasmtime-go. Asking go only about the carried /v51 path makes go say "not a known dependency", which must
// not read as "nothing to set up": the check reports the project as not set up.
func TestSetupWasmtimeCheckExitsOneForAProjectOnADifferentWasmtimeMajor(t *testing.T) {
	swLib(t, swFiles())
	const otherMajor = "github.com/bytecodealliance/wasmtime-go/v48"
	proj, _ := swProjectFor(t, otherMajor, "v48.0.0")
	rc, stdout, stderr := swRun("--dir", proj, "--check")
	if rc != 1 || !strings.Contains(stdout, "not set up") || strings.Contains(stdout, "nothing to set up") {
		t.Fatalf("rc=%d stdout=%q stderr=%q, want exit 1 and 'not set up'", rc, stdout, stderr)
	}
	if !strings.Contains(stdout, otherMajor) || !strings.Contains(stdout, wasmtimeGoModule) {
		t.Errorf("stdout=%q, want it to name both the module the project depends on and the one this cleat carries", stdout)
	}
	if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
		t.Error("--check wrote go.work for a project on another major")
	}
}

func TestSetupWasmtimeCheckLeavesGoModAndGoSumAlone(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if err := os.WriteFile(filepath.Join(proj, "go.sum"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	mod0, sum0 := swRead(t, filepath.Join(proj, "go.mod")), swRead(t, filepath.Join(proj, "go.sum"))
	swRun("--dir", proj, "--check")
	if swRead(t, filepath.Join(proj, "go.mod")) != mod0 || swRead(t, filepath.Join(proj, "go.sum")) != sum0 {
		t.Error("--check rewrote go.mod or go.sum")
	}
}

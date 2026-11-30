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

// cleat#4609. `cleat setup-wasmtime` writes the library a release cleat carries into a per-user cache and points the
// project's go.work at it. These tests run the command against a synthetic project and a synthetic "embedded"
// library, with the cache, HOME and the module under the test's own temp directory, and the real `go` for go.work.
// The end-to-end case that matters, a fresh `cleat init` project that fails `go test` on Go 1.27.4 and passes after,
// needs a release build and is its own CI job (cleat#4609, part 4); what is pinned here is every decision the command
// makes on the way.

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

// swProject makes a project whose go.mod requires the wasmtime-go module, resolved by a replace to a synthetic module
// directory, so `go list -m` finds a Dir without a network or a module cache.
func swProject(t *testing.T) (proj, mod string) {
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
	w(filepath.Join(mod, "go.mod"), "module "+wasmtimeGoModule+"\n\ngo 1.21\n")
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
	w(filepath.Join(proj, "go.mod"), "module example.com/p\n\ngo 1.21\n\nrequire "+wasmtimeGoModule+" v48.0.0\n\nreplace "+wasmtimeGoModule+" => "+mod+"\n")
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
	return filepath.Join(cache, "cleat", "wasmtime", "9.9.9", wasmtimePlatform(), "v48.0.0", "wasmtime-go")
}

func swRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetupWasmtimeInADevBuildExitsTwoAndWritesNothing(t *testing.T) {
	proj, _ := swProject(t)
	old := embeddedWasmtime
	embeddedWasmtime = nil
	t.Cleanup(func() { embeddedWasmtime = old })
	for _, args := range [][]string{{"--dir", proj}, {"--dir", proj, "--check"}} {
		rc, _, stderr := swRun(args...)
		if rc != 2 || !strings.Contains(stderr, "built without the wasmtime library") || !strings.Contains(stderr, "UNMEASURED") {
			t.Errorf("args %v: rc=%d stderr=%q, want exit 2 with the dev-build message", args, rc, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
		t.Error("a dev build wrote a go.work")
	}
}

func TestSetupWasmtimeWritesTheLibraryAndPointsGoWorkAtIt(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	plat := wasmtimePlatform()
	dest := swDest(t)

	rc, _, stderr := swRun("--dir", proj, "--check")
	if rc != 1 {
		t.Fatalf("--check before setup: rc=%d (%s), want 1 (not set up)", rc, stderr)
	}
	rc, stdout, stderr := swRun("--dir", proj)
	if rc != 0 {
		t.Fatalf("setup: rc=%d\nstdout: %s\nstderr: %s", rc, stdout, stderr)
	}
	if got := swRead(t, filepath.Join(dest, "build", plat, "libwasmtime.a")); got != "STRIPPED NEW LIBRARY" {
		t.Errorf("the library is %q, want the embedded one (the module's own must not survive)", got)
	}
	if got := swRead(t, filepath.Join(dest, "build", "include", "wasmtime.h")); !strings.Contains(got, "9.9.9") {
		t.Errorf("wasmtime.h is %q, want the release's header", got)
	}
	for _, gone := range []string{"ffi_test.go", filepath.Join("build", "include", "wasmtime", "old-only.h")} {
		if _, err := os.Stat(filepath.Join(dest, gone)); err == nil {
			t.Errorf("%s was copied into the prepared directory", gone)
		}
	}
	for _, kept := range []string{"ffi.go", "go.mod", filepath.Join("build", "include", "wasm.hh"), filepath.Join("build", plat, "empty.go"), filepath.Join("build", "include", "wasmtime", "x.h")} {
		if _, err := os.Stat(filepath.Join(dest, kept)); err != nil {
			t.Errorf("%s is missing from the prepared directory: %v", kept, err)
		}
	}
	work := swRead(t, filepath.Join(proj, "go.work"))
	if !strings.Contains(work, "replace "+wasmtimeGoModule+" => "+dest) {
		t.Errorf("go.work does not replace the module with %s:\n%s", dest, work)
	}
	gi := swRead(t, filepath.Join(proj, ".gitignore"))
	if !strings.Contains(gi, "go.work\n") || !strings.Contains(gi, "go.work.sum\n") {
		t.Errorf(".gitignore does not list go.work and go.work.sum:\n%s", gi)
	}
	if rc, _, e := swRun("--dir", proj, "--check"); rc != 0 {
		t.Errorf("--check after setup: rc=%d (%s), want 0", rc, e)
	}
	if got := swRead(t, filepath.Join(proj, "go.mod")); strings.Contains(got, dest) {
		t.Error("go.mod names the machine-local directory: only go.work may")
	}
}

func TestSetupWasmtimeIsIdempotent(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	dest := swDest(t)
	if rc, _, e := swRun("--dir", proj); rc != 0 {
		t.Fatalf("first run rc=%d %s", rc, e)
	}
	work1, st1 := swRead(t, filepath.Join(proj, "go.work")), swRead(t, filepath.Join(dest, preparedStampName))
	fi1, _ := os.Stat(filepath.Join(dest, "build", wasmtimePlatform(), "libwasmtime.a"))
	rc, stdout, e := swRun("--dir", proj)
	if rc != 0 {
		t.Fatalf("second run rc=%d %s", rc, e)
	}
	if strings.Contains(stdout, "wrote wasmtime") {
		t.Errorf("the second run wrote the library again:\n%s", stdout)
	}
	fi2, _ := os.Stat(filepath.Join(dest, "build", wasmtimePlatform(), "libwasmtime.a"))
	if swRead(t, filepath.Join(proj, "go.work")) != work1 || swRead(t, filepath.Join(dest, preparedStampName)) != st1 || !fi1.ModTime().Equal(fi2.ModTime()) {
		t.Error("the second run changed go.work, the stamp or the library")
	}
}

func TestSetupWasmtimeRewritesAPreparedDirectoryWhoseLibraryChanged(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	dest := swDest(t)
	if rc, _, e := swRun("--dir", proj); rc != 0 {
		t.Fatalf("setup rc=%d %s", rc, e)
	}
	lib := filepath.Join(dest, "build", wasmtimePlatform(), "libwasmtime.a")
	if err := os.WriteFile(lib, []byte("TAMPERED"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, _, _ := swRun("--dir", proj, "--check"); rc != 1 {
		t.Errorf("--check on a prepared directory with a changed library: rc=%d, want 1", rc)
	}
	if rc, _, e := swRun("--dir", proj); rc != 0 || swRead(t, lib) != "STRIPPED NEW LIBRARY" {
		t.Errorf("setup did not restore the library: rc=%d %s, library %q", rc, e, swRead(t, lib))
	}
}

func TestSetupWasmtimeRefusesADifferentReplaceUnlessForced(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	other := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "go.work"), []byte("go 1.21\n\nuse .\n\nreplace "+wasmtimeGoModule+" => "+other+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rc, _, stderr := swRun("--dir", proj)
	if rc != 2 || !strings.Contains(stderr, "already replaces") || !strings.Contains(stderr, "--force") {
		t.Fatalf("rc=%d stderr=%q, want exit 2 naming --force", rc, stderr)
	}
	if got := swRead(t, filepath.Join(proj, "go.work")); !strings.Contains(got, other) {
		t.Errorf("a refused run changed go.work:\n%s", got)
	}
	if rc, _, e := swRun("--dir", proj, "--force"); rc != 0 {
		t.Fatalf("--force rc=%d %s", rc, e)
	}
	if got := swRead(t, filepath.Join(proj, "go.work")); !strings.Contains(got, swDest(t)) || strings.Contains(got, other) {
		t.Errorf("--force did not replace the directive:\n%s", got)
	}
}

func TestSetupWasmtimeRefusesWhatItCannotTrust(t *testing.T) {
	cases := []struct {
		name   string
		mod    func(p string, l *embeddedLib) map[string]string
		break_ func(l *embeddedLib)
		want   string
	}{
		{"a damaged tarball", nil, func(l *embeddedLib) {
			l.tarball = append([]byte(nil), l.tarball...)
			l.tarball[len(l.tarball)/2] ^= 0xff
		}, "this binary is damaged"},
		{"a manifest for another platform", nil, func(l *embeddedLib) {
			l.manifest = strings.Replace(l.manifest, "platform "+l.platform, "platform nowhere", 1)
		}, "does not describe this platform"},
		{"a library whose digest is not the manifest's", nil, func(l *embeddedLib) {
			l.manifest = strings.Replace(l.manifest, "library_sha256 "+sha256Hex([]byte("STRIPPED NEW LIBRARY")), "library_sha256 "+strings.Repeat("0", 64), 1)
			l.manifest = strings.Replace(l.manifest, "tarball_sha256 "+sha256Hex(l.tarball), "tarball_sha256 "+sha256Hex(l.tarball), 1)
		}, "the embedded library's sha256 is"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := swLib(t, swFiles())
			proj, _ := swProject(t)
			c.break_(l)
			rc, _, stderr := swRun("--dir", proj)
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

func TestSetupWasmtimeRefusesATarballEntryOutsideBuild(t *testing.T) {
	p := wasmtimePlatform()
	// "._name" is the macOS AppleDouble entry that wrote build/<platform>/._libwasmtime.a into a project and broke its link.
	for _, bad := range []string{"../escape", "/abs", "other/file", "build/../../escape", "build/" + p + "/._libwasmtime.a", "build/include/._wasmtime.h", "build/" + p + "/extra.a", "build/include/notes.txt", "build/go.mod"} {
		files := swFiles()
		files[bad] = "x"
		swLib(t, files)
		proj, _ := swProject(t)
		rc, _, stderr := swRun("--dir", proj)
		if rc != 2 || !strings.Contains(stderr, "holds an entry it should not") {
			t.Errorf("entry %q: rc=%d stderr=%q, want exit 2", bad, rc, stderr)
		}
	}
}

func TestSetupWasmtimeEditsAnExistingGoWorkAndKeepsItsOtherLines(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if err := os.WriteFile(filepath.Join(proj, "go.work"), []byte("go 1.21\n\nuse .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, _, e := swRun("--dir", proj); rc != 0 {
		t.Fatalf("rc=%d %s", rc, e)
	}
	got := swRead(t, filepath.Join(proj, "go.work"))
	if !strings.Contains(got, "use .") || !strings.Contains(got, "replace "+wasmtimeGoModule) {
		t.Errorf("go.work lost a line or missed the replace:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(proj, ".gitignore")); err == nil {
		t.Error("an existing go.work was edited, so .gitignore (about a go.work this command created) should not have been touched")
	}
}

func TestSetupWasmtimeNeedsAProjectAndRejectsArguments(t *testing.T) {
	swLib(t, swFiles())
	proj, _ := swProject(t)
	if rc, _, e := swRun("--dir", t.TempDir()); rc != 2 || !strings.Contains(e, "no go.mod") {
		t.Errorf("no go.mod: rc=%d %q, want exit 2", rc, e)
	}
	if rc, _, e := swRun("--dir", proj, "surplus"); rc != 2 || !strings.Contains(e, "takes no arguments") {
		t.Errorf("a positional argument: rc=%d %q, want exit 2", rc, e)
	}
}

// Found in review of #4620: every error of `go list -m` was read as "this project does not depend on the module", so a
// broken go.mod and a go line newer than the toolchain both exited 0 with "nothing to set up", under --check too.
func TestSetupWasmtimeDoesNotReadABrokenProjectAsHavingNothingToDo(t *testing.T) {
	swLib(t, swFiles())
	for name, gomod := range map[string]string{
		"an unterminated require":            "module example.com/p\n\ngo 1.21\n\nrequire (\n\t" + wasmtimeGoModule + " v48.0.0\n",
		"a go line newer than the toolchain": "module example.com/p\n\ngo 1.99\n\nrequire " + wasmtimeGoModule + " v48.0.0\n",
	} {
		for _, args := range [][]string{{}, {"--check"}} {
			proj, _ := swProject(t)
			if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte(gomod), 0o644); err != nil {
				t.Fatal(err)
			}
			rc, stdout, stderr := swRun(append([]string{"--dir", proj}, args...)...)
			if rc != 2 || strings.Contains(stdout, "nothing to set up") || !strings.Contains(stderr, "UNMEASURED") || !strings.Contains(stderr, "go could not read") {
				t.Errorf("%s %v: rc=%d stdout=%q stderr=%q, want exit 2 with go's own message", name, args, rc, stdout, stderr)
			}
		}
	}
}

func TestSetupWasmtimeSaysNothingToDoOnlyForAProjectWithoutTheDependency(t *testing.T) {
	swLib(t, swFiles())
	for _, args := range [][]string{{}, {"--check"}} {
		proj, _ := swProject(t)
		if err := os.WriteFile(filepath.Join(proj, "go.mod"), []byte("module example.com/p\n\ngo 1.21\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rc, stdout, stderr := swRun(append([]string{"--dir", proj}, args...)...)
		if rc != 0 || !strings.Contains(stdout, "nothing to set up") {
			t.Errorf("%v: rc=%d stdout=%q stderr=%q, want exit 0 and 'nothing to set up'", args, rc, stdout, stderr)
		}
		if _, err := os.Stat(filepath.Join(proj, "go.work")); err == nil {
			t.Errorf("%v: wrote go.work for a project that does not use the module", args)
		}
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

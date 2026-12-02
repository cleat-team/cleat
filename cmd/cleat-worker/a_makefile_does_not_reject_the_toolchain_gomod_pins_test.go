package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#3787 added a refusal to `make tools-go` (and so `make setup`) for Go 1.27.4 and newer, because that Go's cgo refused the libwasmtime.a that wasmtime-go
// ships and `make setup` used to print "[OK]" and let the next step fail with a linker message. cleat#3701 removed the cause for a checkout: the library a
// checkout links is now the official release with its LLVM sections stripped (scripts/wasmtime-archive.sh), which Go 1.27.4 accepts, and go.mod's toolchain
// moved to go1.27.4. The refusal was removed with it, because left in place it would refuse the Go this repository pins.
//
// This test is what keeps it removed: it runs the Makefile's own tools-go against a stand-in `go` and asserts that every Go this repository builds with, and the
// ones after it, is accepted with [OK] and exit 0. Every other branch of tools-go ([OLD], [MISSING]) also exits 0, so "it printed something" proves nothing and
// the [OK] text is what is asserted. A version that is too old is the known-positive for the other answer, so the assertion can tell the two apart.
func TestMakeSetupAcceptsTheGoTheRepositoryBuildsWith(t *testing.T) {
	// Not a skip: make is the tool the quick-start tells every reader to run, so a machine running this repository's tests without it is a broken machine, and a
	// skip here would be a green that checked nothing.
	if _, err := exec.LookPath("make"); err != nil {
		t.Fatalf("make is not on PATH: %v", err)
	}
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	run := func(goVersion string) (int, string) {
		dir := t.TempDir()
		stub := "#!/bin/sh\necho \"go version " + goVersion + " linux/amd64\"\n"
		if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("make", "-C", root, "tools-go")
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if err == nil {
			return 0, out.String()
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), out.String()
		}
		t.Fatal(err)
		return -1, ""
	}

	for _, v := range []string{"go1.27.3", "go1.27.4", "go1.27.10", "go1.28.0"} {
		code, out := run(v)
		if code != 0 || !strings.Contains(out, "[OK]") || strings.Contains(out, "BROKEN") {
			t.Errorf("%s: make tools-go exited %d; want 0 and [OK], and no [BROKEN]:\n%s", v, code, out)
		}
	}
	// The known-positive for "the output can say something other than [OK]": a Go older than the floor is reported, so a stand-in that always printed [OK] fails here.
	if code, out := run("go1.26.5"); code != 0 || !strings.Contains(out, "[OLD]") || strings.Contains(out, "[OK]") {
		t.Errorf("go1.26.5: want exit 0 and [OLD], got exit %d:\n%s", code, out)
	}
}

package main

// `cleat setup-wasmtime --check` (cleat#4609, check-only since cleat#4928).
//
// This command used to write a library. Go 1.27.4's linker rejected the libwasmtime.a the wasmtime-go module ships, so a
// project that imports cleat/cleattest or wasmtest could not `go test` there (wasmtime-go#299). The command took the
// already-stripped official library that a RELEASE cleat carries inside it, wrote a copy of the wasmtime-go module with
// that library into a per-user cache, and pointed the project's go.work at it.
//
// Go 1.27.4 was the last toolchain that needed that. Go 1.27.5 links the library the module ships (cleat#4926), and 1.27.4
// and earlier are out of support, so the write path was removed (cleat#4928). What remains is --check: it reports whether
// a project's go.work points at the library this release cleat carries, which is still what a project an earlier cleat set
// up has, and it is what the Homebrew formula's test and scripts/verify-release-cleat.sh run.
//
// A cleat built without the library (a checkout build, or `go install pkg@version`) has nothing to compare against and
// says so with exit 2.
//
// Exit status of the check: 0 the project links the library this cleat carries, or does not depend on wasmtime-go;
// 1 "this project does not link it"; 2 could not establish. 1 says "look at the project", 2 says "the check itself could
// not run, the project may be fine". A run without --check is refused with exit 2 as a usage error (the command no longer
// has a default action); that 2 is not the check's "could not establish", because no check ran.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// wasmtimeGoModuleBase is the module path without a major-version suffix. wasmtime-go puts its major in the path, and a
// project's graph can hold any major (the published SDK still resolves to v48). The check discovers which one the
// project selects rather than asking only about the one this cleat carries.
const wasmtimeGoModuleBase = "github.com/bytecodealliance/wasmtime-go"

// wasmtimeGoModule is the Go module whose bundled library was refused by Go 1.27.4. The major is part of the path, and
// the pinned release (scripts/wasmtime-archive.pins) is built for this one.
const wasmtimeGoModule = wasmtimeGoModuleBase + "/v51"

// embeddedLib is what a release cleat carries for its own platform: a gzipped tar holding build/<platform>/libwasmtime.a
// and build/include/**/*.h, and the manifest scripts/wasmtime-archive.sh embed wrote beside it.
type embeddedLib struct {
	platform string
	tarball  []byte
	manifest string
}

// embeddedWasmtime is nil in a build without the tag cleat_embed_wasmtime. The per-platform files set it.
var embeddedWasmtime *embeddedLib

// wasmtimePlatform names the running platform the way wasmtime-go does, or "" if wasmtime has no library for it.
func wasmtimePlatform() string {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "linux-x86_64"
	case "linux/arm64":
		return "linux-aarch64"
	case "darwin/arm64":
		return "macos-aarch64"
	case "darwin/amd64":
		return "macos-x86_64"
	}
	return ""
}

func parseWasmtimeManifest(s string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// setupUnmeasured reports a failure of the check, exit 2, and says it is not a finding about the project.
func setupUnmeasured(stderr io.Writer, format string, a ...any) int {
	fmt.Fprintf(stderr, "UNMEASURED: "+format+"\n  This is a failure of the check, not a finding about the project.\n", a...)
	return 2
}

// setupNoLongerWrites is what a bare `cleat setup-wasmtime` prints: the write path was retired (cleat#4928).
const setupNoLongerWrites = "cleat setup-wasmtime no longer writes anything: on Go 1.27.5 or newer `go test` links wasmtime with no setup.\n" +
	"  Go 1.27.4 was the last toolchain that needed the write; it and earlier releases are out of support.\n" +
	"  To verify a project, run `cleat setup-wasmtime --check` (add --dir <project> for another directory).\n"

// runSetupWasmtime is the command. It returns the exit status and never calls os.Exit, so a test can run it.
func runSetupWasmtime(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup-wasmtime", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "the project directory (the one holding go.mod)")
	check := fs.Bool("check", false, "exit 0 if the project links the library this cleat carries or does not use wasmtime-go, 1 if not, 2 if the check cannot run (required: the command only checks)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return setupUnmeasured(stderr, "setup-wasmtime takes no arguments, only flags (got %q); see cleat setup-wasmtime -h", fs.Arg(0))
	}
	if !*check {
		fmt.Fprint(stderr, setupNoLongerWrites)
		return 2
	}

	lib := embeddedWasmtime
	if lib == nil {
		return setupUnmeasured(stderr, "this cleat was built without the wasmtime library (release builds carry it).\n"+
			"  In a cleat checkout run `make wasmtime-archive`; otherwise install a release of cleat. On Go 1.27.5 or newer a project needs no setup, so this check is optional.")
	}
	plat := wasmtimePlatform()
	mf := parseWasmtimeManifest(lib.manifest)
	if plat == "" || lib.platform != plat || mf["platform"] != plat || mf["release"] == "" || mf["library_sha256"] == "" || mf["tarball_sha256"] == "" {
		return setupUnmeasured(stderr, "the library embedded in this cleat does not describe this platform (running %s/%s, embedded %q, manifest %q)", runtime.GOOS, runtime.GOARCH, lib.platform, mf["platform"])
	}
	if sha256Hex(lib.tarball) != mf["tarball_sha256"] {
		return setupUnmeasured(stderr, "the library embedded in this cleat does not match its manifest (tarball sha256 %s, manifest %s): this binary is damaged", sha256Hex(lib.tarball), mf["tarball_sha256"])
	}

	proj, err := filepath.Abs(*dir)
	if err != nil {
		return setupUnmeasured(stderr, "cannot resolve --dir %q: %v", *dir, err)
	}
	if _, err := os.Stat(filepath.Join(proj, "go.mod")); err != nil {
		return setupUnmeasured(stderr, "no go.mod in %s; run this in a project directory or pass --dir", proj)
	}
	if v, ok := os.LookupEnv("GOWORK"); ok && v == "off" {
		return setupUnmeasured(stderr, "GOWORK=off is set in the environment, which disables go.work, the file this check reads (go env GOWORK reports off and go work edit -json cannot read it); unset it")
	}

	modPath, modVer, status := wasmtimeModuleOf(proj, stderr)
	if status != 0 {
		return status
	}
	if modPath == "" {
		fmt.Fprintf(stdout, "%s does not depend on wasmtime-go: nothing to set up.\n", proj)
		return 0
	}
	if modPath != wasmtimeGoModule {
		fmt.Fprintf(stdout, "not set up: %s depends on %s %s, and this cleat carries the wasmtime %s library for %s.\n"+
			"  On Go 1.27.5 or newer no setup is needed: `go test` links the library the wasmtime-go module ships.\n",
			proj, modPath, modVer, mf["release"], wasmtimeGoModule)
		return 1
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return setupUnmeasured(stderr, "no per-user cache directory (%v)", err)
	}
	dest := filepath.Join(cache, "cleat", "wasmtime", mf["release"], plat, modVer, "wasmtime-go")

	cur, status := currentWasmtimeReplace(proj, modPath, stderr)
	if status != 0 {
		return status
	}
	if cur == dest && preparedMatches(dest, plat, mf, modVer) {
		fmt.Fprintf(stdout, "ok: %s links wasmtime %s from %s\n", proj, mf["release"], dest)
		return 0
	}
	fmt.Fprintf(stdout, "not set up: %s does not link the wasmtime %s library this cleat carries.\n"+
		"  On Go 1.27.5 or newer no setup is needed: `go test` links the library the wasmtime-go module ships.\n", proj, mf["release"])
	return 1
}

func goCmd(dir string, args ...string) (string, error) {
	c := exec.Command("go", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// wasmtimeModuleOf returns the wasmtime-go module path and version the project's build list selects, or ("", "", 0) when
// the project's graph holds no wasmtime-go module at all. It discovers the major from the graph instead of asking about
// the one module path this cleat carries: asking only for /v51 makes go say "not a known dependency" for a project on
// the published /v48 major, which would read as "nothing to do" for a project that does link wasmtime-go.
// Every failure of go (a go.mod that does not parse, a go line newer than this toolchain, a module that cannot be
// found) is exit 2 with go's stderr, never a quiet success: a command that reads "nothing to set up" off a broken
// project would report it set up.
// GOWORK=off: an existing go.work whose replace points at a directory that is not there would make `go list` fail.
// -mod=readonly: a listing must not rewrite go.mod or go.sum.
func wasmtimeModuleOf(proj string, stderr io.Writer) (modPath, ver string, status int) {
	c := exec.Command("go", "list", "-m", "-f", "{{.Path}} {{.Version}}", "all")
	c.Dir = proj
	c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	var se bytes.Buffer
	c.Stderr = &se
	out, err := c.Output()
	serr := strings.TrimSpace(se.String())
	if err != nil {
		return "", "", setupUnmeasured(stderr, "go could not read this project's dependencies (go list -m all: %v):\n%s", err, serr)
	}
	var found [][2]string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if f[0] == wasmtimeGoModuleBase || strings.HasPrefix(f[0], wasmtimeGoModuleBase+"/") {
			found = append(found, [2]string{f[0], f[1]})
		}
	}
	if len(found) == 0 {
		return "", "", 0
	}
	sort.Slice(found, func(i, j int) bool { return found[i][0] < found[j][0] })
	chosen := found[0]
	// If a graph holds more than one major, the one this cleat carries is the one the check can speak for.
	for _, f := range found {
		if f[0] == wasmtimeGoModule {
			chosen = f
			break
		}
	}
	if chosen[1] == "" {
		return "", "", setupUnmeasured(stderr, "go list -m all printed no version for %s", chosen[0])
	}
	return chosen[0], chosen[1], 0
}

// goWorkFile returns the go.work that applies to the project, or "" if there is none.
func goWorkFile(proj string, stderr io.Writer) (string, int) {
	out, err := goCmd(proj, "env", "GOWORK")
	if err != nil {
		return "", setupUnmeasured(stderr, "go env GOWORK failed: %v\n%s", err, out)
	}
	return out, 0
}

// currentWasmtimeReplace returns the directory the project's go.work replaces the given wasmtime-go module with, or "".
func currentWasmtimeReplace(proj, module string, stderr io.Writer) (string, int) {
	wf, status := goWorkFile(proj, stderr)
	if status != 0 || wf == "" {
		return "", status
	}
	out, err := goCmd(proj, "work", "edit", "-json")
	if err != nil {
		return "", setupUnmeasured(stderr, "go work edit -json failed: %v\n%s", err, out)
	}
	var w struct {
		Replace []struct {
			Old struct{ Path string }
			New struct{ Path string }
		}
	}
	if err := json.Unmarshal([]byte(out), &w); err != nil {
		return "", setupUnmeasured(stderr, "could not read go.work (%v)", err)
	}
	for _, r := range w.Replace {
		if r.Old.Path == module {
			return r.New.Path, 0
		}
	}
	return "", 0
}

const preparedStampName = ".cleat-setup-wasmtime.stamp"

func stampFor(mf map[string]string, modVer string) string {
	return sha256Hex([]byte(mf["release"] + "\n" + mf["library_sha256"] + "\n" + mf["tarball_sha256"] + "\n" + modVer + "\n"))
}

// preparedMatches reports whether dest is a directory an earlier cleat wrote for exactly this release and module version,
// and its library still has the bytes the manifest names.
func preparedMatches(dest, plat string, mf map[string]string, modVer string) bool {
	st, err := os.ReadFile(filepath.Join(dest, preparedStampName))
	if err != nil || strings.TrimSpace(string(st)) != stampFor(mf, modVer) {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dest, "build", plat, "libwasmtime.a"))
	return err == nil && sha256Hex(b) == mf["library_sha256"]
}

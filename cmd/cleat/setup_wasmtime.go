package main

// `cleat setup-wasmtime` (cleat#4609).
//
// From go1.27.4 the go command refuses the libwasmtime.a the wasmtime-go module ships, so a project that imports
// cleat/cleattest or wasmtest cannot `go test` there (wasmtime-go#299). A checkout is fixed by `make wasmtime-archive`.
// A user's project has no such target. This command is that for a project: it takes the already-stripped official
// library that the RELEASE cleat carries inside it, writes a copy of the wasmtime-go module with that library in a
// per-user cache, and points the project's go.work at it. Nothing is stripped and nothing is downloaded on the user's
// machine: the strip is done once, by the release build, and checked there (scripts/wasmtime-archive.sh embed).
//
// A cleat built without the library (a checkout build, or `go install pkg@version`) has nothing to write and says so
// with exit 2. It does not fall back to downloading and stripping, which would bring back the objcopy and the network
// this design exists to avoid.
//
// Exit status: 0 done (or already done); 1 only with --check, "this project is not set up"; 2 could not establish.
// 1 says "look at the project", 2 says "the check itself could not run, the project may be fine".

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// wasmtimeGoModule is the Go module whose bundled library is refused. The major is part of the path, and the pinned
// release (scripts/wasmtime-archive.pins) is built for this one.
const wasmtimeGoModule = "github.com/bytecodealliance/wasmtime-go/v48"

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

// runSetupWasmtime is the command. It returns the exit status and never calls os.Exit, so a test can run it.
func runSetupWasmtime(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup-wasmtime", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "the project directory (the one holding go.mod)")
	check := fs.Bool("check", false, "change nothing: exit 0 if the project already links the library this cleat carries, 1 if not")
	force := fs.Bool("force", false, "replace a different wasmtime-go replace directive in go.work")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		return setupUnmeasured(stderr, "setup-wasmtime takes no arguments, only flags (got %q); see cleat setup-wasmtime -h", fs.Arg(0))
	}

	lib := embeddedWasmtime
	if lib == nil {
		return setupUnmeasured(stderr, "this cleat was built without the wasmtime library (release builds carry it).\n"+
			"  In a cleat checkout run `make wasmtime-archive`. Otherwise install a release of cleat, or build with GOTOOLCHAIN=go1.27.3,\n"+
			"  which accepts the library the wasmtime-go module ships.")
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
		return setupUnmeasured(stderr, "GOWORK=off is set in the environment, which disables go.work, the file this command edits; unset it")
	}

	modDir, modVer, status := wasmtimeModuleOf(proj, !*check, stderr)
	if status != 0 {
		return status
	}
	if modVer == "" {
		fmt.Fprintf(stdout, "%s does not depend on %s: nothing to set up.\n", proj, wasmtimeGoModule)
		return 0
	}

	cache, err := os.UserCacheDir()
	if err != nil {
		return setupUnmeasured(stderr, "no per-user cache directory (%v)", err)
	}
	dest := filepath.Join(cache, "cleat", "wasmtime", mf["release"], plat, modVer, "wasmtime-go")

	workFile, status := goWorkFile(proj, stderr)
	if status != 0 {
		return status
	}
	cur, status := currentWasmtimeReplace(proj, stderr)
	if status != 0 {
		return status
	}
	ready := preparedMatches(dest, plat, mf, modVer)
	if *check {
		if cur == dest && ready {
			fmt.Fprintf(stdout, "ok: %s links wasmtime %s from %s\n", proj, mf["release"], dest)
			return 0
		}
		fmt.Fprintf(stdout, "not set up: run `cleat setup-wasmtime` in %s\n", proj)
		return 1
	}
	if cur != "" && cur != dest && !*force {
		return setupUnmeasured(stderr, "go.work already replaces %s with %s; this command would point it at %s. Pass --force to replace it", wasmtimeGoModule, cur, dest)
	}

	if !ready {
		if err := writePrepared(dest, modDir, plat, lib, mf, modVer); err != nil {
			return setupUnmeasured(stderr, "could not write the library to %s: %v", dest, err)
		}
		fmt.Fprintf(stdout, "wrote wasmtime %s (%s) to %s\n", mf["release"], plat, dest)
	}
	createdWork := workFile == ""
	if createdWork {
		if out, err := goCmd(proj, "work", "init", "."); err != nil {
			return setupUnmeasured(stderr, "go work init failed: %v\n%s", err, out)
		}
	}
	if cur != dest {
		if out, err := goCmd(proj, "work", "edit", "-replace="+wasmtimeGoModule+"="+dest); err != nil {
			return setupUnmeasured(stderr, "go work edit failed: %v\n%s", err, out)
		}
		fmt.Fprintf(stdout, "go.work: replace %s => %s\n", wasmtimeGoModule, dest)
	} else {
		fmt.Fprintf(stdout, "go.work already points at %s: nothing to change\n", dest)
	}
	if createdWork {
		if err := ensureGitignored(proj, "go.work", "go.work.sum"); err != nil {
			fmt.Fprintf(stderr, "note: could not update .gitignore (%v); go.work holds a path on this machine and should not be committed\n", err)
		}
	}
	fmt.Fprintf(stdout, "done: `go test ./...` in %s now links wasmtime %s (library sha256 %s).\n", proj, mf["release"], mf["library_sha256"])
	return 0
}

func goCmd(dir string, args ...string) (string, error) {
	c := exec.Command("go", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// wasmtimeModuleOf returns the directory in the module cache of the wasmtime-go module the project selects, and its
// version. A project that does not depend on the module gets ("", "", 0): that is the one error that means "nothing to
// do", recognised by go's own words, "not a known dependency". Every other failure of go (a go.mod that does not parse,
// a go line newer than this toolchain, a module that cannot be found) is exit 2 with go's stderr, never a quiet
// success: a command that reads "nothing to set up" off a broken project would report it set up. download is false for
// --check, which must not fetch anything; the directory is then "" when the module is not in the cache yet.
// GOWORK=off: an existing go.work whose replace points at a directory that is not there yet would make `go list` fail
// on exactly the state this command exists to repair. -mod=readonly: a listing must not rewrite go.mod or go.sum.
func wasmtimeModuleOf(proj string, download bool, stderr io.Writer) (dir, ver string, status int) {
	run := func(args ...string) (string, string, error) {
		c := exec.Command("go", args...)
		c.Dir = proj
		c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
		var se bytes.Buffer
		c.Stderr = &se
		out, err := c.Output()
		return strings.TrimSpace(string(out)), strings.TrimSpace(se.String()), err
	}
	v, se, err := run("list", "-m", "-f", "{{.Version}}", wasmtimeGoModule)
	if err != nil {
		if strings.Contains(se, "not a known dependency") {
			return "", "", 0
		}
		return "", "", setupUnmeasured(stderr, "go could not read this project's dependencies (go list -m %s: %v):\n%s", wasmtimeGoModule, err, se)
	}
	if v == "" {
		return "", "", setupUnmeasured(stderr, "go list -m %s printed no version", wasmtimeGoModule)
	}
	d, se, err := run("list", "-m", "-f", "{{.Dir}}", wasmtimeGoModule)
	if err != nil {
		return "", "", setupUnmeasured(stderr, "go list -m %s failed: %v\n%s", wasmtimeGoModule, err, se)
	}
	if d == "" && download {
		if _, se, derr := run("mod", "download", wasmtimeGoModule); derr != nil {
			return "", "", setupUnmeasured(stderr, "%s %s is not in the module cache and could not be downloaded (%v):\n%s", wasmtimeGoModule, v, derr, se)
		}
		d, se, err = run("list", "-m", "-f", "{{.Dir}}", wasmtimeGoModule)
		if err != nil || d == "" {
			return "", "", setupUnmeasured(stderr, "go could not locate %s %s after downloading it (%v)\n%s", wasmtimeGoModule, v, err, se)
		}
	}
	return d, v, 0
}

// goWorkFile returns the go.work that applies to the project, or "" if there is none.
func goWorkFile(proj string, stderr io.Writer) (string, int) {
	out, err := goCmd(proj, "env", "GOWORK")
	if err != nil {
		return "", setupUnmeasured(stderr, "go env GOWORK failed: %v\n%s", err, out)
	}
	return out, 0
}

// currentWasmtimeReplace returns the directory the project's go.work replaces the module with, or "".
func currentWasmtimeReplace(proj string, stderr io.Writer) (string, int) {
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
		if r.Old.Path == wasmtimeGoModule {
			return r.New.Path, 0
		}
	}
	return "", 0
}

const preparedStampName = ".cleat-setup-wasmtime.stamp"

func stampFor(mf map[string]string, modVer string) string {
	return sha256Hex([]byte(mf["release"] + "\n" + mf["library_sha256"] + "\n" + mf["tarball_sha256"] + "\n" + modVer + "\n"))
}

// preparedMatches reports whether dest is a directory this command wrote for exactly this release and module version,
// and its library still has the bytes the manifest names.
func preparedMatches(dest, plat string, mf map[string]string, modVer string) bool {
	st, err := os.ReadFile(filepath.Join(dest, preparedStampName))
	if err != nil || strings.TrimSpace(string(st)) != stampFor(mf, modVer) {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dest, "build", plat, "libwasmtime.a"))
	return err == nil && sha256Hex(b) == mf["library_sha256"]
}

// writePrepared builds dest the way scripts/wasmtime-archive.sh prepare does: the module's Go sources without its
// libraries or tests, its C headers replaced by the release's, and the release's library. It is built beside dest
// and renamed into place, so a failure leaves the previous directory as it was.
func writePrepared(dest, modDir, plat string, lib *embeddedLib, mf map[string]string, modVer string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), "wasmtime-go.staging.")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	err = filepath.WalkDir(modDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(modDir, p)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(stage, rel), 0o755)
		}
		if !d.Type().IsRegular() || strings.HasSuffix(rel, ".a") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(stage, rel), b, 0o644)
	})
	if err != nil {
		return fmt.Errorf("copying the module: %w", err)
	}
	// The release's headers replace the module's .h files; its .hh files stay (scripts/wasmtime-archive.sh prepare does the same).
	_ = filepath.WalkDir(filepath.Join(stage, "build", "include"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".h") {
			_ = os.Remove(p)
		}
		return nil
	})
	libPath := path.Join("build", plat, "libwasmtime.a")
	if err := extractEmbedded(lib.tarball, stage, libPath, mf["library_sha256"]); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, preparedStampName), []byte(stampFor(mf, modVer)+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Chmod(stage, 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	return os.Rename(stage, dest)
}

// embeddedEntryAllowed is the allowlist for what the tarball may hold: the library itself and the release's C headers,
// nothing else. scripts/wasmtime-archive.sh embed writes exactly those. An allowlist rather than "anything under build/":
// on macOS an AppleDouble entry (._libwasmtime.a, written for a file's extended attributes) is under build/, was written
// into the user's project, and the linker rejected it (found by the end-to-end run, cleat#4609).
func embeddedEntryAllowed(name, libPath string) bool {
	if name == libPath {
		return true
	}
	return strings.HasPrefix(name, "build/include/") && strings.HasSuffix(name, ".h") &&
		!strings.HasPrefix(path.Base(name), "._") && !strings.Contains(name, "..")
}

// extractEmbedded unpacks the tarball under root. Only regular files under build/ are accepted, and the library must
// be there with exactly the sha256 the manifest records.
func extractEmbedded(tarball []byte, root, libPath, wantLibSHA string) error {
	zr, err := gzip.NewReader(bytes.NewReader(tarball))
	if err != nil {
		return fmt.Errorf("the embedded library is not gzip: %w", err)
	}
	tr := tar.NewReader(zr)
	seenLib := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("reading the embedded library: %w", err)
		}
		name := path.Clean(h.Name)
		if h.Typeflag != tar.TypeReg || !embeddedEntryAllowed(name, libPath) {
			return fmt.Errorf("the embedded library holds an entry it should not: %q", h.Name)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		if name == libPath {
			if sha256Hex(b) != wantLibSHA {
				return fmt.Errorf("the embedded library's sha256 is %s, the manifest says %s", sha256Hex(b), wantLibSHA)
			}
			seenLib = true
		}
		// The allowlist above already refuses every name that could leave root; containment is also checked HERE, at the write, so
		// that what is written is shown to be under root by the code that writes it (CodeQL's Zip Slip alert on this line, found in
		// review of #4620). filepath.IsLocal rejects "..", absolute and empty paths; the Rel check is the same fact computed the
		// other way. Neither can fire today behind the allowlist, so neither has a test of its own: a test would be passing through
		// the allowlist's refusal and say nothing about these.
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return fmt.Errorf("the embedded library holds a path that is not local: %q", h.Name)
		}
		out := filepath.Join(root, filepath.FromSlash(name))
		if rel, err := filepath.Rel(root, out); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("the embedded library would write outside %s: %q", root, h.Name)
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return err
		}
	}
	if !seenLib {
		return fmt.Errorf("the embedded library holds no %s", libPath)
	}
	return nil
}

// ensureGitignored appends each name that is not already a line of proj/.gitignore.
func ensureGitignored(proj string, names ...string) error {
	p := filepath.Join(proj, ".gitignore")
	b, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	have := map[string]bool{}
	for _, l := range strings.Split(string(b), "\n") {
		have[strings.TrimSpace(l)] = true
	}
	add := ""
	for _, n := range names {
		if !have[n] {
			add += n + "\n"
		}
	}
	if add == "" {
		return nil
	}
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		add = "\n" + add
	}
	return os.WriteFile(p, append(b, []byte(add)...), 0o644)
}

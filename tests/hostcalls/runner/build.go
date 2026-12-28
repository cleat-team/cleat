//go:build cgo

package runner

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	cleatwasm "github.com/cleat-team/cleat/wasm"
)

// GoGuestPath, PythonGuestPath, JavaGuestPath, TypeScriptGuestPath and CSharpGuestPath are the script guests, relative to the repository root (section 5.2).
const (
	GoGuestPath         = "tests/hostcalls/testdata/guests/go"
	PythonGuestPath     = "tests/hostcalls/testdata/guests/python"
	JavaGuestPath       = "tests/hostcalls/testdata/guests/java"
	TypeScriptGuestPath = "tests/hostcalls/testdata/guests/typescript"
	// CSharpGuestPath is the C# conformance project: ONE project and one component, holding the script guest (ConformanceScript*.cs, entry
	// `conformance_script`) beside every Group*.cs entry tests/csharp drives.
	CSharpGuestPath = "packages/cleat-csharp/conformance"
	// RustGuestPath is the Rust script guest: one cdylib crate whose `#[cleat_entry] fn run` is the entry, built to a core module.
	RustGuestPath = "tests/hostcalls/testdata/guests/rust"
)

var (
	goGuestOnce sync.Once
	goGuest     []byte
	goGuestErr  error

	pythonGuestOnce sync.Once
	pythonGuest     []byte
	pythonGuestErr  error

	javaGuestOnce sync.Once
	javaGuest     []byte
	javaGuestErr  error

	typeScriptGuestOnce sync.Once
	typeScriptGuest     []byte
	typeScriptGuestErr  error

	csharpGuestOnce sync.Once
	csharpGuest     []byte
	csharpGuestErr  error

	rustGuestOnce sync.Once
	rustGuest     []byte
	rustGuestErr  error
)

// ErrBuildFailed and ErrBuildUnmeasured separate the two ways a `cleat build --target csharp` can end badly, because they send the reader to
// different places. `cleat build` exits 1 when the PROJECT was refused (the determinism vet, or a compile error: a finding about the guest) and 2
// when the TOOLCHAIN could not run (docker, the pinned image, the toolchain directory: a failure of the check, not a finding about the guest). Both fail
// the leg and neither may read as a pass; a caller says UNMEASURED only for the second.
var (
	ErrBuildFailed     = errors.New("the build refused the guest (cleat build exit 1: a finding about the project)")
	ErrBuildUnmeasured = errors.New("the build could not run (cleat build exit 2 or no exit status: a failure of the toolchain, not a finding about the guest)")
)

// declaredLanguage maps an SDK's inventory name to the language its build stamps into `cleat.metadata`, for the SDKs where the two differ. A TypeScript
// module is built by the JavaScript toolchain and declares "javascript" (packages/cleat-ts/build.sh; engine.WasmtimeLanguages), so the check below
// compares against the mapped value; an SDK absent here declares its own name. Append-only: one key per SDK that needs one.
var declaredLanguage = map[string]string{
	"typescript": "javascript",
}

// RepoRoot is the root of the git worktree the runner is running in.
func RepoRoot() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse --show-toplevel: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// BuildGoGuest builds the Go script guest once per process with `cleat build --target go`, as tests/chaos/env_test.go does, and returns the core
// module. A failure to build is the leg's UNMEASURED, never a pass: the caller says so by name.
func BuildGoGuest(ctx context.Context) ([]byte, error) {
	goGuestOnce.Do(func() {
		root, err := RepoRoot()
		if err != nil {
			goGuestErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hostcalls-go-guest-")
		if err != nil {
			goGuestErr = err
			return
		}
		defer os.RemoveAll(dir)
		cmd := exec.CommandContext(ctx, "go", "run", "./cmd/cleat", "build", "--target", "go", "-o", dir, "./"+GoGuestPath)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			goGuestErr = fmt.Errorf("building the Go script guest in %s: %v\n%s", root, err, out)
			return
		}
		goGuest, goGuestErr = os.ReadFile(filepath.Join(dir, "workflow.wasm"))
	})
	return goGuest, goGuestErr
}

// CoreVersionWord and ComponentVersionWord are the 4 bytes after the magic: a core module is 01 00 00 00 and a component is 0d 00 01 00
// (tests/chaos/the_script_guest_is_the_language_that_was_asked_for_test.go).
var (
	CoreVersionWord      = []byte{0x01, 0, 0, 0}
	ComponentVersionWord = []byte{0x0d, 0, 0x01, 0}
)

// BuildPythonGuest builds the Python script guest once per process with `cleat build --target python`, as tests/chaos/env_test.go does, and
// returns the component. It runs the same toolchain Python's own workflow releases do (componentize-py ==0.25.1 and wasm-tools on PATH, a
// python3 that can import cleat_sdk); the caller gates on that toolchain by name before calling, exactly as the engine's Python tests do.
// A failure to build is the leg's UNMEASURED, never a pass.
func BuildPythonGuest(ctx context.Context) ([]byte, error) {
	pythonGuestOnce.Do(func() {
		root, err := RepoRoot()
		if err != nil {
			pythonGuestErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hostcalls-python-guest-")
		if err != nil {
			pythonGuestErr = err
			return
		}
		defer os.RemoveAll(dir)
		// The source is named relative to `root` and resolved by the child against cmd.Dir, exactly as BuildGoGuest names the Go guest: no
		// value read from outside this package -- RepoRoot's `git rev-parse` output included -- reaches the command line, which is what
		// gosec G204 flags; the only other variable argument is `dir`, a temp directory this function just created. `cleat build` makes
		// the entry absolute against its own working directory (cmd/cleat/build_python.go), so the build sees the same file it did when
		// this was passed as an absolute path.
		src := "./" + PythonGuestPath + "/workflow.py"
		cmd := exec.CommandContext(ctx, "go", "run", "./cmd/cleat", "build", "--target", "python", "--entry", src+":run", "-o", dir, src)
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "PYTHONPATH="+filepath.Join(root, "python-sdk"))
		if out, err := cmd.CombinedOutput(); err != nil {
			pythonGuestErr = fmt.Errorf("building the Python script guest in %s (componentize-py and wasm-tools must be on PATH): %v\n%s", root, err, out)
			return
		}
		// The output file is named after the entry point (`build_python.go:334-346`), not after the target: `run.wasm`. Glob rather than
		// assume the name, and refuse zero or several.
		files, err := filepath.Glob(filepath.Join(dir, "*.wasm"))
		if err != nil {
			pythonGuestErr = err
			return
		}
		if len(files) != 1 {
			pythonGuestErr = fmt.Errorf("building the Python script guest in %s produced %d .wasm files, want exactly one", root, len(files))
			return
		}
		pythonGuest, pythonGuestErr = os.ReadFile(files[0])
	})
	return pythonGuest, pythonGuestErr
}

// BuildJavaGuest builds the Java script guest once per process with `cleat build --target java` and returns the core module. The guest carries its own
// Gradle wrapper (a byte-identical copy of the plugin harness's, tests/plugin-harness/testdata/hostcallsjava), so the toolchain it needs from the machine
// is a JDK; the caller gates on `java` by name before calling. A failure to build is the leg's UNMEASURED, never a pass.
//
// The guest's JSON acceptance rule (StrictJson) is run first, as a single-file Java program: it is the one piece of the guest that decides what a
// document is, and a rule that does not hold would only show up as a wrong outcome far from its cause.
func BuildJavaGuest(ctx context.Context) ([]byte, error) {
	javaGuestOnce.Do(func() {
		root, err := RepoRoot()
		if err != nil {
			javaGuestErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hostcalls-java-guest-")
		if err != nil {
			javaGuestErr = err
			return
		}
		defer os.RemoveAll(dir)
		// Named relative to cmd.Dir, as the Go and Python guests are, so no value read from outside this package reaches the command line.
		self := "./" + JavaGuestPath + "/src/main/java/com/cleat/hostcalls/StrictJson.java"
		test := exec.CommandContext(ctx, "java", self)
		test.Dir = root
		if out, err := test.CombinedOutput(); err != nil {
			javaGuestErr = fmt.Errorf("the Java script guest's StrictJson self-test failed (%v), so the guest's document rule does not hold:\n%s", err, out)
			return
		}
		cmd := exec.CommandContext(ctx, "go", "run", "./cmd/cleat", "build", "--target", "java", "-o", dir, "./"+JavaGuestPath)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			javaGuestErr = fmt.Errorf("building the Java script guest in %s (a JDK must be on PATH): %v\n%s", root, err, out)
			return
		}
		// The output file is named after the guest's directory (cmd/cleat/build_java.go), not after the target. Glob rather than assume the name, and
		// refuse zero or several.
		files, err := filepath.Glob(filepath.Join(dir, "*.wasm"))
		if err != nil {
			javaGuestErr = err
			return
		}
		if len(files) != 1 {
			javaGuestErr = fmt.Errorf("building the Java script guest in %s produced %d .wasm files, want exactly one", root, len(files))
			return
		}
		javaGuest, javaGuestErr = os.ReadFile(files[0])
	})
	return javaGuest, javaGuestErr
}

// BuildCSharpGuest builds the C# script guest once per process with `cleat build --target csharp`, as tests/csharp/conformance_harness_test.go does,
// and returns the component. It needs docker and the pinned .NET toolchain image (the first build downloads it); the caller gates on docker by name
// before calling, as the engine's Python tests gate on componentize-py. The component holds every entry of the conformance project, and the leg runs the
// one named CSharpEntry.
//
// The build is `go build` of cmd/cleat and then an exec of that binary, never `go run`: `go run` collapses a child's exit status 2 into 1, and the
// two are the whole point of ErrBuildFailed against ErrBuildUnmeasured.
func BuildCSharpGuest(ctx context.Context) ([]byte, error) {
	csharpGuestOnce.Do(func() {
		csharpGuest, csharpGuestErr = buildCSharpGuest(ctx, nil)
	})
	return csharpGuest, csharpGuestErr
}

// buildCSharpGuest is BuildCSharpGuest's body without the once, so a test can build against a stub toolchain through extraEnv (CLEAT_CSHARP_DIR).
func buildCSharpGuest(ctx context.Context, extraEnv []string) ([]byte, error) {
	root, err := RepoRoot()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	work, err := os.MkdirTemp("", "hostcalls-csharp-guest-")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	defer os.RemoveAll(work)
	// `go test ./tests/hostcalls/...` runs the root package and this one as two processes, and a csharp leg builds in both. build.sh writes obj/ and bin/
	// INSIDE the read-write-mounted project, so two concurrent builds would race on them. The lock is per project directory, so two worktrees do not wait
	// for each other. tests/csharp does not take it (out of scope): do not run it beside this leg in one worktree.
	sum := sha256.Sum256([]byte(filepath.Join(root, CSharpGuestPath)))
	unlock, err := lockFile(filepath.Join(os.TempDir(), "cleat-hostcalls-csharp-"+hex.EncodeToString(sum[:6])+".lock"))
	if err != nil {
		return nil, fmt.Errorf("%w: taking the build lock: %v", ErrBuildUnmeasured, err)
	}
	defer unlock()

	bin := filepath.Join(work, "cleat")
	goBuild := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/cleat")
	goBuild.Dir = root
	if out, err := goBuild.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w: building cmd/cleat in %s: %v\n%s", ErrBuildFailed, root, err, out)
	}
	outDir := filepath.Join(work, "out")
	// Flags BEFORE the path: `cleat build` exits 1 on a flag after the project (cmd/cleat/trailing_flags.go).
	cmd := exec.CommandContext(ctx, bin, "build", "--target", "csharp", "-o", outDir, "--version", "1", CSharpGuestPath)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, fmt.Errorf("%w: cleat build --target csharp %s:\n%s", ErrBuildFailed, CSharpGuestPath, out)
		}
		return nil, fmt.Errorf("%w: cleat build --target csharp %s: %v\n%s", ErrBuildUnmeasured, CSharpGuestPath, err, out)
	}
	// The output file is named after the project's AssemblyName (`conformance.wasm`); exactly one is required.
	files, err := filepath.Glob(filepath.Join(outDir, "*.wasm"))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("%w: building the C# script guest in %s produced %d .wasm files, want exactly one:\n%s", ErrBuildUnmeasured, root, len(files), out)
	}
	wasm, err := os.ReadFile(files[0])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	return wasm, nil
}

// MissingRustTools names what the Rust guest's build needs and this machine lacks, or "" when it is there: `cargo` on PATH and the
// `wasm32-unknown-unknown` target installed (`cleat build --target rust` compiles for that target, cmd/cleat/build_rust.go, and not for wasip1).
// Both packages that build the guest gate on it, so a job that declared rust and has neither FAILS and one that did not declare it skips.
func MissingRustTools() string {
	if _, err := exec.LookPath("cargo"); err != nil {
		return "cargo"
	}
	installed, err := exec.Command("rustup", "target", "list", "--installed").Output()
	if err != nil {
		return "rustup (`rustup target list --installed` failed: " + err.Error() + ")"
	}
	if !slices.Contains(strings.Fields(string(installed)), "wasm32-unknown-unknown") {
		return "the wasm32-unknown-unknown target (rustup target add wasm32-unknown-unknown)"
	}
	return ""
}

// BuildRustGuest builds the Rust script guest once per process with `cleat build --target rust` and returns the core module. The build is a
// `go build` of cmd/cleat and then an exec of that binary, never `go run`: `go run` collapses a child's exit status 2 into 1. For `--target rust`
// `cleat build` exits 1 for every failure it reports, a determinism finding, a missing Cargo.toml, `cargo` not found and a failed cargo build
// alike (cmd/cleat/build_rust.go); it never exits 2. So exit 1 is mapped to ErrBuildFailed, and a failure to start or run the binary at all (not
// an *exec.ExitError) to ErrBuildUnmeasured. Both fail the leg and neither may read as a pass.
//
// `go test ./tests/hostcalls/...` runs the root package and this one as two processes, and a rust leg builds in both. cargo writes `target/`
// inside the guest's crate directory (gitignored) and locks its own build, but `cleat build` reads the .wasm after cargo exits and has released
// that lock, so the lock taken here (per project path, as BuildCSharpGuest takes one) serialises the two packages' builds.
func BuildRustGuest(ctx context.Context) ([]byte, error) {
	rustGuestOnce.Do(func() {
		rustGuest, rustGuestErr = buildRustGuest(ctx)
	})
	return rustGuest, rustGuestErr
}

func buildRustGuest(ctx context.Context) ([]byte, error) {
	root, err := RepoRoot()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	work, err := os.MkdirTemp("", "hostcalls-rust-guest-")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	defer os.RemoveAll(work)
	sum := sha256.Sum256([]byte(filepath.Join(root, RustGuestPath)))
	unlock, err := lockFile(filepath.Join(os.TempDir(), "cleat-hostcalls-rust-"+hex.EncodeToString(sum[:6])+".lock"))
	if err != nil {
		return nil, fmt.Errorf("%w: taking the build lock: %v", ErrBuildUnmeasured, err)
	}
	defer unlock()
	bin := filepath.Join(work, "cleat")
	goBuild := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/cleat")
	goBuild.Dir = root
	if out, err := goBuild.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%w: building cmd/cleat in %s: %v\n%s", ErrBuildFailed, root, err, out)
	}
	outDir := filepath.Join(work, "out")
	// The source is named relative to root and resolved by the child against cmd.Dir, as BuildGoGuest names the Go guest (gosec G204). Flags BEFORE
	// the path: `cleat build` exits 1 on a flag after the project (cmd/cleat/trailing_flags.go).
	cmd := exec.CommandContext(ctx, bin, "build", "--target", "rust", "-o", outDir, "./"+RustGuestPath)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 1 {
			return nil, fmt.Errorf("%w: cleat build --target rust %s:\n%s", ErrBuildFailed, RustGuestPath, out)
		}
		return nil, fmt.Errorf("%w: cleat build --target rust %s: %v\n%s", ErrBuildUnmeasured, RustGuestPath, err, out)
	}
	// The output file is named after the crate (`hostcalls_rust_guest.wasm`); exactly one is required.
	files, err := filepath.Glob(filepath.Join(outDir, "*.wasm"))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	if len(files) != 1 {
		return nil, fmt.Errorf("%w: building the Rust script guest in %s produced %d .wasm files, want exactly one:\n%s", ErrBuildUnmeasured, root, len(files), out)
	}
	wasm, err := os.ReadFile(files[0])
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBuildUnmeasured, err)
	}
	return wasm, nil
}

// CheckDeclaredLanguage says whether the guest the leg built declared itself the SDK it names (section 5.2). CheckLanguage reads the ABI's
// version word, which separates a core module from a component; this reads the build's own `cleat.metadata` language stamp, which separates two
// component SDKs. Both are needed: a Python leg handed a C# component would pass CheckLanguage and measure C# twice, which is the failure
// section 5.2 describes. An unreadable or absent stamp is UNMEASURED too: it is not evidence of the right language.
func CheckDeclaredLanguage(wasm []byte, sdk string) *Unmeasured {
	meta, err := cleatwasm.ReadMetadata(wasm)
	if err != nil {
		return &Unmeasured{fmt.Sprintf("the %s guest's cleat.metadata cannot be read, so the language it was built for is unknown: %v", sdk, err)}
	}
	if meta.Language == "" {
		return &Unmeasured{fmt.Sprintf("the %s guest's cleat.metadata declares no language, so the leg cannot tell which SDK's guest it would run", sdk)}
	}
	want := sdk
	if mapped, ok := declaredLanguage[sdk]; ok {
		want = mapped
	}
	if meta.Language != want {
		return &Unmeasured{fmt.Sprintf("the %s leg's guest declares language %q, want %q: the leg would run another SDK's guest", sdk, meta.Language, want)}
	}
	return nil
}

// CheckLanguage says whether the deployed bytes are the ABI the leg names (section 5.2). A leg that silently ran another SDK's guest would measure
// that SDK twice, so a mismatch is UNMEASURED by name.
func CheckLanguage(wasm []byte, sdk, abi string) *Unmeasured {
	if len(wasm) < 8 || !bytes.Equal(wasm[:4], []byte{0x00, 'a', 's', 'm'}) {
		return &Unmeasured{fmt.Sprintf("the %s guest (%d bytes) is not a WebAssembly binary", sdk, len(wasm))}
	}
	want := CoreVersionWord
	if abi == "component" {
		want = ComponentVersionWord
	}
	if !bytes.Equal(wasm[4:8], want) {
		return &Unmeasured{fmt.Sprintf("the %s leg is a %s ABI but the guest's version word is % x, want % x: the leg would run another SDK's guest", sdk, abi, wasm[4:8], want)}
	}
	return nil
}

// BuildTypeScriptGuest builds the TypeScript script guest once per process with packages/cleat-ts/build.sh, as tests/typescript does, and returns the
// core module. The entry is `run`; build.sh writes `<OUT_DIR>/workflow.wasm`. The caller gates on the toolchain by name first
// (MissingTypeScriptTools). A failure to build, build.sh's exit 2 included, is the leg's UNMEASURED, never a pass.
func BuildTypeScriptGuest(ctx context.Context) ([]byte, error) {
	typeScriptGuestOnce.Do(func() {
		root, err := RepoRoot()
		if err != nil {
			typeScriptGuestErr = err
			return
		}
		dir, err := os.MkdirTemp("", "hostcalls-typescript-guest-")
		if err != nil {
			typeScriptGuestErr = err
			return
		}
		defer os.RemoveAll(dir)
		// build.sh keeps its intermediates, the checker binary, the initialised plugin and the WIT, in the package's own `.work/` under one OUT_NAME, and a
		// `go test ./tests/hostcalls/...` runs this builder in TWO test processes (this package's and tests/hostcalls', which builds for the conformance
		// run): the once above is per process. Two builds interleaving on a cold checkout gave `Error: expected world, interface or use, found keyword
		// export` from the second one's javy (cleat#5207, the first run of this leg: the leg was withheld before it ever ran in CI). The lock is per
		// package directory, as the C# and Rust builders' are per project, so two worktrees do not wait for each other.
		sum := sha256.Sum256([]byte(filepath.Join(root, "packages/cleat-ts")))
		unlock, err := lockFile(filepath.Join(os.TempDir(), "cleat-hostcalls-typescript-"+hex.EncodeToString(sum[:6])+".lock"))
		if err != nil {
			typeScriptGuestErr = fmt.Errorf("taking the TypeScript build lock: %v", err)
			return
		}
		defer unlock()
		// The source is named relative to `root` and resolved by the child against cmd.Dir, as BuildPythonGuest does, so nothing read from outside this
		// package reaches the command line (gosec G204); the only variable argument is `dir`, a temp directory this function just created.
		src := "./" + TypeScriptGuestPath + "/workflow.ts"
		cmd := exec.CommandContext(ctx, "./packages/cleat-ts/build.sh", src, "run")
		cmd.Dir = root
		// build.sh keeps its intermediates in the package's own `.work/` under OUT_NAME, so a name of this leg's own keeps them from `workflow.*` there,
		// which tests/typescript writes: a local run of both would otherwise interleave on one file name.
		cmd.Env = append(os.Environ(), "OUT_DIR="+dir, "OUT_NAME=hostcalls-guest")
		if out, err := cmd.CombinedOutput(); err != nil {
			typeScriptGuestErr = fmt.Errorf("building the TypeScript script guest in %s (run packages/cleat-ts/bootstrap.sh first): %v\n%s", root, err, out)
			return
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.wasm"))
		if err != nil {
			typeScriptGuestErr = err
			return
		}
		if len(files) != 1 {
			typeScriptGuestErr = fmt.Errorf("building the TypeScript script guest in %s produced %d .wasm files, want exactly one", root, len(files))
			return
		}
		typeScriptGuest, typeScriptGuestErr = os.ReadFile(files[0])
	})
	return typeScriptGuest, typeScriptGuestErr
}

// MissingTypeScriptTools names what a TypeScript guest build needs and this checkout or PATH lacks, or "" when all of it is there: the package's own
// Javy binary under `.tools/`, its bundler under `node_modules/.bin/` and the `typescript` package the schema emitter runs on (all installed by packages/cleat-ts/bootstrap.sh), `cargo`, `node`, and the
// Rust target wasm32-wasip1. It is the same set tests/typescript/typescript_build_test.go gates on, and lives here rather than in a test file because
// scripts/check-typescript-tier.py keeps the toolchain's name out of every test file outside tests/typescript/.
func MissingTypeScriptTools(root string) string {
	var missing []string
	for _, rel := range []string{".tools/javy", "node_modules/.bin/esbuild", "node_modules/typescript/package.json"} {
		if _, err := os.Stat(filepath.Join(root, "packages", "cleat-ts", rel)); err != nil {
			missing = append(missing, "packages/cleat-ts/"+rel)
		}
	}
	for _, tool := range []string{"cargo", "node"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if out, err := exec.Command("rustup", "target", "list", "--installed").Output(); err != nil || !strings.Contains(string(out), "wasm32-wasip1") {
		missing = append(missing, "the Rust target wasm32-wasip1")
	}
	return strings.Join(missing, ", ")
}

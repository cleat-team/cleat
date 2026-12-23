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

// GoGuestPath and PythonGuestPath are the script guests, relative to the repository root (section 5.2).
const (
	GoGuestPath     = "tests/hostcalls/testdata/guests/go"
	PythonGuestPath = "tests/hostcalls/testdata/guests/python"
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
	if meta.Language != sdk {
		return &Unmeasured{fmt.Sprintf("the %s leg's guest declares language %q, want %q: the leg would run another SDK's guest", sdk, meta.Language, sdk)}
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

//go:build cgo

package runner

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	cleatwasm "github.com/cleat-team/cleat/wasm"
)

// GoGuestPath, PythonGuestPath and TypeScriptGuestPath are the script guests, relative to the repository root (section 5.2).
const (
	GoGuestPath         = "tests/hostcalls/testdata/guests/go"
	PythonGuestPath     = "tests/hostcalls/testdata/guests/python"
	TypeScriptGuestPath = "tests/hostcalls/testdata/guests/typescript"
)

var (
	goGuestOnce sync.Once
	goGuest     []byte
	goGuestErr  error

	pythonGuestOnce sync.Once
	pythonGuest     []byte
	pythonGuestErr  error

	typeScriptGuestOnce sync.Once
	typeScriptGuest     []byte
	typeScriptGuestErr  error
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
// Javy binary under `.tools/`, its bundler under `node_modules/.bin/` (both installed by packages/cleat-ts/bootstrap.sh), `cargo`, `node`, and the
// Rust target wasm32-wasip1. It is the same set tests/typescript/typescript_build_test.go gates on, and lives here rather than in a test file because
// scripts/check-typescript-tier.py keeps the toolchain's name out of every test file outside tests/typescript/.
func MissingTypeScriptTools(root string) string {
	var missing []string
	for _, rel := range []string{".tools/javy", "node_modules/.bin/esbuild"} {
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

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

// GoGuestPath and PythonGuestPath are the script guests, relative to the repository root (section 5.2).
const (
	GoGuestPath     = "tests/hostcalls/testdata/guests/go"
	PythonGuestPath = "tests/hostcalls/testdata/guests/python"
	JavaGuestPath   = "tests/hostcalls/testdata/guests/java"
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

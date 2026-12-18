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
)

// GoGuestPath is the Go script guest, relative to the repository root (section 5.2).
const GoGuestPath = "tests/hostcalls/testdata/guests/go"

var (
	goGuestOnce sync.Once
	goGuest     []byte
	goGuestErr  error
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

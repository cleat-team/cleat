package typescript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#4182: counting native work in QuickJS must not change what a failing built-in reports. The reference is the golden
// file testdata/conformance/error_stacks.golden, generated from the CONTROL build (CLEAT_SHIMS_OFF=nativepoll
// REBUILD_PLUGIN=1: QuickJS with the counting compiled out). A JavaScript wrapper around JSON.parse, which is the design this
// replaced, adds a frame to the stack and turns this red.
//
// To regenerate (and read the diff before committing it):
//
//	CLEAT_WRITE_ERROR_STACKS_GOLDEN=1 go test ./tests/typescript/ -run TestTypeScriptBuiltinErrorStacksMatchTheUnpatchedQuickJS
//
// That builds the control plugin into its own file under packages/cleat-ts/.work (cleat#3897), so the shipped plugin there is
// untouched and the next ordinary build uses it.
func TestTypeScriptBuiltinErrorStacksMatchTheUnpatchedQuickJS(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/conformance/error_stacks.ts"
	golden := filepath.Join(root, "tests", "typescript", "testdata", "conformance", "error_stacks.golden")
	if os.Getenv("CLEAT_WRITE_ERROR_STACKS_GOLDEN") != "" {
		lines := guestResult(t, root, src, "error_stacks", "CLEAT_SHIMS_OFF=nativepoll", "REBUILD_PLUGIN=1")
		if err := os.WriteFile(golden, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Skipf("wrote %s from the control build", golden)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("no golden: %v", err)
	}
	got := strings.Join(guestResult(t, root, src, "error_stacks"), "\n") + "\n"
	if got != string(want) {
		t.Fatalf("a failing built-in reports differently from the unpatched QuickJS.\n--- golden (control build)\n%s--- shipped build\n%s", want, got)
	}
	if strings.Count(got, "\n") != 7 || strings.Contains(got, "no error") {
		t.Fatalf("the cases did not all fail as intended, so the golden pins nothing:\n%s", got)
	}
}

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// TestGeneratedAdapterCompilesForEveryHostCall runs the real build pipeline over
// a workflow that calls every cleat.HostCalls method, and then hands the
// generated Go to the compiler.
//
// Nothing else in the tree does the last step. TestRunBuild_GoTargetBuildDir
// sits directly above this one and says so in its own comment -- "Verify the
// build directory setup for the go target without requiring actual go build to
// compile" -- and every test in ./wasm/ inspects the generated source as a
// string. A generated identifier that does not exist, or a closure whose
// signature cleat.HostCallsOptions will not accept, passes all of them.
//
// Four host calls shipped broken through that gap, each uncompilable from any
// Go WASM workflow (IMPROVEMENT-PLAN.md 3.204):
//
//   - AcquireLock / AcquireLockMs -- `undefined: ttl_ms`, and an AcquireLockMs
//     field that cleat.HostCallsOptions does not have
//   - CreatePromise / AwaitPromise -- `undefined: promise_idPtr`,
//     `timeout_ms`, `resultOutBuf`
//   - SideEffect -- closure emitted as func(fn func() (string, error)) where
//     the field is func(computedResult string)
//
// This test invokes the Go compiler for wasip1/wasm and is worth the seconds.
//
// It has no skip, deliberately, and it had a -short one for about an hour.
// scripts/check-skips.sh rejected that and its taxonomy says why: this is case
// (c), "the precondition is always satisfiable in this repo", because wasip1
// ships with the standard toolchain. There is no environmental question to
// ask, so any skip here is a choice not to run the test -- which restores
// exactly the blind spot it exists to remove.
func TestGeneratedAdapterCompilesForEveryHostCall(t *testing.T) {
	pattern := filepath.Join(testdataDir(t), "allhostcalls")
	result, _, _, _, usage, tr := analyze(pattern)
	if result == nil {
		t.Fatal("analyze returned nil for the allhostcalls package")
	}

	// The point of the fixture is breadth. If it stops covering the adapter
	// table the test still passes, so assert the breadth rather than assume it.
	if len(usage.Funcs) < 40 {
		t.Fatalf("allhostcalls exercised only %d host functions; it is supposed to "+
			"cover every one. Either the fixture lost calls or usage analysis "+
			"regressed -- both make this test vacuous.", len(usage.Funcs))
	}

	outDir := t.TempDir()
	goVersion := result.GoVersion
	if goVersion == "" {
		goVersion = "1.26"
	}
	cfg := &wasm.BuildConfig{
		SrcDir:      result.TargetPkg.Dir,
		OutDir:      outDir,
		PkgName:     "main",
		ModulePath:  result.ModulePath,
		ProjectRoot: result.ModuleDir,
		GoVersion:   goVersion,
		Outputs:     wasm.BuildOutputs("main", usage, result, "go"),
		WASMOutput:  "entry.wasm",
		Target:      "go",
		XfrmSource:  tr.Files,
	}
	if err := wasm.PrepareBuildDir(cfg); err != nil {
		t.Fatalf("PrepareBuildDir: %v", err)
	}

	// PrepareBuildDir's own doc comment states the contract: "Write a minimal
	// go.mod for wasip1 compilation. go mod tidy is run by the caller to
	// generate go.sum." Every real caller (runBuild, cmd/cleat/main.go) does
	// this before compiling; this test did not, and it worked only because
	// the minimal go.mod it wrote happened to need no further resolution --
	// which stopped being true the moment cleat/go.mod's own dependency
	// versions changed (cleat#1888), and surfaced as an unrelated-looking
	// "go: updates to go.mod needed" here rather than in the real build path,
	// where the missing step this test lacked has always been present.
	tidyCmd := exec.Command("go", "mod", "tidy")
	tidyCmd.Dir = outDir
	if out, err := tidyCmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy in the generated build dir failed:\n%s\nerror: %v", out, err)
	}

	cmd := exec.Command("go", "build", "-o", filepath.Join(outDir, "entry.wasm"), ".")
	cmd.Dir = outDir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the generated host adapter does not compile.\n"+
			"This is what the string-matching tests in ./wasm/ cannot see: an\n"+
			"identifier the generator emits that does not exist, or a closure\n"+
			"cleat.HostCallsOptions will not accept.\n\n"+
			"go build (GOOS=wasip1 GOARCH=wasm) in %s:\n%s\nerror: %v",
			outDir, out, err)
	}
}

// TestEveryHostCallIsExercisedByTheCompileFixture keeps the fixture honest.
//
// The compile test above is only as good as its input: a host call the fixture
// never mentions is a host call nobody compiles. adapterDefs is the table the
// generator emits from, so every FieldName in it must appear in the fixture.
func TestEveryHostCallIsExercisedByTheCompileFixture(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(testdataDir(t), "allhostcalls", "main.go"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	text := string(src)

	// A field no workflow names, because the SDK method that needs it calls it on the workflow's behalf: the fixture exercises it by
	// calling that method, AND the usage scan of the fixture must have wired its import. Naming the method alone would pass a fixture
	// whose scan no longer reaches the field, which is the failure the compositeRequires table exists to prevent.
	viaMethod := map[string]struct{ method, importName string }{
		"SideEffectRecorded": {"SideEffect", "cleat_side_effect_recorded"}, // cleat#4113
		"WaitForEventResumable": {"WaitForEvent", "cleat_wait_for_event_resumable"}, // PROTOTYPE (cleat#4539, design H): reached through the SDK's WaitForEvent
	}
	_, _, _, _, fixtureUsage, _ := analyze(filepath.Join(testdataDir(t), "allhostcalls"))

	missing := []string{}
	for _, name := range wasm.AdapterFieldNames() {
		if via, ok := viaMethod[name]; ok {
			if !strings.Contains(text, "h."+via.method+"(") || fixtureUsage == nil || !fixtureUsage.Used[via.importName] {
				missing = append(missing, name+" (reached through h."+via.method+", import "+via.importName+")")
			}
			continue
		}
		if !strings.Contains(text, "h."+name+"(") {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Errorf("testdata/allhostcalls/main.go does not call %d host method(s): %v\n"+
			"Every adapterDefs entry must be exercised, or the compile test does "+
			"not cover it. Add a call -- the result can be discarded with _.",
			len(missing), missing)
	}
}

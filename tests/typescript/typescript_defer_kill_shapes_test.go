package typescript

import (
	"context"
	"log/slog"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4182: a killed TypeScript workflow runs its defers in EVERY endless shape measured, on both kill arms.
//
// Before the fix, a guest whose work stayed inside a native built-in ("x".repeat(1_000_000)) never reached the QuickJS
// interrupt poll, so the hard trap ended it and its defers were lost (DIVERGENCES.md D1). QuickJS now counts native work
// and polls on it (crates/cleat-js-plugin/vendor/rquickjs-sys/CLEAT-PATCH.md).
//
// EVERY ROW IS POSITIVE EXCEPT the ones in fuelResidue (interrupt_shapes_test.go), which are asserted to lose their defers on the
// fuel arm and say why. A single native operation longer than the reserve is pinned by typescript_defer_kill_single_op_test.go.
//
// Each row asserts that the loop was REACHED (probe/loop is in the caller's record), so a shape whose setup used up the
// budget reads as a sizing failure and not as a pass, and that the defer ran after it.

var camelEntry = func(e string) string {
	p := strings.Split(e, "_")
	for i := 1; i < len(p); i++ {
		p[i] = strings.ToUpper(p[i][:1]) + p[i][1:]
	}
	return strings.Join(p, "")
}

// TestTypeScriptEveryEndlessShapeIsInTheTable fails when the workload file and interruptShapes disagree.
func TestTypeScriptEveryEndlessShapeIsInTheTable(t *testing.T) {
	src, err := os.ReadFile("testdata/workflows/defer_kill_shapes.ts")
	if err != nil {
		t.Fatal(err)
	}
	// Anchored at the start of a line, so a comment that mentions an export cannot match.
	re := regexp.MustCompile(`(?m)^export const (\w+) =`)
	var inFile []string
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		inFile = append(inFile, m[1])
	}
	var inTable []string
	for _, e := range interruptShapes {
		inTable = append(inTable, camelEntry(e))
	}
	sort.Strings(inFile)
	sort.Strings(inTable)
	if !reflect.DeepEqual(inFile, inTable) {
		t.Fatalf("defer_kill_shapes.ts exports %v but interruptShapes lists %v: a shape in one and not the other is a shape the kill test does not cover", inFile, inTable)
	}
	if len(inFile) == 0 {
		t.Fatal("no shapes found: the guard measured nothing")
	}
}

func TestTypeScriptAKilledWorkflowRunsItsDefersInEveryEndlessShape(t *testing.T) {
	src := "tests/typescript/testdata/workflows/defer_kill_shapes.ts"
	wasmBytes := buildEntry(t, src, strings.Join(interruptShapes, ","))

	arms := []struct {
		name string
		opts func(logger *slog.Logger, b shapeBudget) []engine.WasmtimeOption
		want string
	}{
		{"fuel", func(l *slog.Logger, b shapeBudget) []engine.WasmtimeOption {
			// Default 400M: a 32M reserve (min(32M, limit/10)). Several shapes build a large input before their loop.
			return []engine.WasmtimeOption{engine.WithWasmtimeInstructionLimit(b.fuel), engine.WithWasmtimeLogger(l)}
		}, "instruction limit"},
		{"epoch", func(l *slog.Logger, b shapeBudget) []engine.WasmtimeOption {
			// No instruction limit: the epoch fence is the kill, with its 120 ms reserve floor.
			return []engine.WasmtimeOption{engine.WithWasmtimeExecutionTimeout(b.epoch), engine.WithWasmtimeLogger(l)}
		}, ""},
	}
	for _, shape := range interruptShapes {
		for _, arm := range arms {
			t.Run(shape+"/"+arm.name, func(t *testing.T) {
				ctx := context.Background()
				rt, err := engine.NewRuntime(ctx, 0, 0)
				if err != nil {
					t.Fatalf("engine.NewRuntime: %v", err)
				}
				t.Cleanup(func() { _ = rt.Close(ctx) })
				var logs strings.Builder
				logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
				wt, err := engine.NewWasmtimeBackend(ctx, arm.opts(logger, budgetFor(shape))...)
				if err != nil {
					t.Fatalf("engine.NewWasmtimeBackend: %v", err)
				}
				caller := &loopMarkingCaller{}
				e := engine.NewEngine(rt, caller,
					engine.WithWorkflowID("wf-kill-shape-"+shape),
					engine.WithDefName(shape),
					engine.WithDefVersion(1),
					engine.WithBackends(engine.WasmtimeLanguages, wt),
					engine.WithLogger(logger),
				)
				engine.MeasureInterrupt()
				_, _, _, _, _, err = e.Execute(ctx, wasmBytes, shape, []byte(`{}`))
				dp, dg, dt, _, _ := engine.InterruptStats()
				t.Logf("%s/%s: polls=%d maxGapFuel=%d maxGapTime=%s (from probe/loop on; the leading interval is censored)", shape, arm.name, dp, dg, dt)
				residue, isResidue := fuelResidue[shape]
				isResidue = isResidue && arm.name == "fuel"
				if isResidue {
					if err == nil || !strings.Contains(err.Error(), arm.want) {
						t.Fatalf("the residue row was not stopped by the %q kill: %v", arm.want, err)
					}
					got := caller.snapshot()
					if want := []string{"probe/loop"}; !reflect.DeepEqual(got, want) {
						t.Fatalf("the residue changed: recorded %v, want %v.\n\nIf inventory/cleanup is there, %q no longer holds: that is an improvement, not a breakage. Update this test (fuelResidue in interrupt_shapes_test.go), DIVERGENCES.md D1 and the limit paragraph in ABI.md.", got, want, residue)
					}
					return
				}
				if arm.name == "fuel" && !gapExempt[shape] && dg > engine.DefaultWasmtimeInterruptMarginFuel/2 {
					// A gap longer than the reserve passes only by the phase of the poll against the kill. Half the reserve
					// is the bound, so that a pass is not luck.
					t.Fatalf("the largest fuel between two polls was %d, over half of the %d reserve: size the shape so ONE operation is far smaller than the reserve (a single operation longer than the reserve is the documented limit and belongs in the single-operation test)", dg, engine.DefaultWasmtimeInterruptMarginFuel)
				}
				if err == nil {
					t.Fatal("the endless workflow returned without an error: nothing was killed, so this row measured nothing")
				}
				if arm.want != "" && !strings.Contains(err.Error(), arm.want) {
					t.Fatalf("stopped, but not by the %q kill: %v", arm.want, err)
				}
				want := []string{"probe/loop", "inventory/cleanup"}
				if shape == "spin_string_probe" {
					want = []string{"probe/start", "probe/loop", "inventory/cleanup"}
				}
				got := caller.snapshot()
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("recorded %v, want %v. err=%v logs=%s\n\nWithout probe/loop the setup used the whole budget (a sizing failure, not a result). "+
						"Without inventory/cleanup the kill did not reach the guest's interrupt poll and the hard trap ended it.", got, want, err, logs.String())
				}
				if strings.Contains(logs.String(), "could not be run") {
					t.Fatalf("the drain reported a failure although the defer ran. Logs:\n%s", logs.String())
				}
				if !strings.Contains(logs.String(), "ran the defers of a killed workflow") {
					t.Fatalf("the drain did not report running the defers. Logs:\n%s", logs.String())
				}
			})
		}
	}
}

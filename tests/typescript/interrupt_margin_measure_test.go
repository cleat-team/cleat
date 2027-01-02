//go:build measure

// SPIKE-FREE MEASUREMENT HARNESS -- cleat#3922. Build-tagged so it is not a test in the ordinary
// suite: the PostgreSQL Tier 2 job requires every top-level test in this package to RUN and PASS,
// and a harness that skips by default counted as a failure there.
//
// Run it with the tag:
//
//	go test -tags measure ./tests/typescript/ -run TestMeasureInterruptMargin -v
//
// It takes about a minute: twelve runs of an endless loop, two arms. Its output is the derivation
// for DefaultWasmtimeInterruptMarginFuel, DefaultWasmtimeInterruptMarginTime and the unwind grant;
// see the constants in engine/wasmtime_options.go.

package typescript

// cleat#3922: the measurement both interrupt margins are derived from.
//
// The soft kill stops a runaway guest by answering 1 from cleat_interrupt_requested once the budget
// it has left is at or below a reserve. Too small and the guest reaches the hard trap before the
// handler is asked again -- the very trap the soft kill exists to avoid. So each reserve has to be
// at least the largest gap the guest can run between two consecutive handler calls.
//
// TWO ARMS, because they cover different configurations:
//   - fuel:  fires when remaining fuel is at or below DefaultWasmtimeInterruptMarginFuel. Only
//     active when --wasm-instruction-limit is set; the flag defaults to 0.
//   - epoch: fires when the guest's remaining INSTANCE TIMEOUT is at or below
//     DefaultWasmtimeInterruptMarginTime. Always active, and the only arm a default operator has.
//
// The constants are NOT taken from this file: run it, and put what it prints into the defaults.
// Each workload loops for ever; the run ends on the arm under test, so what is measured is the
// observation cadence, not the policy.

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

func TestMeasureInterruptMargin(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/interrupt_workloads.ts"
	entries := []string{"spin_loop", "spin_native", "spin_json", "spin_string", "spin_string_big"}
	res := build(t, root, src, "spin_loop,spin_json,spin_string,spin_string_big,spin_native,spin_string_probe")
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasmBytes, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}

	modes := []struct {
		name string
		opts []engine.WasmtimeOption
	}{
		{"fuel", []engine.WasmtimeOption{engine.WithWasmtimeInstructionLimit(400_000_000)}},
		// No instruction limit: this is the default configuration, where the epoch fence is the kill.
		{"epoch", []engine.WasmtimeOption{engine.WithWasmtimeExecutionTimeout(2 * time.Second)}},
	}

	for _, entry := range entries {
		for _, mode := range modes {
			t.Run(entry+"/"+mode.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				rt, err := engine.NewRuntime(ctx, 0, 0)
				if err != nil {
					t.Fatalf("engine.NewRuntime: %v", err)
				}
				defer func() { _ = rt.Close(ctx) }()
				wt, err := engine.NewWasmtimeBackend(ctx, mode.opts...)
				if err != nil {
					t.Fatalf("engine.NewWasmtimeBackend: %v", err)
				}
				caller := &recordingCaller{}
				e := engine.NewEngine(rt, caller,
					engine.WithWorkflowID("wf-margin-"+entry),
					engine.WithDefName(entry),
					engine.WithDefVersion(1),
					engine.WithBackends(engine.WasmtimeLanguages, wt),
				)
				engine.MeasureInterrupt()
				start := time.Now()
				_, _, _, _, _, execErr := e.Execute(ctx, wasmBytes, entry, []byte(`{}`))
				elapsed := time.Since(start)
				polls, maxGapFuel, maxGapTime, maxUnwind, maxUnwindFuel := engine.InterruptStats()
				t.Logf("%s/%s: polls=%d maxFuelBetweenPolls=%d maxTimeBetweenPolls=%s maxUnwind=%s maxUnwindFuel=%d elapsed=%s callerSaw=%v err=%s",
					entry, mode.name, polls, maxGapFuel, maxGapTime, maxUnwind, maxUnwindFuel, elapsed.Round(time.Millisecond), caller.snapshot(), firstLine(execErr))
				if polls == 0 {
					t.Logf("%s/%s: THE HANDLER WAS NEVER CALLED (gap is at least the whole %s run)", entry, mode.name, elapsed.Round(time.Millisecond))
				}
			})
		}
	}
}

func firstLine(err error) string {
	if err == nil {
		return "<nil>"
	}
	s := err.Error()
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			return s[:i]
		}
	}
	return s
}

// TestMeasureInterruptGapPerShape is the cleat#4182 before/after table: every endless shape the kill test covers, on both
// arms, with the largest gap between two polls from the probe/loop marker on (setup excluded; see loopMarkingCaller) and whether the defer ran. Run it once
// on the shipped plugin and once on the control build:
//
//	CLEAT_SHIMS_OFF= go test -tags measure ./tests/typescript/ -run TestMeasureInterruptGapPerShape -count=1 -v
//	CLEAT_SHIMS_OFF=nativepoll REBUILD_PLUGIN=1 go test -tags measure ./tests/typescript/ -run TestMeasureInterruptGapPerShape -count=1 -v
//
// (the test still forces a plugin rebuild for both variants. Since cleat#3897 a control build has its own plugin file, so it is no
// longer needed to keep the second run off the first one's plugin.)
//
// WHAT THE FIGURE IS. maxGap is the largest COMPLETED interval between two consecutive polls after probe/loop. It does not
// include the LEADING interval (from probe/loop to the first poll) nor the TERMINAL interval (from the
// last poll to the end of the run): those are CENSORED, not measured, and an operation that never polls shows up as
// polls=0 or as a defer that did not run, not as a large gap. So it is not an upper bound on the loop's gap. The columns that
// say whether the loop was reached and how the run ended are printed beside it, because a row whose setup used the budget
// would otherwise read as a loop that polled.
func TestMeasureInterruptGapPerShape(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/defer_kill_shapes.ts"
	// REBUILD_PLUGIN is forced for BOTH variants, as it was when a control build's plugin was the file the next shipped build reused
	// (cleat#3897); each variant has its own plugin file now, so this only keeps the measurement off a stale one.
	env := []string{"REBUILD_PLUGIN=1", "CLEAT_SHIMS_OFF=" + os.Getenv("CLEAT_SHIMS_OFF")}
	res := build(t, root, src, strings.Join(interruptShapes, ","), env...)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasmBytes, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range interruptShapes {
		b := budgetFor(shape)
		for _, arm := range []struct {
			name string
			opts []engine.WasmtimeOption
		}{
			{"fuel", []engine.WasmtimeOption{engine.WithWasmtimeInstructionLimit(b.fuel)}},
			{"epoch", []engine.WasmtimeOption{engine.WithWasmtimeExecutionTimeout(b.epoch)}},
		} {
			func() {
				ctx := context.Background()
				rt, err := engine.NewRuntime(ctx, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rt.Close(ctx) }()
				wt, err := engine.NewWasmtimeBackend(ctx, arm.opts...)
				if err != nil {
					t.Fatal(err)
				}
				caller := &loopMarkingCaller{}
				e := engine.NewEngine(rt, caller, engine.WithWorkflowID("wf-gap-"+shape), engine.WithDefName(shape), engine.WithDefVersion(1),
					engine.WithBackends(engine.WasmtimeLanguages, wt))
				engine.MeasureInterrupt()
				start := time.Now()
				_, _, _, _, _, execErr := e.Execute(ctx, wasmBytes, shape, []byte(`{}`))
				elapsed := time.Since(start)
				polls, gapFuel, gapTime, _, _ := engine.InterruptStats()
				loop, ran := false, false
				for _, op := range caller.snapshot() {
					loop = loop || op == "probe/loop"
					ran = ran || op == "inventory/cleanup"
				}
				t.Logf("%-24s %-5s polls=%-7d maxCompletedGapFuel=%-10d maxCompletedGapTime=%-10s loopReached=%v defersRan=%v elapsed=%s end=%q",
					shape, arm.name, polls, gapFuel, gapTime, loop, ran, elapsed.Round(time.Millisecond), firstLine(execErr))
			}()
		}
	}
}

// TestMeasureNativePollOverhead reports what the native-work counting (cleat#4182) costs an ORDINARY finite workflow, on the
// shipped plugin against the control build: fuel to completion and wall time. Fuel is found by bisecting the instruction
// limit at which the workflow still returns (the engine exposes no consumed-fuel counter), so a figure carries the bisection
// tolerance and the kill reserve: a run finishes only if no poll sees the budget within 32M of the end. Run:
//
//	go test -tags measure ./tests/typescript/ -run TestMeasureNativePollOverhead -count=1 -v
func TestMeasureNativePollOverhead(t *testing.T) {
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/overhead_workloads.ts"
	entries := []string{"ovh_calls", "ovh_json", "ovh_sort_join", "ovh_text"}
	buildModule := func(env ...string) []byte {
		res := build(t, root, src, strings.Join(entries, ","), append(env, "REBUILD_PLUGIN=1")...)
		if res.exit != 0 {
			t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
		}
		b, err := os.ReadFile(res.module)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	control := buildModule("CLEAT_SHIMS_OFF=nativepoll")
	shipped := buildModule()
	// The plugin build is cached by mtime; leave the shipped one in place for whoever runs next.
	run := func(mod []byte, entry string, limit uint64) (time.Duration, error) {
		ctx := context.Background()
		rt, err := engine.NewRuntime(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rt.Close(ctx) }()
		wt, err := engine.NewWasmtimeBackend(ctx, engine.WithWasmtimeInstructionLimit(limit))
		if err != nil {
			t.Fatal(err)
		}
		e := engine.NewEngine(rt, &recordingCaller{}, engine.WithWorkflowID("wf-ovh-"+entry), engine.WithDefName(entry), engine.WithDefVersion(1),
			engine.WithBackends(engine.WasmtimeLanguages, wt))
		start := time.Now()
		_, _, _, _, _, err = e.Execute(ctx, mod, entry, []byte(`{}`))
		return time.Since(start), err
	}
	// fuel: the smallest limit, to 0.5%, at which the workflow returns.
	fuel := func(mod []byte, entry string) uint64 {
		hi := uint64(100_000_000)
		for {
			if _, err := run(mod, entry, hi); err == nil {
				break
			}
			hi *= 2
			if hi > 200_000_000_000 {
				t.Fatalf("%s did not finish in 200G fuel", entry)
			}
		}
		lo := hi / 2
		for hi-lo > hi/200 {
			mid := (lo + hi) / 2
			if _, err := run(mod, entry, mid); err == nil {
				hi = mid
			} else {
				lo = mid
			}
		}
		return hi
	}
	wall := func(mod []byte, entry string) time.Duration {
		var ds []time.Duration
		for i := 0; i < 7; i++ {
			d, err := run(mod, entry, 200_000_000_000)
			if err != nil {
				t.Fatalf("%s: %v", entry, err)
			}
			ds = append(ds, d)
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		return ds[len(ds)/2]
	}
	for _, entry := range entries {
		fc, fs := fuel(control, entry), fuel(shipped, entry)
		wc, ws := wall(control, entry), wall(shipped, entry)
		t.Logf("%-14s fuel control=%d shipped=%d (%+.1f%%)   wall(median of 7) control=%s shipped=%s (%+.1f%%)", entry, fc, fs,
			100*(float64(fs)-float64(fc))/float64(fc), wc.Round(time.Millisecond), ws.Round(time.Millisecond), 100*(float64(ws)-float64(wc))/float64(wc))
	}
}

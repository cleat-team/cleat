//go:build cgo && measure_5298

package engine

import (
	"os"
	"testing"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// cleat#5298 measurement: the peak resident memory of compiling ONE core module in this process against compiling it in the precompile child. Never compiled in CI (the build tag), and it does
// not skip: with the module path unset it FAILS, so a run that measured nothing cannot read as a pass.
//
//	CLEAT_MEASURE_5298_WASM=/path/to/module.wasm go test -tags measure_5298 -run 'TestMeasure5298/inprocess' ./engine/ -count=1 -v
//	CLEAT_MEASURE_5298_WASM=/path/to/module.wasm go test -tags measure_5298 -run 'TestMeasure5298/child'     ./engine/ -count=1 -v
//
// Each arm is its own process: ru_maxrss only rises, so a second arm in the same process would report the first one's peak.
func TestMeasure5298(t *testing.T) {
	path := os.Getenv("CLEAT_MEASURE_5298_WASM")
	if path == "" {
		t.Fatal("CLEAT_MEASURE_5298_WASM is not set: nothing was measured")
	}
	wasm, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read module: %v", err)
	}

	t.Run("inprocess", func(t *testing.T) {
		eng := newWasmtimeEngine(false, true)
		defer eng.Close()
		before := maxRSSKiB()
		start := time.Now()
		mod, err := wasmtime.NewModule(eng, wasm)
		wall := time.Since(start)
		after := maxRSSKiB()
		if err != nil {
			t.Fatalf("compile: %v", err)
		}
		defer mod.Close()
		t.Logf("MEASURE5298 arm=inprocess module_bytes=%d rss_before_kib=%d rss_after_kib=%d peak_delta_kib=%d wall_ms=%d", len(wasm), before, after, after-before, wall.Milliseconds())
	})

	// child is the child with parallel_compilation off (what the worker passes under 1 GiB, and the harness default); childparallel is it on, which is what the in-process compile does and what the
	// worker passes at 1 GiB and over, so it is the like-for-like arm.
	for _, arm := range []struct {
		name     string
		parallel bool
	}{{"child", false}, {"childparallel", true}} {
		arm := arm
		t.Run(arm.name, func(t *testing.T) { measureChild(t, wasm, arm.name, arm.parallel) })
	}
}

func measureChild(t *testing.T, wasm []byte, arm string, parallel bool) {
	{
		b, logs := newPrecompileBackend(t)
		b.precompiler.parallel = parallel
		// Baseline: the child's peak for a trivial module, which is the test binary's own start-up and not the compile.
		if _, err := b.compileModuleMiss("baseline", mustWat2Wasm(t, `(module (func (export "f")))`)); err != nil {
			t.Fatalf("baseline compile: %v\n%s", err, logs.String())
		}
		base := b.precompiler.lastRecord.Load()
		if base == nil {
			t.Fatal("no baseline record")
		}
		before := maxRSSKiB()
		start := time.Now()
		mod, err := b.compileModuleMiss("module", wasm)
		wall := time.Since(start)
		after := maxRSSKiB()
		if err != nil {
			t.Fatalf("child compile: %v\n%s", err, logs.String())
		}
		defer mod.Close()
		rec := b.precompiler.lastRecord.Load()
		if rec == nil || rec.PID == base.PID || b.precompiler.childCompiles.Load() != 2 {
			t.Fatalf("the module was not compiled by its own child (record %+v, childCompiles %d)", rec, b.precompiler.childCompiles.Load())
		}
		t.Logf("MEASURE5298 arm=%s module_bytes=%d parent_rss_before_kib=%d parent_rss_after_kib=%d parent_peak_delta_kib=%d child_max_rss_kib=%d baseline_child_max_rss_kib=%d child_delta_kib=%d artifact_bytes=%d child_compile_ms=%d wall_ms=%d",
			arm, len(wasm), before, after, after-before, rec.MaxRSSKiB, base.MaxRSSKiB, rec.MaxRSSKiB-base.MaxRSSKiB, rec.Bytes, rec.CompileMs, wall.Milliseconds())
	}
}

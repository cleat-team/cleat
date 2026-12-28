//go:build cgo

package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// cleat#5298. A core module (Go, Rust, Java, TypeScript) used to compile in the worker with no timeout, no memory check and no child, so a tenant's module could hang or kill the worker on
// its first run. It now takes the path a component takes: a child compiles it, and the worker deserializes the artifact. These tests reuse the child harness of
// a_component_compiled_in_a_child_process_test.go: the test binary is the child, and a fault is injected by environment, so every outcome below is a real child that really ran.
//
// What differs from a component, and is pinned here: a child that TIMES OUT is a refusal (an in-process compile cannot be stopped), and a module the child cannot compile is the module's own
// error (neither a fallback nor a refusal).

// coreWat is a go-classified core module that calls cleat_complete. n makes each one a different cache key and the same compile cost.
func coreWat(t *testing.T, n int) []byte {
	t.Helper()
	return mustWat2Wasm(t, fmt.Sprintf(`
(module
  (import "env" "cleat_complete" (func $cleat_complete (param i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 2048) "\"done\"")
  (data (i32.const 4096) "variant-%d")
  (func (export "_start")
    (drop (call $cleat_complete (i32.const 0) (i32.const 2048) (i32.const 6))))
)`, n))
}

// invalidCoreModule has the core magic and version and fails VALIDATION (a function returning an i32 with an empty body), which is what a module built to fail at compile looks like.
func invalidCoreModule(t *testing.T) []byte {
	t.Helper()
	b, err := wasmtime.Wat2Wasm(`(module (func (export "f") (result i32)))`)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	if isComponentWasm(b) || len(b) < 8 || string(b[:4]) != "\x00asm" {
		t.Fatalf("the fixture is not a core module: % x", b[:8])
	}
	if _, err := wasmtime.NewModule(wasmtime.NewEngine(), b); err == nil {
		t.Fatal("the fixture compiles, so it is not an invalid module")
	}
	return b
}

// countCoreCompiles counts the in-process core compiles, calling through to the real one. The child is another process, so it never moves this.
func countCoreCompiles(t *testing.T) *atomic.Int64 {
	t.Helper()
	var n atomic.Int64
	old := coreModuleCompileFunc
	coreModuleCompileFunc = func(e *wasmtime.Engine, w []byte) (*wasmtime.Module, error) {
		n.Add(1)
		return old(e, w)
	}
	t.Cleanup(func() { coreModuleCompileFunc = old })
	return &n
}

func runCore(b *wasmtimeBackend, wasm []byte) (*ExecResult, error) {
	return b.PerExecution(0).Execute(context.Background(), wasm, "_start", json.RawMessage(`{}`), &mockHostHandler{})
}

func mustRunCore(t *testing.T, b *wasmtimeBackend, wasm []byte, logs *capturedLog) *ExecResult {
	t.Helper()
	res, err := runCore(b, wasm)
	if err != nil {
		t.Fatalf("Execute: %v\n%s", err, logs.String())
	}
	if res == nil || res.Result != `"done"` {
		t.Fatalf("Execute result = %+v, want %q\n%s", res, `"done"`, logs.String())
	}
	return res
}

// executeBounded runs a core module and fails the test, instead of hanging it, if Execute does not return in 30 seconds. If it does not, the hung child is still the parent's own child, so its pid
// (written by the "hang" fault) is ours to kill, and only that pid is.
func executeBounded(t *testing.T, b *wasmtimeBackend, wasm []byte, pidFile string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := runCore(b, wasm)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 && pid != os.Getpid() {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
		t.Fatal("Execute was not returned within 30s: the child was not stopped by the timeout")
		return nil
	}
}

// 1. SERVED. The module is compiled by another process, once, and the worker never compiles it. CONTROL: a backend with neither option compiles it here, once, and does not wait on the shared slot.
func TestACoreModuleIsServedFromAChildsArtifactAndTheWorkerNeverCompilesIt(t *testing.T) {
	t.Setenv("CLEAT_PRECOMPILE_ENV_PROBE", "secret-the-child-must-not-see")
	inProcess := countCoreCompiles(t)
	b, logs := newPrecompileBackend(t)
	wasm := coreWat(t, 0)

	mustRunCore(t, b, wasm, logs)
	mustRunCore(t, b, wasm, logs) // a hit: nothing more is compiled by anyone

	if got := inProcess.Load(); got != 0 {
		t.Fatalf("the worker compiled the core module %d time(s) in-process, want 0 (served from a child's artifact)\n%s", got, logs.String())
	}
	if got := b.precompiler.childCompiles.Load(); got != 1 {
		t.Fatalf("childCompiles = %d, want 1: a parent-side zero alone proves nothing\n%s", got, logs.String())
	}
	if got := b.precompiler.spawns.Load(); got != 1 {
		t.Errorf("spawns = %d after two runs of one module, want 1: the second run must be a cache hit", got)
	}
	if got := b.precompiler.fallbacks.Load(); got != 0 {
		t.Errorf("fallbacks = %d, want 0\n%s", got, logs.String())
	}
	rec := b.precompiler.lastRecord.Load()
	if rec == nil {
		t.Fatal("no child record was kept")
	}
	if rec.Kind != "core" || rec.PID <= 0 || rec.PID == os.Getpid() || rec.Compiled != 1 || rec.Bytes <= 0 || rec.SHA256 == "" {
		t.Errorf("record = %+v, want a core compile by another process (this one is %d) with a size and a hash", rec, os.Getpid())
	}
	if !strings.Contains(logs.String(), "core module compiled in a child process") {
		t.Errorf("the worker did not log that a child compiled it:\n%s", logs.String())
	}

	// CONTROL: no options, so the same module is compiled here once, and a taken slot does not hold it up (no option, no semaphore).
	plain := newComponentBackend(t)
	t.Cleanup(func() { _ = plain.Close(context.Background()) })
	plain.componentCompileSem <- struct{}{}
	mustRunCore(t, plain, wasm, logs)
	if got := inProcess.Load(); got != 1 {
		t.Errorf("CONTROL: a backend with no precompiler compiled %d time(s) in-process, want 1 (so the 0 above is the child's doing)", got)
	}
}

// 2. The served module RUNS and answers what the in-process one does.
func TestACoreModuleServedFromAChildRunsAndAnswersAsTheInProcessOneDoes(t *testing.T) {
	b, logs := newPrecompileBackend(t)
	plain := newComponentBackend(t)
	t.Cleanup(func() { _ = plain.Close(context.Background()) })
	wasm := coreWat(t, 3)

	served, local := mustRunCore(t, b, wasm, logs), mustRunCore(t, plain, wasm, logs)
	if mustJSON(t, served) != mustJSON(t, local) {
		t.Errorf("a module loaded from a child's artifact answered %s, the in-process one %s", mustJSON(t, served), mustJSON(t, local))
	}
	if got := b.precompiler.childCompiles.Load(); got != 1 {
		t.Errorf("the comparison did not go through a child (childCompiles=%d)", got)
	}
}

// hangingBackend is a precompile backend whose child never finishes, with a timeout short enough to wait for.
func hangingBackend(t *testing.T, timeout time.Duration) (*wasmtimeBackend, *capturedLog, string) {
	t.Helper()
	b, logs := newPrecompileBackend(t)
	pidFile := filepath.Join(t.TempDir(), "hang.pid")
	b.precompiler.timeout = timeout
	b.precompiler.childEnv = []string{precompileFaultEnv + "=hang", precompileHangPIDFileEnv + "=" + pidFile}
	return b, logs, pidFile
}

// 3. TIMEOUT. A child that runs past the timeout is stopped, and the run is refused: not compiled in the worker, which could not stop that compile.
func TestACoreModuleCompileOverTheTimeoutIsStoppedAndRefusedNotCompiledInTheWorker(t *testing.T) {
	inProcess := countCoreCompiles(t)
	b, logs, pidFile := hangingBackend(t, time.Second)

	start := time.Now()
	err := executeBounded(t, b, coreWat(t, 0), pidFile)
	var ref *ComponentCompileRefusedError
	if !errors.As(err, &ref) || !errors.Is(err, ErrComponentCompileRefused) {
		t.Fatalf("a core compile over the timeout returned %v, want a ComponentCompileRefusedError\n%s", err, logs.String())
	}
	if ref.Reason != ComponentCompileRefusedTimeout || ref.ReasonLabel() != "timeout" || !ref.CoreModule || ref.Repeat || ref.Timeout != time.Second {
		t.Errorf("refusal = %+v, want reason timeout, a core module, not a repeat, bound 1s", ref)
	}
	if !strings.Contains(err.Error(), "--component-precompile-timeout") || !strings.Contains(err.Error(), "core module") {
		t.Errorf("the refusal does not name the flag and the kind: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Errorf("returned after %s for a 1s bound", elapsed)
	}
	if got := inProcess.Load(); got != 0 {
		t.Errorf("the worker compiled the module in-process %d time(s) after its child timed out: that compile cannot be stopped", got)
	}
	if got := b.precompiler.fallbacks.Load(); got != 0 {
		t.Errorf("fallbacks = %d, want 0: a timeout is a refusal for a core module", got)
	}
	if got := b.precompiler.refusals.Load(); got != 1 {
		t.Errorf("refusals = %d, want 1", got)
	}
	// If the child got as far as writing its pid, the timeout killed it: it is gone, and was reaped by the parent's Wait.
	if raw, rerr := os.ReadFile(pidFile); rerr == nil {
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && syscall.Kill(pid, 0) == nil {
			t.Errorf("the hung child %d is still running after the timeout", pid)
		}
	}
}

// 4. One attempt per module per window. Inside the window the same module is refused WITHOUT a child; another module is not affected; after the window a healthy child serves it. The window is
// read from a clock the test controls.
func TestACoreModuleWhoseChildTimedOutIsNotTriedAgainInsideTheWindow(t *testing.T) {
	inProcess := countCoreCompiles(t)
	b, logs, pidFile := hangingBackend(t, time.Second)
	p := b.precompiler
	clock := time.Unix(1_000_000, 0)
	p.now = func() time.Time { return clock }
	p.window = 10 * time.Minute
	a, other := coreWat(t, 0), coreWat(t, 1)

	if err := executeBounded(t, b, a, pidFile); !errors.Is(err, ErrComponentCompileRefused) {
		t.Fatalf("first attempt: %v\n%s", err, logs.String())
	}
	clock = clock.Add(3 * time.Minute)
	err := executeBounded(t, b, a, pidFile)
	var ref *ComponentCompileRefusedError
	if !errors.As(err, &ref) || !ref.Repeat || ref.RetryAfter != 7*time.Minute || ref.Reason != ComponentCompileRefusedTimeout || !ref.CoreModule {
		t.Fatalf("second attempt = %v (%+v), want a repeat timeout refusal of a core module retrying in 7m", err, ref)
	}
	if got := p.spawns.Load(); got != 1 {
		t.Errorf("spawns = %d after a refusal inside the window, want still 1: a child was started for a module refused moments ago", got)
	}
	// KNOWN NEGATIVE: a different module has its own window.
	if err := executeBounded(t, b, other, pidFile); !errors.Is(err, ErrComponentCompileRefused) || p.spawns.Load() != 2 {
		t.Errorf("a different module: err=%v spawns=%d, want a fresh attempt (2 spawns) that was refused", err, p.spawns.Load())
	}
	// After the window, with a healthy child, the module is served.
	clock = clock.Add(8 * time.Minute)
	p.childEnv = nil
	p.timeout = 5 * time.Minute
	if err := executeBounded(t, b, a, pidFile); err != nil {
		t.Fatalf("after the window with a healthy child: %v\n%s", err, logs.String())
	}
	if p.childCompiles.Load() != 1 || inProcess.Load() != 0 {
		t.Errorf("child=%d in-process=%d, want served by a child (1, 0)", p.childCompiles.Load(), inProcess.Load())
	}
	p.mu.Lock()
	_, stillRefused := p.refusedUntil[moduleCacheKey(a)]
	p.mu.Unlock()
	if stillRefused {
		t.Error("the expired refusal was not forgotten")
	}
}

// 5. A child killed by SIGKILL (the out-of-memory killer) is refused, not retried in the worker.
func TestACoreModuleWhoseChildWasKilledIsRefusedNotCompiledInTheWorker(t *testing.T) {
	inProcess := countCoreCompiles(t)
	b, logs := newPrecompileBackend(t)
	b.precompiler.childEnv = []string{precompileFaultEnv + "=kill-self"}

	_, err := runCore(b, coreWat(t, 0))
	var ref *ComponentCompileRefusedError
	if !errors.As(err, &ref) || ref.ReasonLabel() != "child_killed" || !ref.CoreModule || ref.Repeat {
		t.Fatalf("a killed child returned %v (%+v), want a child_killed refusal of a core module\n%s", err, ref, logs.String())
	}
	if !strings.Contains(err.Error(), "core module") || strings.Contains(err.Error(), "Compiling the component") {
		t.Errorf("the refusal talks about the wrong kind: %v", err)
	}
	if inProcess.Load() != 0 || b.precompiler.fallbacks.Load() != 0 || b.precompiler.refusals.Load() != 1 {
		t.Errorf("in-process=%d fallbacks=%d refusals=%d, want 0, 0, 1: that compile is the one that kills a container", inProcess.Load(), b.precompiler.fallbacks.Load(), b.precompiler.refusals.Load())
	}
}

// 6. A child that FAILS (cannot run, or writes what the worker will not accept) falls back to the worker, above the headroom, counted, with the hook told why.
func TestACoreModuleWhoseChildFailedFallsBackToTheWorkerAboveTheHeadroom(t *testing.T) {
	for _, tc := range []struct{ fault, reason string }{
		{"unknown-fault", "child_exit"},
		{"truncate-rehash", "deserialize"}, // size and hash agree with the file: only the engine can refuse it
		{"flip-keep-record", "artifact"},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			inProcess := countCoreCompiles(t)
			var mu sync.Mutex
			var reasons []string
			b, logs := newPrecompileBackend(t)
			b.precompiler.onFallback = func(r string) { mu.Lock(); reasons = append(reasons, r); mu.Unlock() }
			b.precompiler.childEnv = []string{precompileFaultEnv + "=" + tc.fault}
			_, h := newFakeHeadroom(1 << 30)
			b.compileHeadroom = h

			mustRunCore(t, b, coreWat(t, 0), logs)

			if got := inProcess.Load(); got != 1 {
				t.Errorf("in-process compiles = %d, want 1: a refused artifact is replaced by an in-process compile\n%s", got, logs.String())
			}
			if b.precompiler.fallbacks.Load() != 1 || b.precompiler.childCompiles.Load() != 0 {
				t.Errorf("fallbacks=%d child=%d, want 1 and 0", b.precompiler.fallbacks.Load(), b.precompiler.childCompiles.Load())
			}
			mu.Lock()
			defer mu.Unlock()
			if len(reasons) != 1 || reasons[0] != tc.reason {
				t.Errorf("the fallback hook was told %v, want [%s]", reasons, tc.reason)
			}
			if out := logs.String(); !strings.Contains(out, "core module precompile in a child failed") {
				t.Errorf("the fallback was not logged as one:\n%s", out)
			}
		})
	}
}

// 7. THE IN-PROCESS CORE COMPILE IS HEADROOM-GATED, both with precompile off and as the fallback after a child that failed.
func TestAnInProcessCoreCompileBelowTheHeadroomIsRefused(t *testing.T) {
	inProcess := countCoreCompiles(t)

	t.Run("precompile off", func(t *testing.T) {
		b := newComponentBackend(t)
		t.Cleanup(func() { _ = b.Close(context.Background()) })
		f, h := newFakeHeadroom(100 << 20)
		b.compileHeadroom = h
		before := inProcess.Load()

		_, err := runCore(b, coreWat(t, 0))
		var ref *ComponentCompileRefusedError
		if !errors.As(err, &ref) || ref.Reason != ComponentCompileRefusedLowHeadroom || !ref.CoreModule || ref.Repeat {
			t.Fatalf("a core compile with 100 MiB left returned %v (%+v), want a low_headroom refusal of a core module", err, ref)
		}
		if !strings.Contains(err.Error(), "core module") {
			t.Errorf("the refusal does not say what it refused: %v", err)
		}
		if got := inProcess.Load() - before; got != 0 {
			t.Fatalf("the core module was compiled %d time(s) although the container had 100 MiB left of the 256 it needs", got)
		}
		// The same module inside the window is answered without reading the memory again.
		reads := f.reads.Load()
		if _, err = runCore(b, coreWat(t, 0)); !errors.As(err, &ref) || !ref.Repeat || f.reads.Load() != reads {
			t.Errorf("the repeat was %v with %d more memory reads, want a repeat refusal and none", err, f.reads.Load()-reads)
		}
		// CONTROL: room came back, and a different module compiles, so the refusals above were the memory's doing and not a compile that cannot run.
		f.avail.Store(1 << 30)
		if _, err := runCore(b, coreWat(t, 1)); err != nil || inProcess.Load()-before != 1 {
			t.Errorf("CONTROL: with 1 GiB left a core module returned %v after %d compiles, want it to run after 1", err, inProcess.Load()-before)
		}
	})
	t.Run("the fallback after a failed child", func(t *testing.T) {
		b, logs := newPrecompileBackend(t)
		b.precompiler.childEnv = []string{precompileFaultEnv + "=unknown-fault"}
		_, h := newFakeHeadroom(100 << 20)
		b.compileHeadroom = h
		before := inProcess.Load()

		_, err := runCore(b, coreWat(t, 2))
		var ref *ComponentCompileRefusedError
		if !errors.As(err, &ref) || ref.Reason != ComponentCompileRefusedLowHeadroom || !ref.CoreModule {
			t.Fatalf("the fallback below the headroom returned %v, want a low_headroom refusal\n%s", err, logs.String())
		}
		if inProcess.Load() != before || b.precompiler.fallbacks.Load() != 1 {
			t.Errorf("in-process compiles +%d, fallbacks %d, want +0 and 1 (the child failed, the fallback was refused)", inProcess.Load()-before, b.precompiler.fallbacks.Load())
		}
	})
}

// 8. FUEL BINDS THE ARTIFACT, for a core module too: an artifact compiled with fuel is not loaded by an engine without it.
func TestACoreArtifactWithADifferentFuelSettingIsNotLoaded(t *testing.T) {
	inProcess := countCoreCompiles(t)
	nonzero := uint64(1_000_000)
	b, logs := newPrecompileBackend(t)
	b.precompiler.childInstructionLimit = &nonzero

	mustRunCore(t, b, coreWat(t, 0), logs)
	if inProcess.Load() != 1 || b.precompiler.fallbacks.Load() != 1 || b.precompiler.childCompiles.Load() != 0 {
		t.Errorf("a fuel-on artifact was not refused by a fuel-off worker (in-process=%d fallbacks=%d child=%d)\n%s",
			inProcess.Load(), b.precompiler.fallbacks.Load(), b.precompiler.childCompiles.Load(), logs.String())
	}
	if !strings.Contains(logs.String(), "deserialize") {
		t.Errorf("the fallback did not name the deserialize stage:\n%s", logs.String())
	}
}

// 9. PerExecution copies share the cache: a module compiled for one run is a hit for the next, and racing runs spawn one child.
func TestACoreModuleCompiledByOnePerExecutionCopyIsACacheHitForAnother(t *testing.T) {
	b, logs := newPrecompileBackend(t)
	wasm := coreWat(t, 0)
	mustRunCore(t, b, wasm, logs)
	mustRunCore(t, b, wasm, logs)
	if got := b.precompiler.spawns.Load(); got != 1 {
		t.Fatalf("two PerExecution copies spawned %d children, want 1\n%s", got, logs.String())
	}

	racing := coreWat(t, 1)
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = runCore(b, racing)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("racer %d: %v", i, err)
		}
	}
	if got := b.precompiler.spawns.Load(); got != 2 {
		t.Errorf("spawns = %d after four racers on one new module, want 2 in all", got)
	}
}

// 10. THE CHILD'S ENTRY POINT, with --kind.
func TestTheChildEntryPointCompilesACoreModuleAndRefusesTheWrongKind(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	core, comp, bad := write("core.wasm", coreWat(t, 0)), write("comp.wasm", distinctComponent(t, 0)), write("bad.wasm", invalidCoreModule(t))
	run := func(args ...string) (int, string, string) {
		var so, se bytes.Buffer
		rc := RunSerializeComponentChild(args, &so, &se)
		return rc, so.String(), se.String()
	}

	if rc, _, msg := run(comp, filepath.Join(dir, "o1"), "--kind=core"); rc != 2 || !strings.Contains(msg, "Component Model") {
		t.Errorf("--kind=core on a component exited %d (%q), want 2 naming the mismatch", rc, msg)
	}
	if rc, _, msg := run(core, filepath.Join(dir, "o2"), "--kind=bogus"); rc != 2 || !strings.Contains(msg, "--kind") {
		t.Errorf("--kind=bogus exited %d (%q), want 2", rc, msg)
	}
	if rc, _, msg := run(core, filepath.Join(dir, "o3")); rc == 0 {
		t.Errorf("a core module with the default kind (component) exited 0 (%q)", msg)
	}
	if rc, _, msg := run(bad, filepath.Join(dir, "o4"), "--kind=core"); rc != childExitModuleInvalid || strings.TrimSpace(msg) == "" || childExitModuleInvalid == 2 {
		t.Errorf("an invalid core module exited %d (%q), want %d with the error on stderr, and not 2", rc, msg, childExitModuleInvalid)
	}
	if _, err := os.Stat(filepath.Join(dir, "o4")); err == nil {
		t.Error("an artifact was written for a module that did not compile")
	}

	out := filepath.Join(dir, "o5")
	rc, so, msg := run(core, out, "--kind=core")
	if rc != 0 {
		t.Fatalf("a valid core module exited %d: %s", rc, msg)
	}
	var rec componentChildRecord
	if err := json.Unmarshal([]byte(so), &rec); err != nil || rec.Kind != "core" {
		t.Errorf("record %q (%v), want kind core", so, err)
	}
	data, err := os.ReadFile(out)
	if err != nil || int64(len(data)) != rec.Bytes || sha256Hex(data) != rec.SHA256 {
		t.Errorf("the artifact does not match its record (%v)", err)
	}
	eng := newWasmtimeEngine(false, true)
	defer eng.Close()
	if _, err := wasmtime.NewModuleDeserialize(eng, data); err != nil {
		t.Errorf("the artifact does not deserialize into an engine configured as the worker's: %v", err)
	}

	if rc, so, msg := run(comp, filepath.Join(dir, "o6")); rc != 0 || !strings.Contains(so, `"kind":"component"`) {
		t.Errorf("a component with the default kind exited %d (%q, %q), want 0 and kind component", rc, so, msg)
	}
}

// 12. A module the child could not compile is the module's own compile error. It is not a fallback (no second, uncancellable compile in the worker), not a refusal, and not counted.
func TestAnInvalidCoreModuleIsACompileErrorNotAFallback(t *testing.T) {
	inProcess := countCoreCompiles(t)
	b, logs := newPrecompileBackend(t)
	hookCalled := false
	b.precompiler.onFallback = func(string) { hookCalled = true }

	_, err := runCore(b, invalidCoreModule(t))
	if err == nil || !strings.Contains(err.Error(), "host: compile:") {
		t.Fatalf("an invalid core module returned %v, want a host: compile error\n%s", err, logs.String())
	}
	if errors.Is(err, ErrComponentCompileRefused) {
		t.Errorf("an invalid module was refused (%v): it would be released and retried forever", err)
	}
	if inProcess.Load() != 0 {
		t.Errorf("the worker compiled the broken module itself %d time(s), want 0", inProcess.Load())
	}
	if b.precompiler.fallbacks.Load() != 0 || hookCalled || b.precompiler.refusals.Load() != 0 || b.precompiler.spawns.Load() != 1 {
		t.Errorf("fallbacks=%d hook=%v refusals=%d spawns=%d, want 0, false, 0, 1", b.precompiler.fallbacks.Load(), hookCalled, b.precompiler.refusals.Load(), b.precompiler.spawns.Load())
	}
	if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("an invalid module logged above DEBUG:\n%s", logs.String())
	}
}

// 13. A core module that waits for the compile slot behind another compile, and whose deadline passes while it waits, never starts: the compile runs BEFORE configureStore, so a spent deadline
// reaches its check. Compiled after it, the guest would start on a budget armed before the wait.
func TestACoreModuleWhoseDeadlineWasSpentWaitingToCompileNeverStarts(t *testing.T) {
	b, logs := newPrecompileBackend(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	b.componentCompileSem <- struct{}{} // another tenant's compile holds the one slot
	released := make(chan struct{})
	go func() {
		<-ctx.Done()
		<-b.componentCompileSem
		close(released)
	}()

	res, err := b.PerExecution(0).Execute(ctx, coreWat(t, 0), "_start", json.RawMessage(`{}`), &mockHostHandler{})
	<-released
	if !errors.Is(err, errDeadlineBeforeGuest) {
		t.Fatalf("a core module whose deadline passed while it waited returned %v (result %+v), want errDeadlineBeforeGuest: the guest must not start\n%s", err, res, logs.String())
	}
	if res != nil {
		t.Errorf("a result was returned for a guest that must not have started: %+v", res)
	}
}

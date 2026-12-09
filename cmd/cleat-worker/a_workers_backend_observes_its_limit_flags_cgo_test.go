//go:build cgo

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v48"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4219. #4217's test observes the memory limit of a real backend built from wasmtimeOptionsFromFlags. The other options that function builds from flags
// were observed by nothing: deleting the instance-timeout line left every test green. Each test below builds a real backend from the same function, the way
// the worker does, and observes one flag by a value the backend PRINTS or HOLDS (an error's text, a logged attribute, a cache's entry count) and never by how
// long anything took. The waits are hang guards only. The flags are package globals, so none of these tests is parallel, and each pins every flag it does not
// vary. The file is cgo-only because the wasmtime backend and wasmtime.Wat2Wasm are.

// recordingHandler keeps every record, so an attribute is read as a value and not parsed back out of text.
type recordingHandler struct {
	mu   *sync.Mutex
	recs *[]slog.Record
}

func newRecordingHandler() *recordingHandler {
	return &recordingHandler{mu: &sync.Mutex{}, recs: &[]slog.Record{}}
}
func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	*h.recs = append(*h.recs, r.Clone())
	return nil
}
func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }
func (h *recordingHandler) snapshot() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]slog.Record(nil), *h.recs...)
}

// workersBackend builds a wasmtime backend from wasmtimeOptionsFromFlags and an engine that routes the wasmtime languages to it, as runOnTheWorkersBackend does.
func workersBackend(t *testing.T, logger *slog.Logger) (*engine.Engine, engine.WasmBackend) {
	t.Helper()
	ctx := context.Background()
	rt, err := engine.NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := engine.NewWasmtimeBackend(ctx, wasmtimeOptionsFromFlags(logger)...)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })
	return engine.NewEngine(rt, noopCaller{}, engine.WithBackends(engine.WasmtimeLanguages, wt)), wt
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func mustWat(t *testing.T, src string) []byte {
	t.Helper()
	b, err := wasmtime.Wat2Wasm(src)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	return b
}

// runBounded runs the module's "run" export with a background context (so no workflow deadline can take over the fence) and waits at most bound. The bound is a
// hang guard: it names what it waited for, and no test compares elapsed time.
func runBounded(t *testing.T, eng *engine.Engine, wasm []byte, bound time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, _, _, _, _, err := eng.Execute(context.Background(), wasm, "run", []byte(`{}`))
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(bound):
		t.Fatalf("Execute of a spinning guest did not return within %s: no limit stopped it", bound)
		return nil
	}
}

const spinRunWat = `
(module
  (memory (export "memory") 1)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (loop $l (br $l))
    unreachable))`

const spinRunAndSpinDrainWat = `
(module
  (memory (export "memory") 1)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (loop $l (br $l))
    unreachable)
  (func (export "__cleat_run_deferred") (result i64)
    (loop $l (br $l))
    (i64.const 0)))`

// cacheModuleWat is a module that returns cleanly with an empty result. i makes each module distinct, and pad inflates the wasm length (a data segment is not
// compiled code, so it costs bytes and not compile time).
func cacheModuleWat(i, pad int) string {
	return fmt.Sprintf(`
(module
  (memory (export "memory") %d)
  (data (i32.const %d) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (i32.const %d))
    (i64.const 0)))`, pad/65536+2, 1024, strings.Repeat("x", pad), i)
}

func pinLimitFlags(t *testing.T) {
	t.Helper()
	for _, n := range []string{"wasm-instance-timeout", "wasm-instruction-limit", "wasm-defer-budget", "wasm-module-cache-max-entries", "wasm-module-cache-max-mb", "wasm-memory-max-mb"} {
		stockFlag(t, n)
	}
}

func mustContain(t *testing.T, row string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: the run returned no error, want one containing %q", row, want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("%s: error %q does not contain %q", row, err, want)
	}
}

func mustNotContain(t *testing.T, row string, err error, bad string) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), bad) {
		t.Fatalf("%s: error %q contains %q", row, err, bad)
	}
}

// --wasm-instance-timeout. The fence's error prints the configured duration, which is what differs between the rows. The stock 30s is not run (it would hold
// the test 30s): its value is compared with the engine's constant by every_engine_default_has_one_owner_test.go.
func TestAWorkersBackendStopsASpinningGuestWithTheFlagsInstanceTimeout(t *testing.T) {
	pinLimitFlags(t)
	wasm := mustWat(t, spinRunWat)

	setFlag(t, "wasm-instance-timeout", "250ms")
	eng, _ := workersBackend(t, discardLogger())
	err := runBounded(t, eng, wasm, 10*time.Second)
	mustContain(t, "250ms (the floor)", err, "execution time limit exceeded (250ms wall-clock budget; configure with --wasm-instance-timeout)")

	// Negative control: another value changes what the error prints.
	setFlag(t, "wasm-instance-timeout", "400ms")
	eng, _ = workersBackend(t, discardLogger())
	err = runBounded(t, eng, wasm, 10*time.Second)
	mustContain(t, "400ms", err, "(400ms wall-clock budget;")
	mustNotContain(t, "400ms", err, "(250ms")
}

// --wasm-instruction-limit. Stock (0) is no fuel, so the fence ends the loop; a limit ends it with the fuel error, which prints the configured limit.
func TestAWorkersBackendEndsALoopWithTheFuelErrorOnlyWhenItsInstructionLimitFlagIsSet(t *testing.T) {
	pinLimitFlags(t)
	wasm := mustWat(t, spinRunWat)

	setFlag(t, "wasm-instance-timeout", "250ms")
	eng, _ := workersBackend(t, discardLogger())
	err := runBounded(t, eng, wasm, 10*time.Second)
	mustContain(t, "stock limit", err, "execution time limit exceeded (250ms")
	mustNotContain(t, "stock limit", err, "instruction limit exceeded")

	setFlag(t, "wasm-instance-timeout", "2s")
	setFlag(t, "wasm-instruction-limit", "10000")
	eng, _ = workersBackend(t, discardLogger())
	err = runBounded(t, eng, wasm, 10*time.Second)
	mustContain(t, "limit 10000", err, "instruction limit exceeded (10000 fuel units;")

	setFlag(t, "wasm-instruction-limit", "20000")
	eng, _ = workersBackend(t, discardLogger())
	err = runBounded(t, eng, wasm, 10*time.Second)
	mustContain(t, "limit 20000", err, "(20000 fuel units;")
	mustNotContain(t, "limit 20000", err, "(10000 ")
}

// --wasm-defer-budget, and WithWasmtimeLogger (the record is read from the handler the worker's logger would be). The budget is read from the Warn record the
// drain of a killed guest logs, as the value it was given.
func TestAWorkersBackendBoundsAKilledGuestsDefersByItsDeferBudgetFlagAndLogsToTheWorkersLogger(t *testing.T) {
	pinLimitFlags(t)
	wasm := mustWat(t, spinRunAndSpinDrainWat)
	setFlag(t, "wasm-instance-timeout", "250ms")

	const msg = "a killed workflow's defers could not be run"
	row := func(name, budget string, want time.Duration) {
		t.Helper()
		if budget == "" {
			stockFlag(t, "wasm-defer-budget")
		} else {
			setFlag(t, "wasm-defer-budget", budget)
		}
		h := newRecordingHandler()
		eng, _ := workersBackend(t, slog.New(h))
		err := runBounded(t, eng, wasm, 15*time.Second)
		mustContain(t, name, err, "execution time limit exceeded (250ms")
		var got []time.Duration
		var seen []string
		for _, r := range h.snapshot() {
			seen = append(seen, r.Message)
			if r.Message != msg {
				continue
			}
			r.Attrs(func(a slog.Attr) bool {
				if a.Key == "defer_budget" {
					got = append(got, a.Value.Duration())
				}
				return true
			})
		}
		if len(got) != 1 {
			t.Fatalf("%s: %d records %q with a defer_budget, want 1; every record the worker's logger saw: %q", name, len(got), msg, seen)
		}
		if got[0] != want {
			t.Fatalf("%s: defer_budget = %s, want %s", name, got[0], want)
		}
	}
	row("300ms", "300ms", 300*time.Millisecond)
	row("700ms, negative control", "700ms", 700*time.Millisecond)
	row("stock", "", engine.DefaultWasmtimeDeferBudget)
}

func cacheEntries(t *testing.T, wt engine.WasmBackend) interface {
	CompiledModuleCacheEntries() int
	CompiledModuleCacheBytes() int64
} {
	t.Helper()
	c, ok := wt.(interface {
		CompiledModuleCacheEntries() int
		CompiledModuleCacheBytes() int64
	})
	if !ok {
		t.Fatalf("%T does not expose its compiled-module cache occupancy", wt)
	}
	return c
}

// --wasm-module-cache-max-entries, observed by how many compiled modules the backend holds after three distinct modules ran.
func TestAWorkersBackendKeepsNoMoreCompiledModulesThanItsCacheEntriesFlag(t *testing.T) {
	pinLimitFlags(t)
	for _, c := range []struct {
		name, flag string
		want       int
	}{{"stock (100)", "", 3}, {"2", "2", 2}, {"3, negative control", "3", 3}} {
		if c.flag == "" {
			stockFlag(t, "wasm-module-cache-max-entries")
		} else {
			setFlag(t, "wasm-module-cache-max-entries", c.flag)
		}
		eng, wt := workersBackend(t, discardLogger())
		for i := 1; i <= 3; i++ {
			if err := runBounded(t, eng, mustWat(t, cacheModuleWat(i, 0)), 30*time.Second); err != nil {
				t.Fatalf("%s: PRECONDITION: module %d must run to completion to be compiled and cached: %v", c.name, i, err)
			}
		}
		if got := cacheEntries(t, wt).CompiledModuleCacheEntries(); got != c.want {
			t.Fatalf("%s: the backend holds %d compiled modules, want %d", c.name, got, c.want)
		}
	}
}

// --wasm-module-cache-max-mb, including the << 20 that turns it into bytes: two modules that fit under 2 MiB together and not under 1 MiB.
func TestAWorkersBackendEvictsPastItsCacheMegabytesFlag(t *testing.T) {
	pinLimitFlags(t)
	w1, w2 := mustWat(t, cacheModuleWat(1, 160<<10)), mustWat(t, cacheModuleWat(2, 160<<10))
	e1, e2 := engine.CompiledSizeEstimate(len(w1)), engine.CompiledSizeEstimate(len(w2))
	if e1 > 1<<20 || e2 > 1<<20 || e1+e2 <= 1<<20 {
		t.Fatalf("PRECONDITION: each estimate must be <= 1 MiB and the pair above it, or no row decides anything (got %d and %d)", e1, e2)
	}
	for _, c := range []struct {
		name, flag string
		want       int
	}{{"stock (1024)", "", 2}, {"1", "1", 1}, {"2, negative control", "2", 2}} {
		if c.flag == "" {
			stockFlag(t, "wasm-module-cache-max-mb")
		} else {
			setFlag(t, "wasm-module-cache-max-mb", c.flag)
		}
		eng, wt := workersBackend(t, discardLogger())
		for i, w := range [][]byte{w1, w2} {
			if err := runBounded(t, eng, w, 30*time.Second); err != nil {
				t.Fatalf("%s: PRECONDITION: module %d must run to completion to be cached: %v", c.name, i+1, err)
			}
		}
		cache := cacheEntries(t, wt)
		if got := cache.CompiledModuleCacheEntries(); got != c.want {
			t.Fatalf("%s: the backend holds %d compiled modules (%d estimated bytes), want %d", c.name, got, cache.CompiledModuleCacheBytes(), c.want)
		}
		if c.flag == "1" && cache.CompiledModuleCacheBytes() > 1<<20 {
			t.Fatalf("%s: %d estimated bytes held, over the 1 MiB bound", c.name, cache.CompiledModuleCacheBytes())
		}
	}
}

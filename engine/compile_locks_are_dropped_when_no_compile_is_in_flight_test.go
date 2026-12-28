//go:build cgo

package engine

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// cleat#5302. The backend's compileLocks kept one entry per key it had ever compiled. These run the
// two real compile paths, core module and component, and read the table's size afterwards.

func TestConcurrentCompilesOfOneCoreModuleShareOneModule(t *testing.T) {
	b := newComponentBackend(t)
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	exec := b.PerExecution(0).(*wasmtimeBackend)

	const rounds, racers = 20, 8
	for r := 0; r < rounds; r++ {
		wasm, err := wasmtime.Wat2Wasm(fmt.Sprintf(`(module (func (export "f%d")))`, r))
		if err != nil {
			t.Fatalf("Wat2Wasm(round %d): %v", r, err)
		}
		key := moduleCacheKey(wasm)

		start := make(chan struct{})
		mods := make([]*wasmtime.Module, racers)
		errs := make([]error, racers)
		var wg sync.WaitGroup
		for i := 0; i < racers; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				mods[i], errs[i] = exec.loadOrCompileModule(key, wasm, time.Now())
			}(i)
		}
		close(start)
		wg.Wait()

		for i := range mods {
			if errs[i] != nil {
				t.Fatalf("round %d racer %d: %v", r, i, errs[i])
			}
			// A second compile of one key returns its own module, so a different pointer is a second compile.
			if mods[i] != mods[0] {
				t.Fatalf("round %d: racers got different modules for one key, so it was compiled more than once", r)
			}
		}
	}
	if got := b.moduleCache.len(); got != rounds {
		t.Errorf("the module cache holds %d modules after %d distinct ones, want %d", got, rounds, rounds)
	}
	if got := b.compileLocks.sizeForTest(); got != 0 {
		t.Errorf("%d compile-lock entries remain after every compile finished, want 0", got)
	}
}

func TestAFailedCompileLeavesNoCompileLock(t *testing.T) {
	b := newComponentBackend(t)
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	bad := []byte("\x00asm\x01\x00\x00\x00garbage")
	key := moduleCacheKey(bad)

	for i := 0; i < 2; i++ {
		if _, err := b.loadOrCompileModule(key, bad, time.Now()); err == nil {
			t.Fatalf("attempt %d: compiling garbage returned no error", i)
		}
	}
	if got := b.compileLocks.sizeForTest(); got != 0 {
		t.Errorf("%d compile-lock entries remain after two failed compiles, want 0: a failed compile is never cached or evicted, so only the lock's own release can drop its entry", got)
	}
	if got := b.moduleCache.len(); got != 0 {
		t.Errorf("a failed compile left %d module(s) in the cache, want 0", got)
	}
}

func TestEvictedComponentsLeaveNoCompileLocks(t *testing.T) {
	b := newComponentBackend(t, WithWasmtimeModuleCacheMaxEntries(1))
	t.Cleanup(func() { _ = b.Close(context.Background()) })

	for n := 0; n < 5; n++ {
		runComponent(t, b, distinctComponent(t, n))
	}
	if got := b.moduleCache.len(); got != 1 {
		t.Errorf("the cache holds %d entries with a bound of 1, want 1", got)
	}
	if got := compilesOf(b); got != 5 {
		t.Errorf("5 distinct components compiled %d time(s), want 5", got)
	}
	if got := b.compileLocks.sizeForTest(); got != 0 {
		t.Errorf("%d compile-lock entries remain after 5 components were compiled and 4 evicted, want 0", got)
	}

	// Concurrent first calls of one more component still compile it once, then leave nothing behind.
	wasm := distinctComponent(t, 5)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			runComponent(t, b, wasm)
		}()
	}
	close(start)
	wg.Wait()
	if got := compilesOf(b); got != 6 {
		t.Errorf("8 concurrent first calls of one component brought the compile count to %d, want 6 (5 before, one more)", got)
	}
	if got := b.compileLocks.sizeForTest(); got != 0 {
		t.Errorf("%d compile-lock entries remain after the concurrent calls, want 0", got)
	}
}

// Pruning the lock table does not touch the eviction hook: it still receives the CodeID of every
// evicted key, once each and in order.
func TestAnEvictionHookStillSeesEveryEvictedKeyWithCompileLocksPruned(t *testing.T) {
	b := newComponentBackend(t, WithWasmtimeModuleCacheMaxEntries(1))
	t.Cleanup(func() { _ = b.Close(context.Background()) })

	var mu sync.Mutex
	var seen []string
	b.OnModuleEvicted(func(codeID string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, codeID)
	})

	for n := 0; n < 3; n++ {
		runComponent(t, b, distinctComponent(t, n))
	}

	mu.Lock()
	got := append([]string(nil), seen...)
	mu.Unlock()
	want := []string{CodeID(distinctComponent(t, 0)), CodeID(distinctComponent(t, 1))}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("the eviction hook saw %v, want %v (components 0 and 1, in order, once each)", got, want)
	}
	if n := b.compileLocks.sizeForTest(); n != 0 {
		t.Errorf("%d compile-lock entries remain, want 0", n)
	}
}

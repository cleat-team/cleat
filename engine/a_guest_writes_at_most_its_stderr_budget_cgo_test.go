//go:build cgo

// The two module paths a guest's stderr can take, each run through a real wasmtime store and bounded by the same budget (cleat#5301): a core
// module writing to fd 2 with WASI preview 1's fd_write, and a component writing to wasi:cli/stderr. The pure-Go writer is tested without cgo in
// a_guest_writes_at_most_its_stderr_budget_test.go; what is shown here is that wasmtime's callback reaches it on each path and that nothing
// reaches the host's own stderr instead.
//
// No row skips: both guests are built in this file or committed under testdata/guest_stderr, so no toolchain is needed.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

// lockedBuffer is a sink the test reads while wasmtime may still hold the writer.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const (
	guestStderrChunks    = 20
	guestStderrChunkSize = 1000
)

// guestStderrPattern is the 20,000 bytes either guest writes: the pattern 0123456789 repeated, so a byte's value says where in the stream it was.
func guestStderrPattern(n int) string {
	return strings.Repeat("0123456789", n/10+1)[:n]
}

// coreStderrWat is a core module whose _start writes `chunks` writes of 1000 bytes to fd 2 and then completes. The import of
// wasi_snapshot_preview1 is what makes wasm.HasWasiImports true, which is what installs WASI on a core module.
func coreStderrWat(chunks int) string {
	return fmt.Sprintf(`
(module
  (import "wasi_snapshot_preview1" "fd_write" (func $fd_write (param i32 i32 i32 i32) (result i32)))
  (import "env" "cleat_complete" (func $cleat_complete (param i32 i32 i32) (result i64)))
  (memory (export "memory") 2)
  (data (i32.const 4096) "\"done\"")
  (data (i32.const 8192) "%s")
  (func (export "_start")
    (local $i i32)
    ;; iov at 16: {ptr=8192, len=1000}; nwritten at 32
    (i32.store (i32.const 16) (i32.const 8192))
    (i32.store (i32.const 20) (i32.const 1000))
    (block $out
      (loop $again
        (br_if $out (i32.ge_u (local.get $i) (i32.const %d)))
        (drop (call $fd_write (i32.const 2) (i32.const 16) (i32.const 1) (i32.const 32)))
        (local.set $i (i32.add (local.get $i) (i32.const 1)))
        (br $again)))
    (drop (call $cleat_complete (i32.const 0) (i32.const 4096) (i32.const 6)))))
`, guestStderrPattern(guestStderrChunkSize), chunks)
}

// newStderrTestBackend returns a per-execution backend whose guest stderr goes to the returned sink, with the given budget (0 = the default).
func newStderrTestBackend(t *testing.T, budget int) (*wasmtimeBackend, *lockedBuffer) {
	t.Helper()
	sink := &lockedBuffer{}
	parent := newDeadlineTestBackend(t)
	parent.guestStderrSink = sink
	parent.guestStderrBudget = budget
	return parent.PerExecution(0).(*wasmtimeBackend), sink
}

// awaitWriterReleased waits for every writer the execution installed to be released, with a bound and no sleep. wasmtime releases it when the store
// drops its WASI configuration, which is when the execution's deferred store.Close() has run.
func awaitWriterReleased(t *testing.T, ws []*guestStderr) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for _, w := range ws {
		select {
		case <-w.done:
		case <-deadline:
			t.Fatalf("the writer with id %d was not released within 10s of its execution ending", w.id)
		}
	}
}

func runCoreStderr(t *testing.T, budget, chunks int) (string, []*guestStderr) {
	t.Helper()
	b, sink := newStderrTestBackend(t, budget)
	res, err := b.Execute(context.Background(), mustWat2Wasm(t, coreStderrWat(chunks)), "run", json.RawMessage(`{}`), &mockHostHandler{})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res == nil {
		t.Fatal("Execute returned no result")
	}
	// Wait for the release first, so the read does not depend on wasmtime delivering the bytes synchronously.
	awaitWriterReleased(t, b.guestStderrs)
	return sink.String(), b.guestStderrs
}

func readStderrComponent(t *testing.T) []byte {
	t.Helper()
	wasmBytes, err := os.ReadFile("testdata/guest_stderr/stderr-0.2.0.wasm")
	if err != nil {
		t.Fatalf("the committed fixture is missing (regenerate with testdata/guest_stderr/build.sh): %v", err)
	}
	return wasmBytes
}

func runComponentStderr(t *testing.T, budget int, viaExecute bool) (string, []*guestStderr) {
	t.Helper()
	b, sink := newStderrTestBackend(t, budget)
	wasmBytes := readStderrComponent(t)
	var res *ExecResult
	var err error
	if viaExecute {
		res, err = b.Execute(context.Background(), wasmBytes, "run", json.RawMessage(`{}`), &mockHostHandler{})
	} else {
		res, err = b.ExecuteComponentCGo(context.Background(), wasmBytes, "run", json.RawMessage(`{}`), OutBufSize)
	}
	if err != nil {
		t.Fatalf("component execution: %v", err)
	}
	if res == nil || !strings.Contains(string(res.Result), `"ok":true`) {
		t.Fatalf("component did not complete with {\"ok\":true}: %+v", res)
	}
	awaitWriterReleased(t, b.guestStderrs)
	return sink.String(), b.guestStderrs
}

// overBudgetWant is what a guest that wrote more than `budget` bytes of the pattern leaves in the sink: the first `budget` bytes, a newline (the
// kept prefix does not end in one), and one marker.
func overBudgetWant(budget int) string {
	return guestStderrPattern(budget) + "\n" + guestStderrMarker(budget)
}

func TestGuestStderrBudget_CoreUnderBudgetUnchanged(t *testing.T) {
	got, ws := runCoreStderr(t, 1<<20, guestStderrChunks)
	if want := guestStderrPattern(guestStderrChunks * guestStderrChunkSize); got != want {
		t.Fatalf("under budget the sink must be exactly what the guest wrote; got %d bytes (marker present: %v), want %d", len(got), strings.Contains(got, "truncated"), len(want))
	}
	awaitWriterReleased(t, ws)
}

func TestGuestStderrBudget_CoreOverBudgetTruncatesOnce(t *testing.T) {
	got, ws := runCoreStderr(t, 5500, guestStderrChunks)
	if want := overBudgetWant(5500); got != want {
		t.Fatalf("core path: got %d bytes, want %d (budget 5500 bytes + newline + one marker)\ngot tail: %q", len(got), len(want), tail(got, 120))
	}
	if n := strings.Count(got, "truncated after"); n != 1 {
		t.Fatalf("the marker must appear once, appeared %d times", n)
	}
	awaitWriterReleased(t, ws)
}

func TestGuestStderrBudget_CoreDefaultBudget(t *testing.T) {
	got, ws := runCoreStderr(t, 0, 70)
	if want := overBudgetWant(DefaultWasmtimeGuestStderrBytes); got != want {
		t.Fatalf("default budget: got %d bytes, want %d (%d kept + newline + marker)", len(got), len(want), DefaultWasmtimeGuestStderrBytes)
	}
	if !strings.Contains(got, "truncated after 65536 bytes") {
		t.Fatalf("the marker must name the default budget, 65536; tail %q", tail(got, 120))
	}
	awaitWriterReleased(t, ws)
}

func TestGuestStderrBudget_ComponentUnderBudgetUnchanged(t *testing.T) {
	got, ws := runComponentStderr(t, 1<<20, false)
	if want := guestStderrPattern(guestStderrChunks * guestStderrChunkSize); got != want {
		t.Fatalf("under budget the sink must be exactly what the guest wrote; got %d bytes, want %d", len(got), len(want))
	}
	awaitWriterReleased(t, ws)
}

func TestGuestStderrBudget_ComponentOverBudgetTruncatesOnce(t *testing.T) {
	got, ws := runComponentStderr(t, 5500, false)
	if want := overBudgetWant(5500); got != want {
		t.Fatalf("component path: got %d bytes, want %d (budget 5500 bytes + newline + one marker)\ngot tail: %q", len(got), len(want), tail(got, 120))
	}
	if n := strings.Count(got, "truncated after"); n != 1 {
		t.Fatalf("the marker must appear once, appeared %d times", n)
	}
	awaitWriterReleased(t, ws)
}

// A componentized guest contains the bytes of wasi_snapshot_preview1, so Execute's needsWasi is true for it. It must still end with ONE writer, the
// component path's, and not a second one that the core install made on a store the component never used.
func TestGuestStderrBudget_ComponentThroughExecuteInstallsOneWriter(t *testing.T) {
	wasmBytes := readStderrComponent(t)
	if !wasm.HasWasiImports(wasmBytes) {
		t.Fatal("the fixture must contain wasi_snapshot_preview1, as every real componentized guest does: without it this row cannot tell the install order apart")
	}
	got, ws := runComponentStderr(t, 5500, true)
	if len(ws) != 1 {
		t.Fatalf("a component execution must install exactly one stderr writer, installed %d", len(ws))
	}
	if want := overBudgetWant(5500); got != want {
		t.Fatalf("through Execute: got %d bytes, want %d", len(got), len(want))
	}
	awaitWriterReleased(t, ws)
}

// Every execution's writer leaves the registry once the execution is over. An id that stayed would keep its sink reachable from a package-level map
// for the life of the process, which is what cbScope exists to prevent in the other registry (cleat#4257).
func TestGuestStderrBudget_NoWriterOutlivesItsExecution(t *testing.T) {
	var all []*guestStderr
	for i := 0; i < 5; i++ {
		_, ws := runCoreStderr(t, 5500, 3)
		all = append(all, ws...)
		_, ws = runComponentStderr(t, 5500, i%2 == 0) // 3 through Execute, 2 straight to the component path
		all = append(all, ws...)
	}
	if len(all) != 10 {
		t.Fatalf("expected one writer per execution, 10 executions made %d", len(all))
	}
	awaitWriterReleased(t, all)
	for _, w := range all {
		if lookupGuestStderr(w.id) != nil {
			t.Fatalf("writer %d is still registered after it was released", w.id)
		}
	}
}

// PerExecution is what runs a workflow; a copy that dropped the seams would send a test's guest to the real stderr while the root looked right.
func TestGuestStderrBudget_PerExecutionCarriesTheSeams(t *testing.T) {
	root := newDeadlineTestBackend(t)
	sink := &lockedBuffer{}
	root.guestStderrSink = sink
	root.guestStderrBudget = 1234
	cp := root.PerExecution(0).(*wasmtimeBackend)
	if cp.guestStderrSink != sink || cp.guestStderrBudget != 1234 {
		t.Fatalf("PerExecution dropped the stderr seams: sink same=%v budget=%d", cp.guestStderrSink == sink, cp.guestStderrBudget)
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

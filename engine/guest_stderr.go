package engine

import (
	"fmt"
	"io"
	"sync"
)

// DefaultWasmtimeGuestStderrBytes is how many bytes of a guest's stderr the host forwards per execution attempt before it drops the rest and
// writes one marker line of its own (cleat#5301). It is a judgment and not a measurement: room for one Python traceback or one Go panic, the same
// order as the 16 KiB `limitedBuffer` caps a child compiler's stderr at (component_precompile_cgo.go).
//
// "Per execution attempt" means one wasmtime store. A replay or a retry is a new store with a new budget, and a core module that suspends and
// resumes is a new store as well, so the total a run id can write is this times its attempts. A per-run-id budget would need process-wide state
// that bounds nothing across workers, so none is kept.
const DefaultWasmtimeGuestStderrBytes = 64 << 10

// guestStderr is the sink a guest's stderr is written to on both wasmtime paths (core fd_write on fd 2, and wasi:cli/stderr). It keeps the first
// `budget` bytes, then writes ONE host-authored marker line and drops everything after, so no guest byte reaches the host's stderr once the budget
// is spent.
//
// It carries no cgo and is unit-tested without it; guest_stderr_cgo.go is the thin layer that hands wasmtime a callback onto it.
type guestStderr struct {
	mu        sync.Mutex
	w         io.Writer
	budget    int
	kept      int
	truncated bool
	lastNL    bool

	// id is the key in guestStderrs under which wasmtime's callback finds this writer.
	id uintptr
	// done is closed when the writer is released, which is when wasmtime has dropped the WASI configuration that owned it.
	done chan struct{}
	once sync.Once
}

// newGuestStderr returns a writer to w that keeps at most budget bytes. The caller resolves a nil w and a budget <= 0 (see
// wasmtimeBackend.guestStderrOptions), so this function has nothing to default.
func newGuestStderr(w io.Writer, budget int) *guestStderr {
	return &guestStderr{w: w, budget: budget, done: make(chan struct{})}
}

// guestStderrMarker is the one line written when the budget is spent. It is the host's text and names a number, never the guest's bytes.
func guestStderrMarker(budget int) string {
	return fmt.Sprintf("cleat: guest stderr truncated after %d bytes (per-execution budget)\n", budget)
}

// write handles one guest write of n bytes. view(k) must return the first k bytes of that write, 0 < k <= n; it is called at most once, and ONLY
// with the number of bytes that will be kept, so a write after the budget is spent never looks at the guest's buffer, let alone copies it.
//
// It always accounts for the whole of n: the guest is told its write succeeded in full, so it has no reason to retry in a loop.
func (g *guestStderr) write(n uint64, view func(k int) []byte) {
	if n == 0 {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	remaining := g.budget - g.kept
	k := remaining
	if uint64(remaining) >= n {
		k = int(n)
	}
	if k > 0 {
		b := view(k)
		_, _ = g.w.Write(b) // a sink error is the host's problem, not the guest's
		g.kept += k
		g.lastNL = b[k-1] == '\n'
	}
	if uint64(k) < n && !g.truncated {
		g.truncated = true
		m := guestStderrMarker(g.budget)
		if g.kept > 0 && !g.lastNL {
			m = "\n" + m
		}
		_, _ = io.WriteString(g.w, m)
	}
}

// Write implements io.Writer over write and reports len(p) always.
func (g *guestStderr) Write(p []byte) (int, error) {
	g.write(uint64(len(p)), func(k int) []byte { return p[:k] })
	return len(p), nil
}

// release closes done, once.
func (g *guestStderr) release() { g.once.Do(func() { close(g.done) }) }

// guestStderrs maps the id wasmtime holds as its callback data to the writer. It is a registry of its own and not cbRegistry (component_cgo.go),
// because a miss there traps the guest and a miss here must drop the bytes and return; and it is not runtime/cgo.Handle, whose Value panics on a
// stale id, and a panic inside a Go function C calls takes the worker down. Entries are removed by wasmtime's finalizer for the callback data,
// so an execution that ends leaves none behind (cleat#4257 was the same leak in the other registry).
var guestStderrs = struct {
	sync.Mutex
	next    uintptr
	entries map[uintptr]*guestStderr
}{entries: map[uintptr]*guestStderr{}}

// registerGuestStderr adds g and returns its id, which is also stored in g.id. Ids start at 1: wasmtime is handed the id as a pointer, and 0 is nil.
func registerGuestStderr(g *guestStderr) uintptr {
	guestStderrs.Lock()
	defer guestStderrs.Unlock()
	guestStderrs.next++
	g.id = guestStderrs.next
	guestStderrs.entries[g.id] = g
	return g.id
}

// lookupGuestStderr returns the writer for id, or nil.
func lookupGuestStderr(id uintptr) *guestStderr {
	guestStderrs.Lock()
	defer guestStderrs.Unlock()
	return guestStderrs.entries[id]
}

// releaseGuestStderr removes id and releases its writer. Releasing an unknown or already released id does nothing.
func releaseGuestStderr(id uintptr) {
	guestStderrs.Lock()
	g := guestStderrs.entries[id]
	delete(guestStderrs.entries, id)
	guestStderrs.Unlock()
	if g != nil {
		g.release()
	}
}

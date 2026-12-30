//go:build cgo

// See the comment at the top of component_cgo.go for the cgo setup this file shares (the -I to the vendored wasmtime headers is declared once
// for the package there).
//
// This file is where a guest's stderr is bounded (cleat#5301). wasmtime-go offers only InheritStderr and SetStderrFile for stderr and hides the
// C pointer behind WasiConfig, so neither can carry a byte budget; the C API's wasi_config_set_stderr_custom can, and both module paths read the
// WASI configuration of the store, so one installer serves them.

package engine

// #include <wasmtime.h>
// #include <stdint.h>
// #include <stdlib.h>
//
// // Every static here is named cleat_guest_stderr_* or cleat_set_guest_*: component_cgo.go and component_callbacks.go carry statics of their own
// // (store_context, get_error_message, cleat_dup, make_component_val_*), cgo concatenates the preambles of files that //export into one
// // translation unit, and a second definition of any of those names would not compile there.
// extern ptrdiff_t goGuestStderrWrite(uintptr_t id, unsigned char *buf, size_t n);
// extern void goGuestStderrRelease(uintptr_t id);
//
// static ptrdiff_t cleat_guest_stderr_cb(void *data, const unsigned char *buf, size_t n) {
//     return goGuestStderrWrite((uintptr_t)data, (unsigned char *)buf, n);
// }
//
// static void cleat_guest_stderr_fin(void *data) {
//     goGuestStderrRelease((uintptr_t)data);
// }
//
// // The id travels as an integer through Go and is a pointer only here, for the same reason add_func_with_id is (cleat#4417).
// static void cleat_set_guest_stderr(wasi_config_t *cfg, uintptr_t id) {
//     wasi_config_set_stderr_custom(cfg, cleat_guest_stderr_cb, (void *)id, cleat_guest_stderr_fin);
// }
//
// static wasmtime_error_t *cleat_guest_stderr_install(void *ctx, wasi_config_t *cfg) {
//     return wasmtime_context_set_wasi((wasmtime_context_t *)ctx, cfg);
// }
import "C"

import (
	"fmt"
	"io"
	"os"
	"unsafe"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// goGuestStderrWrite is wasmtime's callback for one guest write to stderr. It returns n whatever happens, and never panics: a panic in a Go function
// C called ends the worker.
//
// The decision of how many bytes to keep is made from n before the buffer is looked at, and only that many are viewed, so a spent budget costs a map
// lookup and a lock, and a size_t of any size can neither truncate nor allocate.
//
//export goGuestStderrWrite
func goGuestStderrWrite(id C.uintptr_t, buf *C.uchar, n C.size_t) C.ptrdiff_t {
	// maxPtrdiff is the largest ptrdiff_t on this target (2^63-1 on 64-bit, 2^31-1 on 32-bit), so the constant fits either.
	const maxPtrdiff = ^uint(0) >> 1
	ret := C.ptrdiff_t(maxPtrdiff)
	if uint64(n) <= uint64(maxPtrdiff) {
		ret = C.ptrdiff_t(n)
	}
	if n == 0 || buf == nil {
		return ret
	}
	g := lookupGuestStderr(uintptr(id))
	if g == nil {
		return ret
	}
	g.write(uint64(n), func(k int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(buf)), k) })
	return ret
}

// goGuestStderrRelease is wasmtime's finalizer for the callback data: it runs once the WASI configuration holding it is dropped.
//
//export goGuestStderrRelease
func goGuestStderrRelease(id C.uintptr_t) {
	releaseGuestStderr(uintptr(id))
}

// installGuestWasi gives store a WASI configuration whose stderr is a guestStderr writer, with env as its environment (nil for none). It is the
// only place either module path configures a guest's stderr.
//
// The writer is also appended to b.guestStderrs, which is how a test finds the writers one execution made.
func (b *wasmtimeBackend) installGuestWasi(store *wasmtime.Store, envKeys, envVals []string) error {
	cfg := C.wasi_config_new()
	if len(envKeys) != len(envVals) {
		C.wasi_config_delete(cfg)
		return fmt.Errorf("host: wasi config: mismatched numbers of environment keys and values")
	}
	if len(envKeys) > 0 {
		names := make([]*C.char, len(envKeys))
		values := make([]*C.char, len(envKeys))
		for i := range envKeys {
			names[i] = C.CString(envKeys[i])
			values[i] = C.CString(envVals[i])
		}
		ok := C.wasi_config_set_env(cfg, C.size_t(len(envKeys)), &names[0], &values[0])
		for i := range names {
			C.free(unsafe.Pointer(names[i]))
			C.free(unsafe.Pointer(values[i]))
		}
		if !ok {
			C.wasi_config_delete(cfg)
			return fmt.Errorf("host: wasi config: environment is not valid UTF-8")
		}
	}

	var sink io.Writer = os.Stderr
	if b.guestStderrSink != nil {
		sink = b.guestStderrSink
	}
	budget := DefaultWasmtimeGuestStderrBytes
	if b.guestStderrBudget > 0 {
		budget = b.guestStderrBudget
	}
	g := newGuestStderr(sink, budget)
	id := registerGuestStderr(g)
	C.cleat_set_guest_stderr(cfg, C.uintptr_t(id))
	b.guestStderrs = append(b.guestStderrs, g)

	// wasmtime consumes cfg whether or not this succeeds (wasmtimeinc/wasmtime/store.h), so there is nothing to delete here; the finalizer may not run
	// on the error path, so the writer is released by hand.
	if err := C.cleat_guest_stderr_install(unsafe.Pointer(store.Context()), cfg); err != nil {
		releaseGuestStderr(id)
		return fmt.Errorf("host: wasi config: %s", componentErrorMessage(err))
	}
	return nil
}

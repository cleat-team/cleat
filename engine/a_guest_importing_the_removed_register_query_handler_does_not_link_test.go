//go:build cgo

package engine

// cleat#4108 removed cleat_register_query_handler (core) and
// durable-register-query-handler (component). It had been a no-op that
// recorded a name and nothing read it back, and every SDK dropped its wrapper
// on 2026-08-09. There is no compatibility shim: a guest that still imports
// it must fail at LINK, naming the import, rather than instantiate and call a
// handler that does nothing.
//
// These tests make that a checked fact. Nothing else would notice the import
// coming back: the host function is unreachable from every SDK, so no
// behavioural test calls it.

import (
	"context"
	"strings"
	"testing"

	"github.com/bytecodealliance/wasmtime-go/v51"

	"github.com/cleat-team/cleat/wasm"
)

func TestACoreGuestImportingTheRemovedRegisterQueryHandlerDoesNotLink(t *testing.T) {
	const removed = "cleat_register_query_handler"
	ctx := context.Background()
	b, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("wasmtime backend failed to initialise: %v", err)
	}
	t.Cleanup(func() { b.Close(ctx) })
	b.handler = &mockHostHandler{}

	// The same (ptr,len) -> i64 shape the import had.
	wasmBytes := closureWasm([]string{removed}, [][]byte{wasmFunctype([]byte{wasmValI32, wasmValI32}, []byte{wasmValI64})})

	eng := wasmtime.NewEngine()
	mod, err := wasmtime.NewModule(eng, wasmBytes)
	if err != nil {
		t.Fatalf("compile the guest: %v", err)
	}
	t.Cleanup(func() { mod.Close() })
	store := wasmtime.NewStore(eng)
	t.Cleanup(func() { store.Close() })
	linker := wasmtime.NewLinker(eng)

	// The production registration path, not a hand-picked subset of it.
	var result, errStr string
	if err := b.registerAllImports(linker, &result, &errStr, false, mod); err != nil {
		t.Fatalf("registerAllImports: %v", err)
	}
	_, err = linker.Instantiate(store, mod)
	if err == nil {
		t.Fatalf("a guest importing env.%s instantiated; the import was removed in cleat#4108 and must not link", removed)
	}
	if !strings.Contains(err.Error(), removed) {
		t.Errorf("the guest failed to link, but the error does not name the removed import %q: %v", removed, err)
	}
}

func TestTheRemovedRegisterQueryHandlerIsInNeitherComponentTable(t *testing.T) {
	const removed = "durable-register-query-handler"
	for module, funcs := range wasm.WitToEnvImport {
		if _, ok := funcs[removed]; ok {
			t.Errorf("wasm.WitToEnvImport[%q] still maps %q", module, removed)
		}
	}
	for module, funcs := range witTypeMap {
		if _, ok := funcs[removed]; ok {
			t.Errorf("witTypeMap[%q] still maps %q", module, removed)
		}
	}
}

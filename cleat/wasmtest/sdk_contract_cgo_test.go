//go:build cgo

package wasmtest

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/wasm"
)

func TestTheContractGuestRoutesToWasmtime(t *testing.T) {
	guest, err := os.ReadFile("testdata/guest.wasm")
	if err != nil {
		t.Fatal(err)
	}
	backend, err := engine.NewWasmtimeBackend(t.Context())
	if err != nil {
		t.Fatalf("create Wasmtime backend: %v", err)
	}
	if backend == nil {
		t.Fatal("no Wasmtime backend")
	}
	t.Cleanup(func() { _ = backend.Close(context.Background()) })
	if language := wasm.DetectLanguage(guest); !slices.Contains(engine.WasmtimeLanguages, language) {
		t.Fatalf("contract guest language %q does not route to Wasmtime", language)
	}
}

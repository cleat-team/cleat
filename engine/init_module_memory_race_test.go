//go:build cgo

package engine

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// These tests pin cleat#5288: InitModule polled mod.Memory().Size() from the
// caller's goroutine while _start ran guest code on another one. A guest
// memory.grow writes wazero's MemoryInstance on _start's goroutine, so the read
// was a data race under the Go memory model. The scheduled `./engine/... -race`
// run reported it in TestAReplayOfATruncatedStateIsRefusedBeforeAnyGuestCall.
//
// The regression test is only red under `-race`. A plain `go test` run cannot
// see an unsynchronised read, so it passes on the unfixed tree; the AST guard
// below is the check that does not need the race detector.

// initModuleHostName and initModuleBlockFunc name the host import that the
// blocking guest calls from _start.
const (
	initModuleHostName  = "cleat_test_initmodule"
	initModuleBlockFunc = "block"
)

// initSec is wasmSection (backend_wasmtime_test.go) taking the payload bytes
// as arguments.
func initSec(id byte, payload ...byte) []byte { return wasmSection(id, payload) }

// initModuleBytes joins the preamble and the sections.
func initModuleBytes(sections ...[]byte) []byte {
	out := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	for _, s := range sections {
		out = append(out, s...)
	}
	return out
}

// initCodeSec is a code section holding one function body with no locals.
func initCodeSec(instrs ...byte) []byte {
	body := append([]byte{0x00}, instrs...) // 0 local declarations
	fn := append(encodeULEB128(uint32(len(body))), body...)
	return initSec(0x0a, append([]byte{0x01}, fn...)...)
}

// wasmStartGrowsMemory returns a module whose _start grows its memory by one
// page and returns. The memory is min 1, max 2 and is exported as "memory" so a
// test can read its size afterwards; wazero's Memory() returns a defined memory
// whether or not it is exported, so the export does not gate the old poll.
func wasmStartGrowsMemory() []byte {
	return initModuleBytes(
		initSec(0x01, 0x01, 0x60, 0x00, 0x00), // type 0: () -> ()
		initSec(0x03, 0x01, 0x00),             // func 0: type 0
		initSec(0x05, 0x01, 0x01, 0x01, 0x02), // memory 0: min 1, max 2
		initSec(0x07, append([]byte{0x02},
			append(append(wasmName("_start"), 0x00, 0x00),
				append(wasmName("memory"), 0x02, 0x00)...)...)...),
		// i32.const 1; memory.grow 0; drop
		initCodeSec(0x41, 0x01, 0x40, 0x00, 0x1a, 0x0b),
	)
}

// wasmStartWithoutMemory returns a module with an empty _start and no memory
// section at all.
func wasmStartWithoutMemory() []byte {
	return initModuleBytes(
		initSec(0x01, 0x01, 0x60, 0x00, 0x00),
		initSec(0x03, 0x01, 0x00),
		initSec(0x07, append([]byte{0x01}, append(wasmName("_start"), 0x00, 0x00)...)...),
		initCodeSec(0x0b),
	)
}

// wasmStartWithEmptyMemory returns a module with an empty _start and an
// exported memory of zero pages (min 0, max 1).
func wasmStartWithEmptyMemory() []byte {
	return initModuleBytes(
		initSec(0x01, 0x01, 0x60, 0x00, 0x00),
		initSec(0x03, 0x01, 0x00),
		initSec(0x05, 0x01, 0x01, 0x00, 0x01),
		initSec(0x07, append([]byte{0x02},
			append(append(wasmName("_start"), 0x00, 0x00),
				append(wasmName("memory"), 0x02, 0x00)...)...)...),
		initCodeSec(0x0b),
	)
}

// wasmStartBlocksOnImport returns a module whose _start calls the host import
// initModuleHostName.initModuleBlockFunc and then returns. One page of memory
// is exported, so the unfixed InitModule reached its grace branch.
func wasmStartBlocksOnImport() []byte {
	imp := append([]byte{0x01}, wasmName(initModuleHostName)...)
	imp = append(imp, wasmName(initModuleBlockFunc)...)
	imp = append(imp, 0x00, 0x00) // func import, type 0
	return initModuleBytes(
		initSec(0x01, 0x01, 0x60, 0x00, 0x00),
		initSec(0x02, imp...),
		initSec(0x03, 0x01, 0x00), // func 1: type 0 (func 0 is the import)
		initSec(0x05, 0x01, 0x01, 0x01, 0x01),
		initSec(0x07, append([]byte{0x02},
			append(append(wasmName("_start"), 0x00, 0x01),
				append(wasmName("memory"), 0x02, 0x00)...)...)...),
		initCodeSec(0x10, 0x00, 0x0b), // call 0
	)
}

// initModuleFixture compiles and instantiates wasm on a fresh Runtime and
// registers the cleanups. If block is non-nil, the host import the blocking
// guest calls is registered first and blocks until block is closed.
func initModuleFixture(t *testing.T, ctx context.Context, wasm []byte, block <-chan struct{}) (*Runtime, api.Module) {
	t.Helper()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(context.Background()) })

	if block != nil {
		_, err := rt.wazeroRuntime.NewHostModuleBuilder(initModuleHostName).
			NewFunctionBuilder().
			WithFunc(func() { <-block }).
			Export(initModuleBlockFunc).
			Instantiate(ctx)
		if err != nil {
			t.Fatalf("registering the blocking host import: %v", err)
		}
	}

	compiled, err := rt.CompileModule(ctx, wasm)
	if err != nil {
		t.Fatalf("CompileModule: %v", err)
	}
	t.Cleanup(func() { compiled.Close(context.Background()) })

	mod, err := rt.InstantiateModule(ctx, compiled)
	if err != nil {
		t.Fatalf("InstantiateModule: %v", err)
	}
	t.Cleanup(func() { mod.Close(context.Background()) })
	return rt, mod
}

// TestInitModuleDoesNotReadMemoryWhileStartGrowsIt is the regression test for
// cleat#5288, and it is red only under `-race`: on the unfixed tree the race
// detector reports MemoryInstance.Size (the poller's read in InitModule)
// against MemoryInstance.Grow (the guest's memory.grow on _start's goroutine).
// No happens-before edge orders the two, so the report does not depend on the
// accesses overlapping in time. It asserts only that InitModule succeeds; it
// reads no memory itself.
func TestInitModuleDoesNotReadMemoryWhileStartGrowsIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rt, mod := initModuleFixture(t, ctx, wasmStartGrowsMemory(), nil)

	if err := rt.InitModule(ctx, mod); err != nil {
		t.Fatalf("InitModule on a guest whose _start grows memory: %v", err)
	}
}

// TestInitModuleReturnsWhenStartFinishesWithoutUsableMemory covers two side
// effects of removing the poll, each red on the unfixed tree. A module with no
// memory made the old `mem != nil && mem.Size() > 0` test dereference a nil
// *MemoryInstance (mod.Memory() returned a typed nil, so `!= nil` held) and
// panic. A module with a zero-page memory never satisfied it, and the old loop
// never looked at done, so InitModule spun until ctx ended with
// context.DeadlineExceeded although _start had returned.
func TestInitModuleReturnsWhenStartFinishesWithoutUsableMemory(t *testing.T) {
	for _, tc := range []struct {
		name string
		wasm []byte
	}{
		{"no-memory", wasmStartWithoutMemory()},
		{"zero-pages", wasmStartWithEmptyMemory()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			rt, mod := initModuleFixture(t, ctx, tc.wasm, nil)

			if err := rt.InitModule(ctx, mod); err != nil {
				t.Fatalf("InitModule on a guest whose _start returned: %v", err)
			}
		})
	}
}

// TestInitModuleReturnsWhileStartIsStillBlocked pins the bounded grace: a
// _start that has not finished must not hold InitModule. The host import blocks
// until the test releases it, so a nil result here can only come from the grace
// branch. The test asserts no duration; a regression that waited on done would
// run into the 30s ctx and fail with DeadlineExceeded.
func TestInitModuleReturnsWhileStartIsStillBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release := make(chan struct{})
	rt, mod := initModuleFixture(t, ctx, wasmStartBlocksOnImport(), release)
	// Registered last, so it runs first: the host import returns before the
	// module and the runtime are closed. Nothing waits for the _start goroutine
	// to finish, so mod.Close can still overlap it. This guest makes no WASI
	// calls, so it never touches the state Close clears; a guest that does would
	// race here, as cleat#5288's replay case does. Do not copy this for one.
	t.Cleanup(func() { close(release) })

	if err := rt.InitModule(ctx, mod); err != nil {
		t.Fatalf("InitModule returned %v while _start was blocked; "+
			"want nil from the bounded grace", err)
	}
}

// TestInitModuleReturnsCtxErrWhenCancelled pins that a cancelled ctx is
// reported as ctx.Err(). The guest blocks in a host import and wazero does not
// watch ctx here (no WithCloseOnContextDone), so the cancelled ctx is the only
// thing that is ready when InitModule selects.
func TestInitModuleReturnsCtxErrWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	rt, mod := initModuleFixture(t, context.Background(), wasmStartBlocksOnImport(), release)
	t.Cleanup(func() { close(release) })

	cancel()
	err := rt.InitModule(ctx, mod)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("InitModule on a cancelled ctx returned %v, want context.Canceled", err)
	}
}

// memoryAccessSelectors returns the position of every `.Memory` and `.Size`
// selector inside node. Either one in InitModule reads the module's memory
// instance from the caller's goroutine.
func memoryAccessSelectors(fset *token.FileSet, node ast.Node) []string {
	var found []string
	ast.Inspect(node, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if ok && (sel.Sel.Name == "Memory" || sel.Sel.Name == "Size") {
			found = append(found, fset.Position(sel.Sel.Pos()).String()+" ."+sel.Sel.Name)
		}
		return true
	})
	return found
}

// TestInitModuleReadsNoGuestMemory is the deterministic form of the
// cleat#5288 guard: it needs no race detector. InitModule runs _start on one
// goroutine and waits on another, so no Memory or Size selector may appear
// anywhere in it, the goroutine literal included. A future `.Size()` here is
// refused even if it is harmless, because it cannot be told apart from the
// racing read without running guest code under -race. It is lexical and reads
// the body of InitModule only: a Memory or Size read moved into a helper that
// InitModule calls passes it, and only the -race run would see that.
func TestInitModuleReadsNoGuestMemory(t *testing.T) {
	const path = "runtime.go"
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	var fn *ast.FuncDecl
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && fd.Name.Name == "InitModule" {
			fn = fd
		}
	}
	if fn == nil {
		t.Fatalf("no InitModule method found in %s; retarget this guard, because "+
			"an unmatched search would make it vacuous", path)
	}

	// Known-positive: the same scanner must see the racing read it exists to
	// refuse. Without it a scanner that matched nothing would pass.
	const positive = "package p\nfunc f(mod interface{ Memory() interface{ Size() int } }) {\n" +
		"\t_ = mod.Memory().Size()\n}\n"
	pf, err := parser.ParseFile(token.NewFileSet(), "positive.go", positive, 0)
	if err != nil {
		t.Fatalf("parsing the known-positive: %v", err)
	}
	if got := memoryAccessSelectors(fset, pf); len(got) != 2 {
		t.Fatalf("known-positive `mod.Memory().Size()` produced %d selector(s) %v, want 2; "+
			"the scanner is broken", len(got), got)
	}

	for _, pos := range memoryAccessSelectors(fset, fn) {
		t.Errorf("InitModule touches the module's memory at %s.\n\n"+
			"InitModule runs _start on a second goroutine, and a guest memory.grow "+
			"writes wazero's MemoryInstance there. Reading it from this goroutine is a "+
			"data race (cleat#5288). Decide readiness from done, errCh and the grace "+
			"timer instead.", pos)
	}
}

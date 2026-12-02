package engine

// cleat#4535, T10: the executor's own two skips at the start of a session. A run that failed before it recorded anything and was re-replayed has the
// history [re_replay]; the guest's first host call would read that row as its own record unless Execute and Replay consume it first. The differential in
// an_operator_audit_row_is_invisible_to_the_guest_test.go calls skipOperatorAuditRows itself, so it cannot see either executor call removed.

import (
	"context"
	"os"
	"testing"
)

func TestAReplayOverALeadingOperatorRowRunsTheGuestToTheSameResult(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "basic"))
	if err != nil {
		t.Fatalf("read WASM: %v", err)
	}
	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)
	backend, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("wasmtime backend unavailable: %v", err)
	}
	defer backend.Close(ctx)

	input := []byte(`{"userID":"test-user","cart":[{"sku":"ABC-123","qty":1}]}`)
	eng := NewEngine(rt, &mockCaller{}, WithBackend("go", backend))
	want, history, _, _, _, err := eng.Execute(ctx, wasmBytes, "place_order", input)
	if err != nil {
		t.Fatalf("fresh execute: %v", err)
	}

	// The same run with an operator's row in front of everything it recorded.
	withRow, _ := opWithAudits(history, []opInsertion{{0, adminActionReReplay}})

	rt2, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt2.Close(ctx)
	eng2 := NewEngine(rt2, &mockCaller{}, WithBackend("go", backend))
	got, _, _, _, _, err := eng2.Replay(ctx, wasmBytes, "place_order", input, withRow)
	if err != nil {
		t.Fatalf("replay over a leading operator row: %v (the guest's first call read the audit row as its own record)", err)
	}
	if got != want {
		t.Errorf("replay result %q, the original run's %q", got, want)
	}
}

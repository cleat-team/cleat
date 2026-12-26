package pluginharness

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cleat-team/cleat/cleat/wasmtest"
	"github.com/cleat-team/cleat/engine"
)

// cleat#5253: a durable defer the host REFUSES after a suspension must not be registered, in Rust and Java.
//
// The host refuses every fresh effect once the segment has suspended, a continue-as-new included (cleat#4285; deferStep is an effect step), and
// answers the defer call with the stop word. Rust's cleat_defer and Java's cleatDefer read that word as err_code 0 and returned an empty,
// successful id, so the SDK registered the closure and the continuation's own drain ran its body, which the host had refused to record.
//
// The three rows share one fixture entry (defer_around_continue_as_new) that drops continue_as_new's result on purpose, as await_then_call does:
// the guest that carries on is the case under test. `After` is the refused registration. `Before` is the control, the same two calls the other
// way round: nothing is refused, so the continuation's drain runs the body, which proves the harness can see a drain at all. `Combined` is
// defer(A); continueAsNew; defer(B). It asserts only the in-scope invariant (B, the refused one, did not run and was not recorded) and LOGS A, so the
// finding the PR reports about A is re-runnable: `go test -run TestHostCallsRustADeferAfterContinueAsNewIsRefused -v` prints it.
//
// The names start with TestHostCalls on purpose: plugin-harness-ci.yml's Layer 2 selects by that unanchored term.

type deferAroundContinueAsNewRun struct {
	reason    string
	bodyB     int // defer_body at the recording caller
	bodyBHist int // defer_body as a call event in the history
	bodyA     int // defer_body_a at the recording caller
	defers    int // defer events in the history
}

func runDeferAroundContinueAsNew(t *testing.T, wasm []byte, order string) deferAroundContinueAsNewRun {
	t.Helper()
	env := NewTestPluginEnvInMemory(t)
	defer env.Close()
	wenv := wasmtest.NewWasmTestEnv(t, wasmtest.WithPluginRegistry(env.Registry))
	defer wenv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	input, _ := json.Marshal(map[string]string{"call": order})
	entry := "defer_around_continue_as_new"
	_, history, suspended, _, _, err := wenv.H().Execute(ctx, wasm, entry, input)
	if err != nil {
		t.Fatalf("engine: %v", err)
	}
	// The guest has to be in the state under test: the host took the continuation. Without that, a zero count below could be a guest that never
	// got as far as the defer.
	if suspended == nil || suspended.Reason != "continue_as_new" {
		t.Fatalf("PRECONDITION FAILED: %s suspended as %+v, want reason continue_as_new, so the run was not in the state under test", order, suspended)
	}
	var r deferAroundContinueAsNewRun
	r.reason = suspended.Reason
	for _, c := range wenv.Caller().Calls {
		if c.Service != "harness-service" {
			continue
		}
		switch c.Op {
		case "defer_body":
			r.bodyB++
		case "defer_body_a":
			r.bodyA++
		}
	}
	for _, e := range history {
		switch {
		case e.EventType == engine.EventTypeCall && e.Service == "harness-service" && e.Op == "defer_body":
			r.bodyBHist++
		case e.EventType == engine.EventTypeDefer:
			r.defers++
		}
	}
	return r
}

func assertDeferAroundContinueAsNew(t *testing.T, wasm []byte, sdk string) {
	t.Helper()
	rows := []struct {
		order      string
		wantBody   int // defer_body, at the caller AND in the history
		wantDefers int
	}{
		// CONTROL: nothing is refused, so the continuation's drain runs the body.
		{"Before", 1, 1},
		// The refused registration: neither recorded nor run.
		{"After", 0, 0},
		// B is refused. A is logged, not asserted: see the finding in the PR body.
		{"Combined", 0, 1},
	}
	ranControl := false
	for _, row := range rows {
		row := row
		t.Run(row.order, func(t *testing.T) {
			got := runDeferAroundContinueAsNew(t, wasm, row.order)
			t.Logf("%s %s: defer_body at caller=%d in history=%d, defer_body_a at caller=%d, defer events=%d", sdk, row.order, got.bodyB, got.bodyBHist, got.bodyA, got.defers)
			if got.bodyB != row.wantBody || got.bodyBHist != row.wantBody {
				t.Errorf("%s: the deferred body made its call %d time(s) at the caller and %d in the history, want %d each. "+
					"A registration the host refused after the suspension was taken by the SDK (the stop word read as success), and its body ran in the continuation's drain (cleat#5253).",
					row.order, got.bodyB, got.bodyBHist, row.wantBody)
			}
			if got.defers != row.wantDefers {
				t.Errorf("%s: %d defer event(s) recorded, want %d", row.order, got.defers, row.wantDefers)
			}
			if row.order == "Before" && got.bodyB == 1 {
				ranControl = true
			}
		})
	}
	if !ranControl {
		t.Fatalf("the Before control did not show the body running, so the zero counts above prove nothing about the refusal: the harness cannot see a continuation's drain")
	}
}

func TestHostCallsRustADeferAfterContinueAsNewIsRefused(t *testing.T) {
	assertDeferAroundContinueAsNew(t, buildRustHostCallWasm(t), "rust")
}

func TestHostCallsJavaADeferAfterContinueAsNewIsRefused(t *testing.T) {
	assertDeferAroundContinueAsNew(t, buildJavaHostCallWasm(t), "java")
}

//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// createPromiseWat creates the promise "p9" and returns. With no promise store the engine refuses it with its no-store message, which the trace's
// answer carries.
const createPromiseWat = `(module
  (import "env" "cleat_create_promise" (func $create (param i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "p9")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $create (i32.const 64) (i32.const 2) (i32.const 512) (i32.const 256)))
    (i64.const 0)))`

// TestNoPromiseStoreSelector: `host.stores: ["no-promise-store"]` builds a run with no promise store, and the engine refuses create_promise with
// its own no-store message; without the selector the same module creates the promise. The id the engine runs under is still "w", the id the
// promise store would have supplied, so the run is the same run with one store removed rather than a differently-identified one.
func TestNoPromiseStoreSelector(t *testing.T) {
	ctx := context.Background()
	wasm := mustWat(t, createPromiseWat)
	answer := func(t *testing.T, in Input) string {
		t.Helper()
		in.Nonce = "np"
		out, err := Run(ctx, wasm, in)
		if err != nil {
			t.Fatal(err)
		}
		return answerOf(t, out, "cleat_create_promise")
	}

	refused := answer(t, Input{NoPromiseStore: true})
	if !strings.Contains(refused, "no promise store") {
		t.Errorf("with no promise store the answer is %q, want the engine's no-store message", refused)
	}
	created := answer(t, Input{Promises: NewPromiseStore("w")})
	if strings.Contains(created, "no promise store") {
		t.Errorf("with a promise store the call was refused: %q", created)
	}

	// The id default chain: the case's own id wins, then the promise store's, then "w".
	if got := workflowID(Input{WorkflowID: "case-id", Promises: NewPromiseStore("store-id")}); got != "case-id" {
		t.Errorf("workflow id = %q, want the case's", got)
	}
	if got := workflowID(Input{Promises: NewPromiseStore("store-id")}); got != "store-id" {
		t.Errorf("workflow id = %q, want the promise store's", got)
	}
	if got := workflowID(Input{NoPromiseStore: true}); got != "w" {
		t.Errorf("workflow id = %q, want the default w with no store", got)
	}
}

// TestNoPromiseStoreSelectorThroughTheLeg: the selector reaches the fixture from a case's host.stores, and a promise seed under it is a case error
// by name rather than an UNMEASURED or a panic on the nil store.
func TestNoPromiseStoreSelectorThroughTheLeg(t *testing.T) {
	tree := loadTree(t)
	c := guard.Case{
		ID:    "np/selector",
		Steps: []guard.Step{{Op: "create_promise", Args: map[string]json.RawMessage{"id": json.RawMessage(`"p"`)}}},
		Host:  guard.Host{Stores: []string{"no-promise-store"}},
	}
	e := &Env{Tree: tree, SDK: "go", Wasm: mustWat(t, createPromiseWat)}
	in, u, err := e.fixture(context.Background(), c.ID, c.Host, scriptInput("np", false, c.Steps), "np", nil)
	if err != nil {
		t.Fatal(err)
	}
	if u != nil {
		t.Fatalf("the selector fixture: %s", u.Reason)
	}
	if in.Promises != nil || !in.NoPromiseStore {
		t.Errorf("the fixture built promises=%v noPromiseStore=%v, want no store and the flag", in.Promises, in.NoPromiseStore)
	}

	seeded := c
	seeded.Host = guard.Host{Stores: []string{"no-promise-store"}, SeedValues: map[string]json.RawMessage{"promise:p1": json.RawMessage(`{"state":"pending"}`)}}
	// A promise seed with no promise store is the contradiction the arm refuses by name: seeding would write to a store the run does not have.
	if _, u, err := e.fixture(context.Background(), seeded.ID, seeded.Host, scriptInput("np", false, seeded.Steps), "np", nil); err != nil {
		t.Fatal(err)
	} else if u == nil || !strings.Contains(u.Reason, "builds no promise store") {
		t.Fatalf("a promise seed under the selector: %v, want UNMEASURED naming the missing store", u)
	}
}

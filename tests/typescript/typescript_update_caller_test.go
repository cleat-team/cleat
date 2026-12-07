package typescript

// cleat#4514: ctx.updateCaller() in the TypeScript SDK.
//
// The fixture F is shared with the other SDKs. Its caller document holds a `}` and an escaped quote inside a string, nested
// braces, a space, and `1.0`. The engine compacts the stored text (it drops the space and keeps `1.0`), so the document the guest
// reads is Fc, byte for byte. `JSON.parse` then `JSON.stringify` would turn `1.0` into `1`, which is what makes a re-encoding
// in the wrapper visible here.

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

const (
	callerF  = `{"sub":"a}b\"c","n":1.0,"k":[1, {"x":2}]}`
	callerFc = `{"sub":"a}b\"c","n":1.0,"k":[1,{"x":2}]}`
)

type callerResult struct {
	Seen          []json.RawMessage `json:"seen"`
	OutsideBefore json.RawMessage   `json:"outsideBefore"`
	OutsideAfter  json.RawMessage   `json:"outsideAfter"`
}

func buildUpdateCaller(t *testing.T) []byte {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/update_caller.ts"
	res := build(t, root, src, "update_caller")
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

// callerStore has one pending row per caller text, with "" meaning no caller.
func callerStore(callers ...string) *memUpdates {
	reqs := make([][2]string, len(callers))
	for i := range callers {
		reqs[i] = [2]string{"who", `{}`}
	}
	m := newMemUpdates(reqs...)
	for i, c := range callers {
		m.rows[i].info.Caller = c
	}
	return m
}

func wantCaller(t *testing.T, got json.RawMessage, subject, document string) {
	t.Helper()
	if subject == "" && document == "" {
		if string(got) != "null" {
			t.Errorf("got %s, want null", got)
		}
		return
	}
	var c struct{ Subject, Document string }
	if err := json.Unmarshal(got, &c); err != nil {
		t.Errorf("got %s, which is not a caller: %v", got, err)
		return
	}
	if c.Subject != subject || c.Document != document {
		t.Errorf("caller = {%q, %q}, want {%q, %q}", c.Subject, c.Document, subject, document)
	}
}

func TestTypeScriptUpdateCallerInsideAHandlerIsTheDeliveredCaller(t *testing.T) {
	wasm := buildUpdateCaller(t)
	store := callerStore(callerF, "")
	e, closeRT := newEngineWith(t, engine.WithUpdateStore(store))
	defer closeRT()
	out, _, _, _, _, err := e.Execute(context.Background(), wasm, "update_caller", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("running the workflow: %v", err)
	}
	if store.pending() != 0 {
		t.Fatalf("%d request(s) still pending: nothing was delivered, so every assertion below would be vacuous", store.pending())
	}
	var r callerResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("result %q: %v", out, err)
	}
	if len(r.Seen) != 4 {
		t.Fatalf("seen %d reads, want 4 (validator and handler, for each of two updates): %s", len(r.Seen), out)
	}
	wantCaller(t, r.Seen[0], `a}b"c`, callerFc) // validator
	wantCaller(t, r.Seen[1], `a}b"c`, callerFc) // handler
	wantCaller(t, r.Seen[2], "", "")            // the second update has no caller: nothing leaked from the first
	wantCaller(t, r.Seen[3], "", "")
	wantCaller(t, r.OutsideBefore, "", "")
	wantCaller(t, r.OutsideAfter, "", "") // control: the first delivery had a caller, so only the clear makes this null
}

func TestTypeScriptANonObjectCallerIsNoCaller(t *testing.T) {
	wasm := buildUpdateCaller(t)
	// READ: the engine passes a valid non-object through (callerField), so the SDK decides this one.
	store := callerStore(`[1]`)
	e, closeRT := newEngineWith(t, engine.WithUpdateStore(store))
	defer closeRT()
	out, _, _, _, _, err := e.Execute(context.Background(), wasm, "update_caller", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var r callerResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if store.pending() != 0 || len(r.Seen) != 2 {
		t.Fatalf("the update was not delivered (pending %d, seen %d): %s", store.pending(), len(r.Seen), out)
	}
	wantCaller(t, r.Seen[0], "", "")
	wantCaller(t, r.Seen[1], "", "")
}

// The design's replay test: a replay takes the caller from the history EVENT, not from the request row. After the first run the
// row is put back to pending with a different caller. A replay that read the row would show it.
func TestTypeScriptAReplayTakesTheCallerFromTheEventNotTheRow(t *testing.T) {
	wasm := buildUpdateCaller(t)
	store := callerStore(callerF)
	e, closeRT := newEngineWith(t, engine.WithUpdateStore(store))
	defer closeRT()
	out1, history, _, _, _, err := e.Execute(context.Background(), wasm, "update_caller", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var r1 callerResult
	if err := json.Unmarshal([]byte(out1), &r1); err != nil || len(r1.Seen) != 2 {
		t.Fatalf("first run: %q (%v)", out1, err)
	}
	wantCaller(t, r1.Seen[0], `a}b"c`, callerFc)

	// Put the row back: same request id and promise id, so its key is unchanged, but pending and with another caller.
	store.mu.Lock()
	store.rows[0].completed = false
	store.rows[0].info.Caller = `{"sub":"key:EDITED"}`
	store.mu.Unlock()

	// The replay settles the completed request again (a second CompleteUpdateRequest and ResolvePromise); nothing asserted here
	// depends on that.
	out2, _, _, _, _, err := e.Replay(context.Background(), wasm, "update_caller", json.RawMessage(`{}`), history)
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	var r2 callerResult
	if err := json.Unmarshal([]byte(out2), &r2); err != nil {
		t.Fatal(err)
	}
	if len(r2.Seen) != 2 {
		t.Fatalf("the replay saw %d reads, want 2 (a third means the re-pended row was delivered again): %s", len(r2.Seen), out2)
	}
	wantCaller(t, r2.Seen[0], `a}b"c`, callerFc)
	wantCaller(t, r2.Seen[1], `a}b"c`, callerFc)
	if out1 != out2 {
		t.Errorf("replay output differs:\n first:  %s\n replay: %s", out1, out2)
	}
}

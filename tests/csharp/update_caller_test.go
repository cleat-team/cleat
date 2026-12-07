//go:build cgo

package csharp

import (
	"encoding/json"
	"testing"
)

// cleat#4514: HostCalls.UpdateCaller() in the C# SDK, through the real engine and the built conformance component (the unit tests in
// packages/cleat-csharp/tests reach UpdateHandlers but not the public accessor, because that project compiles only src/Runtime).
//
// The fixture F is shared with the other SDKs. Its caller document holds a `}` and an escaped quote inside a string, nested braces, a space,
// and `1.0`. The engine compacts the stored text (it drops the space, keeps `1.0`), so the guest reads Fc byte for byte.
const (
	callerF  = `{"sub":"a}b\"c","n":1.0,"k":[1, {"x":2}]}`
	callerFc = `{"sub":"a}b\"c","n":1.0,"k":[1,{"x":2}]}`
)

type csCaller struct {
	Subject  string `json:"subject"`
	Document string `json:"document"`
}

type csCallerResult struct {
	Seen          []*csCaller `json:"seen"`
	OutsideBefore *csCaller   `json:"outsideBefore"`
	OutsideAfter  *csCaller   `json:"outsideAfter"`
}

func decodeCallerResult(t *testing.T, res conformanceResult) csCallerResult {
	t.Helper()
	if res.Err != nil || res.Suspended != nil {
		t.Fatalf("the entry did not finish: err=%v suspended=%v", res.Err, res.Suspended != nil)
	}
	var r csCallerResult
	if err := json.Unmarshal([]byte(res.Result), &r); err != nil {
		t.Fatalf("result %q: %v", res.Result, err)
	}
	return r
}

func wantF(t *testing.T, label string, got *csCaller) {
	t.Helper()
	if got == nil || got.Subject != `a}b"c` || got.Document != callerFc {
		t.Errorf("%s = %+v, want {%q, %q}", label, got, `a}b"c`, callerFc)
	}
}

func TestCSharpUpdateCallerIsTheDeliveredCaller(t *testing.T) {
	store := newFakeUpdateStore()
	store.addWithCaller("who", "{}", callerF)
	store.add("who", "{}") // no caller
	res := runConformanceEntry(t, "e_update_caller", entryRun{Options: withUpdates(store)})
	r := decodeCallerResult(t, res)
	if _, _, done := store.outcome("req-2"); !done {
		t.Fatal("the second update was not completed: nothing was delivered, so every assertion below would be vacuous")
	}
	if len(r.Seen) != 4 {
		t.Fatalf("seen %d reads, want 4 (validator and handler, for each of two updates): %s", len(r.Seen), res.Result)
	}
	wantF(t, "validator", r.Seen[0])
	wantF(t, "handler", r.Seen[1])
	if r.Seen[2] != nil || r.Seen[3] != nil {
		t.Errorf("the update without a caller saw %+v, %+v: the first update's caller leaked", r.Seen[2], r.Seen[3])
	}
	if r.OutsideBefore != nil || r.OutsideAfter != nil {
		t.Errorf("outside a handler: before=%+v after=%+v, want null (the first delivery had a caller, so only the clear makes `after` null)", r.OutsideBefore, r.OutsideAfter)
	}
}

// The design's replay test: a replay takes the caller from the history EVENT, not from the request row. After the first run the row is put
// back to pending with a different caller; a replay that read the row would show it.
func TestCSharpAReplayTakesTheCallerFromTheEventNotTheRow(t *testing.T) {
	store := newFakeUpdateStore()
	store.addWithCaller("who", "{}", callerF)
	first := runConformanceEntry(t, "e_update_caller", entryRun{WorkflowID: "wf-cs-caller", Options: withUpdates(store)})
	r1 := decodeCallerResult(t, first)
	if len(r1.Seen) != 2 {
		t.Fatalf("first run saw %d reads, want 2: %s", len(r1.Seen), first.Result)
	}
	wantF(t, "first run, validator", r1.Seen[0])

	// Same request id and promise id, so the key is unchanged, but pending and with another caller.
	store.mu.Lock()
	delete(store.completed, "req-1")
	store.requests[0].Caller = `{"sub":"key:EDITED"}`
	store.mu.Unlock()

	// The replay settles the completed request again; nothing asserted here depends on that.
	second := runConformanceEntry(t, "e_update_caller", entryRun{WorkflowID: "wf-cs-caller", Options: withUpdates(store), Replay: first.History})
	r2 := decodeCallerResult(t, second)
	if len(r2.Seen) != 2 {
		t.Fatalf("the replay saw %d reads, want 2 (a third means the re-pended row was delivered again): %s", len(r2.Seen), second.Result)
	}
	wantF(t, "replay, validator", r2.Seen[0])
	wantF(t, "replay, handler", r2.Seen[1])
	if first.Result != second.Result {
		t.Errorf("replay output differs:\n first:  %s\n replay: %s", first.Result, second.Result)
	}
}

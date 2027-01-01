//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// cleat#3390: durable-poll-child and durable-await-any-child were registered
// with the component linker but had no witTypeMap entry, so they linked to the
// deprecated cbTypeDefault fallback and a Python guest on a worker never reached
// PollChild or AwaitAnyChild.
//
// These drive the dispatchers over a REAL execSession and a child-store double,
// not over mockHostHandler. The mock returns a canned word and writes nothing to
// the buffer, which is how TestDispatchAwaitChild can assert only "a string came
// back"; here the string's content is the claim.

// childDispatchSession returns a backend whose handler is a real session over
// the given child store, and the session so a test can read what it recorded.
func childDispatchSession(store *mockChildStore) (*wasmtimeBackend, *execSession) {
	s := newTestExecSession()
	s.nowMs = 2_000
	s.engine.childWfStore = store
	return &wasmtimeBackend{handler: s}, s
}

func dispatchChildCall(t *testing.T, b *wasmtimeBackend, method int, arg string) string {
	t.Helper()
	strPtr, _, free := cgotestMakeStrArgs(arg)
	defer free()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(method, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	got, ok := cgotestReadResultString(resultPtr)
	if !ok {
		t.Fatal("the dispatcher wrote no string into the result slot -- the cbTypeDefault " +
			"fallback writes a u64, which is what these two calls got before cleat#3390")
	}
	return got
}

// dispatchChildOutcome dispatches one of the three child awaits and reads its `result<string, call-failure>`: the kind ("ok", "suspended",
// "failed"), the payload, the failure code, and the callback's own error (a trap). A dispatcher that wrote no result at all reads as kind "".
func dispatchChildOutcome(t *testing.T, b *wasmtimeBackend, method int, arg string) (kind, payload string, code uint32, trap error) {
	t.Helper()
	strPtr, _, free := cgotestMakeStrArgs(arg)
	defer free()
	resultPtr := cgotestAllocResult()
	trap = b.cgotestDispatchStr(method, strPtr, 1, resultPtr)
	if trap != nil {
		return "", "", 0, trap
	}
	kind, payload, code = cgotestReadCallOutcome(resultPtr)
	return kind, payload, code, nil
}

const (
	dispatchAwaitChildMethod       = 17
	dispatchAwaitAllChildrenMethod = 18
	dispatchPollChildMethod        = 26
	dispatchAwaitAnyChildMethod    = 27
)

func TestDispatchPollChildReturnsTheHostsDocument(t *testing.T) {
	completed := &mockChildStore{
		getChildResultFn: func(ctx context.Context, runID string) (ChildOutcome, error) {
			return ChildOutcome{Completed: true, Result: `{"ok":true}`}, nil
		},
		getChildCompletedAtMsFn: func(ctx context.Context, runID string) (int64, bool, error) {
			return 1_000, true, nil
		},
	}
	b, _ := childDispatchSession(completed)
	got := dispatchChildCall(t, b, dispatchPollChildMethod, "run-1")
	var doc struct {
		Status string `json:"status"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("poll_child answered %q, which is not the host's JSON document: %v", got, err)
	}
	if doc.Status != "completed" || doc.Result != `{"ok":true}` {
		t.Errorf("poll_child answered %+v, want status=completed result={\"ok\":true}", doc)
	}

	running := &mockChildStore{getChildResultFn: func(ctx context.Context, runID string) (ChildOutcome, error) {
		return ChildOutcome{}, nil
	}}
	b, _ = childDispatchSession(running)
	if got := dispatchChildCall(t, b, dispatchPollChildMethod, "run-1"); got != `{"status":"running"}` {
		t.Errorf("poll_child on a running child answered %q, want {\"status\":\"running\"}", got)
	}
}

// A store that cannot answer is a HOST error, not a child status. WIT types the
// result as a bare string, so the guest receives the host's message: not valid
// JSON, so the Python parse fails loudly instead of reading a status.
func TestDispatchPollChildStoreErrorArrivesAsTheHostsMessage(t *testing.T) {
	broken := &mockChildStore{getChildResultFn: func(ctx context.Context, runID string) (ChildOutcome, error) {
		return ChildOutcome{}, fmt.Errorf("connection refused")
	}}
	b, _ := childDispatchSession(broken)
	got := dispatchChildCall(t, b, dispatchPollChildMethod, "run-1")
	if !strings.Contains(got, "connection refused") {
		t.Errorf("poll_child answered %q, want the host's message naming the store error", got)
	}
	if json.Valid([]byte(got)) {
		t.Errorf("the host's error message %q parses as JSON, so a guest could read it as a status", got)
	}
}

func TestDispatchAwaitAnyChildReturnsTheWinner(t *testing.T) {
	done := &mockChildStore{getChildResultFn: func(ctx context.Context, runID string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: `{"v":1}`}, nil
	}}
	b, s := childDispatchSession(done)
	kind, got, _, trap := dispatchChildOutcome(t, b, dispatchAwaitAnyChildMethod, `["run-b","run-a"]`)
	if trap != nil || kind != "ok" {
		t.Fatalf("await_any_child answered kind %q (trap %v), want ok carrying the winner's document", kind, trap)
	}
	var doc struct {
		RunID  string `json:"run_id"`
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("await_any_child answered %q, not the winner's document: %v", got, err)
	}
	if doc.RunID != "run-a" || doc.Result != `{"v":1}` {
		t.Errorf("await_any_child answered %+v, want run-a (the sorted-first completed child) with {\"v\":1}", doc)
	}
	if s.suspendErr != nil {
		t.Errorf("a completed child suspended the run: %+v", s.suspendErr)
	}
}

// The pending case is the one packAwaitChildResultSuspend (1<<62) answers, and all three child awaits answer it. It was flattened to 64 KiB
// of zero bytes until cleat#3429, then to a trap (ordinary segment) or an empty answer (a defer segment, the guest's own drain) because WIT
// typed the calls `-> string`. They now return `result<string, call-failure>` and a pending await is `err(suspended)` in EVERY context
// (cleat#5185): the callback returns no error, so the instance survives to run its defers, and the SDK unwinds on the value.
func TestPendingChildAwaitsAnswerSuspendedInEveryContext(t *testing.T) {
	pending := func() *mockChildStore {
		return &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
			return ChildOutcome{}, nil
		}}
	}
	calls := []struct {
		name   string
		method int
		arg    string
	}{
		{"await_child", dispatchAwaitChildMethod, "run-a"},
		{"await_all_children", dispatchAwaitAllChildrenMethod, `["run-a"]`},
		{"await_any_child", dispatchAwaitAnyChildMethod, `["run-a"]`},
	}
	contexts := []struct {
		name  string
		setup func(*wasmtimeBackend, *execSession)
	}{
		{"ordinary segment", func(*wasmtimeBackend, *execSession) {}},
		{"host defer segment", func(b *wasmtimeBackend, _ *execSession) { b.deferPhase = true }},
		{"guests own defer drain", func(_ *wasmtimeBackend, s *execSession) { s.SetDeferPhase(context.Background(), true) }},
	}
	for _, c := range calls {
		for _, cx := range contexts {
			t.Run(c.name+"/"+cx.name, func(t *testing.T) {
				b, s := childDispatchSession(pending())
				cx.setup(b, s)
				kind, payload, _, trap := dispatchChildOutcome(t, b, c.method, c.arg)
				if trap != nil {
					t.Fatalf("a pending %s trapped (%v): the instance would die and the host could not run its defers", c.name, trap)
				}
				if kind != "suspended" {
					t.Errorf("a pending %s answered %q (payload %d bytes), want err(suspended)", c.name, kind, len(payload))
				}
				if s.suspendErr == nil {
					t.Errorf("a pending %s did not suspend the run", c.name)
				}
			})
		}
	}
}

// What is NOT a stop stays what it was, and what used to arrive as text now arrives as a failure. Each row is one of the answers that changed
// arm (cleat#5185): a failed child, an invalid run-ID list, an answer too large for the response buffer, and a replay divergence. A completed
// child and a failed any-child WINNER stay ok: the winner's document carries its own error.
func TestChildAwaitOutcomesOkAndFailed(t *testing.T) {
	completed := func(result string) *mockChildStore {
		return &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
			return ChildOutcome{Completed: true, Result: result}, nil
		}}
	}
	failedChild := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{Failed: true, Error: "child exploded"}, nil
	}}
	storeDown := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{}, fmt.Errorf("connection refused")
	}}

	want := func(t *testing.T, b *wasmtimeBackend, method int, arg, wantKind, wantSubstr string) {
		t.Helper()
		kind, payload, code, trap := dispatchChildOutcome(t, b, method, arg)
		if trap != nil {
			t.Fatalf("trapped: %v", trap)
		}
		if kind != wantKind {
			t.Fatalf("answered %q (payload %q), want %q", kind, payload, wantKind)
		}
		if wantKind == "failed" && code != 0 {
			t.Errorf("failed code = %d, want 0: the simple layout carries no classification", code)
		}
		if !strings.Contains(payload, wantSubstr) {
			t.Errorf("payload %q does not contain %q", payload, wantSubstr)
		}
	}

	t.Run("a completed child is ok with its result", func(t *testing.T) {
		b, _ := childDispatchSession(completed(`{"v":1}`))
		want(t, b, dispatchAwaitChildMethod, "run-a", "ok", `{"v":1}`)
	})
	t.Run("a completed child is ok with an EMPTY result too", func(t *testing.T) {
		// An empty string is a plausible child result; it is `ok("")`, which only a different ARM can now be told apart from.
		b, _ := childDispatchSession(completed(""))
		want(t, b, dispatchAwaitChildMethod, "run-a", "ok", "")
	})
	t.Run("a failed child is err(failed) with its message", func(t *testing.T) {
		b, _ := childDispatchSession(failedChild)
		want(t, b, dispatchAwaitChildMethod, "run-a", "failed", "child exploded")
	})
	t.Run("a store error is err(failed) with its message", func(t *testing.T) {
		b, _ := childDispatchSession(storeDown)
		want(t, b, dispatchAwaitChildMethod, "run-a", "failed", "connection refused")
	})
	t.Run("await_all_children over completed children is ok", func(t *testing.T) {
		b, _ := childDispatchSession(completed(`{"v":1}`))
		want(t, b, dispatchAwaitAllChildrenMethod, `["run-a"]`, "ok", "run-a")
	})
	t.Run("await_any_child with a failed winner is still ok", func(t *testing.T) {
		failedWinner := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
			return ChildOutcome{Completed: true, Failed: true, Error: "child exploded"}, nil
		}}
		b, _ := childDispatchSession(failedWinner)
		want(t, b, dispatchAwaitAnyChildMethod, `["run-a"]`, "ok", "child exploded")
	})
	t.Run("an invalid run-ID list is err(failed)", func(t *testing.T) {
		for name, method := range map[string]int{"await_all_children": dispatchAwaitAllChildrenMethod, "await_any_child": dispatchAwaitAnyChildMethod} {
			b, _ := childDispatchSession(completed(`{}`))
			t.Run(name, func(t *testing.T) { want(t, b, method, `not json`, "failed", "") })
		}
	})
	t.Run("an answer over the response buffer is err(failed), not a truncated ok", func(t *testing.T) {
		huge := strings.Repeat("x", int(hostCallResponseLimit())+1)
		for name, method := range map[string]int{"await_child": dispatchAwaitChildMethod, "await_any_child": dispatchAwaitAnyChildMethod} {
			arg := "run-a"
			if method == dispatchAwaitAnyChildMethod {
				arg = `["run-a"]`
			}
			b, _ := childDispatchSession(completed(huge))
			t.Run(name, func(t *testing.T) {
				kind, payload, _, trap := dispatchChildOutcome(t, b, method, arg)
				if trap != nil {
					t.Fatalf("trapped: %v", trap)
				}
				if kind != "failed" {
					t.Fatalf("a %d-byte answer over the %d-byte limit reached the guest as %q, want err(failed)", len(huge), hostCallResponseLimit(), kind)
				}
				if len(payload) == 0 {
					t.Error("the failure carries no text")
				}
			})
		}
	})
	t.Run("a replay divergence is err(failed) with its text", func(t *testing.T) {
		for name, c := range map[string]struct {
			method int
			arg    string
		}{
			"await_child":        {dispatchAwaitChildMethod, "run-a"},
			"await_all_children": {dispatchAwaitAllChildrenMethod, `["run-a"]`},
			"await_any_child":    {dispatchAwaitAnyChildMethod, `["run-a"]`},
		} {
			b, s := childDispatchSession(completed(`{}`))
			s.isReplay = true
			s.history = []EventRecord{{Step: 0, EventType: EventTypeCall, Service: "svc", Op: "op", Response: `{}`}}
			t.Run(name, func(t *testing.T) { want(t, b, c.method, c.arg, "failed", "replay divergence") })
		}
	})
}

// The name and oversize refusals on the three awaits are call failures too, classified invalid-request (4), where they used to trap outside
// a defer and answer "" inside one. No handler method runs, so nothing is recorded.
func TestChildAwaitRefusalsAreCallFailures(t *testing.T) {
	done := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: `{}`}, nil
	}}
	old := MaxWasmStringLen
	MaxWasmStringLen = 64
	t.Cleanup(func() { MaxWasmStringLen = old })
	oversize := strings.Repeat("x", 65)
	cases := []struct {
		name   string
		method int
		arg    string
	}{
		{"await_child with a NUL name", dispatchAwaitChildMethod, "run\x00a"},
		{"await_all_children over the request limit", dispatchAwaitAllChildrenMethod, oversize},
		{"await_any_child over the request limit", dispatchAwaitAnyChildMethod, oversize},
	}
	for _, c := range cases {
		for _, cx := range []struct {
			name  string
			setup func(*wasmtimeBackend, *execSession)
		}{
			{"ordinary", func(*wasmtimeBackend, *execSession) {}},
			{"host defer segment", func(b *wasmtimeBackend, _ *execSession) { b.deferPhase = true }},
		} {
			t.Run(c.name+"/"+cx.name, func(t *testing.T) {
				b, s := childDispatchSession(done)
				cx.setup(b, s)
				before := len(s.history)
				kind, payload, code, trap := dispatchChildOutcome(t, b, c.method, c.arg)
				if trap != nil {
					t.Fatalf("a refused %s trapped: %v", c.name, trap)
				}
				if kind != "failed" || code != uint32(callErrorInvalidRequest) {
					t.Errorf("answered %q code %d (%q), want err(failed) code %d", kind, code, payload, callErrorInvalidRequest)
				}
				if len(s.history) != before || s.suspendErr != nil {
					t.Errorf("a refusal recorded an event or suspended the run")
				}
			})
		}
	}
}

func TestExtractChildAnswerIsNotTheSimpleExtractorForTheSuspendWord(t *testing.T) {
	buf := make([]byte, 65536)
	suspend := packAwaitChildResultSuspend()

	// The control: the extractor the other child dispatchers use turns the
	// suspend word into a buffer-sized string. If it ever stops doing so this
	// test is no longer about anything.
	if got := extractStringFromSimplePacked(suspend, buf); len(got) != len(buf) {
		t.Fatalf("extractStringFromSimplePacked(suspend) = %d bytes, want %d; the premise of "+
			"extractChildAnswer has changed", len(got), len(buf))
	}
	if got := extractChildAnswer(suspend, buf); got != "" {
		t.Errorf("extractChildAnswer(suspend) = %d bytes, want the empty string", len(got))
	}

	// And it still reads an ordinary answer.
	copy(buf, `{"a":1}`)
	if got := extractChildAnswer(packSimpleResult(0, 7), buf); got != `{"a":1}` {
		t.Errorf("extractChildAnswer(ordinary) = %q, want {\"a\":1}", got)
	}
}

// A pending child await is `err(suspended)` to the guest, and on the host-call trace it is `suspends` ALONE: the await suspends the run through
// its own word (packAwaitChildResultSuspend), which is not the stop sentinel, and the core path's trace for the same await says the same, so the
// conformance templates read `await_child suspends`. Writing the outcome through setResultCallOutcome recorded `stop` too (measured on the first
// Python and C# legs of cleat#5185: `await_child stop suspends` where the template has `await_child suspends`, eleven tuples).
func TestAPendingChildAwaitIsTracedAsSuspendsAndNotAsAStop(t *testing.T) {
	for _, c := range []struct {
		typ  cbType
		name string
		arg  string
	}{
		{cbTypeAwaitChild, "durable-await-child", "run-a"},
		{cbTypeAwaitAllChildren, "durable-await-all-children", `["run-a"]`},
		{cbTypeAwaitAnyChild, "durable-await-any-child", `["run-a"]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			pending := &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) { return ChildOutcome{}, nil }}
			b, events := wordCodeBackend(t, WithChildWorkflowStore(pending))
			scope := &cbScope{}
			defer scope.release()
			cb := scope.register(b, c.typ, c.name)
			strPtr, _, free := cgotestMakeStrArgs(c.arg)
			defer free()
			result := cgotestAllocResult()
			if err := cgotestGoComponentCallback(cb, strPtr, 1, result); err != nil {
				t.Fatalf("%s trapped: %s", c.name, componentErrorMessage(err))
			}
			if kind, _, _ := cgotestReadCallOutcome(result); kind != "suspended" {
				t.Fatalf("the guest read %q, want err(suspended)", kind)
			}
			e := traceEvent(t, *events, "wit:"+c.name)
			if !e.Suspends || e.Stop {
				t.Errorf("trace: suspends=%t stop=%t (source %q), want suspends alone", e.Suspends, e.Stop, e.StopSource)
			}
		})
	}
}

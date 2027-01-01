//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// awaitPromiseWat awaits the promise id once and returns. The id is the SEEDED id (SeedID of the case and the seed's name), because that is the id
// the runner creates and the wake settles; a module naming the raw seed name would await a promise nobody created, which reads `pending` forever.
// The engine's trace records the answer the host handed the guest, which is what the replay assertion reads: the fresh run suspends, and the replay
// answers the result the wake resolved it with.
func awaitPromiseWat(id string) string {
	return fmt.Sprintf(`(module
  (import "env" "cleat_await_promise" (func $await (param i32 i32 i64 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $await (i32.const 64) (i32.const %d) (i64.const 3600000) (i32.const 512) (i32.const 256)))
    (i64.const 0)))`, id, len(id))
}

// awaitSignalsWat awaits the signal `approve` for an hour and returns. A signal delivered between the two runs is what its replay answers.
const awaitSignalsWat = `(module
  (import "env" "cleat_await_signals" (func $await (param i32 i32 i64 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 64) "approve")
  (data (i32.const 128) "{}")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $await (i32.const 64) (i32.const 7) (i64.const 3600000) (i32.const 256) (i32.const 64) (i32.const 512) (i32.const 256)))
    (i64.const 0)))`

// bracketedAwaitPromiseWat is awaitPromiseWat with the runner's step brackets around the await, for the tuple fixture: a script guest writes
// `open <path>` and `close <path>` as log lines, and the trace attributes a dispatch to a step only between them (engine/hostcalltrace.go). A
// module with no brackets leaves its dispatch outside every step, which is a trace departure before any want-side assertion is reached.
func bracketedAwaitPromiseWat(nonce, id string) string {
	open, closing := BracketPrefix(nonce)+"open/0", BracketPrefix(nonce)+"close/0"
	return fmt.Sprintf(`(module
  (import "env" "cleat_await_promise" (func $await (param i32 i32 i64 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) %q)
  (data (i32.const 64) %q)
  (data (i32.const 128) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $log (i32.const 16) (i32.const %d)))
    (drop (call $await (i32.const 64) (i32.const %d) (i64.const 3600000) (i32.const 512) (i32.const 256)))
    (drop (call $log (i32.const 128) (i32.const %d)))
    (i64.const 0)))`, open, id, closing, len(open), len(id), len(closing))
}

// promiseAnswer is the answer the host handed the guest for the first await_promise dispatch of a run.
func promiseAnswer(t *testing.T, o Observed) string {
	t.Helper()
	for _, d := range o.Raw {
		if d.Identity == "core:cleat_await_promise" && d.Answer != nil {
			return *d.Answer
		}
	}
	return ""
}

// wakeCase is the minimal wake case the fixtures run, built in memory: a case is a `guard.Case`, so no file is added.
func wakeCase(id string, steps []guard.Step, seed map[string]json.RawMessage, wake map[string]json.RawMessage, replayEffects guard.Effects) guard.Case {
	return guard.Case{
		ID:    id,
		Steps: steps,
		Host:  guard.Host{SeedValues: seed, Stores: []string{"signal"}},
		Wake:  wake,
		Replay: &guard.Replay{
			Expect:  "wake",
			Effects: replayEffects,
		},
	}
}

// TestWakeModeEndToEnd is the contract's Done-when: a promise settled and a signal delivered between two runs are seen by the replay, and a clock
// advanced between them completes a sleep that the fresh run suspended on. Each half runs the real engine on a hand-built module — the script
// guests have no await_promise, await_signals or sleep arm, and a WAT module importing the cleat_* function is the pattern clock_test.go's sleep
// uses.
func TestWakeModeEndToEnd(t *testing.T) {
	ctx := context.Background()
	e := &Env{SDK: "go", Tree: loadTree(t)}

	t.Run("a promise settled between the runs", func(t *testing.T) {
		wasm := mustWat(t, awaitPromiseWat(SeedID("wake/promise", "p1")))
		e.Wasm = wasm
		c := wakeCase("wake/promise", []guard.Step{{Op: "await_promise"}},
			map[string]json.RawMessage{"promise:p1": json.RawMessage(`{"state":"pending"}`)},
			map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"p1","result":"7"}`)},
			guard.Effects{"promise.get": {SeedID("wake/promise", "p1")}})
		run, u, err := e.runWake(ctx, c, c.Steps, "nw")
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			t.Fatalf("UNMEASURED: %s", u.Reason)
		}
		if run.Fresh.Suspension == nil {
			t.Fatalf("the fresh run did not suspend: err=%q", run.Fresh.Err)
		}
		if got := promiseAnswer(t, run.Replay); got != "7" {
			t.Errorf("the replay answered %q, want 7: the promise the wake resolved was not visible to the replay", got)
		}
		if run.Replay.Suspension != nil {
			t.Errorf("the replay suspended again at %q", run.Replay.Suspension.Reason)
		}
		// The replay's accesses are its own: the access mark slices the shared log, so the fresh half's read is not counted twice and the effects
		// block (replay.effects) is compared against what the replay did.
		if got := checkEffects(c.Replay.Effects, run.Replay.Accesses); len(got) != 0 {
			t.Errorf("the replay's accesses do not match replay.effects: %v (%v)", got, run.Replay.Accesses)
		}
		// A wake that settled nothing is the mutation this asserts against: the replay would suspend and the effects check would name the missing
		// read. The positive control is the line above.
		if got := checkEffects(c.Replay.Effects, run.Fresh.Accesses); len(got) != 0 {
			t.Errorf("the fresh half's accesses do not match either: %v", got)
		}
	})

	t.Run("a signal delivered between the runs", func(t *testing.T) {
		wasm := mustWat(t, awaitSignalsWat)
		e.Wasm = wasm
		c := wakeCase("wake/signal", []guard.Step{{Op: "await_signals"}},
			nil,
			map[string]json.RawMessage{"deliver_signal": json.RawMessage(`{"name":"approve","payload":"{}"}`)},
			guard.Effects{"signal_store.poll": {"approve"}, "signal_store.consume": {""}})
		run, u, err := e.runWake(ctx, c, c.Steps, "nw")
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			t.Fatalf("UNMEASURED: %s", u.Reason)
		}
		if run.Fresh.Suspension == nil {
			t.Fatalf("the fresh run did not suspend: err=%q", run.Fresh.Err)
		}
		if run.Replay.Suspension != nil {
			t.Errorf("the replay suspended again at %q: the delivered signal was not visible", run.Replay.Suspension.Reason)
		}
		// The replay's accesses are its own: the access mark slices the shared log. The delivered signal is read (poll) and consumed, and the
		// effects block says so — the fresh half's poll alone would not match it.
		if got := checkEffects(c.Replay.Effects, run.Replay.Accesses); len(got) != 0 {
			t.Errorf("the replay's accesses do not match replay.effects: %v (%v)", got, run.Replay.Accesses)
		}
	})

	t.Run("a clock advanced between the runs", func(t *testing.T) {
		wasm := mustWat(t, sleepWat)
		e.Wasm = wasm
		c := wakeCase("wake/clock", []guard.Step{{Op: "sleep"}},
			nil,
			map[string]json.RawMessage{"advance_clock": json.RawMessage(`{"ms":60000}`)},
			guard.Effects{})
		run, u, err := e.runWake(ctx, c, c.Steps, "nw")
		if err != nil {
			t.Fatal(err)
		}
		if u != nil {
			t.Fatalf("UNMEASURED: %s", u.Reason)
		}
		if run.Fresh.Suspension == nil {
			t.Fatalf("the fresh run did not suspend on the minute sleep")
		}
		if run.Replay.Suspension != nil {
			t.Errorf("the replay suspended at %q: the clock the wake advanced did not complete the sleep", run.Replay.Suspension.Reason)
		}
	})
}

// TestWakeTupleReachesTheWakeArm: a tuple whose mode is `wake` (what the guard's mode table derives for a `U.*` or `R.wake` credit) reaches
// RunTuple's wake arm and not the default. The case is in memory — no file is added — so the tuple's steps are the ones this fixture builds.
func TestWakeTupleReachesTheWakeArm(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	tuple := guard.Tuple{SDK: "go", Call: "durable-await-promise", Case: "wake/in-memory", Mode: "wake"}
	wasm := mustWat(t, bracketedAwaitPromiseWat(Nonce(tuple), SeedID("wake/in-memory", "p1")))
	env := &Env{Tree: tree, SDK: "go", Wasm: wasm}
	c := wakeCase("wake/in-memory", []guard.Step{{Op: "await_promise"}},
		map[string]json.RawMessage{"promise:p1": json.RawMessage(`{"state":"pending"}`)},
		map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"p1","result":"7"}`)},
		guard.Effects{"promise.get": {SeedID("wake/in-memory", "p1")}})
	file := guard.CaseFile{Call: "durable-await-promise", Cases: []guard.Case{c}}
	withCase := cloneTree(tree)
	withCase.Cases["tests/hostcalls/cases/durable-await-promise.json"] = file
	env.Tree = withCase
	got := env.RunTuple(ctx, tuple)
	if strings.Contains(got.Reason, "is not run by this slice") {
		t.Fatalf("the wake tuple fell into the mode switch's default: %s", got.Reason)
	}
	// The arm has to have RUN, and a missing arm in the second switch is not caught by the message above: the switches are separate, so the
	// tuple then reaches the want comparison with an empty observation and fails on a missing access. A pass is the only status that says the
	// replay answered.
	if got.Status != guard.StatusPass {
		t.Fatalf("the wake tuple is %s, want pass: %s", got.Status, got.Reason)
	}
}

// TestParseSettlementsIsStrictInBothForms: the single-object form and a list element are decoded the same way, so a field the settlement shape does
// not have is refused by name whichever form carries it. Without this, `[{"name":"p1","reslut":"7"}]` would be accepted with `result` empty and the
// wake would settle the promise with nothing — a pass that measured nothing, where the same typo in the object form is refused.
func TestParseSettlementsIsStrictInBothForms(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"the object form", `{"name":"p1","reslut":"7"}`, `json: unknown field "reslut"`},
		{"a list element", `[{"name":"p1","reslut":"7"}]`, `json: unknown field "reslut"`},
		{"an empty list", `[]`, "the list is empty"},
		{"an element with no name", `[{"result":"7"}]`, "an element names no seed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSettlements("resolve_promise", json.RawMessage(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
	// The positive control: the well-formed single and list forms both parse, so the strictness above is about the typo and not about lists.
	if got, err := parseSettlements("resolve_promise", json.RawMessage(`{"name":"p1","result":"7"}`)); err != nil || len(got) != 1 || got[0].Result != "7" {
		t.Errorf("the single form: %v %v", got, err)
	}
	if got, err := parseSettlements("resolve_promise", json.RawMessage(`[{"name":"p1"},{"name":"p2","result":"8"}]`)); err != nil || len(got) != 2 || got[1].Result != "8" {
		t.Errorf("the list form: %v %v", got, err)
	}
}

// TestWakeFreeLockFreesASeededLockVerbatim: `free_lock` settles a LOCK seed (the other workflow releasing a virtual object between the two runs, cleat#5191).
// A lock seed's id is the engine's own key and is never translated (seedID, leg.go:151-156), so the wake frees the name as written; it is refused for a
// seed of another kind, and it is the runner's act, so it records no access on the log the case asserts.
func TestWakeFreeLockFreesASeededLockVerbatim(t *testing.T) {
	const key = "vo:order:o-1"
	seeds := []SeedSpec{{Kind: "lock", ID: key}, {Kind: "promise", ID: "p1"}}
	wake := map[string]json.RawMessage{"free_lock": json.RawMessage(`{"name":"` + key + `"}`)}
	if _, err := validateWake(wake, seeds); err != nil {
		t.Fatalf("a free_lock naming a declared lock seed was refused: %v", err)
	}
	if _, err := validateWake(map[string]json.RawMessage{"free_lock": json.RawMessage(`{"name":"p1"}`)}, seeds); err == nil || !strings.Contains(err.Error(), "a promise seed; free_lock settles a lock") {
		t.Errorf("a free_lock naming a promise seed: %v, want a refusal by kind", err)
	}
	log := &AccessLog{}
	locks := NewLockStore()
	locks.Log = log
	locks.SetHeld(key, "other")
	st := &stores{Locks: locks, Log: log}
	ctx := context.Background()
	if ok, _ := locks.acquireUnlogged(key, "me"); ok {
		t.Fatal("PRECONDITION: the seeded key was not held, so the wake would free nothing")
	}
	if err := applyWake(wake, st, "scope/busy-in-a-defer-drain", 0); err != nil {
		t.Fatal(err)
	}
	if got := len(log.All()); got != 0 {
		t.Errorf("the wake recorded %d access(es); it is the runner's act and records none", got)
	}
	if ok, err := locks.AcquireConcurrencyKey(ctx, key, "me", 0); err != nil || !ok {
		t.Errorf("the key is still held after the wake: acquired %v, %v", ok, err)
	}
	if err := applyWake(wake, &stores{Log: log}, "c", 0); err == nil || !strings.Contains(err.Error(), "no lock store") {
		t.Errorf("a free_lock on a case with no lock store: %v, want a refusal by name", err)
	}
}

// TestWakeRefusesUnknownKey: a wake key the runner does not have, a settlement naming a seed the case never declared, a settlement whose seed is
// of the wrong kind, and a deliver_signal with no name are each a case error by name — never a silent no-op that measures a replay of the
// suspended run.
func TestWakeRefusesUnknownKey(t *testing.T) {
	seeds := []SeedSpec{{Kind: "child", ID: "c1"}, {Kind: "promise", ID: "p1"}}
	for _, tc := range []struct {
		name string
		wake map[string]json.RawMessage
		want string
	}{
		{"an unknown key", map[string]json.RawMessage{"release_promise": json.RawMessage(`{"name":"k"}`)}, `wake "release_promise" is not a wake key`},
		{"a settlement naming no seed", map[string]json.RawMessage{"complete_child": json.RawMessage(`{"name":"c9"}`)}, `wake complete_child names "c9", which no host seed of the case declares`},
		{"a settlement of the wrong kind", map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"c1"}`)}, `wake resolve_promise names "c1", a child seed; resolve_promise settles a promise`},
		{"a deliver_signal with no name", map[string]json.RawMessage{"deliver_signal": json.RawMessage(`{"payload":"{}"}`)}, `wake deliver_signal: name is empty`},
		{"a negative clock", map[string]json.RawMessage{"advance_clock": json.RawMessage(`{"ms":-1}`)}, `wake advance_clock: ms -1 is negative`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := validateWake(tc.wake, seeds); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
	if _, err := validateWake(map[string]json.RawMessage{
		"complete_child":  json.RawMessage(`[{"name":"c1"},{"name":"c1"}]`),
		"resolve_promise": json.RawMessage(`{"name":"p1"}`),
		"deliver_signal":  json.RawMessage(`{"name":"approve","payload":"{}"}`),
		"advance_clock":   json.RawMessage(`{"ms":1000}`),
	}, seeds); err != nil {
		t.Errorf("a well-formed wake block was refused: %v", err)
	}
}

// TestWakeNeedsAReplayBlock: a wake case with no replay block would read the fresh half's want.effects for its second half, so the arm refuses it by
// name rather than comparing the wrong block.
func TestWakeNeedsAReplayBlock(t *testing.T) {
	e := &Env{SDK: "go", Tree: loadTree(t)}
	e.Wasm = mustWat(t, awaitPromiseWat(SeedID("wake/no-replay", "p1")))
	c := wakeCase("wake/no-replay", []guard.Step{{Op: "await_promise"}}, nil, nil, nil)
	c.Replay = nil
	_, u, err := e.runWake(context.Background(), c, c.Steps, "nw")
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || !strings.Contains(u.Reason, "a wake case needs a replay block") {
		t.Errorf("got %v, want UNMEASURED naming the missing replay block", u)
	}
}

// TestWakeRefusesReplaySteps: a wake case that states `replay.steps` is refused by name. The mode's point is that the replay runs the fresh history
// unchanged; a variant would be dropped by the tuple arm (`steps = freshSteps`) and would also pass the guard's tree check, because the tree swaps
// to replay paths only for `expect: replay`. A stated variant is the third contradiction of the mode, beside a missing replay block and
// `equal_across: fresh`.
func TestWakeRefusesReplaySteps(t *testing.T) {
	e := &Env{SDK: "go", Tree: loadTree(t), Wasm: mustWat(t, awaitPromiseWat(SeedID("wake/variant", "p1")))}
	c := wakeCase("wake/variant", []guard.Step{{Op: "await_promise"}},
		map[string]json.RawMessage{"promise:p1": json.RawMessage(`{"state":"pending"}`)},
		map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"p1","result":"7"}`)},
		guard.Effects{"promise.get": {SeedID("wake/variant", "p1")}})
	// A second script, the shape `expect: diverge` uses: the replay would run something other than the fresh history.
	c.Replay.Steps = []guard.Step{{Op: "await_promise"}}
	_, u, err := e.runWake(context.Background(), c, c.Steps, "nw")
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || !strings.Contains(u.Reason, "may not state replay.steps") {
		t.Errorf("got %v, want UNMEASURED naming the stated replay.steps", u)
	}
	// The clean twin: the same case with no variant runs.
	c.Replay.Steps = nil
	if _, u, err := e.runWake(context.Background(), c, c.Steps, "nw"); err != nil || u != nil {
		t.Errorf("clean twin: %v %v", u, err)
	}
}

// TestWakeRefusesEqualAcrossFresh: `equal_across: fresh` on a wake case is refused by name. The fresh half of a wake tuple suspends at the call the
// wake settles, and a stopped run writes no outcome list, so the relation would compare against nothing and pass on zero evidence.
func TestWakeRefusesEqualAcrossFresh(t *testing.T) {
	e := &Env{SDK: "go", Tree: loadTree(t), Wasm: mustWat(t, awaitPromiseWat(SeedID("wake/equal", "p1")))}
	c := wakeCase("wake/equal", []guard.Step{{Op: "await_promise"}},
		map[string]json.RawMessage{"promise:p1": json.RawMessage(`{"state":"pending"}`)},
		map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"p1","result":"7"}`)},
		guard.Effects{"promise.get": {SeedID("wake/equal", "p1")}})
	c.Want.Outcomes = []guard.Outcome{{Kind: "ok", EqualAcross: []guard.Mode{"fresh"}}}
	_, u, err := e.runWake(context.Background(), c, c.Steps, "nw")
	if err != nil {
		t.Fatal(err)
	}
	if u == nil || !strings.Contains(u.Reason, "may not state equal_across fresh") {
		t.Errorf("got %v, want UNMEASURED naming equal_across fresh", u)
	}
	// The clean twin: the same case without the relation runs.
	c.Want.Outcomes = nil
	if _, u, err := e.runWake(context.Background(), c, c.Steps, "nw"); err != nil || u != nil {
		t.Errorf("clean twin: %v %v", u, err)
	}
}

// TestWakeCaseInTheTreeCheck drives the guard over a wake case and a lock seed carrying the engine's scope key: the tree check accepts both, which
// is the guard half of items 1 and 6.
func TestWakeCaseInTheTreeCheck(t *testing.T) {
	tree := loadTree(t)
	c := wakeCase("wake/tree", []guard.Step{{Op: "await_promise"}},
		map[string]json.RawMessage{
			"promise:p1":    json.RawMessage(`{"state":"pending"}`),
			"lock:vo:o:o-1": json.RawMessage(`{"holder":"self"}`),
		},
		map[string]json.RawMessage{"resolve_promise": json.RawMessage(`{"name":"p1"}`)},
		guard.Effects{})
	c.Credits = []guard.Credit{{Outcome: "U.wait", Step: "0"}, {Outcome: "R.wake", Step: "0"}}
	file := tree.Cases["tests/hostcalls/cases/durable-await-promise.json"]
	file.Cases = append(append([]guard.Case(nil), file.Cases...), c)
	edited := cloneTree(tree)
	edited.Cases["tests/hostcalls/cases/durable-await-promise.json"] = file
	var found []string
	for _, v := range guard.CheckTree(edited) {
		if strings.Contains(v, "wake/tree") {
			found = append(found, v)
		}
	}
	for _, v := range found {
		if strings.Contains(v, "invalid host seed") {
			t.Errorf("the guard refused the scope-keyed lock seed: %s", v)
		}
	}
}

// TestWakeEnqueueUpdateQueuesAfterTheFreshRun: `enqueue_update` (cleat#5183) is the runner's act between the halves. It needs the update store, a request_id
// and a name, and the request it queues is in the store the replay reads and not in one the fresh run saw.
func TestWakeEnqueueUpdateQueuesAfterTheFreshRun(t *testing.T) {
	wake := map[string]json.RawMessage{"enqueue_update": json.RawMessage(`{"request_id":"r1","name":"bump","payload":"{}"}`)}
	if _, err := validateWake(wake, nil); err != nil {
		t.Fatalf("a well-formed enqueue_update was refused: %v", err)
	}
	for name, raw := range map[string]string{
		"no request id":  `{"name":"bump"}`,
		"no name":        `{"request_id":"r1"}`,
		"an empty list":  `[]`,
		"an unknown key": `{"request_id":"r1","name":"bump","paylod":"{}"}`,
	} {
		if _, err := validateWake(map[string]json.RawMessage{"enqueue_update": json.RawMessage(raw)}, nil); err == nil {
			t.Errorf("%s: enqueue_update %s was accepted", name, raw)
		}
	}
	if err := applyWake(wake, &stores{}, "c", 0); err == nil || !strings.Contains(err.Error(), "no update store") {
		t.Errorf("an enqueue_update on a case with no update store: %v, want a refusal by name", err)
	}
	st := &stores{Updates: NewUpdateStore()}
	ctx := context.Background()
	if pending, _ := st.Updates.GetPendingUpdateRequests(ctx, "w"); len(pending) != 0 {
		t.Fatalf("PRECONDITION: the store held %d request(s) before the wake", len(pending))
	}
	if err := applyWake(wake, st, "c", 0); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.Updates.GetPendingUpdateRequests(ctx, "w")
	if len(pending) != 1 || pending[0].RequestID != "r1" || pending[0].UpdateName != "bump" {
		t.Errorf("after the wake the store holds %+v, want the one request r1/bump", pending)
	}
	// A list queues each, in order.
	st = &stores{Updates: NewUpdateStore()}
	list := map[string]json.RawMessage{"enqueue_update": json.RawMessage(`[{"request_id":"a","name":"x"},{"request_id":"b","name":"y"}]`)}
	if err := applyWake(list, st, "c", 0); err != nil {
		t.Fatal(err)
	}
	if pending, _ := st.Updates.GetPendingUpdateRequests(ctx, "w"); len(pending) != 2 || pending[0].RequestID != "a" || pending[1].RequestID != "b" {
		t.Errorf("a list queued %+v, want a then b", pending)
	}
}

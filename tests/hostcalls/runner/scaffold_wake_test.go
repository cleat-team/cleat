//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// twoChildWat waits on two children, with either `cleat_await_all_children` or `cleat_await_any_child` (the module's `$call` is what the test
// substitutes), and answers what the host handed it. Its step 1.1 is the only bracket that holds a dispatch.
func twoChildWat(op string, ids []string) string {
	list, _ := json.Marshal(ids)
	open, closing := "cleat-hostcalls/w2/open/1.1", "cleat-hostcalls/w2/close/1.1"
	return fmt.Sprintf(`(module
  (import "env" %q (func $await (param i32 i32 i32 i32) (result i64)))
  (import "env" "cleat_log" (func $log (param i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 16) %q)
  (data (i32.const 64) %q)
  (data (i32.const 256) %q)
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (drop (call $log (i32.const 16) (i32.const %d)))
    (drop (call $await (i32.const 64) (i32.const %d) (i32.const 512) (i32.const 256)))
    (drop (call $log (i32.const 256) (i32.const %d)))
    (i64.const 0)))`, op, open, string(list), closing, len(open), len(list), len(closing))
}

// TestScaffoldTwoChildWake is design section 6.2's two-child row: all-children answers both outcomes in input order once both seeds settle,
// any-child answers the first child once it settles, and a `[c2,c1]` forwarder loses the companion credit at index 0 even though c2 is a
// seeded child. The wake pair is the runner's own (one store set, the settlement between the two halves); the children are the K2 waits' seeds.
func TestScaffoldTwoChildWake(t *testing.T) {
	ctx := context.Background()
	tree := loadTree(t)
	caseID := "wake/two-child"
	c1, c2 := SeedID(caseID, "c1"), SeedID(caseID, "c2")

	// All-children: both seeds settle between the runs, and the replay answers both, in the order the guest listed them.
	t.Run("all children, both settle", func(t *testing.T) {
		c := guard.Case{ID: caseID,
			Host: guard.Host{SeedValues: map[string]json.RawMessage{
				"child:c1": json.RawMessage(`{"state":"running"}`),
				"child:c2": json.RawMessage(`{"state":"running"}`),
			}},
			Wake:   map[string]json.RawMessage{"complete_child": json.RawMessage(`[{"name":"c1","result":"r1"},{"name":"c2","result":"r2"}]`)},
			Replay: &guard.Replay{Expect: "wake", Effects: guard.Effects{}},
		}
		wasm := mustWat(t, twoChildWat("cleat_await_all_children", []string{c1, c2}))
		e := &Env{Tree: tree, SDK: "go", Wasm: wasm}
		run, u, err := e.runWakeRules(ctx, c, []guard.Step{{Op: "await_all_children"}}, "w2", wakeModeRules, 0)
		if err != nil || u != nil {
			t.Fatalf("%v %v", u, err)
		}
		if run.Fresh.Suspension == nil {
			t.Fatal("the fresh half did not suspend on two running children")
		}
		if run.Replay.Suspension != nil {
			t.Fatalf("the replay suspended again: %+v", run.Replay.Suspension)
		}
		answer := answerAt(observation{tokens: guard.BuildTokens(tree, "go", []guard.ScriptStep{{Path: "1.1", Op: "await_all_children"}}, run.Replay.Raw)}, "1.1")
		if answer == nil {
			t.Fatal("no answer recorded for the await")
		}
		for _, want := range []string{`"run_id":"` + c1 + `"`, `"result":"r1"`, `"run_id":"` + c2 + `"`, `"result":"r2"`} {
			if !strings.Contains(*answer, want) {
				t.Errorf("the answer %s does not hold %s", *answer, want)
			}
		}
		if strings.Index(*answer, c1) > strings.Index(*answer, c2) {
			t.Errorf("the answer is not in the guest's input order: %s", *answer)
		}
	})

	// Any-child: c1 settles and the replay answers it; the second seed's settlement is not what the call waited for.
	t.Run("any child, c1 settles", func(t *testing.T) {
		c := guard.Case{ID: caseID,
			Host: guard.Host{SeedValues: map[string]json.RawMessage{
				"child:c1": json.RawMessage(`{"state":"running"}`),
				"child:c2": json.RawMessage(`{"state":"running"}`),
			}},
			Wake:   map[string]json.RawMessage{"complete_child": json.RawMessage(`{"name":"c1","result":"r1"}`)},
			Replay: &guard.Replay{Expect: "wake", Effects: guard.Effects{}},
		}
		wasm := mustWat(t, twoChildWat("cleat_await_any_child", []string{c1, c2}))
		e := &Env{Tree: tree, SDK: "go", Wasm: wasm}
		run, u, err := e.runWakeRules(ctx, c, []guard.Step{{Op: "await_any_child"}}, "w2", wakeModeRules, 0)
		if err != nil || u != nil {
			t.Fatalf("%v %v", u, err)
		}
		if run.Replay.Suspension != nil {
			t.Fatalf("the replay suspended again: %+v", run.Replay.Suspension)
		}
		answer := answerAt(observation{tokens: guard.BuildTokens(tree, "go", []guard.ScriptStep{{Path: "1.1", Op: "await_any_child"}}, run.Replay.Raw)}, "1.1")
		if answer == nil || !strings.Contains(*answer, `"run_id":"`+c1+`"`) {
			t.Errorf("the answer is %v, want c1's outcome", answer)
		}
	})

	// The wrong member: the guest forwards [c2,c1] where the case names [c1,c2]. c2 is a seeded child, so this is not an unseeded-id case;
	// the order is the difference, and the companion credit is lost at index 0.
	t.Run("wrong member", func(t *testing.T) {
		handles := map[string][]string{"1.1": {"c1", "c2"}}
		o := observation{tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{
			"1.1": {{Kind: "dispatch", Identity: "core:cleat_await_all_children", HandleIn: []string{c2, c1}}},
		}}}
		deps := checkHandleIn(caseID, o, handles)
		if len(deps) != 1 || deps[0].Assertion != "handle_in@1.1" {
			t.Fatalf("the wrong member: %v", deps)
		}
		var dep struct {
			Index int `json:"index"`
		}
		_ = json.Unmarshal(deps[0].Observed, &dep)
		if dep.Index != 0 {
			t.Errorf("the departure names index %d, want 0: c2 is a seeded child, so only the order differs", dep.Index)
		}
		// The companion control: the same two ids in the case's order pass.
		if got := checkHandleIn(caseID, observation{tokens: guard.TokenResult{Inside: map[string][]guard.Dispatch{
			"1.1": {{Kind: "dispatch", Identity: "core:cleat_await_all_children", HandleIn: []string{c1, c2}}},
		}}}, handles); len(got) != 0 {
			t.Errorf("the exact order: %v", got)
		}
	})
}

// TestScaffoldFirstPendingReason: await_all_children's terminal reason names the first PENDING child, not the first one listed, which is what
// the engine formats (engine/children.go:791-803). A case seeding c1 completed and c2 running suspends on c2, and the template's reason must say
// so — a handles-only derivation would name c1 and fail a correct guest.
func TestScaffoldFirstPendingReason(t *testing.T) {
	c := guard.Case{ID: "g1/first-pending", Host: guard.Host{SeedValues: map[string]json.RawMessage{
		"child:c1": json.RawMessage(`{"state":"completed","result":"r1"}`),
		"child:c2": json.RawMessage(`{"state":"running"}`),
	}}}
	pending, err := childPending(c)
	if err != nil {
		t.Fatal(err)
	}
	if !pending[SeedID(c.ID, "c2")] || pending[SeedID(c.ID, "c1")] {
		t.Fatalf("childPending = %v, want c1 terminal and c2 pending", pending)
	}
	x := guard.Step{Op: "await_all_children", Args: map[string]json.RawMessage{
		"run_ids": mustJSON([]string{SeedID(c.ID, "c1"), SeedID(c.ID, "c2")}),
	}}
	got, err := ReasonOf("go", "await_all_children", x, pending)
	if err != nil {
		t.Fatal(err)
	}
	if want := "await_all_children(" + SeedID(c.ID, "c2") + ")"; got != want {
		t.Errorf("reason = %q, want %q (the first pending child, not the first listed)", got, want)
	}
}

// TestScaffoldHModeIsUnmeasuredWithoutTheDrain: arm H's precondition is that the host drain switched on (`drain host`). Without it the drain never
// started, so the tuple is UNMEASURED — not failed and not passed — exactly as the rule test reports it (engine/defer_suspension_rule_test.go:135-137).
// The twin, with the drain present, is clean: it passes the comparison and the effects check, so the local positive control is a real pass.
func TestScaffoldHModeIsUnmeasuredWithoutTheDrain(t *testing.T) {
	e := &Env{Tree: loadTree(t), SDK: "go"}
	c := guard.Case{ID: "h/precondition"}
	template, _, err := HTemplate("sleep", "cleat_sleep(60000ms)")
	if err != nil {
		t.Fatal(err)
	}
	effects, _ := ScaffoldEffects("h")
	refused := []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service refused stop", "drain host",
		"open 1.0", "1.0 service", "close 1.0", "open 1.1", "1.1 sleep suspends", "open 0.0", "0.0 service", "close 0.0",
		"end suspended cleat_sleep(60000ms)"}
	accesses := []Access{{Boundary: "service", Key: "svc/newer_before"}, {Boundary: "service", Key: "svc/older"}}
	run := func(tokens []string) ([]guard.Departure, *Unmeasured) {
		return e.checkScaffold(guard.Tuple{SDK: "go", Mode: "h"}, c,
			observation{tokens: guard.TokenResult{Tokens: tokens, Inside: map[string][]guard.Dispatch{}}, obs: Observed{Accesses: accesses}},
			nil, "1.1", "sleep", template, effects)
	}
	if deps, u := run(refused); u != nil || len(deps) != 0 {
		t.Fatalf("the clean twin is not clean: %s (%v)", u.Reason, deps)
	}
	noDrain := slices.DeleteFunc(slices.Clone(refused), func(tok string) bool { return tok == "drain host" })
	if _, u := run(noDrain); u == nil || !strings.Contains(u.Reason, "never reached a host drain") {
		t.Errorf("h without the host drain: %v", u)
	}
}

// TestScaffoldG1EarlyStopIsUnmeasured: the §6.2 early-stop fixture through the arm's comparison, not only through the function it calls. The
// observed tokens end at `close 1.0` and `end suspended`: X never entered, so the tuple is UNMEASURED — not failed at the first difference
// (`end suspended` where the template has `open 1.1`) and not passed. The UNMEASURED reason carries BOTH halves (design :1310): the precondition
// says why the mode measured nothing, and the first difference says where the run left the template.
func TestScaffoldG1EarlyStopIsUnmeasured(t *testing.T) {
	e := &Env{Tree: loadTree(t), SDK: "go"}
	c := guard.Case{ID: "g1/early-stop"}
	template, _, err := G1Template("sleep", "cleat_sleep(60000ms)")
	if err != nil {
		t.Fatal(err)
	}
	effects, _ := ScaffoldEffects("g1")
	early := []string{"open 0", "0 defer", "close 0", "open 1", "1 defer", "close 1", "open 2", "2 service", "close 2", "return",
		"open 1.0", "1.0 service", "close 1.0", "end suspended"}
	deps, u := e.checkScaffold(guard.Tuple{SDK: "go", Mode: "g1"}, c,
		observation{tokens: guard.TokenResult{Tokens: early, Inside: map[string][]guard.Dispatch{}}},
		nil, "1.1", "sleep", template, effects)
	if u == nil {
		t.Fatalf("the early stop was not UNMEASURED; departures: %v", deps)
	}
	if !strings.Contains(u.Reason, "did not suspend") {
		t.Errorf("the UNMEASURED reason does not name the precondition: %q", u.Reason)
	}
	if !strings.Contains(u.Reason, "`end suspended` where the template has `open 1.1`") {
		t.Errorf("the UNMEASURED reason does not name the first difference: %q", u.Reason)
	}
}

// TestScaffoldRefusesACaseStatedWant: a scaffold tuple takes its sequence and its effects from the template, so a case that states its own would
// have the block ignored — a want nothing compares is a case that measured nothing, and silently. Each shape is refused by name, in the
// direction that cannot be read as a pass.
func TestScaffoldRefusesACaseStatedWant(t *testing.T) {
	e := &Env{Tree: loadTree(t), SDK: "go"}
	template, _, err := HTemplate("sleep", "cleat_sleep(60000ms)")
	if err != nil {
		t.Fatal(err)
	}
	effects, _ := ScaffoldEffects("h")
	obs := observation{tokens: guard.TokenResult{Tokens: []string{"open 2", "2 service refused stop", "drain host", "open 1.1", "1.1 sleep suspends"}, Inside: map[string][]guard.Dispatch{}}}
	for _, tc := range []struct {
		name string
		want guard.Want
	}{
		{"want.trace", guard.Want{Trace: map[guard.Mode]guard.Trace{"h": {Sequence: []string{"end suspended"}}}}},
		{"want.effects", guard.Want{Effects: guard.Effects{"service": {"svc/cleaner"}}}},
		{"want.outcomes", guard.Want{Outcomes: []guard.Outcome{{Kind: guard.OK}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, u := e.checkScaffold(guard.Tuple{SDK: "go", Mode: "h"}, guard.Case{ID: "h/stated", Want: tc.want}, obs, nil, "1.1", "sleep", template, effects)
			if u == nil || !strings.Contains(u.Reason, "compared against nothing") && !strings.Contains(u.Reason, "measured nothing") {
				t.Errorf("a case stating %s: %v", tc.name, u)
			}
		})
	}
	// A mixed-mode case's want.effects belongs to its NON-scaffold tuple: the guard requires a handle-taking D2.continue case to carry a same-seed
	// U.wait companion, whose fresh/wake modes compare that block. The scaffold tuple must leave it alone rather than refuse it.
	mixed := guard.Case{ID: "h/mixed", Credits: []guard.Credit{{Outcome: "U.wait", Step: "1.1"}},
		Want: guard.Want{Effects: guard.Effects{"service": {"svc/cleaner"}}}}
	if _, u := e.checkScaffold(guard.Tuple{SDK: "go", Mode: "h"}, mixed, obs, nil, "1.1", "sleep", template, effects); u != nil {
		t.Errorf("a mixed-mode case's want.effects was refused: %s", u.Reason)
	}
	// The clean twin: the same case with no stated want is not UNMEASURED. It is not a full pass either — `obs` is a token fragment with no
	// accesses, so the comparison and the effects check both depart — but the refusal is the only thing this test pins.
	if _, u := e.checkScaffold(guard.Tuple{SDK: "go", Mode: "h"}, guard.Case{ID: "h/stated"}, obs, nil, "1.1", "sleep", template, effects); u != nil {
		t.Errorf("a case with no stated want: %s", u.Reason)
	}
}

// TestD0RegAssertsTheDeferPhaseHistory: the d0reg token template cannot tell a replay that ran the registration's body from one that ignored
// WithStopAtLastStoppable, so the arm asserts the `in_defer_phase` history row beside it. A history with no marked cleanup is UNMEASURED, and
// the comparison is not reached; the twin with the row present is clean (the comparison and the effects check both pass).
func TestD0RegAssertsTheDeferPhaseHistory(t *testing.T) {
	e := &Env{Tree: loadTree(t), SDK: "go"}
	template, _, err := D0RegTemplate("defer", d0RegReason)
	if err != nil {
		t.Fatal(err)
	}
	effects, _ := ScaffoldEffects("d0reg")
	tokens := []string{"open 0", "0 service", "close 0", "open 1", "1 defer refused stop", "drain host",
		"open 1.0", "1.0 service", "close 1.0", "end suspended workflow suspended"}
	accesses := []Access{{Boundary: "service", Key: "svc/cleanup"}}
	cleanup := engine.EventRecord{EventType: engine.EventTypeCall, Service: "svc", Op: "cleanup", InDeferPhase: true}
	mark := func(history []engine.EventRecord) (*Unmeasured, []guard.Departure) {
		deps, u := e.checkScaffold(guard.Tuple{SDK: "go", Mode: "d0reg"}, guard.Case{ID: "d0reg/history"},
			observation{tokens: guard.TokenResult{Tokens: tokens, Inside: map[string][]guard.Dispatch{}}, obs: Observed{History: history, Accesses: accesses}},
			nil, "1", "defer", template, effects)
		return u, deps
	}
	if u, _ := mark(nil); u == nil || !strings.Contains(u.Reason, "in_defer_phase") {
		t.Errorf("a replay with no marked cleanup: %v", u)
	}
	if u, deps := mark([]engine.EventRecord{cleanup}); u != nil || len(deps) != 0 {
		t.Errorf("the twin with the marked cleanup is not clean: %s (%v)", u.Reason, deps)
	}
}

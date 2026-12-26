package guard

import (
	"slices"
	"testing"
)

// The poll is the TypeScript guest's JS-engine interrupt handler's (cleat#5207): the TypeScript SDK declares it in ambient.anywhere, and no other SDK does.
const poll = "core:cleat_interrupt_requested"

func tsTree(t *testing.T) Tree {
	t.Helper()
	tree := treeFor(t, InventoryMilestone)
	if _, ok := tree.Inventory.SDKs["typescript"].Ambient.Anywhere[poll]; !ok {
		t.Fatalf("the real inventory's typescript section does not declare %s in ambient.anywhere", poll)
	}
	return tree
}

func seqs(ds []Dispatch) []uint64 {
	var out []uint64
	for _, d := range ds {
		out = append(out, d.Seq)
	}
	return out
}

func TestAnywherePollInsideAStepIsNotAToken(t *testing.T) {
	tree := tsTree(t)
	st := steps("1=call", "2=call")
	// seq 1 opens 1; polls land at 2 (before the target), 4 (after it), 6 (between brackets) and 8 (inside step 2, which has no target of its own yet).
	raw := trace("open 1", poll, "core:cleat_call", poll, "close 1", poll, "open 2", poll, "core:cleat_call", "close 2", "return", "end completed")
	clean := trace("open 1", "core:cleat_call", "close 1", "open 2", "core:cleat_call", "close 2", "return", "end completed")
	got := BuildTokens(tree, "typescript", st, raw)
	want := BuildTokens(tree, "typescript", st, clean)
	if !slices.Equal(got.Tokens, want.Tokens) {
		t.Fatalf("tokens with the polls %q, without %q", got.Tokens, want.Tokens)
	}
	if slices.ContainsFunc(got.Tokens, func(s string) bool { return s == "1 !"+poll || s == "2 !"+poll }) {
		t.Errorf("a poll became a token: %q", got.Tokens)
	}
	if len(got.Errors) != 0 {
		t.Errorf("errors %v: a poll between brackets must not be an undeclared dispatch", got.Errors)
	}
	if len(got.Inside["1"]) != 1 || got.Inside["1"][0].Identity != "core:cleat_call" {
		t.Errorf("step 1's brackets hold %v, want only its own call", seqs(got.Inside["1"]))
	}
	if got.Targets["1"] != 1 || got.Targets["2"] != 1 {
		t.Errorf("targets %v: a poll must not count as a step's target", got.Targets)
	}
	if !slices.Equal(seqs(got.Ambient), []uint64{2, 4, 6, 8}) {
		t.Errorf("ambient holds seqs %v, want 2 4 6 8 (inside, inside, between brackets, inside)", seqs(got.Ambient))
	}
}

// A negative control: the declaration names ONE identity. Another identity inside a step is a token, whether it is undeclared or declared in
// ambient.outside only (an outside grant does not leak into a step), and a poll beside it changes nothing about that.
func TestAnywhereDoesNotDeclareOtherIdentities(t *testing.T) {
	tree := tsTree(t)
	raw := trace("open 1", poll, "core:cleat_complete", "core:cleat_defer_phase", "core:cleat_call", "close 1", "return", "end completed")
	got := BuildTokens(tree, "typescript", steps("1=call"), raw)
	for _, tok := range []string{"1 !core:cleat_complete", "1 !core:cleat_defer_phase"} {
		if !slices.Contains(got.Tokens, tok) {
			t.Errorf("tokens %q lack %q: the declaration must not hide another identity", got.Tokens, tok)
		}
	}
	if _, outside := tree.Inventory.SDKs["typescript"].Ambient.Outside["core:cleat_defer_phase"]; !outside {
		t.Fatal("the control needs core:cleat_defer_phase declared in ambient.outside")
	}
}

func TestAnywhereHidesNoOtherDifference(t *testing.T) {
	tree := tsTree(t)
	st := steps("1=call", "2=call")
	want := []string{"open 1", "1 call", "close 1", "open 2", "2 call", "close 2", "return", "end completed"}
	// The control: with every poll dropped the sequence matches.
	ok := BuildTokens(tree, "typescript", st, trace("open 1", poll, "core:cleat_call", "close 1", "open 2", poll, "core:cleat_call", "close 2", "return", "end completed"))
	assertViolations(t, diffs(FirstDifference("sequence", want, ok.Tokens)))
	// Step 2's target is missing: the first difference names that, not a poll.
	bad := BuildTokens(tree, "typescript", st, trace("open 1", poll, "core:cleat_call", "close 1", "open 2", poll, "close 2", "return", "end completed"))
	assertViolations(t, diffs(FirstDifference("sequence", want, bad.Tokens)), "`close 2` where the sequence has `2 call`")
}

func TestAnywhereIsPerSDK(t *testing.T) {
	tree := tsTree(t)
	raw := trace("open 1", poll, "core:cleat_call", "close 1", "return", "end completed")
	for _, name := range []string{"go", "python", "csharp"} {
		if _, declares := tree.Inventory.SDKs[name].Ambient.Anywhere[poll]; declares {
			t.Fatalf("%s declares %s in ambient.anywhere: the rule is per SDK and only typescript needs it", name, poll)
		}
		got := BuildTokens(tree, name, steps("1=call"), raw)
		if !slices.Contains(got.Tokens, "1 !"+poll) {
			t.Errorf("%s: tokens %q lack `1 !%s`: an SDK without the declaration still sees the poll", name, got.Tokens, poll)
		}
	}
	// And the typescript SDK with the declaration cleared is the same as them.
	cleared := tree
	sdk := cleared.Inventory.SDKs["typescript"]
	sdk.Ambient.Anywhere = nil
	cleared.Inventory.SDKs["typescript"] = sdk
	got := BuildTokens(cleared, "typescript", steps("1=call"), raw)
	if !slices.Contains(got.Tokens, "1 !"+poll) {
		t.Errorf("typescript with ambient.anywhere cleared: tokens %q lack `1 !%s`", got.Tokens, poll)
	}
}

// A dispatch that handed the guest a stop or a suspension is part of the trace's meaning, and a declaration never hides it. No real trace can set
// either flag on this identity today (the engine records no answer of an i32-returning import), so this is a synthetic control.
func TestAnywhereStopStaysVisible(t *testing.T) {
	tree := tsTree(t)
	for _, flag := range []string{"stop", "suspends"} {
		raw := trace("open 1", poll+" "+flag, "close 1", "return", "end completed")
		got := BuildTokens(tree, "typescript", steps("1=call"), raw)
		if want := "1 !" + poll; !slices.Contains(got.Tokens, want) {
			t.Errorf("%s: tokens %q lack %q", flag, got.Tokens, want)
		}
		if len(got.Ambient) != 0 {
			t.Errorf("%s: ambient %v, want none", flag, seqs(got.Ambient))
		}
	}
}

// A poll after a stop neither sets nor clears the unwound state: the dispatch after it is still reported as made after the step unwound.
func TestAnywherePollKeepsUnwound(t *testing.T) {
	tree := tsTree(t)
	withPoll := BuildTokens(tree, "typescript", steps("1=call"), trace("open 1", "core:cleat_call refused stop", poll, "core:cleat_x", "drain host", "end suspended"))
	without := BuildTokens(tree, "typescript", steps("1=call"), trace("open 1", "core:cleat_call refused stop", "core:cleat_x", "drain host", "end suspended"))
	if !slices.Equal(withPoll.Tokens, without.Tokens) {
		t.Errorf("tokens with the poll %q, without %q", withPoll.Tokens, without.Tokens)
	}
	if want := []string{"undeclared dispatch after the step unwound at 1: core:cleat_x at seq 4"}; !slices.Equal(withPoll.Errors, want) {
		t.Errorf("errors %q, want exactly %q", withPoll.Errors, want)
	}
	if !slices.Equal(seqs(withPoll.Ambient), []uint64{3}) {
		t.Errorf("ambient seqs %v, want the poll alone at 3", seqs(withPoll.Ambient))
	}
}

// A raised step whose brackets hold only a poll is still an SDK-side refusal: Inside excludes the poll, so the credit does not move with the
// bytecode count. Without the declaration the same trace is not one (the control).
func TestAnywherePollKeepsSDKSideRefusal(t *testing.T) {
	tree, tuples := refusalTree(t)
	sdk := tree.Inventory.SDKs["go"]
	sdk.Ambient.Anywhere = map[string]string{"core:cleat_poll_update": "declared for the fixture: the runtime polls wherever it is"}
	tree.Inventory.SDKs["go"] = sdk
	refusal := tuples[1]
	refusal.Raw = trace("open 0", "core:cleat_poll_update", "close 0", "end completed")
	got, problems := EarnCredit(tree, tuples, refusal, refusal.Credits0())
	assertViolations(t, problems)
	if got.Layer != "sdk" {
		t.Errorf("credit %+v: want the sdk layer with a poll in the brackets", got)
	}
	bad := slices.Clone(tuples)
	bad[1] = refusal
	assertViolations(t, CheckResults(tree, results(bad)))
	t.Run("without the declaration", func(t *testing.T) {
		tree, tuples := refusalTree(t)
		refusal := tuples[1]
		refusal.Raw = trace("open 0", "core:cleat_poll_update", "close 0", "end completed")
		_, problems := EarnCredit(tree, tuples, refusal, refusal.Credits0())
		assertViolations(t, problems, "its brackets hold core:cleat_poll_update at seq 2")
	})
}

func TestAnywhereTreeRules(t *testing.T) {
	assertViolations(t, CheckTree(tsTree(t)))
	for _, tc := range []struct {
		name string
		edit func(*SDK)
		want string
	}{
		{"no reason", func(s *SDK) { s.Ambient.Anywhere[poll] = "" }, "SDK typescript ambient anywhere " + poll + " without reason"},
		{"also outside", func(s *SDK) {
			s.Ambient.Outside[poll] = "an outside grant beside the anywhere one, which would be dead"
		},
			"SDK typescript ambient anywhere " + poll + " is also in ambient outside"},
		{"not an expected gap", func(s *SDK) { delete(s.ExpectedUnsupported, poll) },
			"SDK typescript ambient anywhere " + poll + " is not in expected_unsupported"},
		{"an op's target", func(s *SDK) {
			s.Ambient.Anywhere["core:cleat_call"] = "a target of an op is never ambient, for the control"
		},
			"SDK typescript ambient anywhere core:cleat_call is not in expected_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := tsTree(t)
			sdk := tree.Inventory.SDKs["typescript"]
			sdk.Ambient.Anywhere = maps2(sdk.Ambient.Anywhere)
			sdk.Ambient.Outside = maps2(sdk.Ambient.Outside)
			sdk.ExpectedUnsupported = maps2(sdk.ExpectedUnsupported)
			tc.edit(&sdk)
			tree.Inventory.SDKs["typescript"] = sdk
			assertViolations(t, CheckTree(tree), tc.want)
		})
	}
}

func maps2(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

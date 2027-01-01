package guard

import (
	"slices"
	"testing"
)

// wrapTree is a fixture for the component-only outcome table (cleat#5182): a K2 call whose case file requires L.timeout.wrap, with one case that
// credits it on the component ABI only, so a core SDK has no tuple for it.
func wrapTree(t *testing.T) (Tree, CaseFile) {
	t.Helper()
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-await-signals")
	f.Requires = append(f.Requires, "L.timeout.wrap")
	delete(f.NA, "L.timeout.wrap")
	c := scriptCase("await-signals/wrapped-timeout-waits", "L.timeout.wrap", "await_signals")
	c.OnlyABI = &OnlyABI{ABIs: []ABI{Component}, Why: fixtureReason}
	f.Cases = append(f.Cases, c)
	tree.Cases[casePath(f.Call)] = f
	return tree, f
}

func TestComponentOnlyWrapCaseIsAdmittedAndNarrowed(t *testing.T) {
	tree, _ := wrapTree(t)
	assertViolations(t, CheckTree(tree))
	// Core: no tuple carries the outcome, and E says nothing about it. Component: the case derives its tuples.
	core, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	for _, tuple := range core {
		if tuple.Case == "await-signals/wrapped-timeout-waits" {
			t.Errorf("a core leg carries the component-only case: %s", tuple)
		}
	}
	comp, errs := ExpectedSet(tree, "python")
	assertViolations(t, errs)
	if !slices.ContainsFunc(comp, func(tp Tuple) bool { return tp.Case == "await-signals/wrapped-timeout-waits" }) {
		t.Errorf("the component leg has no tuple for the wrap case: %v", names(comp))
	}
}

func TestComponentOnlyWrapCaseIsRefusedWhenItCreditsWhatCoreHas(t *testing.T) {
	tree, f := wrapTree(t)
	f.Requires = append(f.Requires, "L.timeout.max")
	delete(f.NA, "L.timeout.max")
	f.Cases[1].Credits = append(f.Cases[1].Credits, Credit{Outcome: "L.timeout.max", Step: "0"})
	tree.Cases[casePath(f.Call)] = f
	assertViolations(t, CheckTree(tree), "durable-await-signals case await-signals/wrapped-timeout-waits: only_abi is redundant; all ops target every ABI of the call",
		"durable-await-signals: required outcome L.timeout.max has no credit in a case that applies on core")
}

func TestComponentOnlyWrapCaseOnCoreIsRefused(t *testing.T) {
	tree, f := wrapTree(t)
	f.Cases[1].OnlyABI = &OnlyABI{ABIs: []ABI{Core}, Why: fixtureReason}
	tree.Cases[casePath(f.Call)] = f
	got := CheckTree(tree)
	if len(got) == 0 {
		t.Fatal("only_abi: [core] with a component-only credit was admitted")
	}
}

func TestComponentOnlyWrapStillRequiredOnComponent(t *testing.T) {
	tree, f := wrapTree(t)
	f.Cases = f.Cases[:1]
	tree.Cases[casePath(f.Call)] = f
	_, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	_, errs = ExpectedSet(tree, "python")
	assertViolations(t, errs, "required outcome L.timeout.wrap of durable-await-signals contributes no tuple to E on component")
}

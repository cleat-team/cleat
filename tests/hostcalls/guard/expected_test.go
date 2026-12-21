package guard

import (
	"slices"
	"strings"
	"testing"
)

func names(set []Tuple) []string {
	out := make([]string, len(set))
	for i, tuple := range set {
		out[i] = tuple.String()
	}
	return out
}

// assertNone fails when any message contains the fragment: a clean twin must not mention the violation its broken twin names.
func assertNone(t *testing.T, got []string, fragment string) {
	t.Helper()
	for _, msg := range got {
		if strings.Contains(msg, fragment) {
			t.Errorf("unexpected %q in %v", fragment, got)
		}
	}
}

func TestExpectedSetOneCoreOnlyRowTwoABIs(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	requiredCase(t, &tree, "cleat_json_parse")
	requiredCase(t, &tree, "durable-version")
	got, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	if want := []string{"go/cleat_json_parse/cleat_json_parse/d0/d0", "go/durable-version/durable-version/d0/d0"}; !slices.Equal(names(got), want) {
		t.Errorf("go E = %v, want %v", names(got), want)
	}
	got, errs = ExpectedSet(tree, "python")
	assertViolations(t, errs)
	if want := []string{"python/durable-version/durable-version/d0/d0"}; !slices.Equal(names(got), want) {
		t.Errorf("python E = %v, want %v: a core-only row is required of Go and of no component SDK", names(got), want)
	}
	delete(tree.Cases, casePath("cleat_json_parse"))
	_, errs = ExpectedSet(tree, "go")
	assertViolations(t, errs, "required call cleat_json_parse contributes no tuple to E on core")
	_, errs = ExpectedSet(tree, "python")
	assertNone(t, errs, "cleat_json_parse")
}

func TestExpectedSetEmptyAndUnknown(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	_, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs, "empty expected set for go")
	_, errs = ExpectedSet(tree, "cobol")
	assertViolations(t, errs, "SDK cobol is not in the inventory")
	requiredCase(t, &tree, "durable-version")
	_, errs = ExpectedSet(tree, "go")
	assertViolations(t, errs)
}

// helperTree is the section 6.2 control for the applicability rule: durable-version is required on both ABIs, and one case uses a helper op whose row has
// a component identity only.
func helperTree(t *testing.T) (Tree, *CaseFile) {
	tree := treeFor(t, InventoryMilestone)
	tree.sources = map[string][]byte{"engine/fixture.go": []byte("package engine\nfunc (s *execSession) helper() {}\n")}
	tree.tracked["engine/fixture.go"] = true
	tree.Universe[Component]["wit:x-helper"] = nil
	for name, sdk := range tree.Inventory.SDKs {
		if sdk.ABI == Component {
			sdk.Identities["wit:x-helper"] = Listing{Status: "listed", Reason: "pending: fixture helper issue #1"}
			tree.Inventory.SDKs[name] = sdk
		}
	}
	tree.Calls.Calls = append(tree.Calls.Calls, CallRow{
		Call: "x-helper", Class: "K3", Identities: CallIdentities{WIT: "x-helper"},
		Ops: []string{"x"}, Step: []byte("null"), Cases: "pending: fixture helper issue #1",
		DSlot: &DeferSlot{ID: "D3.answers", By: "no-refusal", Cite: "engine/fixture.go:2"},
	})
	f := requiredCase(t, &tree, "durable-version")
	f.Requires = append(f.Requires, "S.value", "R.recorded")
	delete(f.NA, "S.value")
	delete(f.NA, "R.recorded")
	f.Cases = append(f.Cases, scriptCase("version/value", "S.value", "version", "service"),
		scriptCase("version/replay-helper", "R.recorded", "version", "x"))
	tree.Cases[casePath(f.Call)] = f
	return tree, &f
}

func TestExpectedSetHelperLosesItsTarget(t *testing.T) {
	tree, f := helperTree(t)
	// Without only_abi the case has no applicable derivation on core: an error by case, step, op and ABI, never a quietly smaller E.
	_, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs, "version/replay-helper step 1 op x has no target on core, and the case declares no only_abi")
	// The disagreement is a property of the case, so every leg reports it, not only the leg of the ABI that lost the target.
	_, errs = ExpectedSet(tree, "python")
	assertViolations(t, errs, "version/replay-helper step 1 op x has no target on core, and the case declares no only_abi")
	// With only_abi added the guard and the leg both still fail, by different messages, and the leg names the outcome while version/value still runs.
	f.Cases[2].OnlyABI = &OnlyABI{ABIs: []ABI{Component}, Why: fixtureReason}
	tree.Cases[casePath(f.Call)] = *f
	assertViolations(t, CheckTree(tree), "durable-version: required outcome R.recorded has no credit in a case that applies on core")
	got, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs, "required outcome R.recorded of durable-version contributes no tuple to E on core")
	if !slices.Contains(names(got), "go/durable-version/version/value/fresh") {
		t.Errorf("version/value stopped running on go: %v", names(got))
	}
	_, errs = ExpectedSet(tree, "python")
	assertViolations(t, errs)
}

func TestExpectedSetOnlyABIMustBeBorneOut(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-version")
	f.Requires = append(f.Requires, "S.value")
	delete(f.NA, "S.value")
	f.Cases = append(f.Cases, scriptCase("version/value", "S.value", "version", "service"))
	tree.Cases[casePath(f.Call)] = f
	_, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	f.Cases[1].OnlyABI = &OnlyABI{ABIs: []ABI{Core}, Why: fixtureReason}
	tree.Cases[casePath(f.Call)] = f
	_, errs = ExpectedSet(tree, "go")
	assertViolations(t, errs, "only_abi not borne out by the call table: every op of the case has a component target")
}

func TestExpectedSetRegistrationIsComponentOnly(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-defer")
	f.Requires = append(f.Requires, "D0.registration")
	f.Cases = append(f.Cases, Case{
		ID: "defer/registration", Scaffold: "defer", Steps: []Step{{Op: "defer"}},
		Credits: []Credit{{Outcome: "D0.registration", Step: "x"}},
	})
	tree.Cases[casePath(f.Call)] = f
	_, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	// Delete the case that carries the credit: the component leg must now say so, and the core leg still must not (the runner's per-ABI na).
	f.Cases = f.Cases[:1]
	tree.Cases[casePath(f.Call)] = f
	_, errs = ExpectedSet(tree, "go")
	assertViolations(t, errs)
	_, errs = ExpectedSet(tree, "python")
	assertViolations(t, errs, "required outcome D0.registration of durable-defer contributes no tuple to E on component")
}

func TestTupleOrderAndDuplicateKey(t *testing.T) {
	a := Tuple{"go", "durable-log", "log/a", "fresh"}
	for _, tc := range []struct {
		name string
		b    Tuple
		want int
	}{
		{"same", a, 0},
		{"sdk first", Tuple{"python", "a", "a", "fresh"}, -1},
		{"then call", Tuple{"go", "durable-now", "a", "fresh"}, -1},
		{"then case", Tuple{"go", "durable-log", "log/b", "fresh"}, -1},
		{"then mode in the table's order, not by name", Tuple{"go", "durable-log", "log/a", "replay"}, -1},
		{"d0 sorts after wake", Tuple{"go", "durable-log", "log/a", "d0"}, -1},
	} {
		if got := a.Compare(tc.b); got != tc.want {
			t.Errorf("%s: Compare = %d, want %d", tc.name, got, tc.want)
		}
	}
	if (Tuple{"go", "c", "x", "wake"}).Compare(Tuple{"go", "c", "x", "d0"}) >= 0 {
		t.Error("wake must sort before d0, the order of the mode table")
	}
	// Duplicate key: the same four fields. A differing mode is a different tuple.
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-version")
	f.Requires = append(f.Requires, "S.value")
	delete(f.NA, "S.value")
	f.Cases = append(f.Cases, scriptCase("version/value", "S.value", "version", "service"))
	tree.Cases[casePath(f.Call)] = f
	set, errs := ExpectedSet(tree, "go")
	assertViolations(t, errs)
	if !slices.Contains(names(set), "go/durable-version/version/value/fresh") || !slices.Contains(names(set), "go/durable-version/version/value/replay") {
		t.Errorf("one case, two modes: %v", names(set))
	}
	f.Cases = append(f.Cases, f.Cases[1])
	tree.Cases[casePath(f.Call)] = f
	_, errs = ExpectedSet(tree, "go")
	assertViolations(t, errs, "expected tuple go/durable-version/version/value/fresh appears twice")
}

// TestD0RegTupleIsComponentOnlyOnlyTheTuple: d0reg is component-only (design section 3.6 — armStopAtLastStoppable returns at once on a core module), so a
// core leg must carry no d0reg tuple. The narrowing is PER TUPLE, not per case: the same case often pairs D0.registration with a credit a core
// leg earns in another mode, and dropping Core for the whole case would silently remove that other mode's core tuple. Both halves are asserted
// here, and the known-positive is a case whose only credit is D0.registration (it must contribute nothing to the core E).
func TestD0RegTupleIsComponentOnlyOnlyTheTuple(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-defer")
	f.Requires = append(f.Requires, "D0.registration")
	// One case pairing the registration with a FRESH credit — the mode a core leg can run — and one case that carries only the registration.
	f.Cases = append(f.Cases,
		Case{
			ID: "defer/registration-and-fresh", Scaffold: "defer", Steps: []Step{{Op: "defer"}},
			Credits: []Credit{{Outcome: "D0.registration", Step: "x"}, {Outcome: "S.value", Step: "0"}},
		},
		Case{
			ID: "defer/registration-only", Scaffold: "defer", Steps: []Step{{Op: "defer"}},
			Credits: []Credit{{Outcome: "D0.registration", Step: "x"}},
		},
	)
	// The freshest case needs a trace the guard's checks accept; the other checks are not what this test is about, so only the tuple set is
	// read and every other violation is ignored.
	for i := range f.Cases {
		if f.Cases[i].ID == "defer/registration-and-fresh" {
			f.Cases[i].Want.Trace = map[Mode]Trace{"fresh": {Sequence: []string{"open 0", "0 defer", "close 0", "end completed"}}}
		}
	}
	tree.Cases[casePath(f.Call)] = f

	goSet, _ := ExpectedSet(tree, "go")
	pySet, _ := ExpectedSet(tree, "python")
	has := func(set []Tuple, mode Mode, id string) bool {
		return slices.ContainsFunc(set, func(t Tuple) bool { return t.Mode == mode && t.Case == id })
	}
	if has(goSet, "d0reg", "defer/registration-and-fresh") || has(goSet, "d0reg", "defer/registration-only") {
		t.Errorf("a core leg carries a d0reg tuple: %v", goSet)
	}
	if !has(pySet, "d0reg", "defer/registration-and-fresh") || !has(pySet, "d0reg", "defer/registration-only") {
		t.Errorf("a component leg carries no d0reg tuple: %v", pySet)
	}
	// The per-tuple half: the paired case's fresh tuple survives on core, so the edit did not drop Core for the whole case.
	if !has(goSet, "fresh", "defer/registration-and-fresh") {
		t.Errorf("the paired case lost its core fresh tuple: %v", goSet)
	}
}

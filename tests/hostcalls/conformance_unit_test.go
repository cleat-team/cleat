//go:build cgo

package hostcalls

import (
	"flag"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// TestPartialIsByValue: flag.Lookup("test.run") is non-nil in every test binary, so a leg that read its presence would call every run narrowed. Only
// a non-empty value narrows.
func TestPartialIsByValue(t *testing.T) {
	f := flag.Lookup("test.run")
	if f == nil {
		t.Fatal("test.run is not registered: this is not a test binary")
	}
	old := f.Value.String()
	t.Cleanup(func() { _ = f.Value.Set(old) })
	for _, tc := range []struct {
		value string
		want  bool
	}{{"", false}, {"TestHostCallConformance", true}, {"^$", true}} {
		if err := f.Value.Set(tc.value); err != nil {
			t.Fatal(err)
		}
		if got := narrowed(); got != tc.want {
			t.Errorf("-run %q: narrowed() = %v, want %v", tc.value, got, tc.want)
		}
	}
}

// TestLegUnselected: with no CLEAT_HOSTCALLS_SDK the leg skips by name and measures nothing.
func TestLegUnselected(t *testing.T) {
	t.Setenv(envSDK, "")
	var inner *testing.T
	t.Run("leg", func(it *testing.T) {
		inner = it
		TestHostCallConformance(it)
	})
	if !inner.Skipped() {
		t.Error("an unselected leg did not skip")
	}
}

func tupleOf(status guard.Status) guard.TupleResult {
	return guard.TupleResult{Tuple: guard.Tuple{SDK: "go", Call: "durable-now", Case: "now/value", Mode: "fresh"}, Status: status, Reason: "why"}
}

// TestUnmeasuredFailsLeg and TestSkippedFailsCILeg: an `unmeasured` tuple fails the leg whatever the environment, and a `skipped` one fails it when
// CLEAT_REQUIRE_TOOLCHAINS is declared (sections 3.6, 7.4).
func TestUnmeasuredFailsLeg(t *testing.T) {
	got := legFailures([]guard.TupleResult{tupleOf(guard.StatusPass), tupleOf(guard.StatusUnmeasured)}, false)
	if len(got) != 1 || !strings.Contains(got[0], "is UNMEASURED: why") {
		t.Errorf("%v", got)
	}
	if got := legFailures([]guard.TupleResult{tupleOf(guard.StatusPass), tupleOf(guard.StatusUnsupported), tupleOf(guard.StatusKnown)}, false); len(got) != 0 {
		t.Errorf("clean twin: %v", got)
	}
}

func TestSkippedFailsCILeg(t *testing.T) {
	skipped := []guard.TupleResult{tupleOf(guard.StatusSkipped)}
	if got := legFailures(skipped, true); len(got) != 1 || !strings.Contains(got[0], "was skipped and CLEAT_REQUIRE_TOOLCHAINS is declared") {
		t.Errorf("declared: %v", got)
	}
	if got := legFailures(skipped, false); len(got) != 0 {
		t.Errorf("not declared: %v", got)
	}
	t.Setenv(envToolchains, "go")
	if !requiredToolchains() {
		t.Error("CLEAT_REQUIRE_TOOLCHAINS=go is not read as declared")
	}
}

// TestEmptyEForSelectedLeg and TestRequiredCaseFileDeleted: the leg's own expected set, over the real tree and over copies of it.
func TestEmptyEForSelectedLeg(t *testing.T) {
	tree := realTree(t)
	if _, problems := guard.ExpectedSet(tree, "go"); len(problems) != 0 {
		t.Fatalf("the real tree's E has problems: %v", problems)
	}
	empty := tree
	empty.Calls.Calls = slices.Clone(tree.Calls.Calls)
	for i := range empty.Calls.Calls {
		empty.Calls.Calls[i].Cases = "pending: not written #1"
	}
	_, problems := guard.ExpectedSet(empty, "go")
	if !slices.Contains(problems, "empty expected set for go") {
		t.Errorf("%v", problems)
	}
}

func TestRequiredCaseFileDeleted(t *testing.T) {
	tree := realTree(t)
	missing := tree
	missing.Cases = make(map[string]guard.CaseFile)
	for path, file := range tree.Cases {
		if file.Call != "durable-log" {
			missing.Cases[path] = file
		}
	}
	set, problems := guard.ExpectedSet(missing, "go")
	want := "required call durable-log contributes no tuple to E on core: case file tests/hostcalls/cases/durable-log.json is missing"
	if !slices.Contains(problems, want) {
		t.Errorf("problems %v, want %q", problems, want)
	}
	for _, tuple := range set {
		if tuple.Call == "durable-log" {
			t.Errorf("durable-log still contributes %s", tuple)
		}
	}
	if len(set) == 0 {
		t.Error("every other K3 tuple must still be in E")
	}
}

func realTree(t *testing.T) guard.Tree {
	t.Helper()
	tree, err := guard.LoadTree("../..")
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

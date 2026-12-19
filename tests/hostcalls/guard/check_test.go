package guard

import (
	"slices"
	"testing"
)

// The gated milestone is the one the tree is at: `.github/workflows/hostcalls.yml` is tracked, which is the switch
// (design section 6.4). S7a sets Go's and Python's legs `required`; every identity is still `listed` because nothing
// is `covered` until S3 measures results, and every K3 row is `required` with its whole case file. Every other class
// is still pending (K1, K2, K4) or permanently unreachable (K5). The guard passes the tree, CheckResults has no
// `covered` row to read, and the expected set of every SDK holds K3 tuples and nothing else: a core-only row is the
// Go-and-core-SDKs' and no component SDK's.
//
// This was TestInventoryMilestoneRealTree until S7a: the name described the milestone the tree had left, and a test
// named for one milestone while asserting the other is a stale name waiting to mislead.
func TestGatedMilestoneRealTree(t *testing.T) {
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Milestone != GatedMilestone {
		t.Fatalf("milestone %s: .github/workflows/hostcalls.yml is tracked, so the tree is at the gated milestone", tree.Milestone)
	}
	for _, name := range []string{"go", "python"} {
		if leg := tree.Inventory.SDKs[name].Leg; leg != "required" {
			t.Errorf("S7a's two legs are required and %s's is %q", name, leg)
		}
	}
	for name, sdk := range tree.Inventory.SDKs {
		for id, listing := range sdk.Identities {
			if listing.Status != "listed" {
				t.Errorf("%s (%s) is %q: nothing is covered until a slice measures results (S3)", id, name, listing.Status)
			}
		}
	}
	k3 := 0
	for _, row := range tree.Calls.Calls {
		switch {
		case row.Class == "K3":
			k3++
			if row.Cases != "required" {
				t.Errorf("K3 row %s is %q, want required with its case file", row.Call, row.Cases)
			}
			if _, ok := tree.Cases[casePath(row.Call)]; !ok {
				t.Errorf("K3 row %s has no case file %s", row.Call, casePath(row.Call))
			}
		case row.Cases == "required":
			t.Errorf("row %s (%s) is required before its case file exists", row.Call, row.Class)
		}
	}
	if k3 == 0 {
		t.Fatal("read no K3 rows")
	}
	if len(tree.Cases) != k3 {
		t.Errorf("%d case files for %d K3 rows", len(tree.Cases), k3)
	}
	assertViolations(t, CheckTree(tree))
	assertViolations(t, CheckResults(tree, nil))
	for name, sdk := range tree.Inventory.SDKs {
		set, errs := ExpectedSet(tree, name)
		assertViolations(t, errs)
		if len(set) == 0 {
			t.Errorf("%s: E is empty with the K3 files present", name)
		}
		for _, tuple := range set {
			if tuple.SDK != name {
				t.Errorf("%s: tuple %s is another SDK's", name, tuple)
			}
			if row := callIndex(tree).names[tuple.Call]; row.Class != "K3" || row.Identities.name(sdk.ABI) == "" {
				t.Errorf("%s: tuple %s is not a K3 call with an identity on %s", name, tuple, sdk.ABI)
			}
		}
	}
}

// A `replay.expect` outside section 3.5's four values is a case-file error here, not a recorded replay at run time: a typo has to be named by the tree
// check, because the leg cannot tell it from the mode it meant. The real tree, whose 17 files use recorded and reenter, is the clean control.
func TestReplayExpectIsAClosedSet(t *testing.T) {
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	path := casePath("side-effect-recorded")
	file := tree.Cases[path]
	file.Cases = slices.Clone(file.Cases)
	edited := false
	for i := range file.Cases {
		if file.Cases[i].Replay == nil {
			continue
		}
		replay := *file.Cases[i].Replay
		replay.Expect = "recored"
		file.Cases[i].Replay = &replay
		edited = true
	}
	if !edited {
		t.Fatal("side-effect-recorded has no replay block to edit")
	}
	tree.Cases[path] = file
	assertViolations(t, CheckTree(tree), `replay.expect "recored" is not one of recorded, reenter, wake, diverge`)
}

// The tree entry never reads O: a leg has none, and a covered row with no results must not read as "no passing credit" there.
func TestEntryPointsLegSide(t *testing.T) {
	for _, tc := range []struct {
		milestone Milestone
		want      []string
	}{
		{GatedMilestone, nil},
		{InventoryMilestone, []string{"core:cleat_version (go): covered before the gated milestone"}},
	} {
		tree := treeFor(t, tc.milestone)
		requiredCase(t, &tree, "durable-version")
		sdk := tree.Inventory.SDKs["go"]
		sdk.Identities["core:cleat_version"] = Listing{Status: "covered"}
		tree.Inventory.SDKs["go"] = sdk
		got := CheckTree(tree)
		if tc.want == nil {
			assertNone(t, got, "no passing credit")
		}
		assertViolations(t, got, tc.want...)
	}
	// The aggregate entry with that tree and no results for the covered identity's SDK reads nothing; with an empty O for it, the covered rule fires.
	tree := treeFor(t, GatedMilestone)
	requiredCase(t, &tree, "durable-version")
	sdk := tree.Inventory.SDKs["go"]
	sdk.Leg = "required"
	sdk.Identities["core:cleat_version"] = Listing{Status: "covered"}
	tree.Inventory.SDKs["go"] = sdk
	assertViolations(t, CheckResults(tree, nil))
	assertViolations(t, CheckResults(tree, []Results{{Header: Header{SDK: "go"}}}), "core:cleat_version (go) covered with no passing credit for the ID D3.answers: tuple go/durable-version/durable-version/d0/d0 is not in O")
}

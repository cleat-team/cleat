package guard

import (
	"strings"
	"testing"
)

// The inventory milestone is the one the tree is at: no workflow, no case file, every K3 row still pending. The guard passes it, CheckResults has
// nothing to read, and a leg selected there has an empty expected set by name rather than a quiet pass.
func TestInventoryMilestoneRealTree(t *testing.T) {
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Milestone != InventoryMilestone {
		t.Fatalf("milestone %s: this slice's done-when is the inventory milestone", tree.Milestone)
	}
	if len(tree.Cases) != 0 {
		t.Fatalf("case files present at S1b-2a: %d", len(tree.Cases))
	}
	k3 := 0
	for _, row := range tree.Calls.Calls {
		if row.Class == "K3" {
			k3++
			if !strings.HasPrefix(row.Cases, "pending:") {
				t.Errorf("K3 row %s is %q, want pending", row.Call, row.Cases)
			}
		}
		if row.Cases == "required" {
			t.Errorf("row %s is required before its case file exists", row.Call)
		}
	}
	if k3 == 0 {
		t.Fatal("read no K3 rows")
	}
	assertViolations(t, CheckTree(tree))
	assertViolations(t, CheckResults(tree, nil))
	for name := range tree.Inventory.SDKs {
		set, errs := ExpectedSet(tree, name)
		if len(set) != 0 {
			t.Errorf("%s: E holds %v with no case file", name, names(set))
		}
		assertViolations(t, errs, "empty expected set for "+name)
	}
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

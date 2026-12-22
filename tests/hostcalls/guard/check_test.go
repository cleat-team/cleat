package guard

import (
	"slices"
	"strings"
	"testing"
)

// The gated milestone is the one the tree is at: `.github/workflows/hostcalls.yml` is tracked, which is the switch
// (design section 6.4). S7a set Go's and Python's legs `required`. S3b wrote 13 K1 case files and S3c four more
// (durable-schedule-cron, durable-list-crons, plugin-call, plugin-call-streaming), flipping each row to `required`
// and covering the K1 and K3 identities for Go and Python -- except Go's four permanent K3 records and the K1
// row below that no legal case can be written for yet (fetch was a second until cleat#5166 landed it). (durable-delete-cron was a third until
// cleat#5176 typed the import and wrote its case file, and Python's `durable-poll-update` was a fourth exception, an open
// departure on its frontier refusal, until cleat#5145 typed the import.) S4c wrote the six K2 waits that have a reachable binding on both SDKs; the two
// that do not stay pending on the issue that says why. S4d wrote the nine K4 lifecycle calls that have a legal case (continue-as-new-versioned on Python
// only, Go's `core:cleat_continue_as_new_versioned` a declared gap in expected_unsupported on #5190); the one with no binding an arm can call stays
// pending on the issue that says why (#5192), and K5 stays permanently unreachable.
//
// N.no-store is CREDITED for the first time here (plugin/no-registry, stream/no-registry, cron/no-store), and the
// predicate that makes that legal is worth stating rather than counting: before S3c every declaration of it in the
// tree was an `na`, because no case had ever observed a K1 call's unconfigured-store path on both ABIs. The `N.`
// family carries fresh+replay rules (guard/modes.go:24), so a crediting case has to earn the credit on BOTH halves,
// and each of these does: the refusal is recorded (or, for a plugin call, produced live again at the empty-history
// frontier) and asserted by text both ABIs carry.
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
	// Every row this batch wrote is required WITH its file; every other row is not required. The one K1 row left
	// pending is deliberate and names the filed issue rather than a slice, because "a later slice" is not a
	// reason a reader can check. (fetch left this set when cleat#5166 landed: its case file is written.)
	pendingK1 := map[string]string{
		"side-effect": "#5169",
	}
	// The K2 waits: the six written are required with their files, and the two with no reachable binding are pending on the issue that says why
	// (neither SDK dispatches core:cleat_wait_for_event, #5181; the resumable wait's slot and re-entry are unwritable, #5183). The set is closed in
	// both directions, so a K2 row that is neither is a regression and not an unchecked row.
	writtenK2 := map[string]bool{
		"durable-sleep":              true,
		"durable-await-signals":      true,
		"durable-await-child":        true,
		"durable-await-all-children": true,
		"durable-await-any-child":    true,
		"durable-await-promise":      true,
	}
	pendingK2 := map[string]string{
		"durable-wait-for-event":           "#5181",
		"durable-wait-for-event-resumable": "#5183",
	}
	// The K4 lifecycle calls (S4d): the nine written are required with their files (continue-as-new-versioned measured on Python only, with Go's
	// `core:cleat_continue_as_new_versioned` in expected_unsupported on #5190, the generated Go import disagreeing with the host's registration), and
	// the one with no binding an arm can call is pending on the issue that says why (durable-defer-phase, #5192). Closed in both directions, as K2's is.
	writtenK4 := map[string]bool{
		"durable-acquire-lock":            true,
		"continue-as-new-versioned":       true,
		"durable-complete-update":         true,
		"durable-continue-as-new":         true,
		"durable-defer":                   true,
		"durable-register-update-handler": true,
		"durable-release-lock":            true,
		"set-query-state":                 true,
		"set-scope":                       true,
	}
	pendingK4 := map[string]string{
		"durable-defer-phase": "#5192",
	}
	wrote := 0
	for _, row := range tree.Calls.Calls {
		switch {
		case row.Class == "K3", row.Class == "K1" && row.Cases == "required", row.Class == "K2" && writtenK2[row.Call], row.Class == "K4" && writtenK4[row.Call]:
			if row.Cases != "required" {
				t.Errorf("row %s (%s) is %q, want required with its case file", row.Call, row.Class, row.Cases)
				continue
			}
			if _, ok := tree.Cases[casePath(row.Call)]; !ok {
				t.Errorf("required row %s has no case file %s", row.Call, casePath(row.Call))
				continue
			}
			wrote++
		case row.Class == "K2" && pendingK2[row.Call] != "":
			if !strings.HasPrefix(row.Cases, "pending:") || !strings.Contains(row.Cases, pendingK2[row.Call]) {
				t.Errorf("the %s row is %q, want pending on the issue that blocks it (%s)", row.Call, row.Cases, pendingK2[row.Call])
			}
		case row.Class == "K4" && pendingK4[row.Call] != "":
			if !strings.HasPrefix(row.Cases, "pending:") || !strings.Contains(row.Cases, pendingK4[row.Call]) {
				t.Errorf("the %s row is %q, want pending on the issue that blocks it (%s)", row.Call, row.Cases, pendingK4[row.Call])
			}
		case row.Class == "K4":
			t.Errorf("K4 row %s is %q; every K4 row must be required with its case file, or the one named pending (durable-defer-phase #5192)", row.Call, row.Cases)
		case row.Class == "K2":
			t.Errorf("K2 row %s is %q; every K2 row must be required with its case file, or one of the two named pendings (durable-wait-for-event #5181, durable-wait-for-event-resumable #5183)", row.Call, row.Cases)
		case pendingK1[row.Call] != "":
			if !strings.HasPrefix(row.Cases, "pending:") || !strings.Contains(row.Cases, pendingK1[row.Call]) {
				t.Errorf("the %s row is %q, want pending on the issue that blocks it (%s)", row.Call, row.Cases, pendingK1[row.Call])
			}
		case row.Class == "K1":
			// The pending set is closed: a K1 row that is neither required with its case file nor one of the
			// two named pendings above is a regression, not an unchecked row.
			t.Errorf("K1 row %s is %q; every K1 row must be required with its case file, or the one named pending (side-effect #5169)", row.Call, row.Cases)
		case row.Cases == "required":
			t.Errorf("row %s (%s) is required, and this batch wrote no file for it", row.Call, row.Class)
		}
	}
	if wrote == 0 {
		t.Fatal("read no written rows")
	}
	// Covered, or listed with a reason. The one identity this batch could not measure is listed pending on its issue.
	for name, sdk := range tree.Inventory.SDKs {
		for id, listing := range sdk.Identities {
			switch listing.Status {
			case "covered":
			case "listed":
				if listing.Reason == "" {
					t.Errorf("%s (%s) is listed with no reason", id, name)
				}
			default:
				t.Errorf("%s (%s) is %q, want covered or listed", id, name, listing.Status)
			}
		}
	}
	assertViolations(t, CheckTree(tree))
	assertViolations(t, CheckResults(tree, nil))
	for name, sdk := range tree.Inventory.SDKs {
		if sdk.Leg != "required" {
			continue
		}
		set, errs := ExpectedSet(tree, name)
		assertViolations(t, errs)
		if len(set) == 0 {
			t.Errorf("%s: E is empty with its required rows' files present", name)
		}
		for _, tuple := range set {
			if tuple.SDK != name {
				t.Errorf("%s: tuple %s is another SDK's", name, tuple)
			}
			if row := callIndex(tree).names[tuple.Call]; row.Cases != "required" || row.Identities.name(sdk.ABI) == "" {
				t.Errorf("%s: tuple %s is not a required call with an identity on %s", name, tuple, sdk.ABI)
			}
		}
	}
}

// A `replay.expect` outside section 3.5's four values is a case-file error here, not a recorded replay at run time: a typo has to be named by the tree
// check, because the leg cannot tell it from the mode it meant. The real tree, whose files use recorded, diverge and reenter, is the clean control.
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

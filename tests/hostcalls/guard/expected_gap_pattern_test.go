package guard

import (
	"strings"
	"testing"
)

// TestAnExpectedGapHasNoAmbiguousPair: a case whose expected sequence holds a step's own target twice is ambiguous for every SDK whose pattern places it
// once, but only for an SDK that can earn a credit there. An SDK that declares the identity an expected gap has no arm, so no tuple of the case can run on
// it (cleat#5183). Deleting the declaration, the day the SDK gets an arm, brings the demand for a pattern back by the same message.
func TestAnExpectedGapHasNoAmbiguousPair(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	f := requiredCase(t, &tree, "durable-call")
	c := scriptCase("call/twice", "S.value", "service", "call")
	c.Want.Trace["fresh"] = Trace{Sequence: []string{"open 1", "1 call", "1 call#2", "close 1", "end completed"}, Omitted: []string{"0"}}
	f.Cases = append(f.Cases, c)
	tree.Cases[casePath(f.Call)] = f
	ambiguous := func() map[string]bool {
		out := make(map[string]bool)
		for _, line := range CheckPatterns(tree) {
			if _, rest, ok := strings.Cut(line, "credit on ambiguous pair "); ok {
				sdk, _, _ := strings.Cut(rest, "/")
				out[sdk] = true
			}
		}
		return out
	}
	if before := ambiguous(); !before["rust"] || !before["go"] {
		t.Fatalf("PRECONDITION: the unplaced repeat is ambiguous for rust and go, got %v", before)
	}
	sdk := tree.Inventory.SDKs["rust"]
	identity := "core:cleat_call"
	sdk.ExpectedUnsupported[identity] = "pending: the fixture has no arm for this call yet #1"
	tree.Inventory.SDKs["rust"] = sdk
	after := ambiguous()
	if after["rust"] {
		t.Errorf("rust declares %s an expected gap and is still reported ambiguous: %v", identity, after)
	}
	if !after["go"] {
		t.Errorf("go declares no gap and stopped being reported ambiguous: %v", after)
	}
}

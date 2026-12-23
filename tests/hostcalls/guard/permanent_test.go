package guard

import (
	"testing"
)

// TestPermanentDepartures is the rule's own control (section 6.2: a fixture is written with its
// check). permanentFor is the one place the suite records that an SDK deliberately never dispatches
// an identity, and no tree entry exercised it before cleat#5125, so every branch below is a fixture
// this rule ships with rather than a property an existing file happened to cover.
//
// The real tree is the clean control: after cleat#5125 Go's six identities were listed `permanent:`
// with a cite that resolves, and the allowlist's reverse direction was satisfied by the same six;
// cleat#5192 gave `core:cleat_defer_phase` a method (DeferPhase), leaving five.
func TestPermanentDepartures(t *testing.T) {
	const why = "the reason the Go SDK never dispatches this identity"
	for _, milestone := range []Milestone{InventoryMilestone, GatedMilestone} {
		t.Run(string(milestone), func(t *testing.T) {
			t.Run("clean: the real tree", func(t *testing.T) {
				assertViolations(t, CheckTree(treeFor(t, milestone)))
			})
			t.Run("permanent on an identity no allowlist records", func(t *testing.T) {
				tree := treeFor(t, milestone)
				recordPermanent(&tree, "go", "core:cleat_version", why)
				assertViolations(t, CheckTree(tree), "core:cleat_version (go): permanent is not a recorded departure for this SDK")
			})
			t.Run("cite line does not carry the export name", func(t *testing.T) {
				withPermanentFor(t, func(m map[string]map[string]string) {
					m["go"]["core:cleat_uuid"] = "wasm/hostfunctions_completeness_test.go:1"
				})
				assertViolations(t, CheckTree(treeFor(t, milestone)),
					"core:cleat_uuid (go): permanent cite wasm/hostfunctions_completeness_test.go:1 does not carry cleat_uuid")
			})
			t.Run("cite path is untracked", func(t *testing.T) {
				withPermanentFor(t, func(m map[string]map[string]string) {
					m["go"]["core:cleat_uuid"] = "engine/absent.go:1"
				})
				assertViolations(t, CheckTree(treeFor(t, milestone)),
					"core:cleat_uuid (go): permanent cite engine/absent.go:1 is untracked")
			})
			t.Run("reason is not substantive", func(t *testing.T) {
				tree := treeFor(t, milestone)
				recordPermanent(&tree, "go", "core:cleat_json_parse", "too short")
				assertViolations(t, CheckTree(tree), "core:cleat_json_parse (go): permanent reason is under 16 characters")
			})
			t.Run("halves disagree: permanent listing, pending gap", func(t *testing.T) {
				tree := treeFor(t, milestone)
				sdk := tree.Inventory.SDKs["go"]
				sdk.Identities["core:cleat_uuid"] = Listing{Status: "listed", Reason: "permanent: " + why}
				sdk.ExpectedUnsupported["core:cleat_uuid"] = "pending: the binding is scheduled #5125"
				tree.Inventory.SDKs["go"] = sdk
				assertViolations(t, CheckTree(tree), "expected gap does not match the inventory: core:cleat_uuid (go), one half is a permanent record")
			})
			t.Run("halves disagree: pending listing, permanent gap", func(t *testing.T) {
				tree := treeFor(t, milestone)
				sdk := tree.Inventory.SDKs["go"]
				sdk.Identities["core:cleat_uuid"] = Listing{Status: "listed", Reason: "pending: the binding is scheduled #5125"}
				sdk.ExpectedUnsupported["core:cleat_uuid"] = "permanent: " + why
				tree.Inventory.SDKs["go"] = sdk
				assertViolations(t, CheckTree(tree), "expected gap does not match the inventory: core:cleat_uuid (go), one half is a permanent record")
			})
			t.Run("halves disagree: two permanent texts", func(t *testing.T) {
				tree := treeFor(t, milestone)
				sdk := tree.Inventory.SDKs["go"]
				sdk.Identities["core:cleat_uuid"] = Listing{Status: "listed", Reason: "permanent: " + why}
				sdk.ExpectedUnsupported["core:cleat_uuid"] = "permanent: a different reason of the same length"
				tree.Inventory.SDKs["go"] = sdk
				assertViolations(t, CheckTree(tree), "expected gap does not match the inventory: core:cleat_uuid (go), the permanent reasons differ")
			})
			t.Run("K5 clean control: no allowlist entry, no cite", func(t *testing.T) {
				tree := treeFor(t, milestone)
				recordPermanent(&tree, "go", "core:cleat_poll_work", why)
				assertViolations(t, CheckTree(tree))
			})
			t.Run("allowlist entry the inventory does not carry", func(t *testing.T) {
				withPermanentFor(t, func(m map[string]map[string]string) {
					m["go"]["core:cleat_version"] = "wasm/hostfunctions_completeness_test.go:33"
				})
				assertViolations(t, CheckTree(treeFor(t, milestone)),
					"core:cleat_version (go): permanentFor records a departure the inventory does not list permanently")
			})
			t.Run("allowlist entry not in the universe", func(t *testing.T) {
				withPermanentFor(t, func(m map[string]map[string]string) {
					m["go"]["core:cleat_retired"] = "wasm/hostfunctions_completeness_test.go:33"
				})
				assertViolations(t, CheckTree(treeFor(t, milestone)),
					"core:cleat_retired (go): permanentFor names an identity not in the universe")
			})
			t.Run("allowlist entry for a component identity", func(t *testing.T) {
				withPermanentFor(t, func(m map[string]map[string]string) {
					m["python"] = map[string]string{"wit:durable-log": "wasm/hostfunctions_completeness_test.go:33"}
				})
				tree := treeFor(t, milestone)
				recordPermanent(&tree, "python", "wit:durable-log", why)
				assertViolations(t, CheckTree(tree), "wit:durable-log (python): permanentFor requires a core identity")
			})
			t.Run("a declared permanent gap whose tuples pass is stale", func(t *testing.T) {
				tree, tuples := refusalTree(t)
				sdk := tree.Inventory.SDKs["go"]
				sdk.Identities["core:cleat_version"] = Listing{Status: "listed", Reason: "permanent: " + why}
				sdk.ExpectedUnsupported = map[string]string{"core:cleat_version": "permanent: " + why}
				tree.Inventory.SDKs["go"] = sdk
				assertViolations(t, CheckResults(tree, results(tuples)), "stale: go binds core:cleat_version")
			})
		})
	}
}

// withPermanentFor edits the allowlist for one fixture and restores it afterwards: it is package
// state, so an entry a fixture adds must not leak into the next one.
func withPermanentFor(t *testing.T, mutate func(map[string]map[string]string)) {
	t.Helper()
	original := permanentFor
	clone := make(map[string]map[string]string, len(original))
	for sdk, ids := range original {
		clone[sdk] = make(map[string]string, len(ids))
		for id, cite := range ids {
			clone[sdk][id] = cite
		}
	}
	permanentFor = clone
	t.Cleanup(func() { permanentFor = original })
	mutate(permanentFor)
}

// recordPermanent writes one identity's listing and expected value with the same text, the shape the
// pairing rule requires.
func recordPermanent(tree *Tree, sdkName, id, why string) {
	sdk := tree.Inventory.SDKs[sdkName]
	sdk.Identities[id] = Listing{Status: "listed", Reason: "permanent: " + why}
	sdk.ExpectedUnsupported[id] = "permanent: " + why
	tree.Inventory.SDKs[sdkName] = sdk
}

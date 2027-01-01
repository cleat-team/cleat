package guard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func editRow(t *testing.T, tree *Tree, call string) *CallRow {
	t.Helper()
	i := slices.IndexFunc(tree.Calls.Calls, func(row CallRow) bool { return row.Call == call })
	if i < 0 {
		t.Fatalf("missing fixture row %s", call)
	}
	return &tree.Calls.Calls[i]
}

func TestCallTableControls(t *testing.T) {
	for _, tc := range []struct {
		name, call, want string
		edit             func(*CallRow)
	}{
		{"default cannot answer", "side-effect-recorded", "spec-default at engine/step_dispatcher.go:645 requires the dispatcher default line, a non-pure spec without Refuse, and D0.refused", func(r *CallRow) { r.DSlot.ID = "D3.answers" }},
		{"spec refusal cites wrong line", "side-effect-recorded", "requires the Refuse field of step \"side_effect_recorded\"", func(r *CallRow) { r.DSlot.By = "spec-refuse"; r.DSlot.Cite = "engine/lifecycle.go:543" }},
		{"inline citation moved", "durable-child-workflow", "inline at engine/children.go:170 requires a host stopBeforeNewWork() call", func(r *CallRow) { r.DSlot.Cite = "engine/children.go:170" }},
		{"an inline gate ahead of a step that can refuse on its own", "durable-poll-update", "requires a host stopBeforeNewWork() call, D0.refused without when, and a null step or a neverRefuse step the gate sits ahead of", func(r *CallRow) {
			r.DSlot.By, r.DSlot.Cite, r.DSlot.When = "inline", "engine/wait_for_event.go:139", nil
		}},
		{"an inline slot whose cite is not a gate", "durable-wait-for-event-resumable", "inline at engine/children.go:170 requires a host stopBeforeNewWork() call, D0.refused without when, and a null step or a neverRefuse step the gate sits ahead of", func(r *CallRow) { r.DSlot.Cite = "engine/children.go:170" }},
		{"neverRefuse cites another spec", "durable-await-child", "requires the Refuse field of step \"await_child\" at engine/children.go:316", func(r *CallRow) { r.DSlot.Cite = "engine/children.go:565" }},
		{"duplicate service", "durable-send", "op service is in two rows: durable-call and durable-send", func(r *CallRow) { r.Ops = append(r.Ops, "service") }},
		{"no stop condition", "durable-defer", "requires D3.answers with when: stop_armed: false", func(r *CallRow) { r.DSlot.When = nil }},
		{"flipped stop condition", "durable-defer", "requires D3.answers with when: stop_armed: false", func(r *CallRow) { *r.DSlot.When.StopArmed = true }},
		{"missing bare result declaration", "durable-now", "durable-now: bare WIT result requires a returns_word boolean", func(r *CallRow) { r.ReturnsWord = nil }},
		{"null bare result declaration", "durable-now", "durable-now: bare WIT result requires a returns_word boolean", func(r *CallRow) { r.ReturnsWord = []byte("null") }},
		{"spurious bare result declaration", "durable-call", "durable-call: returns_word is only allowed", func(r *CallRow) { r.ReturnsWord = []byte("false") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := treeFor(t, InventoryMilestone)
			assertViolations(t, CheckTree(tree))
			tc.edit(editRow(t, &tree, tc.call))
			assertViolations(t, CheckTree(tree), tc.want)
		})
	}

	t.Run("unclaimed spec", func(t *testing.T) {
		tree := treeFor(t, InventoryMilestone)
		tree.sources = map[string][]byte{
			"engine/fixture.go": []byte("package engine\nvar fixtureStep = stepSpec{Name: \"fixture\", Effect: effectEffect}\n"),
		}
		tree.tracked["engine/fixture.go"] = true
		tree.Calls.UnclaimedSpecs["fixture"] = "internal maintenance step"
		assertViolations(t, CheckTree(tree))
		delete(tree.Calls.UnclaimedSpecs, "fixture")
		assertViolations(t, CheckTree(tree), "step spec fixture is unclaimed")
	})

	t.Run("mapped spec cannot be exempted", func(t *testing.T) {
		tree := treeFor(t, InventoryMilestone)
		assertViolations(t, CheckTree(tree))
		editRow(t, &tree, "side-effect-recorded").Step = []byte("null")
		tree.Calls.UnclaimedSpecs["side_effect_recorded"] = "claimed as internal"
		assertViolations(t, CheckTree(tree), "side-effect-recorded: call must claim mapped step spec side_effect_recorded",
			"unclaimed_specs: side_effect_recorded must be a known internal")
	})
}

func TestAPermanentKeyWithNoCallTableRowIsAViolation(t *testing.T) {
	const stale = "core:cleat_removed_for_this_test"
	tree := treeFor(t, InventoryMilestone)
	assertViolations(t, CheckTree(tree))
	permanent[stale] = true
	t.Cleanup(func() { delete(permanent, stale) })
	assertViolations(t, CheckTree(tree), "call table: permanent names "+stale+", which no K5 call-table row owns")
}

func TestAddedExportNeedsCallTableRow(t *testing.T) {
	tree := treeFor(t, InventoryMilestone)
	imports, err := tree.source("engine/imports.go")
	if err != nil {
		t.Fatal(err)
	}
	wit, err := tree.source("python-sdk/wit/cleat.wit")
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "imports.go")
	check := func(source []byte, want ...string) {
		t.Helper()
		if err := os.WriteFile(copyPath, source, 0600); err != nil {
			t.Fatal(err)
		}
		copySource, err := os.ReadFile(copyPath)
		if err != nil {
			t.Fatal(err)
		}
		tree.Universe, err = ExtractUniverse(copySource, wit)
		if err != nil {
			t.Fatal(err)
		}
		assertViolations(t, CheckTree(tree), want...)
	}
	check(imports)
	mutated := regexp.MustCompile(`(?m)^func registerHostFunctions[^\n]+\{`).ReplaceAllStringFunc(string(imports), func(line string) string {
		return line + "\n\tbuilder.NewFunctionBuilder().WithFunc(func() {}).Export(\"cleat_table_control\")"
	})
	if !strings.Contains(mutated, `.Export("cleat_table_control")`) {
		t.Fatal("export mutation did not apply")
	}
	check([]byte(mutated), "call table: identity core:cleat_table_control is missing from every row")
}

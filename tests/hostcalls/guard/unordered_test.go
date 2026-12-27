package guard

import (
	"strings"
	"testing"
)

const (
	unorderedCall = "durable-await-all-children"
	unorderedCase = "await-all-children/completed-two"
	unorderedWake = "await-all-children/wake-two"
)

// TestUnorderedIsCleanOnTheRealTree is the known-negative for the controls below: the real two-child cases carry `effects_unordered` on a
// concurrent read and the tree check reports nothing.
func TestUnorderedIsCleanOnTheRealTree(t *testing.T) {
	tree := editRealCase(t, unorderedCall, func(*CaseFile) {})
	var got Case
	for _, c := range tree.Cases[casePath(unorderedCall)].Cases {
		if c.ID == unorderedCase {
			got = c
		}
	}
	if len(got.Want.EffectsUnordered) != 1 || got.Want.EffectsUnordered[0] != "child" {
		t.Fatalf("the real %s case does not state want.effects_unordered [child]: %v", unorderedCase, got.Want.EffectsUnordered)
	}
	assertViolations(t, CheckTree(tree))
}

// TestUnorderedControls is one broken control per rule U1, U2 and U4 (U3 has its own test below), each asserted on the rule's own text so that a different check that happens to
// refuse the same tree does not stand in for it.
func TestUnorderedControls(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *CaseFile)
		want []string
	}{
		{"U1 a key that is not in effects", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, unorderedCase, func(c *Case) { c.Want.EffectsUnordered = []string{"promise"} })
		}, []string{`want.effects_unordered "promise": not in want.effects, so it would compare nothing`}},
		{"U1 a replay key that is not in the replay block", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, unorderedWake, func(c *Case) { c.Replay.EffectsUnordered = []string{"promise"} })
		}, []string{`replay.effects_unordered "promise": not in replay.effects`}},
		{"U2 a one-entry list", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, unorderedCase, func(c *Case) {
				c.Want.Effects = Effects{"service": c.Want.Effects["service"], "child": {"get one"}}
			})
		}, []string{`want.effects_unordered "child": has fewer than two entries in want.effects`}},
		{"U4 a repeated key", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, unorderedCase, func(c *Case) { c.Want.EffectsUnordered = []string{"child", "child"} })
		}, []string{`want.effects_unordered "child": named twice`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := editRealCase(t, unorderedCall, func(f *CaseFile) { tc.edit(t, f) })
			assertViolations(t, CheckTree(tree), tc.want...)
		})
	}
}

// TestUnorderedRefusedOnACallWhoseReadsAreSequential is rule U3 at its sharpest: await_any_child reads its children one after another, in sorted
// order, so its list is deterministic and an unordered key would stop checking an order that is real. The case is the real any-child file's, with
// the key added to a list that has two entries.
func TestUnorderedRefusedOnACallWhoseReadsAreSequential(t *testing.T) {
	tree := editRealCase(t, "durable-await-any-child", func(f *CaseFile) {
		editHalf(t, f, "await-any-child/completed", func(c *Case) {
			c.Want.Effects = Effects{"child": {"get a", "get b"}, "service": c.Want.Effects["service"]}
			c.Want.EffectsUnordered = []string{"child"}
		})
	})
	assertViolations(t, CheckTree(tree), `want.effects_unordered "child": not a concurrent read of durable-await-any-child`)
}

// TestUnorderedSchemaIsStrict: the new field decodes under want and under replay, and a misspelling of it is refused like any other unknown key
// (the decoder rejects unknown fields), so a typo cannot turn an unordered case into a silently ordered one.
func TestUnorderedSchemaIsStrict(t *testing.T) {
	const good = `{"call":"version","class":"K3","cases":[{"id":"a","want":{"effects":{"child":["x","y"]},"effects_unordered":["child"]},"replay":{"expect":"recorded","effects":{"child":["x","y"]},"effects_unordered":["child"]}}]}`
	var f CaseFile
	if err := decode([]byte(good), &f); err != nil {
		t.Fatal(err)
	}
	c := f.Cases[0]
	if len(c.Want.EffectsUnordered) != 1 || len(c.Replay.EffectsUnordered) != 1 {
		t.Fatalf("effects_unordered did not decode under both blocks: %+v", c)
	}
	for _, typo := range []string{`"effects_unorderd"`, `"effects_unordered_keys"`} {
		body := strings.ReplaceAll(good, `"effects_unordered"`, typo)
		var broken CaseFile
		if err := decode([]byte(body), &broken); err == nil || !strings.Contains(err.Error(), "unknown field "+typo) {
			t.Errorf("%s: %v, want unknown field", typo, err)
		}
	}
}

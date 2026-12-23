package guard

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// editRealCase returns the real tree with one case file edited: the files are cloned down to the case slice, so an edit never reaches the next test.
// The real tree is the control here and not treeFor's stripped one, because a split needs a real call row whose every op targets both ABIs, and the
// fetch file is that row's own case file.
func editRealCase(t *testing.T, call string, edit func(*CaseFile)) Tree {
	t.Helper()
	tree, err := LoadTree(root)
	if err != nil {
		t.Fatal(err)
	}
	path := casePath(call)
	file := tree.Cases[path]
	file.Cases = slices.Clone(file.Cases)
	file.Requires = slices.Clone(file.Requires)
	edit(&file)
	tree.Cases[path] = file
	return tree
}

func caseIndex(t *testing.T, f *CaseFile, id string) int {
	t.Helper()
	i := slices.IndexFunc(f.Cases, func(c Case) bool { return c.ID == id })
	if i < 0 {
		t.Fatalf("no case %s in %s", id, f.Call)
	}
	return i
}

// editHalf replaces one case with a copy its edit may change. OnlyABI is a pointer, so it is copied too.
func editHalf(t *testing.T, f *CaseFile, id string, edit func(*Case)) {
	t.Helper()
	i := caseIndex(t, f, id)
	c := f.Cases[i]
	if c.OnlyABI != nil {
		o := *c.OnlyABI
		c.OnlyABI = &o
	}
	c.Credits = slices.Clone(c.Credits)
	edit(&c)
	f.Cases[i] = c
}

const (
	splitCore = "fetch/payload-over-core"
	splitComp = "fetch/payload-over-component"
)

// TestSplitIsCleanOnTheRealTree is the positive control for S1-S5: the real fetch file carries two splits (an oversize body and an invalid method) and
// the tree check reports nothing, and each half is in E of the ABI it names and not of the other.
func TestSplitIsCleanOnTheRealTree(t *testing.T) {
	tree := editRealCase(t, "fetch", func(*CaseFile) {})
	assertViolations(t, CheckTree(tree))
	for sdk, want := range map[string][2]string{"go": {splitCore, splitComp}, "python": {splitComp, splitCore}} {
		set, errs := ExpectedSet(tree, sdk)
		assertViolations(t, errs)
		var have []string
		for _, tuple := range set {
			if tuple.Call == "fetch" {
				have = append(have, tuple.Case)
			}
		}
		if !slices.Contains(have, want[0]) || slices.Contains(have, want[1]) {
			t.Errorf("%s: fetch cases in E = %v, want %s and not %s", sdk, have, want[0], want[1])
		}
	}
}

// TestSplitControls: one broken control per rule. Each asserts the rule's own text, and the S2/S4 rows also assert the consequence the ordering exists
// for: a rejected half earns no credit, so the outcome it was the only credit for is reported as having none on that ABI. A violation recorded
// BEFORE the per-case loop is invisible to the loop's `before := len(*v)` test, so without that second assertion a rejected half would still credit.
func TestSplitControls(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testing.T, *CaseFile)
		want []string
	}{
		{"S1 a split on an only_abi the call table already bears out", func(t *testing.T, f *CaseFile) {
			for _, id := range []string{splitCore, splitComp} {
				editHalf(t, f, id, func(c *Case) {
					c.Steps = []Step{{Op: "json_parse"}}
					c.Credits = nil
					c.Limit = nil
				})
			}
		}, []string{"split on an only_abi the call table already bears out"}},
		{"S2 the sibling does not name this case back", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitComp, func(c *Case) { c.OnlyABI.Split = "fetch/success" })
		}, []string{"whose only_abi does not name this case back", "required outcome L.payload.over has no credit in a case that applies on core"}},
		{"S2 the sibling is not a case of this file", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitCore, func(c *Case) { c.OnlyABI.Split = "fetch/absent" })
		}, []string{`split names "fetch/absent", which is not another case of this file`}},
		{"S2 the halves overlap", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitComp, func(c *Case) { c.OnlyABI.ABIs = []ABI{Core, Component} })
		}, []string{"must name disjoint ABI lists that together are exactly"}},
		{"S3 the halves run different probes", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitComp, func(c *Case) {
				c.Steps = slices.Clone(c.Steps)
				step := c.Steps[0]
				step.Args = map[string]json.RawMessage{"method": json.RawMessage(`"GET"`), "url": json.RawMessage(`"http://other.example/"`), "headers": json.RawMessage(`"{}"`), "body": step.Args["body"]}
				c.Steps[0] = step
			})
		}, []string{"run different probes", "required outcome L.payload.over has no credit in a case that applies on core"}},
		{"S4 the halves want the same answer", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitComp, func(c *Case) { c.Want = f.Cases[caseIndex(t, f, splitCore)].Want })
		}, []string{"split is redundant", "required outcome L.payload.over has no credit in a case that applies on core"}},
		{"S5 the halves credit different outcomes", func(t *testing.T, f *CaseFile) {
			editHalf(t, f, splitComp, func(c *Case) { c.Credits = nil })
		}, []string{"credit different outcomes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := editRealCase(t, "fetch", func(f *CaseFile) { tc.edit(t, f) })
			assertViolations(t, CheckTree(tree), tc.want...)
		})
	}
}

// TestCoveredIdentityIgnoresTheOtherHalf is the aggregate's control (P-agg). checkCovered used to walk every crediting case with no ABI filter, so on a
// covered identity each leg reported the OTHER half's tuples as missing from O. With the filter, python's missing tuples name the component half and
// not the core one, and go's the reverse; deleting the filter puts both halves in both lists.
func TestCoveredIdentityIgnoresTheOtherHalf(t *testing.T) {
	tree := editRealCase(t, "fetch", func(*CaseFile) {})
	index := callIndex(tree)
	row := index.names["fetch"]
	for sdkName, tc := range map[string]struct{ id, have, absent string }{
		"python": {"wit:fetch", splitComp, splitCore},
		"go":     {"core:cleat_fetch", splitCore, splitComp},
	} {
		var v violations
		v.checkCovered(tree, index, sdkName, tree.Inventory.SDKs[sdkName], row, tc.id, Results{}, map[Tuple]TupleResult{}, map[Tuple]*LedgerEntry{})
		joined := strings.Join(v, "\n")
		if !strings.Contains(joined, tc.have) || strings.Contains(joined, tc.absent) {
			t.Errorf("%s: the missing-tuple report names %s=%v and %s=%v, want the first only:\n%s", sdkName, tc.have, strings.Contains(joined, tc.have), tc.absent, strings.Contains(joined, tc.absent), joined)
		}
	}
}

// TestCoveredIdentityNeedsACreditThatAppliesOnItsABI: a required outcome credited only by the OTHER ABI's half has no tuple on this SDK's leg and no case
// that could produce one. The last check in checkCovered used to ask only whether ANY case credited it, so the silent pass depended on CheckTree's per-ABI
// rule catching it elsewhere; checkCovered now stands alone. The outcome is moved onto the core half alone, so python (component) has none.
func TestCoveredIdentityNeedsACreditThatAppliesOnItsABI(t *testing.T) {
	tree := editRealCase(t, "fetch", func(f *CaseFile) {
		f.Requires = append(f.Requires, "F.code2")
		editHalf(t, f, splitCore, func(c *Case) { c.Credits = append(slices.Clone(c.Credits), Credit{Outcome: "F.code2", Step: "0"}) })
	})
	index := callIndex(tree)
	var v violations
	v.checkCovered(tree, index, "python", tree.Inventory.SDKs["python"], index.names["fetch"], "wit:fetch", Results{}, map[Tuple]TupleResult{}, map[Tuple]*LedgerEntry{})
	if joined := strings.Join(v, "\n"); !strings.Contains(joined, "the ID F.code2: no case that applies on component credits it") {
		t.Errorf("python's report does not name the missing component credit:\n%s", joined)
	}
}

package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"testing"
)

// cleat#5050 review round 2: pathFieldsByType was a hand-picked list, and two rounds each found a record type that compaction preserves with
// guest-visible content and the digest left out. This makes a new type a decision: every type with a field-copy arm in extractCompactionStateFrom must
// be projected by pathFieldsByType or named below with its reason.
var pathDigestExcluded = map[string]string{
	"EventTypeAdminAction":  "an operator audit row; it is not visible to the guest and the digest skips it (isOperatorAuditRow)",
	"EventTypeAwaitPromise": "its arm copies no field: it carries ids only, and the promise's outcome is a PromiseResolved/Rejected record, which is projected",
}

func astIdentNames(t *testing.T, file string, pick func(n ast.Node) []string) map[string]bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		for _, s := range pick(n) {
			out[s] = true
		}
		return true
	})
	return out
}

func TestEveryCompactedRecordTypeIsProjectedByThePathDigestOrExcludedOnPurpose(t *testing.T) {
	arms := map[string]bool{}
	f, err := parser.ParseFile(token.NewFileSet(), "compaction.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "extractCompactionStateFrom" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if cc, ok := n.(*ast.CaseClause); ok {
				for _, e := range cc.List {
					if id, ok := e.(*ast.Ident); ok && len(id.Name) > 9 && id.Name[:9] == "EventType" {
						arms[id.Name] = true
					}
				}
			}
			return true
		})
	}
	if len(arms) < 20 {
		t.Fatalf("UNMEASURED: found only %d field-copy arms in extractCompactionStateFrom; the scan is not reading the function it names", len(arms))
	}
	projected := astIdentNames(t, "wait_deadline_carry.go", func(n ast.Node) []string {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return nil
		}
		if id, ok := kv.Key.(*ast.Ident); ok && len(id.Name) > 9 && id.Name[:9] == "EventType" {
			if _, isList := kv.Value.(*ast.CompositeLit); isList {
				return []string{id.Name}
			}
		}
		return nil
	})
	var missing []string
	for a := range arms {
		if !projected[a] && pathDigestExcluded[a] == "" {
			missing = append(missing, a)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("compaction preserves these record types but the wait path digest neither projects nor excludes them: %v. Add them to pathFieldsByType, or to pathDigestExcluded with the reason", missing)
	}
	for ex := range pathDigestExcluded {
		if !arms[ex] {
			t.Errorf("pathDigestExcluded names %s, which has no compaction arm: remove the stale exclusion", ex)
		}
	}
}

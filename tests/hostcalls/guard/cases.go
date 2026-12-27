package guard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

var floors = map[string][]string{
	"K1": {"S.value", "R.recorded", "R.diverge", "L.payload.at", "L.payload.over", "N.no-store"},
	"K2": {"S.value", "U.wait", "D1.stop", "D1.wake", "D2.continue", "R.recorded", "R.wake", "L.timeout.neg", "L.timeout.zero", "L.timeout.max", "L.timeout.wrap", "N.no-store"},
	"K3": {"S.value", "R.recorded"},
	"K4": {"S.value", "R.recorded", "N.no-store"},
	"K5": {},
}

func (v *violations) checkCaseFile(t Tree, f CaseFile, codes []codeRule, row CallRow, index indexedCalls) {
	if len(f.Cases) == 0 {
		v.add("%s: case file has zero cases", f.Call)
	}
	class := f.Class
	if row.Call != "" {
		class = row.Class
	}
	floor, ok := floors[class]
	if !ok {
		v.add("%s: unknown class %q", f.Call, f.Class)
	}
	required := make(map[string]bool)
	for _, id := range f.Requires {
		if required[id] {
			v.add("%s: %s repeated in requires", f.Call, id)
		}
		required[id] = true
	}
	for id, reason := range f.NA {
		if required[id] {
			v.add("%s: %s in both requires and na", f.Call, id)
		}
		if !substantive(reason) {
			v.add("%s: %s na without a reason of at least 16 characters", f.Call, id)
		}
	}
	for _, id := range floor {
		if !declared(f, required, id) {
			v.add("%s: floor ID not declared: %s", f.Call, id)
		}
	}
	if row.DSlot != nil && !required[row.DSlot.ID] {
		v.add("%s: d_slot %s must be required", f.Call, row.DSlot.ID)
	}
	params, wit := t.Universe[Component][row.Identities.name(Component)]
	if !wit {
		params = f.Params
	}
	for _, param := range params {
		if !declared(f, required, "V."+param) {
			v.add("%s: parameter not declared: V.%s", f.Call, param)
		}
	}
	v.checkCodes(t, f, codes, required)
	credited := make(map[string]bool)
	byABI := make(map[ABI]map[string]bool)
	for _, abi := range abis {
		byABI[abi] = make(map[string]bool)
	}
	ids := make(map[string]bool)
	// A half of a rejected split earns no credit, even though the violation checkSplits recorded predates the loop's `before` below.
	rejected := v.checkSplits(f, row, index)
	for _, c := range f.Cases {
		before := len(*v)
		if c.ID == "" || ids[c.ID] {
			v.add("%s: missing or repeated case id %q", f.Call, c.ID)
		}
		ids[c.ID] = true
		label := f.Call + " case " + c.ID
		caseCredits := make(map[string]bool)
		v.checkCase(label, c, required, caseCredits)
		targets := v.caseTargets(label, row, c, index)
		v.checkHandles(label, c)
		v.checkLimit(label, c)
		v.checkUnordered(label, f, c)
		for _, credit := range c.Credits {
			v.checkSlotCredit(label, row, c, credit)
		}
		if len(*v) == before && !rejected[c.ID] {
			for id := range caseCredits {
				credited[id] = true
				for abi := range targets {
					byABI[abi][id] = true
				}
			}
		}
	}
	for id := range required {
		if !credited[id] {
			v.add("%s: required outcome %s has no credit", f.Call, id)
		}
		for _, abi := range abis {
			if row.Identities.name(abi) != "" && !(abi == Core && id == "D0.registration") && !byABI[abi][id] {
				v.add("%s: required outcome %s has no credit in a case that applies on %s", f.Call, id, abi)
			}
		}
	}
}

func declared(f CaseFile, required map[string]bool, id string) bool {
	_, na := f.NA[id]
	return required[id] || na
}

type codeRule struct {
	key            string
	tokens         []string
	hasDeclaration bool
}

func (t Tree) source(path string) ([]byte, error) {
	if data, ok := t.sources[path]; ok {
		return data, nil
	}
	return os.ReadFile(filepath.Join(t.root, filepath.FromSlash(path)))
}

func loadCodes(t Tree) ([]codeRule, error) {
	constants := make(map[string]bool)
	for path := range t.tracked {
		if !strings.HasPrefix(path, "engine/") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := t.source(path)
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			group, ok := decl.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, spec := range group.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					constants[name.Name] = true
				}
			}
		}
	}
	var rules []codeRule
	for _, code := range engine.GuestCallErrorCodes() {
		tokens := []string{"callError" + code.Name, "errCode" + code.Name}
		if code.Code == 2 {
			tokens = append(tokens, "callFailureCode")
		}
		rule := codeRule{key: fmt.Sprint(code.Code), tokens: tokens}
		for _, tok := range tokens {
			rule.hasDeclaration = rule.hasDeclaration || constants[tok]
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func (v *violations) checkCodes(t Tree, f CaseFile, rules []codeRule, required map[string]bool) {
	if rules == nil {
		return // The caller already reported a source loading failure.
	}
	known := make(map[string]bool)
	for _, rule := range rules {
		key := rule.key
		known[key] = true
		id := "F.code" + key
		label := f.Call + " code " + key
		decision, ok := f.Codes[key]
		if !ok {
			v.add("%s not declared (tokens: %s)", label, strings.Join(rule.tokens, ", "))
			continue
		}
		switch {
		case decision.ProducedAt != "":
			if decision.NA != "" || !required[id] {
				v.add("%s needs %s in requires and no code na with produced_at", label, id)
			}
			v.checkCitation(t, label, decision.ProducedAt, rule.tokens)
		case required[id]:
			v.add("%s required as %s without produced_at", label, id)
		case decision.NA != "":
			if !substantive(decision.NA) {
				v.add("%s na without a reason of at least 16 characters", label)
			}
		case rule.hasDeclaration:
			v.add("%s needs produced_at or na (tokens: %s)", label, strings.Join(rule.tokens, ", "))
		default:
			// The explicit empty decision is NA because no production token is declared.
		}
	}
	for key := range f.Codes {
		if !known[key] {
			v.add("%s code %s is not an engine guest failure code", f.Call, key)
		}
	}
}

func (t Tree) citationLine(cite string) (string, error) {
	path, number, ok := strings.Cut(cite, ":")
	if !ok {
		return "", fmt.Errorf("invalid production citation %q", cite)
	}
	if !t.tracked[path] {
		return "", fmt.Errorf("%s is untracked", cite)
	}
	data, err := t.source(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", cite, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	lineNo, err := strconv.Atoi(number)
	if err != nil || lineNo < 1 || lineNo > len(lines) || len(data) == 0 {
		return "", fmt.Errorf("%s line does not exist", cite)
	}
	return lines[lineNo-1], nil
}

func (v *violations) checkCitation(t Tree, label, cite string, tokens []string) {
	line, err := t.citationLine(cite)
	if err != nil {
		v.add("%s: %v (tokens: %s)", label, err, strings.Join(tokens, ", "))
		return
	}
	for _, tok := range tokens {
		if regexp.MustCompile(`^\s*(const\s+)?` + tok + `\s+(byte\s+)?=`).MatchString(line) {
			v.add("%s: %s is the declaration of %s: %s", label, cite, tok, line)
			return
		}
	}
	for _, tok := range tokens {
		if regexp.MustCompile(`\b` + tok + `\b`).MatchString(line) {
			return
		}
	}
	v.add("%s: %s carries none of %s: %s", label, cite, strings.Join(tokens, ", "), line)
}

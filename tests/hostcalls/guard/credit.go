package guard

import (
	"fmt"
	"slices"
	"strings"
)

// creditPath is the step a credit names in a tuple. The scaffolds' step `x` is the call under test, which the templates (section 3.6) put at step 1
// in `d0` and `d0reg` and at 1.1 in `g1`, `g2` and `h`.
func creditPath(mode Mode, step string) string {
	if step != "x" {
		return step
	}
	switch mode {
	case "g1", "g2", "h":
		return "1.1"
	}
	return "1"
}

func holds(inside []Dispatch, identity string) bool {
	return slices.ContainsFunc(inside, func(d Dispatch) bool { return d.Kind == "dispatch" && d.Identity == identity })
}

// placementProblem is the position rule of section 5.4: which of a step's target dispatches earns which credit. With `n` target dispatches in one step
// (a re-entered resumable wait), an `I.*` credit is earned at the re-entries, so it needs a target dispatch answered code 9 that a LATER target
// dispatch follows; every other credit is earned at the final dispatch, so the last one must not be a code-9 answer (a wait that was interrupted and
// never called again). Code 9 is answered by no other call. It returns "" when the placement is right.
func placementProblem(credit Credit, path, target string, inside []Dispatch) string {
	var targets []Dispatch
	for _, d := range inside {
		if d.Kind == "dispatch" && d.Identity == target {
			targets = append(targets, d)
		}
	}
	isCode9 := func(d Dispatch) bool { return d.ABICode != nil && *d.ABICode == 9 }
	if strings.HasPrefix(credit.Outcome, "I.") {
		for i, d := range targets {
			if isCode9(d) && i < len(targets)-1 {
				return ""
			}
		}
		return fmt.Sprintf("%s needs a re-entry: step %s holds no %s dispatch answered code 9 with a later %s dispatch after it, so the interruption the outcome names did not happen", credit.Outcome, path, target, target)
	}
	if n := len(targets); n > 0 && isCode9(targets[n-1]) {
		return fmt.Sprintf("%s is earned at a step's final %s dispatch, and step %s's last one answered code 9: the wait was interrupted and never finished", credit.Outcome, target, path)
	}
	return ""
}

func hasLayer(c Credit, layer string) bool {
	if len(c.Layers) == 0 {
		return layer == "host"
	}
	return slices.Contains(c.Layers, layer)
}

// EarnCredit applies the evidence rule of section 5.4 to one credit of one tuple against that tuple's recorded raw dispatches, and says which layer
// earned it, or why none did. o is every tuple of the same leg, which an SDK-side refusal needs for its sibling.
//
// host: the tuple passed and the step's own target was dispatched inside the step's brackets.
// sdk: the tuple passed, the step's raw brackets hold no dispatch of any kind (the ambient.outside declaration does not apply inside a step; an ambient.anywhere dispatch is dropped from the brackets), its
// outcome is `raised`, and a passing tuple of the same leg has a step with the same op whose brackets hold the target.
func EarnCredit(t Tree, o []TupleResult, tr TupleResult, credit Credit) (CreditResult, []string) {
	path := creditPath(tr.Tuple.Mode, credit.Step)
	got := CreditResult{Outcome: credit.Outcome, Step: path}
	if tr.Status != StatusPass {
		return got, []string{fmt.Sprintf("tuple %s is %s, not pass: only a passing tuple earns credit", tr.Tuple, tr.Status)}
	}
	sdk := t.Inventory.SDKs[tr.Tuple.SDK]
	index := callIndex(t)
	var step *StepResult
	for i := range tr.Steps {
		if tr.Steps[i].Path == path {
			step = &tr.Steps[i]
		}
	}
	if step == nil {
		return got, []string{fmt.Sprintf("step %s was not run", path)}
	}
	target := index.ops[step.Op].Identities.name(sdk.ABI)
	steps := make([]ScriptStep, len(tr.Steps))
	for i, s := range tr.Steps {
		steps[i] = ScriptStep{s.Path, s.Op}
	}
	tokens := BuildTokens(t, tr.Tuple.SDK, steps, tr.Raw)
	inside, ran := tokens.Inside[path]
	switch {
	case !ran:
		return got, []string{fmt.Sprintf("step %s never opened", path)}
	case holds(inside, target):
		if problem := placementProblem(credit, path, target, inside); problem != "" {
			return got, []string{problem}
		}
		if !hasLayer(credit, "host") {
			return got, []string{fmt.Sprintf("credit %s allows only the sdk layer, and step %s's brackets hold a dispatch: not an SDK-side refusal", credit.Outcome, path)}
		}
		got.Layer = "host"
		return got, nil
	case len(inside) != 0:
		return got, []string{fmt.Sprintf("step %s made no dispatch of %s: its brackets hold %s at seq %d; not an SDK-side refusal, the ambient.outside declaration does not apply inside a step (an ambient.anywhere dispatch is dropped there, and this is not one)",
			path, target, inside[0].Identity, inside[0].Seq)}
	}
	// Empty brackets: the only way to a credit is an SDK-side refusal.
	if !hasLayer(credit, "sdk") || step.Outcome != Raised {
		return got, []string{fmt.Sprintf("step %s made no dispatch of %s; the tokens read open %s, close %s", path, target, path, path)}
	}
	for _, sib := range o {
		if sib.Tuple == tr.Tuple || sib.Tuple.SDK != tr.Tuple.SDK {
			continue
		}
		if sib.Status != StatusPass {
			continue
		}
		sibSteps := make([]ScriptStep, len(sib.Steps))
		for i, s := range sib.Steps {
			sibSteps[i] = ScriptStep{s.Path, s.Op}
		}
		sibTokens := BuildTokens(t, sib.Tuple.SDK, sibSteps, sib.Raw)
		for _, s := range sib.Steps {
			if s.Op == step.Op && holds(sibTokens.Inside[s.Path], target) {
				got.Layer, got.Sibling, got.SiblingStep = "sdk", sib.Tuple.String(), s.Path
				return got, nil
			}
		}
	}
	for _, sib := range o {
		if sib.Tuple != tr.Tuple && sib.Tuple.SDK == tr.Tuple.SDK && sib.Status != StatusPass {
			for _, s := range sib.Steps {
				if s.Op == step.Op {
					return got, []string{fmt.Sprintf("sdk-layer credit for %s has no passing sibling in O (sibling status %s)", credit.Outcome, sib.Status)}
				}
			}
		}
	}
	return got, []string{fmt.Sprintf("no evidence the binding reaches the host: step %s has empty brackets and op %s has no passing sibling whose brackets hold %s", path, step.Op, target)}
}

// recordedLayerProblems re-applies the layer rule to a recorded credit: the layer the runner wrote must be the one the raw dispatches give.
func recordedLayerProblems(t Tree, tr TupleResult, rec CreditResult) []string {
	steps := make([]ScriptStep, len(tr.Steps))
	for i, s := range tr.Steps {
		steps[i] = ScriptStep{s.Path, s.Op}
	}
	inside := BuildTokens(t, tr.Tuple.SDK, steps, tr.Raw).Inside[rec.Step]
	if rec.Layer == "sdk" && len(inside) != 0 {
		return []string{fmt.Sprintf("recorded layer sdk disagrees with the raw dispatches (%s inside step %s)", countOf(len(inside)), rec.Step)}
	}
	if rec.Layer == "host" && len(inside) == 0 {
		return []string{fmt.Sprintf("recorded layer host disagrees with the raw dispatches (none inside step %s)", rec.Step)}
	}
	return nil
}

func countOf(n int) string {
	if n == 1 {
		return "one dispatch"
	}
	return fmt.Sprintf("%d dispatches", n)
}

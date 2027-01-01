package guard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ScriptStep is one step of the script a tuple ran, at its path (`1`, `1.0`), with the op the script gave it. A token is labelled from this op and
// never from an identity lookup among the case's ops: two ops can share one target (`call` and `service` are both durable-call's).
type ScriptStep struct {
	Path string
	Op   string
}

// TokenResult is the raw trace turned into the section 5.4 vocabulary.
type TokenResult struct {
	Tokens []string
	// Inside holds, for every step that opened, the raw dispatches between its open and the next bracket token. The only dispatches left out are
	// those the SDK declared in ambient.anywhere, which are in Ambient instead, so an empty slice is an empty host apart from them. A step that
	// never opened has no key.
	Inside map[string][]Dispatch
	// Targets counts, per step, the dispatches of the step's own target identity.
	Targets map[string]int
	// Ambient is every dispatch outside every bracket that the SDK declared in ambient.outside, and every dispatch of an identity the SDK declared
	// in ambient.anywhere wherever it landed. It is listed and is not a token.
	Ambient []Dispatch
	// Errors are the undeclared dispatches outside every bracket.
	Errors []string
}

// ResolveRole turns a role `@<call>` into the identity of that call's row on the ABI (section 5.4 rule 2). A role naming no row, or a row with no
// identity on the ABI, is an error naming the role and the ABI.
func ResolveRole(t Tree, role string, abi ABI) (string, error) {
	call, ok := strings.CutPrefix(role, "@")
	if !ok {
		return "", fmt.Errorf("%q names a raw identity, not a role: write @<call>, the call-table name", role)
	}
	row, ok := callIndex(t).names[call]
	if !ok {
		return "", fmt.Errorf("role @%s names no call-table row (%s)", call, abi)
	}
	id := row.Identities.name(abi)
	if id == "" {
		return "", fmt.Errorf("role @%s names a row with no identity on %s", call, abi)
	}
	return id, nil
}

// BuildTokens turns the raw trace into tokens. Each bracket becomes its token and so do `drain host` and `end`. A dispatch inside an open bracket is
// attributed to that step and labelled from the step's declared op: the op's own target is `<p> <op>` (`<p> <op>#<k>` for the k-th, k >= 2); an
// identity the SDK's in-step pattern for the op declares, as a role, is `<p> <op>/<identity>`; anything else is `<p> !<identity>`, which no
// expected sequence contains. A dispatch outside every bracket must be in the SDK's ambient.outside set, and then it is listed and is not a token.
// One kind of dispatch is taken out before any of that: a plain dispatch (not a stop, not a suspension) of an identity in the SDK's ambient.anywhere
// set, which the SDK's runtime makes on its own account wherever it is (the QuickJS interrupt poll, cleat#5207). It is listed in Ambient and is no
// token, in no step's Inside, no step's target count, and it neither sets nor clears the unwound state. Every other in-step dispatch is a token.
func BuildTokens(t Tree, sdkName string, steps []ScriptStep, raw []Dispatch) TokenResult {
	sdk := t.Inventory.SDKs[sdkName]
	abi := sdk.ABI
	index := callIndex(t)
	ops := make(map[string]string, len(steps))
	for _, s := range steps {
		ops[s.Path] = s.Op
	}
	out := TokenResult{Inside: make(map[string][]Dispatch), Targets: make(map[string]int)}
	cur := ""
	// unwound is set by a dispatch that handed the guest a stop OR a suspension. Either one unwinds the guest through its SDK's entry wrapper,
	// which then reports to the host (the generated Go entry calls cleat_defer_phase and cleat_complete): dispatches of the SDK's own runtime,
	// made after the step's binding returned, that land inside the stopped step's still-open bracket. They are not the step's dispatches
	// (section 5.4 rules out crediting a step with one) and, nothing having closed the bracket, they would otherwise be `!` tokens in every
	// stopped AND every suspending step of every leg. Measured 2026-12-18 with the real Go guest after a STOP: `1 call refused stop`,
	// `1 !core:cleat_complete`, `drain host`. Measured 2026-12-21 after a SUSPENSION (the g1/g2/h scaffolds): `1.1 sleep suspends`,
	// `1.1 !core:cleat_defer_phase`, `1.1 !core:cleat_complete`. Attributed to no step: they must be declared in ambient.outside, as any
	// dispatch outside every step must, and then they are listed and are not tokens; undeclared, they are errors naming them.
	unwound := false
	for _, d := range raw {
		switch d.Kind {
		case "drain host":
			out.Tokens = append(out.Tokens, "drain host")
			cur, unwound = "", false
			continue
		case "end":
			tok := "end " + d.Status
			if d.Reason != "" {
				tok += " " + d.Reason
			}
			out.Tokens = append(out.Tokens, tok)
			cur, unwound = "", false
			continue
		}
		if d.Bracket != "" {
			out.Tokens = append(out.Tokens, d.Bracket)
			verb, path, _ := strings.Cut(d.Bracket, " ")
			cur, unwound = "", false
			if verb == "open" {
				cur = path
				if _, opened := out.Inside[path]; !opened {
					out.Inside[path] = []Dispatch{}
				}
			}
			continue
		}
		if _, anywhere := sdk.Ambient.Anywhere[d.Identity]; anywhere && d.Kind == "dispatch" && !d.Stop && !d.Suspends {
			out.Ambient = append(out.Ambient, d)
			continue
		}
		if cur == "" || unwound {
			if _, declared := sdk.Ambient.Outside[d.Identity]; declared {
				out.Ambient = append(out.Ambient, d)
			} else if cur == "" {
				out.Errors = append(out.Errors, fmt.Sprintf("undeclared dispatch outside every step: %s at seq %d", d.Identity, d.Seq))
			} else {
				out.Errors = append(out.Errors, fmt.Sprintf("undeclared dispatch after the step unwound at %s: %s at seq %d", cur, d.Identity, d.Seq))
			}
			continue
		}
		unwound = d.Stop || d.Suspends
		out.Inside[cur] = append(out.Inside[cur], d)
		op := ops[cur]
		target := index.ops[op].Identities.name(abi)
		switch {
		case op != "" && d.Identity == target:
			out.Targets[cur]++
			label := cur + " " + op
			if k := out.Targets[cur]; k >= 2 {
				label += "#" + strconv.Itoa(k)
			}
			out.Tokens = append(out.Tokens, label+flags(d))
		case op != "" && secondary(t, sdk, op, abi, d.Identity):
			out.Tokens = append(out.Tokens, cur+" "+op+"/"+d.Identity+flags(d))
		default:
			out.Tokens = append(out.Tokens, cur+" !"+d.Identity)
		}
	}
	return out
}

// flags writes a dispatch's flags in the canonical order: refused, stop, suspends, code=<n>. A zero code is the ordinary answer and is not written.
func flags(d Dispatch) string {
	var out string
	if d.Refused != nil && *d.Refused {
		out += " refused"
	}
	if d.Stop {
		out += " stop"
	}
	if d.Suspends {
		out += " suspends"
	}
	if d.ABICode != nil && *d.ABICode != 0 {
		out += " code=" + strconv.Itoa(int(*d.ABICode))
	}
	return out
}

// secondary says whether identity is one of the roles the SDK's in-step pattern for op declares, resolved for the leg's ABI.
func secondary(t Tree, sdk SDK, op string, abi ABI, identity string) bool {
	for _, element := range sdk.Ambient.InStep[op] {
		if id, err := ResolveRole(t, element.Op, abi); err == nil && id == identity {
			return true
		}
	}
	return false
}

// ResolveSequence resolves each role in an expected sequence to the identity it stands for on the ABI, so the comparison with observed tokens is
// exact per leg. A raw identity where a role belongs, or a role the ABI cannot resolve, is an error before any run.
func ResolveSequence(t Tree, abi ABI, sequence []string) ([]string, []string) {
	var errs []string
	out := make([]string, len(sequence))
	for i, tok := range sequence {
		out[i] = tok
		fields := strings.Fields(tok)
		if len(fields) < 2 {
			continue
		}
		op, role, ok := strings.Cut(fields[1], "/")
		if !ok {
			continue
		}
		id, err := ResolveRole(t, role, abi)
		if err != nil {
			errs = append(errs, fmt.Sprintf("token %q: %v", tok, err))
			continue
		}
		fields[1] = op + "/" + id
		out[i] = strings.Join(fields, " ")
	}
	return out, errs
}

// FirstDifference compares the observed tokens with the expected sequence and names the first token where they differ, observed first, then the
// expected one (kind is "template" or "sequence"). Empty means equal.
func FirstDifference(kind string, want, got []string) string {
	for i := 0; i < max(len(want), len(got)); i++ {
		switch {
		case i >= len(got):
			return fmt.Sprintf("the trace ended where the %s has `%s`", kind, want[i])
		case i >= len(want):
			return fmt.Sprintf("`%s` where the %s ends", got[i], kind)
		case want[i] != got[i]:
			return fmt.Sprintf("`%s` where the %s has `%s`", got[i], kind, want[i])
		}
	}
	return ""
}

// ForwardedPairs checks the resumable wait's forwarded pair (section 5.4): the pair_in of the next target dispatch must equal the pair_out of the
// re-entry before it, deadline and attempt. step is the step's raw dispatches and target is the op's target identity.
func ForwardedPairs(step []Dispatch, target string) []string {
	var errs []string
	var out *Pair
	k, noPair := 0, 0
	for _, d := range step {
		if d.Identity != target {
			continue
		}
		k++
		if noPair != 0 {
			// A re-entry with no pair_out leaves nothing to compare, and silence there would read as a pair that matched.
			errs = append(errs, fmt.Sprintf("target dispatch #%d answered code 9 without a pair_out, so the pair forwarded to dispatch #%d cannot be checked", noPair, k))
			noPair = 0
		}
		if out != nil {
			switch {
			case d.PairIn == nil:
				errs = append(errs, fmt.Sprintf("target dispatch #%d received no pair_in where the re-entry's pair_out was (%d, %d)", k, out.Deadline, out.Attempt))
			case *d.PairIn != *out:
				errs = append(errs, fmt.Sprintf("pair_in of target dispatch #%d is (%d, %d), pair_out of the re-entry was (%d, %d); I.deadline-unchanged is not earned",
					k, d.PairIn.Deadline, d.PairIn.Attempt, out.Deadline, out.Attempt))
			}
		}
		out = d.PairOut
		if d.ABICode == nil || *d.ABICode != 9 {
			out = nil
		} else if out == nil {
			noPair = k
		}
	}
	return errs
}

// pattern is an op's declared in-step pattern read for the one thing credit rule 3 needs: how many times it places the op's own target, whether a
// loop (`(...)*` around the target) lets it repeat, and whether every target position but the last is marked as a re-entry (`target code=9`).
type pattern struct {
	places int
	loop   bool
	marked bool
}

// patternElements splits a pattern into its words, with the group marks as words of their own.
func patternElements(p string) []string {
	return strings.Fields(strings.NewReplacer("(", " ( ", ")", " ) ", "*", " * ").Replace(p))
}

func parsePattern(p string) pattern {
	out := pattern{marked: true}
	fields := patternElements(p)
	var starts []int
	var groups [][2]int
	targets := 0
	var targetAt []int
	for i, f := range fields {
		switch f {
		case "(":
			starts = append(starts, i)
		case ")":
			if len(starts) == 0 {
				continue
			}
			start := starts[len(starts)-1]
			starts = starts[:len(starts)-1]
			if i+1 < len(fields) && fields[i+1] == "*" {
				groups = append(groups, [2]int{start, i})
			}
		case "target":
			targets++
			targetAt = append(targetAt, i)
		}
	}
	out.places = targets
	for _, g := range groups {
		for _, at := range targetAt {
			if at > g[0] && at < g[1] {
				out.loop = true
			}
		}
	}
	for n, at := range targetAt {
		if n < len(targetAt)-1 && !(at+1 < len(fields) && fields[at+1] == "code=9") {
			out.marked = false
		}
	}
	return out
}

// CheckPatterns is the static half of credit rule 3: an SDK's declared pattern that repeats its target without re-entry markers, and a case's
// expected sequence that holds a step's own target more times than the SDK's pattern places it. A placed repeat is not ambiguous.
func CheckPatterns(t Tree) []string {
	var v violations
	index := callIndex(t)
	for name, sdk := range t.Inventory.SDKs {
		for op, elements := range sdk.Ambient.InStep {
			for _, e := range elements {
				if _, err := ResolveRole(t, e.Op, sdk.ABI); err != nil {
					v.add("SDK %s in-step pattern for %s: %v", name, op, err)
				}
			}
		}
		for op, text := range sdk.Ambient.Pattern {
			// Section 5.4: before any run, a pattern element must be a role that resolves on this ABI, never a raw identity, and the pattern's op must be
			// one of the call table's ops with a target here. A role the pattern uses must also be declared in the op's in-step list, which is where its
			// reason lives and where the labeller reads it; otherwise the dispatch is labelled `!<identity>` and every case of the op fails naming the SDK.
			if row, known := index.ops[op]; !known {
				v.add("SDK %s pattern for %s: %s is not an op of any call-table row", name, op, op)
			} else if row.Identities.name(sdk.ABI) == "" {
				v.add("SDK %s pattern for %s: its row %s has no identity on %s", name, op, row.Call, sdk.ABI)
			}
			declared := make(map[string]bool)
			for _, e := range sdk.Ambient.InStep[op] {
				declared[e.Op] = true
			}
			for _, field := range patternElements(text) {
				switch {
				case field == "target" || field == "code=9" || field == "(" || field == ")" || field == "*":
				case strings.HasPrefix(field, "@"):
					if _, err := ResolveRole(t, field, sdk.ABI); err != nil {
						v.add("SDK %s pattern for %s: %v", name, op, err)
					} else if !declared[field] {
						v.add("SDK %s pattern for %s: role %s is not declared in the op's in-step list, so it would be labelled as an undeclared dispatch", name, op, field)
					}
				default:
					v.add("SDK %s pattern for %s: element %q is not a role (write @<call>, `target` or `code=9`): a raw identity names no call-table row", name, op, field)
				}
			}
			if p := parsePattern(text); !p.marked {
				v.add("the pattern for %s/%s repeats its target without re-entry markers: %q", name, op, text)
			}
		}
		for _, file := range t.Cases {
			row, ok := index.names[file.Call]
			if !ok || row.Identities.name(sdk.ABI) == "" {
				continue
			}
			for _, c := range file.Cases {
				for mode, trace := range c.Want.Trace {
					for _, abi := range abis {
						if row.Identities.name(abi) == "" {
							continue
						}
						if _, errs := ResolveSequence(t, abi, trace.Sequence); len(errs) != 0 {
							for _, e := range errs {
								v.add("%s case %s (%s): on %s, %s", file.Call, c.ID, mode, abi, e)
							}
						}
					}
				}
				// An SDK that declares the row's identity an expected gap has no arm, so no tuple of this case can run on it and nothing can be credited to
				// it: a pair is ambiguous only where a credit could be earned. The declaration is what leaves this check the day the SDK gets an arm
				// (its entry is deleted), so the pattern is then demanded, by the same message (cleat#5183).
				if _, gap := sdk.ExpectedUnsupported[row.Identities.name(sdk.ABI)]; gap {
					continue
				}
				ops := make(map[string]string)
				walkSteps(c.Steps, "", func(p string, s Step) { ops[p] = s.Op })
				for mode, trace := range c.Want.Trace {
					seq := trace.Sequence
					if trace.AliasFresh {
						seq = c.Want.Trace["fresh"].Sequence
					}
					held := make(map[string]int)
					for _, tok := range seq {
						fields := strings.Fields(tok)
						if len(fields) < 2 || ops[fields[0]] == "" {
							continue
						}
						if base, _, _ := strings.Cut(fields[1], "#"); base == ops[fields[0]] {
							held[fields[0]]++
						}
					}
					for step, n := range held {
						op := ops[step]
						allowed := 1
						if text, declared := sdk.Ambient.Pattern[op]; declared {
							if p := parsePattern(text); p.loop {
								continue
							} else {
								allowed = p.places
							}
						}
						if n > allowed {
							target := index.ops[op].Identities.name(sdk.ABI)
							v.add("%s case %s (%s): credit on ambiguous pair %s/%s: step %s holds target %s %d times, the declared pattern places it %d",
								file.Call, c.ID, mode, name, op, step, target, n, allowed)
						}
					}
				}
			}
		}
	}
	slices.Sort(v)
	return slices.Compact(v)
}

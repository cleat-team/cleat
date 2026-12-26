package guard

import "slices"

// This file is the seam the aggregate command reads the guard through. Each function wraps an unexported derivation
// rather than restating it: the aggregate reconciles artifacts against the same tree the guard checks, and a second
// copy of the case-path convention or of the credit rule would be free to drift from the first.

// CasePath is the canonical path of a call's case file: the call table names a call and the file lives at
// tests/hostcalls/cases/<call>.json (design section 3.8).
func CasePath(call string) string { return casePath(call) }

// CaseFile returns a call's case file, if the tree holds it.
func (t Tree) CaseFile(call string) (CaseFile, bool) {
	file, ok := t.Cases[casePath(call)]
	return file, ok
}

// CreditPath is the step a credit names in a tuple: the scaffolds' step `x` is the call under test, which the
// templates put at step 1 in `d0`/`d0reg` and at 1.1 in `g1`/`g2`/`h`.
func CreditPath(mode Mode, step string) string { return creditPath(mode, step) }

// CreditedStep says whether any credit of the tuple's case names path. It is the rule "an unsupported reported at a
// step no credit names (a helper, marker or uncredited defer-body step) fails the tuple", applied to a recorded
// artifact by the aggregate exactly as CheckResults applies it to an in-memory result.
func CreditedStep(file CaseFile, tuple Tuple, path string) bool {
	return creditedStep(file, tuple, path)
}

// OpIdentity is the identity an op's call-table row carries on abi, or "" when no row names the op on that ABI.
func (t Tree) OpIdentity(op string, abi ABI) string {
	return callIndex(t).ops[op].Identities.name(abi)
}

// RowIdentity is the identity a call-table row carries on abi, or "" when the row has none on that ABI. It wraps
// CallIdentities.name, the derivation the guard's own checks use, so the aggregate's row lookups cannot drift from it.
func (r CallRow) RowIdentity(abi ABI) string { return r.Identities.name(abi) }

// RowForCall returns the call-table row a call names.
func (t Tree) RowForCall(call string) (CallRow, bool) {
	row, ok := callIndex(t).names[call]
	return row, ok
}

// CheckTrace runs the guard's trace checks over one expected sequence and the step paths it is meant to cover: the bracket rule
// (section 3.3, per body), the final end token, and the sequence/omitted coverage. It wraps the unexported checkTrace so a runner
// test can run the same rule over a GENERATED scaffold template, which has no Case to round-trip through CheckTree. The empty
// slice means the sequence satisfies every rule.
func CheckTrace(label string, paths map[string]bool, trace Trace) []string {
	var v violations
	v.checkTrace(label, paths, trace)
	slices.Sort(v)
	return v
}

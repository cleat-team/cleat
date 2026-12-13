package engine

// cleat#4946 slice 3b: the ONE implementation of the required-capability-set predicate.
//
// Two packages need this answer: the definition POST's admission check (this package, and the
// worker's gate) and the claim-time backstop slice 3c adds. A second implementation would drift
// from the first, so the derivation lives here and both call it.
//
// It is the same predicate `cleat capability-check` (contract/validate.Check) runs, in the same
// order, minus the target comparison: the deployment tier is not part of the question the pool
// record answers, so there is no advertisement argument here.

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/contract/validate"
)

// RequiredCallIDs derives the required call.* ids of an artefact the way design §9.3/§9.10 read
// them. It returns a non-empty unmeasuredReason when the required set cannot be judged; ids and
// reason are never both non-empty.
//
// The rules, in the order validate.Check runs them (contract/validate/validate.go):
//
//  1. DeriveImports is called once and always: it yields the form, the import list and the abi.
//  2. The artefact's ABI version is judged FIRST, before the form's own unmeasured reason, so a
//     component with a newer ABI reports the newer-ABI sentence -- the sentence Check reports for
//     the same bytes. DeriveImports does not do this comparison and Resolve takes no abi, so
//     this rule exists only here.
//  3. A non-empty reason from DeriveImports is the answer: not a wasm binary, a component, or an
//     import section that did not parse. wasm.StrictImportList is never called directly: on a
//     component it returns no imports and no error, which would read every component as
//     "requires nothing".
//  4. Resolve's requirements are the required ids. A not-in-registry finding whose subject is
//     env.<name> additionally contributes call.<name>: no worker can ever serve an id the
//     contract does not define, so this makes the deploy check refuse it and slice 3c's claim
//     check release such a run. A finding for a subject outside env.* (a Java guest's teavm.*,
//     say) is ignored here: it has no call.* equivalent, the validator already reports it, and
//     treating it as unmeasured would exempt every Java guest from the claim check while its
//     env.cleat_* imports are judgeable. Support and WASI imports come back from Resolve as
//     notices, not findings, so they are skipped.
//  5. Zero ids and no reason is (nil, "", nil).
func RequiredCallIDs(reg *contract.Registry, wasmBytes []byte) (ids []string, unmeasuredReason string, err error) {
	// Not one of the five rules: every real caller has a registry, and this makes a nil one a
	// message rather than a panic.
	if reg == nil {
		return nil, "", errors.New("the capability registry is nil")
	}

	_, imports, abi, reason := validate.DeriveImports(wasmBytes)
	if abi != nil && *abi > reg.ABIVersion {
		return nil, fmt.Sprintf("this tool is older than the artefact (artefact ABI %d, registry ABI %d); required set not judged",
			*abi, reg.ABIVersion), nil
	}
	if reason != "" {
		return nil, reason, nil
	}

	required, findings, _ := validate.Resolve(reg, imports)
	set := make(map[string]bool, len(required))
	for _, r := range required {
		set[r.ID] = true
	}
	for _, f := range findings {
		if f.Code != contract.NotInRegistry {
			continue
		}
		module, name, ok := strings.Cut(f.ID, ".")
		if !ok || module != "env" || name == "" {
			continue
		}
		set["call."+name] = true
	}
	if len(set) == 0 {
		return nil, "", nil
	}
	out := make([]string, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, "", nil
}

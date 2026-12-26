package validate

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/contract"
)

// Judge decides finding (a) and (b) for every required id (§9.6), with these
// combination rules:
//
//   - (b) no-tier-implements subsumes (a) tier-lacks-capability: when an id is
//     absent from the target and no known tier advertises it, exactly one
//     finding is reported, and its detail says the target lacks it too;
//   - disabled-by-deployment and tier-lacks-capability are exclusive for one id
//     and a target;
//   - a finding is reported once per id, with every import under it.
//
// The target is read in validate mode first (§7.1): an invalid target makes the
// whole run exit 2, because no per-id verdict is meaningful.
//
// known.Unreadable is §9.7's conditional clause: exit 2 only when a required id
// is absent from the target (the verdict then depends on finding (b)), and a
// notice when every required id is present. known.Invalid (a parsed tier that
// failed validate mode) is handled by the loader as an unconditional exit 2.
func Judge(reg *contract.Registry, target contract.Advertisement, required []Requirement, known KnownTierSet) (findings []Finding, notices []Notice, unmeasured string) {
	if vs, _ := contract.Validate(reg, target); len(vs) > 0 {
		for _, v := range vs {
			findings = append(findings, Finding{
				Code: v.Code, ID: v.ID, Kind: v.Kind, Spec: v.Spec, Detail: v.Detail,
			})
		}
		return findings, notices, "the target advertisement is not valid (invalid-tier-set): " + joinFindings(vs)
	}

	caps, disabled, unavailable := targetStates(target)

	var absent []Requirement
	for _, req := range required {
		if caps[req.ID] {
			// Present in the target's effective set.
			continue
		}
		// The id appears in the state the target reported, so this is not
		// absence: reading a blank detail as absence would turn a deployment's
		// own refusal into no-tier-implements. contract.Validate has already
		// refused a served entry that names no source (R4(i)), so a target that
		// reaches here carries a source the state's vocabulary allows.
		if src, ok := disabled[req.ID]; ok {
			findings = append(findings, Finding{
				Code:    contract.DisabledByDeployment,
				ID:      req.ID,
				Kind:    req.Kind,
				Spec:    req.Spec,
				Detail:  withRole(req, fmt.Sprintf("the target has it and this deployment turns it off (by %s %s)", src.Kind, src.Name)),
				Imports: req.Imports,
			})
			continue
		}
		if src, ok := unavailable[req.ID]; ok {
			findings = append(findings, Finding{
				Code:    contract.TierLacksCapability,
				ID:      req.ID,
				Kind:    req.Kind,
				Spec:    req.Spec,
				Detail:  withRole(req, fmt.Sprintf("the target marks it unavailable (by %s %s)", src.Kind, src.Name)),
				Imports: req.Imports,
			})
			continue
		}
		absent = append(absent, req)
	}

	if len(absent) > 0 {
		var ids []string
		for _, req := range absent {
			ids = append(ids, req.ID)
		}
		sort.Strings(ids)
		switch {
		case known.Unreadable != "":
			return findings, notices, fmt.Sprintf(
				"the known-tier set could not be read (%s), and %s absent from the target, so no-tier-implements cannot be established",
				known.Unreadable, pluralIDs(ids))
		case len(known.Tiers) == 0:
			return findings, notices, fmt.Sprintf(
				"the known-tier set is empty, and %s absent from the target, so no-tier-implements cannot be established",
				pluralIDs(ids))
		}
	}

	for _, req := range absent {
		if advertisesAny(reg, req.ID, known.Tiers) {
			findings = append(findings, Finding{
				Code:    contract.TierLacksCapability,
				ID:      req.ID,
				Kind:    req.Kind,
				Spec:    req.Spec,
				Detail:  withRole(req, "not in the target's capabilities"),
				Imports: req.Imports,
			})
			continue
		}
		findings = append(findings, Finding{
			Code:    contract.NoTierImplements,
			ID:      req.ID,
			Kind:    req.Kind,
			Spec:    req.Spec,
			Detail:  withRole(req, "no known tier advertises it; the target does not either"),
			Imports: req.Imports,
		})
	}

	// The known-tier set was consulted and could not be read, but every required
	// id is in the target: the verdict does not depend on it. Say so rather than
	// letting a silent input failure look like a clean consult.
	if len(absent) == 0 {
		switch {
		case known.Unreadable != "":
			notices = append(notices, Notice{
				Code:   NoticeKnownTiersAbsent,
				Detail: known.Unreadable + "; every required id is in the target, so the verdict does not depend on it",
			})
		case len(known.Tiers) == 0:
			notices = append(notices, Notice{
				Code:   NoticeKnownTiersAbsent,
				Detail: "the known-tier set is empty; whether any tier implements an absent id was not judged, and every required id is in the target",
			})
		}
	}

	sort.SliceStable(findings, func(i, j int) bool { return findings[i].ID < findings[j].ID })
	return findings, notices, ""
}

// targetStates reads the target's three effective states. The file form has
// one state: a listed id, qualified or bare, is present (§6.3: a qualified
// claim is a declared variance, not a failure).
func targetStates(target contract.Advertisement) (caps map[string]bool, disabled, unavailable map[string]contract.StateSource) {
	caps = map[string]bool{}
	disabled = map[string]contract.StateSource{}
	unavailable = map[string]contract.StateSource{}
	switch ad := target.(type) {
	case *contract.FileAdvertisement:
		for _, c := range ad.Capabilities {
			caps[c.ID] = true
		}
	case *contract.ServedAdvertisement:
		for _, id := range ad.Capabilities {
			caps[id] = true
		}
		for _, e := range ad.Disabled {
			disabled[e.ID] = e.By
		}
		for _, e := range ad.Unavailable {
			unavailable[e.ID] = e.By
		}
	}
	return caps, disabled, unavailable
}

// advertisesAny reports whether any known tier advertises id, live at that
// tier's own registry_version. A tier's `only:` qualifier is not a shape this
// tool resolves for finding (b): a tier that claims the id in any shape
// implements it somewhere, which is enough to keep tier-lacks-capability.
func advertisesAny(reg *contract.Registry, id string, tiers []KnownTier) bool {
	for _, t := range tiers {
		c, ok := reg.Capability(id)
		if !ok {
			continue
		}
		if c.SinceRegistry > t.RegistryVersion {
			continue
		}
		if c.RemovedRegistry != nil && *c.RemovedRegistry <= t.RegistryVersion {
			continue
		}
		switch ad := t.Adv.(type) {
		case *contract.FileAdvertisement:
			for _, fc := range ad.Capabilities {
				if fc.ID == id {
					return true
				}
			}
		case *contract.ServedAdvertisement:
			for _, got := range ad.Capabilities {
				if got == id {
					return true
				}
			}
		}
	}
	return false
}

// withRole prefixes the detail with the id's role when it is not
// workflow-facing, so the operator learns the kind of gap (§9.6's worked
// example 11).
func withRole(req Requirement, detail string) string {
	if req.Role != "" && req.Role != contract.RoleWorkflowFacing {
		return fmt.Sprintf("role %s: %s", req.Role, detail)
	}
	return detail
}

func pluralIDs(ids []string) string {
	if len(ids) == 1 {
		return ids[0] + " is"
	}
	return strings.Join(ids, ", ") + " are"
}

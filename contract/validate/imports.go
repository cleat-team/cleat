package validate

import (
	"fmt"
	"sort"

	"github.com/cleat-team/cleat/contract"
)

// Resolve applies §9.3's import rules and returns the required set (sorted by
// id, each with its imports in encounter order), the not-in-registry findings
// and the support/WASI notices.
//
// Only function imports are judged. A table, memory or global import is not a
// call and the registry's vocabulary is calls; no tracked fixture has one, and
// the rule is stated rather than left to the first fixture that does.
//
// §9.3 says "env.<name> where <name> is in the export set"; this keys on a live
// registry row instead. They coincide wherever the registry passes R6, which
// scripts/check-capabilities.py enforces in CI; under a --registry override
// that violates R6 the validator follows the rows. Recorded as a deviation.
func Resolve(reg *contract.Registry, imports []Import) (required []Requirement, findings []Finding, notices []Notice) {
	byID := map[string]*Requirement{}
	seenImported := map[string]bool{}

	for _, imp := range imports {
		if imp.Kind != 0 {
			continue
		}
		subject := imp.Module + "." + imp.Name
		if seenImported[subject] {
			continue
		}
		seenImported[subject] = true

		switch {
		case imp.Module == "teavm" || (imp.Module == "env" && imp.Name == "abort"):
			notices = append(notices, Notice{
				Code:   NoticeSupportImport,
				Detail: fmt.Sprintf("%s: a support import (host-provided, in no registry row; §9.3)", subject),
			})
		case imp.Module == "wasi_snapshot_preview1":
			notices = append(notices, Notice{
				Code:   NoticeWASIImport,
				Detail: fmt.Sprintf("%s: a WASI import; a notice in v1 (owner decision O5); the WASI surface is not judged against a tier", subject),
			})
		case imp.Module == "env":
			id := "call." + imp.Name
			if c, ok := liveCapability(reg, id); ok {
				req := byID[id]
				if req == nil {
					req = &Requirement{ID: c.ID, Kind: c.Kind, Spec: c.Spec, Role: c.Role}
					byID[id] = req
				}
				req.Imports = append(req.Imports, imp)
				continue
			}
			findings = append(findings, Finding{
				Code:    contract.NotInRegistry,
				ID:      subject,
				Detail:  fmt.Sprintf("the artefact imports %s, which the developer contract does not define", subject),
				Imports: []Import{imp},
			})
		default:
			findings = append(findings, Finding{
				Code:    contract.NotInRegistry,
				ID:      subject,
				Detail:  fmt.Sprintf("the artefact imports %s from module %q, which the developer contract does not define", subject, imp.Module),
				Imports: []Import{imp},
			})
		}
	}

	required = make([]Requirement, 0, len(byID))
	for _, r := range byID {
		required = append(required, *r)
	}
	sort.Slice(required, func(i, j int) bool { return required[i].ID < required[j].ID })
	return required, findings, notices
}

// liveCapability returns the row for id if the registry has it live at its own
// registry_version. liveIDs is unexported, so the two liveness fields are read
// directly (contract.go's Capability doc).
func liveCapability(reg *contract.Registry, id string) (contract.Capability, bool) {
	c, ok := reg.Capability(id)
	if !ok {
		return contract.Capability{}, false
	}
	v := reg.RegistryVersion
	if c.SinceRegistry > v {
		return contract.Capability{}, false
	}
	if c.RemovedRegistry != nil && *c.RemovedRegistry <= v {
		return contract.Capability{}, false
	}
	return c, true
}

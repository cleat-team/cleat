package validate

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/cleat-team/cleat/contract"
	"github.com/cleat-team/cleat/wasm"
)

type componentImport struct {
	Import
	wasiInterface bool
}

// componentImports expands Cleat instance imports to one entry per exported
// function. A Cleat instance with no functions contributes no entries. All
// other imports contribute one entry named by their externname.
func componentImports(b []byte) ([]componentImport, error) {
	decoded, err := wasm.StrictComponentImportList(b)
	if err != nil {
		return nil, err
	}
	var imports []componentImport
	for _, imp := range decoded {
		if imp.Sort == "instance" && strings.HasPrefix(imp.Module, "cleat:host-calls/") {
			for _, fn := range imp.Functions {
				imports = append(imports, componentImport{Import: Import{Module: imp.Module, Name: fn}})
			}
			continue
		}
		imports = append(imports, componentImport{
			Import:        Import{Module: imp.Module},
			wasiInterface: imp.Sort == "instance" && strings.HasPrefix(imp.Module, "wasi:"),
		})
	}
	return imports, nil
}

// countComponentImports counts Cleat functions, WASI interfaces and other
// imports (including standalone functions). Empty Cleat instances contribute
// no functions.
func countComponentImports(imports []componentImport) (cleat, other, wasi int) {
	for _, imp := range imports {
		switch {
		case imp.Name != "":
			cleat++
		case imp.wasiInterface:
			wasi++
		default:
			other++
		}
	}
	return cleat, other, wasi
}

func componentSubject(imp Import) string {
	if imp.Name == "" {
		return imp.Module
	}
	return imp.Module + "#" + imp.Name
}

// resolveComponent is the component half of §9.3. It serves Check only.
func resolveComponent(reg *contract.Registry, imports []componentImport) (required []Requirement, findings []Finding, notices []Notice) {
	byID := map[string]*Requirement{}
	seen := map[componentImport]bool{}
	for _, imp := range imports {
		if seen[imp] {
			continue
		}
		seen[imp] = true
		subject := componentSubject(imp.Import)

		if imp.wasiInterface {
			notices = append(notices, Notice{
				Code:   NoticeWASIImport,
				Detail: fmt.Sprintf("%s: a WASI interface; the WASI surface is not judged against a tier", subject),
			})
			continue
		}
		if imp.Name != "" {
			if c, ok := liveCapabilityByWit(reg, subject); ok {
				req := byID[c.ID]
				if req == nil {
					req = &Requirement{ID: c.ID, Kind: c.Kind, Spec: c.Spec, Role: c.Role}
					byID[c.ID] = req
				}
				req.Imports = append(req.Imports, imp.Import)
				continue
			}
		}
		findings = append(findings, Finding{
			Code:    contract.NotInRegistry,
			ID:      subject,
			Detail:  fmt.Sprintf("the artefact imports %s, which the developer contract does not define", subject),
			Imports: []Import{imp.Import},
		})
	}

	required = make([]Requirement, 0, len(byID))
	for _, req := range byID {
		required = append(required, *req)
	}
	sort.Slice(required, func(i, j int) bool { return required[i].ID < required[j].ID })
	return required, findings, notices
}

// R8 gives each WIT function one live row. If an override violates R8,
// the first matching live row in registry order wins.
func liveCapabilityByWit(reg *contract.Registry, key string) (contract.Capability, bool) {
	for _, c := range reg.Capabilities {
		if c.Kind == contract.KindCall && slices.Contains(c.Wit, key) {
			if live, ok := liveCapability(reg, c.ID); ok {
				return live, true
			}
		}
	}
	return contract.Capability{}, false
}

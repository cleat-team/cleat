package guard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var callName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
var abis = []ABI{Core, Component}

type indexedCalls struct {
	names map[string]CallRow
	ops   map[string]CallRow
}

func casePath(call string) string { return "tests/hostcalls/cases/" + call + ".json" }

func (v *violations) checkCallTable(t Tree) indexedCalls {
	index := indexedCalls{make(map[string]CallRow), make(map[string]CallRow)}
	owners := make(map[string]string)
	specs, sites := v.readCallSources(t)
	claimed := make(map[string]string)
	if t.Calls.UnclaimedSpecs == nil {
		v.add("call table: unclaimed_specs must be an object")
	}
	for _, row := range t.Calls.Calls {
		if !callName.MatchString(row.Call) {
			v.add("call table: invalid call name %q", row.Call)
		}
		if _, exists := index.names[row.Call]; exists {
			v.add("call table: repeated call %s", row.Call)
		}
		index.names[row.Call] = row
		if _, ok := floors[row.Class]; !ok {
			v.add("%s: unknown call class %q", row.Call, row.Class)
		}
		k5 := row.Class == "K5"
		if row.Identities == (CallIdentities{}) {
			v.add("%s: no call-table identities", row.Call)
		}
		for _, abi := range abis {
			id := row.Identities.name(abi)
			if id == "" {
				continue
			}
			if _, ok := t.Universe[abi][id]; !ok {
				v.add("%s: call-table identity %s is not in the universe", row.Call, id)
			}
			if previous, ok := owners[id]; ok {
				v.add("call-table identity %s is in two rows: %s and %s", id, previous, row.Call)
			}
			owners[id] = row.Call
			if permanent[id] != k5 {
				v.add("%s: K5 disposition disagrees with identity %s", row.Call, id)
			}
			if t.Milestone == GatedMilestone && row.Cases != "required" {
				for sdk, entry := range t.Inventory.SDKs {
					if entry.Identities[id].Status == "covered" {
						v.add("%s: %s is covered for %s but its case file is not required", row.Call, id, sdk)
					}
				}
			}
		}
		if k5 == (len(row.Ops) != 0) {
			v.add("%s: K1-K4 require ops and K5 permits none", row.Call)
		}
		for _, op := range row.Ops {
			if strings.TrimSpace(op) != op || op == "" {
				v.add("%s: invalid op %q", row.Call, op)
			}
			if previous, ok := index.ops[op]; ok {
				v.add("op %s is in two rows: %s and %s", op, previous.Call, row.Call)
			}
			index.ops[op] = row
		}
		if t.bareResults[row.Identities.name(Component)] {
			if string(row.ReturnsWord) != "false" && string(row.ReturnsWord) != "true" {
				v.add("%s: bare WIT result requires a returns_word boolean", row.Call)
			}
		} else if row.ReturnsWord != nil {
			v.add("%s: returns_word is only allowed for bare u64/s64 WIT results", row.Call)
		}
		v.checkCaseStatus(t, row)
		var step string
		if row.Step != nil && (json.Unmarshal(row.Step, &step) != nil || (step == "" && string(row.Step) != "null")) {
			v.add("%s: step must be a spec name or null", row.Call)
		}
		if k5 {
			if row.DSlot != nil || row.Step != nil {
				v.add("%s: K5 permits no step or d_slot", row.Call)
			}
			continue
		}
		if row.Step == nil {
			v.add("%s: missing step (use null if there is no spec)", row.Call)
		}
		if step != "" {
			if previous, ok := claimed[step]; ok {
				v.add("step spec %s claimed by both %s and %s", step, previous, row.Call)
			}
			claimed[step] = row.Call
			if spec, ok := specs[step]; !ok || spec.core == "" || spec.core != row.Identities.Core {
				v.add("%s: step spec %s does not map to core identity %q", row.Call, step, row.Identities.Core)
			}
		}
		v.checkSlot(t, row, specs[step], sites)
	}
	for abi := range t.Universe {
		for id := range t.Universe[abi] {
			if _, ok := owners[id]; !ok {
				v.add("call table: identity %s is missing from every row", id)
			}
		}
	}
	// `permanent` is otherwise only read as an allow-set, so a key left behind by a removed
	// export was silent (cleat#4108 removed one). Every key must be owned by a call-table row.
	for _, id := range slices.Sorted(maps.Keys(permanent)) {
		if _, ok := owners[id]; !ok {
			v.add("call table: permanent names %s, which no K5 call-table row owns", id)
		}
	}
	for step, spec := range specs {
		if owner, guest := owners["core:"+spec.core]; guest && claimed[step] != owner {
			v.add("%s: call must claim mapped step spec %s", owner, step)
		}
		if claimed[step] == "" && t.Calls.UnclaimedSpecs[step] == "" {
			v.add("step spec %s is unclaimed", step)
		}
	}
	for name, reason := range t.Calls.UnclaimedSpecs {
		spec, ok := specs[name]
		if !ok || spec.core != "" || claimed[name] != "" || strings.TrimSpace(reason) == "" {
			v.add("unclaimed_specs: %s must be a known internal unclaimed spec with a reason", name)
		}
	}
	return index
}

func (v *violations) checkCaseStatus(t Tree, row CallRow) {
	filename := casePath(row.Call)
	_, exists := t.Cases[filename]
	switch {
	case row.Class == "K5":
		reason, ok := strings.CutPrefix(row.Cases, "permanent:")
		if !ok || !substantive(reason) {
			v.add("%s: %s needs a permanent reason for K5", row.Call, filename)
		}
	case row.Cases == "required":
	case pendingIssue(row.Cases) != "":
	default:
		v.add("%s: %s needs required or a pending reason with an issue number", row.Call, filename)
	}
	if (row.Cases == "required") != exists {
		v.add("%s: %s must exist iff cases is required; cases is %q", row.Call, filename, row.Cases)
	}
}

type stepSource struct {
	core, effect, refuseAt, refuse string
}

type slotSites struct {
	defaults, inline, funcs map[string]bool
}

func coreForSpec(name string, core map[string][]string) string {
	switch name {
	case "durable_send":
		name = "send"
	case "call_with_retry":
		name = "call_retry"
	case "call_with_heartbeat":
		name = "call_heartbeat"
	}
	for _, candidate := range []string{name, "cleat_" + name} {
		if _, ok := core["core:"+candidate]; ok {
			return candidate
		}
	}
	return ""
}

func (v *violations) readCallSources(t Tree) (map[string]stepSource, slotSites) {
	specs := make(map[string]stepSource)
	sites := slotSites{make(map[string]bool), make(map[string]bool), make(map[string]bool)}
	for filename := range t.tracked {
		if path.Dir(filename) != "engine" || !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		data, err := t.source(filename)
		if err != nil {
			v.add("call-table sources: %s: %v", filename, err)
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filename, data, parser.SkipObjectResolution)
		if err != nil {
			v.add("call-table sources: %v", err)
			continue
		}
		cite := func(pos token.Pos) string { return fmt.Sprintf("%s:%d", filename, fset.PositionFor(pos, false).Line) }
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil {
					sites.funcs[cite(d.Pos())] = true
				}
				if d.Body == nil {
					continue
				}
				ast.Inspect(d.Body, func(n ast.Node) bool {
					switch node := n.(type) {
					case *ast.CallExpr:
						if member, ok := node.Fun.(*ast.SelectorExpr); ok && member.Sel.Name == "stopBeforeNewWork" && len(node.Args) == 0 {
							sites.inline[cite(node.Pos())] = true
						}
					case *ast.AssignStmt:
						if filename == "engine/step_dispatcher.go" && d.Name.Name == "step" &&
							string(data[fset.PositionFor(node.Pos(), false).Offset:fset.PositionFor(node.End(), false).Offset]) == "refused = s.stopBeforeNewWork()" {
							sites.defaults[cite(node.Pos())] = true
						}
					}
					return true
				})
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, declared := range d.Specs {
					for _, expr := range declared.(*ast.ValueSpec).Values {
						lit, ok := expr.(*ast.CompositeLit)
						if !ok {
							continue
						}
						typ, ok := lit.Type.(*ast.Ident)
						if !ok || typ.Name != "stepSpec" {
							continue
						}
						var name string
						var spec stepSource
						for _, elem := range lit.Elts {
							field, ok := elem.(*ast.KeyValueExpr)
							if !ok {
								continue
							}
							key, ok := field.Key.(*ast.Ident)
							if !ok {
								continue
							}
							value := string(data[fset.PositionFor(field.Value.Pos(), false).Offset:fset.PositionFor(field.Value.End(), false).Offset])
							switch key.Name {
							case "Name":
								name, _ = strconv.Unquote(value)
							case "Effect":
								spec.effect = value
							case "Refuse":
								spec.refuseAt, spec.refuse = cite(field.Pos()), value
							}
						}
						if _, exists := specs[name]; exists || name == "" {
							v.add("%s: empty or repeated step spec Name %q", cite(lit.Pos()), name)
						}
						spec.core = coreForSpec(name, t.Universe[Core])
						specs[name] = spec
					}
				}
			}
		}
	}
	return specs, sites
}

func (v *violations) checkSlot(t Tree, row CallRow, spec stepSource, sites slotSites) {
	slot := row.DSlot
	if slot == nil {
		v.add("%s: missing d_slot", row.Call)
		return
	}
	line, err := t.citationLine(slot.Cite)
	if err != nil {
		v.add("%s: d_slot %s: %v", row.Call, slot.By, err)
		return
	}
	problem := ""
	switch slot.By {
	case "spec-default":
		if !sites.defaults[slot.Cite] || spec.effect == "" || spec.effect == "effectPure" || spec.refuseAt != "" || slot.ID != "D0.refused" || slot.When != nil {
			problem = "requires the dispatcher default line, a non-pure spec without Refuse, and D0.refused without when"
		}
	case "spec-refuse":
		switch {
		case spec.refuseAt != slot.Cite:
			problem = fmt.Sprintf("requires the Refuse field of step %s at %s", row.Step, spec.refuseAt)
		case spec.refuse == "neverRefuse":
			if slot.ID != "D3.answers" || slot.When != nil {
				problem = "neverRefuse requires D3.answers without when"
			}
		case spec.refuse == "func(s *execSession) bool { return s.stopArmed && s.stopBeforeNewWork() }":
			if slot.ID != "D3.answers" || slot.When == nil || slot.When.StopArmed == nil || *slot.When.StopArmed || slot.When.Store != "" {
				problem = "requires D3.answers with when: stop_armed: false"
			}
		case spec.refuse == "func(s *execSession) bool { return s.engine.updateStore != nil && s.stopBeforeNewWork() }":
			if slot.ID != "D0.refused" || slot.When == nil || slot.When.Store != "update" || slot.When.StopArmed != nil {
				problem = "requires D0.refused with when: store: update"
			}
		default:
			problem = "unrecognized custom Refuse condition"
		}
	case "inline":
		// A gate in the host function that runs AHEAD of a claimed step: the export refuses first, and the step only ever sees a call the gate let through.
		// That is admitted only for a step that never refuses on its own (neverRefuse), so the row still names exactly one refusal site. Any other Refuse
		// would be a second refusal the slot does not describe (cleat#5183).
		stepOK := string(row.Step) == "null" || spec.refuse == "neverRefuse"
		if !stepOK || slot.ID != "D0.refused" || slot.When != nil || !sites.inline[slot.Cite] || sites.defaults[slot.Cite] {
			problem = "requires a host stopBeforeNewWork() call, D0.refused without when, and a null step or a neverRefuse step the gate sits ahead of"
		}
	case "no-refusal":
		if string(row.Step) != "null" || (slot.ID != "D3.answers" && slot.ID != "D0.suspends") || slot.When != nil || !sites.funcs[slot.Cite] {
			problem = "requires a host function declaration, null step and D3.answers or D0.suspends without when"
		}
	default:
		problem = "unknown refusal path"
	}
	if problem != "" {
		v.add("%s: d_slot %s at %s %s: %s", row.Call, slot.By, slot.Cite, problem, line)
	}
}

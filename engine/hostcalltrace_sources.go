package engine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// HostCallFlagSources describes which flags can be observed for an identity.
type HostCallFlagSources struct {
	Refused  bool `json:"refused"`
	Stop     bool `json:"stop"`
	Suspends bool `json:"suspends"`
	ABICode  bool `json:"abi_code"`
}

// CheckHostCallTraceFlagsForTest checks each observed stop against the source
// description for its identity.
func CheckHostCallTraceFlagsForTest(event HostCallTraceEvent, sources map[string]HostCallFlagSources) error {
	if event.Stop && !sources[event.Identity].Stop {
		return fmt.Errorf("%s dispatch %d observed stop via %s but has no stop source", event.Identity, event.Seq, event.StopSource)
	}
	return nil
}

// ClassifyHostCallTraceSourcesForTest reads Go callback wiring and WIT
// independently. The input contains the callback registrations and switch,
// plus the dispatchers and handler methods they reach. Word rows use wit:
// identities and are required for every bare u64 or s64 callback.
func ClassifyHostCallTraceSourcesForTest(goSources map[string][]byte, wit []byte, wordRows map[string]bool) (map[string]HostCallFlagSources, map[string]bool, error) {
	return classifyHostCallTraceSources(goSources, wit, wordRows, voidNoResultSlot)
}

// classifyHostCallTraceSources is the classifier with its list of void no-result-slot identities passed in, so a test can read the same sources
// under another list without touching the package's own.
func classifyHostCallTraceSources(goSources map[string][]byte, wit []byte, wordRows map[string]bool, voidNoResult map[string]bool) (map[string]HostCallFlagSources, map[string]bool, error) {
	src, err := parseHostCallSource(goSources)
	if err != nil {
		return nil, nil, err
	}
	layouts := make(map[string]string)
	witText := hostCallWITComment.ReplaceAllString(string(wit), "")
	// A world's `export name: func(...)` is a guest entry point, not a host call.
	witText = hostCallWITExportFunc.ReplaceAllString(witText, "")
	for _, decl := range hostCallWITFunc.FindAllStringSubmatch(witText, -1) {
		layouts["wit:"+decl[1]] = strings.Join(strings.Fields(decl[2]), "")
	}
	identities := make([]string, 0, len(layouts))
	for id := range layouts {
		identities = append(identities, id)
	}
	sort.Strings(identities)
	sources := make(map[string]HostCallFlagSources, len(layouts))
	returnsWord := make(map[string]bool)
	for _, id := range identities {
		layout := layouts[id]
		word := layout == "u64" || layout == "s64"
		witOutcome := strings.HasPrefix(layout, "result<") && strings.HasSuffix(layout, ",call-failure>")
		row, declared := wordRows[id]
		if word != declared {
			return nil, nil, fmt.Errorf("%s returns_word row presence %t for layout %q", id, declared, layout)
		}
		witWord := word && row
		witStop := witOutcome || witWord
		target := src.dispatch[src.registrations[strings.TrimPrefix(id, "wit:")]]
		if target == nil {
			return nil, nil, fmt.Errorf("%s has no Go callback dispatch", id)
		}
		goFlags := src.flags(target, make(map[*ast.FuncDecl]bool))
		if layout == "" && voidNoResult[id] {
			// A void callback has no result slot, so the numeric setter it reaches returns before it writes or traces anything
			// (setResultU64, engine/component_cgo.go) and nothing it passes can reach the guest. Only the identities listed in
			// voidNoResultSlot are read this way: any other void call that sets a numeric result keeps reporting a stop.
			goFlags.word = false
		}
		goStop := goFlags.outcome || goFlags.word
		if goFlags.outcome != witOutcome || goFlags.word != witWord {
			return nil, nil, fmt.Errorf("%s Go stop=%t (outcome=%t, word=%t), WIT stop=%t (layout=%q)", id, goStop, goFlags.outcome, goFlags.word, witStop, layout)
		}
		sources[id] = HostCallFlagSources{Refused: goFlags.step, Stop: goStop, Suspends: true, ABICode: goFlags.outcome || goFlags.code}
		if goFlags.word {
			returnsWord[id] = true
		}
	}
	for id := range wordRows {
		if _, ok := layouts[id]; !ok {
			return nil, nil, fmt.Errorf("%s returns_word row has no WIT layout", id)
		}
	}
	return sources, returnsWord, nil
}

// voidNoResultSlot names the void WIT calls whose Go callback passes a value to a numeric setter although the call returns nothing. The setter
// returns before writing or tracing when the callback has no result slot, so that value is not a stop. The list is closed on purpose: a second void
// call that sentinel-returns is a disagreement a person must read and add here with its reason, not one the classifier absorbs.
var voidNoResultSlot = map[string]bool{"wit:durable-delete-cron": true}

var (
	hostCallWITFunc       = regexp.MustCompile(`([a-z][a-z0-9-]*)\s*:\s*func\s*\([^)]*\)\s*(?:->\s*([^;]+))?;`)
	hostCallWITExportFunc = regexp.MustCompile(`\bexport\s+[a-z][a-z0-9-]*\s*:\s*func\s*\([^)]*\)\s*(?:->\s*[^;]+)?\s*;`)
	hostCallWITComment    = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`)
)

type hostCallSource struct {
	funcs         map[string]*ast.FuncDecl
	registrations map[string]string
	dispatch      map[string]*ast.FuncDecl
	// neverStopSpecs names the package-level stepSpec declarations a call can go through without becoming a stop site (see neverStopSpec).
	neverStopSpecs map[string]bool
}

func parseHostCallSource(sources map[string][]byte) (*hostCallSource, error) {
	src := &hostCallSource{
		funcs:         make(map[string]*ast.FuncDecl),
		registrations: make(map[string]string),
		dispatch:      make(map[string]*ast.FuncDecl),

		neverStopSpecs: make(map[string]bool),
	}
	fset := token.NewFileSet()
	for name, data := range sources {
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				key := d.Name.Name
				if d.Recv != nil {
					recv := hostCallExprName(d.Recv.List[0].Type)
					key = recv + "." + key
				}
				src.funcs[key] = d
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					v, ok := spec.(*ast.ValueSpec)
					if ok && len(v.Names) == 1 && len(v.Values) == 1 && neverStopSpec(v.Values[0]) {
						src.neverStopSpecs[v.Names[0].Name] = true
					}
					if !ok || len(v.Names) != 1 || v.Names[0].Name != "witTypeMap" {
						continue
					}
					ast.Inspect(v, func(n ast.Node) bool {
						kv, ok := n.(*ast.KeyValueExpr)
						if !ok {
							return true
						}
						k, keyOK := kv.Key.(*ast.BasicLit)
						cb, valueOK := kv.Value.(*ast.Ident)
						if keyOK && valueOK && strings.HasPrefix(cb.Name, "cb") {
							name, err := strconv.Unquote(k.Value)
							if err == nil {
								src.registrations[name] = cb.Name
							}
						}
						return true
					})
				}
			}
		}
	}
	wrapper := src.funcs["goComponentCallback"]
	if wrapper == nil {
		return nil, fmt.Errorf("Go sources have no goComponentCallback")
	}
	ast.Inspect(wrapper.Body, func(n ast.Node) bool {
		arm, ok := n.(*ast.CaseClause)
		if !ok || len(arm.List) != 1 {
			return true
		}
		cb := hostCallExprName(arm.List[0])
		if !strings.HasPrefix(cb, "cb") {
			return true
		}
		ast.Inspect(arm, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if ok {
				if target := src.funcs["wasmtimeBackend."+hostCallExprName(call.Fun)]; target != nil {
					src.dispatch[cb] = target
				}
			}
			return true
		})
		return false
	})
	return src, nil
}

// neverStopSpec says whether a `stepSpec{...}` literal is a spec the dispatcher can never answer with the stop sentinel: it is never refused
// (Refuse: neverRefuse), it names its own answer after a suspension (an AfterSuspend, because without one step answers callSuspendSentinel), and its
// declaration neither calls suspendingAwaitResult or awaitSuspendOrPark nor names callSuspendSentinel. It reads the same three tokens as
// canAnswerWithTheStop in stop_correspondence_guard_test.go, which is a _test.go file this non-test source cannot import; keep the two together.
// "Never refused" alone is not the rule: await_promise is never refused and is a stop site, because a suspending await answers with the sentinel
// (W4 of cleat#4152). The AfterSuspend requirement only narrows that predicate, so a spec this misses reads as a stop, the safe direction.
func neverStopSpec(expr ast.Expr) bool {
	lit, ok := expr.(*ast.CompositeLit)
	if !ok || hostCallExprName(lit.Type) != "stepSpec" {
		return false
	}
	neverRefused, afterSuspend := false, false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch hostCallExprName(kv.Key) {
		case "Refuse":
			neverRefused = hostCallExprName(kv.Value) == "neverRefuse"
		case "AfterSuspend":
			if id, nilLit := kv.Value.(*ast.Ident); !nilLit || id.Name != "nil" {
				afterSuspend = true
			}
		}
	}
	if !neverRefused || !afterSuspend {
		return false
	}
	canStop := false
	ast.Inspect(lit, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			canStop = canStop || x.Name == "callSuspendSentinel"
		case *ast.CallExpr:
			switch hostCallExprName(x.Fun) {
			case "suspendingAwaitResult", "awaitSuspendOrPark":
				canStop = true
			}
		}
		return !canStop
	})
	return !canStop
}

func hostCallExprName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.StarExpr:
		return hostCallExprName(x.X)
	}
	return ""
}

func (src *hostCallSource) callTarget(f *ast.FuncDecl, expr ast.Expr) *ast.FuncDecl {
	name := hostCallExprName(expr)
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return src.funcs[name]
	}
	if base, ok := sel.X.(*ast.SelectorExpr); ok && base.Sel.Name == "handler" {
		return src.funcs["execSession."+name]
	}
	if f.Recv != nil && len(f.Recv.List[0].Names) != 0 && hostCallExprName(sel.X) == f.Recv.List[0].Names[0].Name {
		return src.funcs[hostCallExprName(f.Recv.List[0].Type)+"."+name]
	}
	return nil
}

type hostCallGoFlags struct {
	outcome, word, step, code bool
}

func (src *hostCallSource) flags(f *ast.FuncDecl, visited map[*ast.FuncDecl]bool) (flags hostCallGoFlags) {
	if visited[f] {
		return flags
	}
	visited[f] = true
	ast.Inspect(f.Body, func(n ast.Node) bool {
		if _, literal := n.(*ast.FuncLit); literal {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch hostCallExprName(call.Fun) {
		case "setResultCallOutcome":
			flags.outcome = true
		case "setCode", "recordWordCode":
			// A code written on a callback that SUCCEEDED: the packed status word the string and variant callbacks
			// unpack and used to drop (cleat#5145). It is an abi_code source but never a stop source.
			flags.code = true
		case "setResultU64", "setResultS64":
			if len(call.Args) >= 3 {
				flags.word = flags.word || src.hasStopBit(f, call.Args[2], 0, make(map[hostCallReturn]bool))
			}
		case "step":
			flags.step = true
		default:
			if callee := src.callTarget(f, call.Fun); callee != nil {
				nested := src.flags(callee, visited)
				flags.outcome = flags.outcome || nested.outcome
				flags.word = flags.word || nested.word
				flags.step = flags.step || nested.step
				flags.code = flags.code || nested.code
			}
		}
		return true
	})
	return flags
}

type hostCallReturn struct {
	fn   *ast.FuncDecl
	slot int
}

// hasStopBit follows values written to a numeric result. A test of the bit
// or a sentinel returned only in a different tuple slot isn't a source.
func (src *hostCallSource) hasStopBit(f *ast.FuncDecl, expr ast.Expr, slot int, visiting map[hostCallReturn]bool) bool {
	switch x := expr.(type) {
	case *ast.Ident:
		if x.Name == "callSuspendSentinel" {
			return true
		}
		if x.Obj == nil {
			return false
		}
		for _, def := range hostCallDefinitions(f, x) {
			if src.hasStopBit(f, def.expr, def.slot, visiting) {
				return true
			}
		}
	case *ast.ParenExpr:
		return src.hasStopBit(f, x.X, slot, visiting)
	case *ast.BinaryExpr:
		if x.Op == token.OR {
			return src.hasStopBit(f, x.X, slot, visiting) || src.hasStopBit(f, x.Y, slot, visiting)
		}
	case *ast.CallExpr:
		switch hostCallExprName(x.Fun) {
		case "uint64", "int64", "int", "uint":
			if len(x.Args) == 1 {
				return src.hasStopBit(f, x.Args[0], 0, visiting)
			}
		}
		callee := src.callTarget(f, x.Fun)
		if callee == nil {
			return false
		}
		if callee == src.funcs["execSession.step"] && src.stepSpecNeverStops(x) {
			return false
		}
		key := hostCallReturn{callee, slot}
		if visiting[key] {
			return false
		}
		visiting[key] = true
		defer delete(visiting, key)
		found := false
		ast.Inspect(callee.Body, func(n ast.Node) bool {
			if _, nested := n.(*ast.FuncLit); nested {
				return false
			}
			if r, ok := n.(*ast.ReturnStmt); ok {
				if len(r.Results) == 1 {
					found = found || src.hasStopBit(callee, r.Results[0], slot, visiting)
				} else if slot < len(r.Results) {
					found = found || src.hasStopBit(callee, r.Results[slot], 0, visiting)
				}
			}
			return !found
		})
		return found
	}
	return false
}

// stepSpecNeverStops says whether a call to the dispatcher hands it a spec in neverStopSpecs: the third argument is `&name` of a recorded spec.
// Any other argument (a spec through a variable, a spec not recorded, a spec that can answer with the stop) leaves the dispatcher's own returns
// in play, so it reads as a stop.
func (src *hostCallSource) stepSpecNeverStops(call *ast.CallExpr) bool {
	if len(call.Args) < 3 {
		return false
	}
	// The only unary expression that yields a *stepSpec from a name is &name.
	addr, ok := call.Args[2].(*ast.UnaryExpr)
	if !ok {
		return false
	}
	id, ok := addr.X.(*ast.Ident)
	return ok && src.neverStopSpecs[id.Name]
}

type hostCallDefinition struct {
	expr ast.Expr
	slot int
}

// hostCallDefinitions tracks assignments made before the read. An assignment
// in the containing block kills earlier definitions. Assignments in branches
// that rejoin the containing block contribute possible values.
func hostCallDefinitions(f *ast.FuncDecl, id *ast.Ident) []hostCallDefinition {
	var defs []hostCallDefinition
	var visit func(ast.Stmt, bool)
	visit = func(stmt ast.Stmt, dominates bool) {
		if stmt == nil || stmt.Pos() >= id.Pos() {
			return
		}
		switch s := stmt.(type) {
		case *ast.BlockStmt:
			if s != nil {
				for _, child := range s.List {
					visit(child, dominates)
				}
			}
		case *ast.IfStmt:
			visit(s.Init, dominates && id.Pos() < s.End())
			if s.Body.Pos() < id.Pos() && id.Pos() < s.Body.End() {
				visit(s.Body, dominates)
			} else if s.Else != nil && s.Else.Pos() < id.Pos() && id.Pos() < s.Else.End() {
				visit(s.Else, dominates)
			} else if s.End() < id.Pos() {
				visit(s.Body, false)
				visit(s.Else, false)
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if v, ok := lhs.(*ast.Ident); ok && v.Obj == id.Obj && s.End() <= id.Pos() {
					if dominates {
						defs = defs[:0]
					}
					if len(s.Rhs) == 1 {
						defs = append(defs, hostCallDefinition{s.Rhs[0], i})
					} else if i < len(s.Rhs) {
						defs = append(defs, hostCallDefinition{s.Rhs[i], 0})
					}
				}
			}
		case *ast.DeclStmt:
			if decl, ok := s.Decl.(*ast.GenDecl); ok {
				for _, spec := range decl.Specs {
					v, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range v.Names {
						if name.Obj == id.Obj && len(v.Values) == 1 {
							defs = append(defs, hostCallDefinition{v.Values[0], i})
						} else if name.Obj == id.Obj && i < len(v.Values) {
							defs = append(defs, hostCallDefinition{v.Values[i], 0})
						}
					}
				}
			}
		}
	}
	visit(f.Body, true)
	return defs
}

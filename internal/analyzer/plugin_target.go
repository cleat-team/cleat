package analyzer

// cleat#4526. Which plugin does a call site name?
//
// The build used to learn only THAT a workflow makes plugin calls (plugin_call is linked), never which plugin,
// so the deploy-time dependency check had nothing to check. PluginCallSite reads one call expression and says
// either "this names plugin X" or "this calls a plugin whose name the build cannot read".

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"strconv"
	"sync"
)

// PluginSite is one plugin call found in a function body.
type PluginSite struct {
	// Name is the plugin's name when Resolved.
	Name     string
	Resolved bool
	// Call is the call as written up to its arguments, for example "h.PluginCall" or "f.Call".
	Call string
	// Expr is the expression the name could not be read from (unresolved sites only).
	Expr string
}

// pluginVarInit is the initialiser of one package-level variable.
type pluginVarInit struct {
	expr ast.Expr
	pkg  *Package
}

type pluginVarIndex struct {
	once sync.Once
	m    map[string]pluginVarInit
}

// maxPluginTargetDepth bounds the chain of variable and method hops PluginTarget follows.
const maxPluginTargetDepth = 8

// isPluginNameParam reports whether a parameter name marks the plugin's name.
func isPluginNameParam(name string) bool { return name == "pluginName" || name == "plugin" }

// PluginParamIndex returns the index of the parameter that carries a plugin's name, or -1.
func PluginParamIndex(sig *types.Signature) int {
	if sig == nil {
		return -1
	}
	for i := 0; i < sig.Params().Len(); i++ {
		if isPluginNameParam(sig.Params().At(i).Name()) {
			return i
		}
	}
	return -1
}

// selectionSignature returns the signature of the method (or func-typed field) a selection names.
func selectionSignature(sel *types.Selection) *types.Signature {
	if sel == nil {
		return nil
	}
	switch o := sel.Obj().(type) {
	case *types.Func:
		sig, _ := o.Type().(*types.Signature)
		return sig
	case *types.Var:
		sig, _ := o.Type().Underlying().(*types.Signature)
		return sig
	}
	return nil
}

// PluginCallSite reports whether call is a plugin call and, if so, what plugin it names. body is the function
// body the call sits in, used to resolve a local variable; it may be nil.
//
// Three shapes are read:
//  1. a method on cleat.HostCalls with a plugin/pluginName parameter (PluginCall, PluginCallStreaming,
//     WaitForEvent, ...), whose argument is reduced to a constant string;
//  2. a method of a cleat PluginCaller (a typed client's Call or WaitFor), whose receiver is reduced with
//     PluginTarget;
//  3. a package-level function of the SDK root package with a plugin/pluginName parameter
//     (cleat.PluginCallTyped), whose argument is reduced to a constant string.
func (r *AnalysisResult) PluginCallSite(pkg *Package, body ast.Node, call *ast.CallExpr) (PluginSite, bool) {
	if pkg == nil || pkg.Info == nil || call == nil {
		return PluginSite{}, false
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if s, ok := pkg.Info.Selections[sel]; ok {
			if HostCallsMethod(s) {
				sig := selectionSignature(s)
				idx := PluginParamIndex(sig)
				if idx < 0 {
					return PluginSite{}, false
				}
				return argSite(pkg, call, idx, types.ExprString(call.Fun)), true
			}
			if PluginCallerMethod(s) {
				// A method that returns another PluginCaller (WithWake, Bind) only builds one.
				if sig := selectionSignature(s); sig != nil && sig.Results().Len() == 1 && ImplementsPluginCaller(sig.Results().At(0).Type()) {
					return PluginSite{}, false
				}
				name, ok := r.PluginTarget(pkg, body, sel.X)
				if ok {
					return PluginSite{Name: name, Resolved: true, Call: types.ExprString(call.Fun)}, true
				}
				return PluginSite{Call: types.ExprString(call.Fun), Expr: "the plugin client " + types.ExprString(sel.X) + " is not a constant"}, true
			}
		}
	}
	// A package-level function of the SDK root package.
	fn := calleeFunc(pkg, call.Fun)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Name() != "cleat" || fn.Name() == "NewPluginFunc" {
		return PluginSite{}, false
	}
	sig, _ := fn.Type().(*types.Signature)
	if sig == nil || sig.Recv() != nil {
		return PluginSite{}, false
	}
	idx := PluginParamIndex(sig)
	if idx < 0 {
		return PluginSite{}, false
	}
	return argSite(pkg, call, idx, types.ExprString(unwrapIndex(call.Fun))), true
}

func argSite(pkg *Package, call *ast.CallExpr, idx int, callText string) PluginSite {
	if idx >= len(call.Args) {
		return PluginSite{Call: callText, Expr: "no plugin argument"}
	}
	if name, ok := constantString(pkg, call.Args[idx]); ok {
		return PluginSite{Name: name, Resolved: true, Call: callText}
	}
	return PluginSite{Call: callText, Expr: types.ExprString(call.Args[idx])}
}

// MethodValuePluginSite reports a selector that names a HostCalls plugin method (or a PluginCaller call
// method) without calling it: `pc := h.PluginCall`, or `h.PluginCall` passed as an argument. Which plugin it
// is later called with cannot be read, so the site is unresolved. isFun is true when the selector is the Fun of
// a call, which PluginCallSite reads instead.
func MethodValuePluginSite(pkg *Package, sel *ast.SelectorExpr) (PluginSite, bool) {
	if pkg == nil || pkg.Info == nil {
		return PluginSite{}, false
	}
	s, ok := pkg.Info.Selections[sel]
	if !ok {
		return PluginSite{}, false
	}
	switch {
	case HostCallsMethod(s):
		if PluginParamIndex(selectionSignature(s)) < 0 {
			return PluginSite{}, false
		}
	case PluginCallerMethod(s):
		if sig := selectionSignature(s); sig == nil || (sig.Results().Len() == 1 && ImplementsPluginCaller(sig.Results().At(0).Type())) {
			return PluginSite{}, false
		}
	default:
		return PluginSite{}, false
	}
	return PluginSite{Call: types.ExprString(sel), Expr: "method value"}, true
}

func unwrapIndex(e ast.Expr) ast.Expr {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		default:
			return e
		}
	}
}

// calleeFunc returns the *types.Func a call's Fun names when it is a plain or package-qualified function.
func calleeFunc(pkg *Package, fun ast.Expr) *types.Func {
	switch x := unwrapIndex(fun).(type) {
	case *ast.Ident:
		fn, _ := pkg.Info.Uses[x].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		if _, isSel := pkg.Info.Selections[x]; isSel {
			return nil
		}
		fn, _ := pkg.Info.Uses[x.Sel].(*types.Func)
		return fn
	}
	return nil
}

func constantString(pkg *Package, arg ast.Expr) (string, bool) {
	if pkg != nil && pkg.Info != nil {
		if tv, ok := pkg.Info.Types[arg]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value), true
		}
	}
	if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		if s, err := strconv.Unquote(lit.Value); err == nil {
			return s, true
		}
	}
	return "", false
}

// PluginTarget reduces the receiver of a PluginCaller method call to the plugin name it was built with.
// Recognised:
//   - cleat.NewPluginFunc[..](<const>, ...) called directly;
//   - a method of a cleat PluginCaller type that returns a PluginCaller (WithWake, Bind), recursing on its receiver;
//   - an identifier or selector naming a PACKAGE-LEVEL var of any loaded package with syntax: the workflow's own
//     package and the packages the build depends on;
//   - an identifier naming a LOCAL var of the function that is defined exactly once and never on the left of any
//     other assignment, inc/dec or address-of in that body.
//
// The search is bounded to a depth of 8. A function parameter, a struct field, a map/slice element, a
// reassigned local or a multi-value initialiser returns ok=false, and the caller records it as unresolved.
func (r *AnalysisResult) PluginTarget(pkg *Package, body ast.Node, x ast.Expr) (string, bool) {
	return r.pluginTarget(pkg, body, x, 0)
}

func (r *AnalysisResult) pluginTarget(pkg *Package, body ast.Node, x ast.Expr, depth int) (string, bool) {
	if depth > maxPluginTargetDepth || pkg == nil || pkg.Info == nil {
		return "", false
	}
	switch e := x.(type) {
	case *ast.ParenExpr:
		return r.pluginTarget(pkg, body, e.X, depth+1)
	case *ast.StarExpr:
		return r.pluginTarget(pkg, body, e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return r.pluginTarget(pkg, body, e.X, depth+1)
		}
	case *ast.CallExpr:
		if fn := calleeFunc(pkg, e.Fun); fn != nil && fn.Pkg() != nil && fn.Pkg().Name() == "cleat" && fn.Name() == "NewPluginFunc" {
			if len(e.Args) > 0 {
				return constantString(pkg, e.Args[0])
			}
			return "", false
		}
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if s, ok := pkg.Info.Selections[sel]; ok && PluginCallerMethod(s) {
				if sig := selectionSignature(s); sig != nil && sig.Results().Len() == 1 && ImplementsPluginCaller(sig.Results().At(0).Type()) {
					return r.pluginTarget(pkg, body, sel.X, depth+1)
				}
			}
		}
	case *ast.Ident:
		return r.pluginVar(pkg, body, pkg.Info.Uses[e], depth)
	case *ast.SelectorExpr:
		if _, isField := pkg.Info.Selections[e]; isField {
			return "", false
		}
		return r.pluginVar(pkg, body, pkg.Info.Uses[e.Sel], depth)
	}
	return "", false
}

func (r *AnalysisResult) pluginVar(pkg *Package, body ast.Node, obj types.Object, depth int) (string, bool) {
	v, ok := obj.(*types.Var)
	if !ok || v.IsField() || v.Pkg() == nil {
		return "", false
	}
	if v.Parent() == v.Pkg().Scope() {
		r.plugVars.once.Do(r.buildPluginVarIndex)
		init, ok := r.plugVars.m[v.Pkg().Path()+"."+v.Name()]
		if !ok {
			return "", false
		}
		return r.pluginTarget(init.pkg, nil, init.expr, depth+1)
	}
	if body == nil {
		return "", false
	}
	init := singleLocalInit(pkg, body, v)
	if init == nil {
		return "", false
	}
	return r.pluginTarget(pkg, body, init, depth+1)
}

// singleLocalInit returns the initialiser of local variable v when it is defined exactly once, from a single
// value, and is never reassigned, incremented or address-taken in body.
func singleLocalInit(pkg *Package, body ast.Node, v *types.Var) ast.Expr {
	defs := 0
	bad := false
	var init ast.Expr
	isV := func(e ast.Expr) (defined, used bool) {
		id, ok := e.(*ast.Ident)
		if !ok {
			return false, false
		}
		return pkg.Info.Defs[id] == types.Object(v), pkg.Info.Uses[id] == types.Object(v)
	}
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, l := range s.Lhs {
				def, use := isV(l)
				switch {
				case def:
					defs++
					if len(s.Lhs) == len(s.Rhs) {
						init = s.Rhs[i]
					} else {
						bad = true
					}
				case use:
					bad = true
				}
			}
		case *ast.ValueSpec:
			for i, id := range s.Names {
				if def, _ := isV(id); def {
					defs++
					if len(s.Values) == len(s.Names) {
						init = s.Values[i]
					} else {
						bad = true
					}
				}
			}
		case *ast.IncDecStmt:
			if _, use := isV(s.X); use {
				bad = true
			}
		case *ast.UnaryExpr:
			if s.Op == token.AND {
				if _, use := isV(s.X); use {
					bad = true
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{s.Key, s.Value} {
				if e == nil {
					continue
				}
				if def, use := isV(e); def || use {
					bad = true
				}
			}
		}
		return true
	})
	if bad || defs != 1 {
		return nil
	}
	return init
}

func (r *AnalysisResult) buildPluginVarIndex() {
	r.plugVars.m = map[string]pluginVarInit{}
	var pkgs []*Package
	pkgs = append(pkgs, r.TargetPkg)
	pkgs = append(pkgs, r.UserPkgs...)
	pkgs = append(pkgs, r.ImportedPkgs...)
	for _, pkg := range pkgs {
		if pkg == nil || pkg.Info == nil {
			continue
		}
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				gd, ok := decl.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, spec := range gd.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok || len(vs.Values) != len(vs.Names) {
						continue
					}
					for i, name := range vs.Names {
						r.plugVars.m[pkg.Path+"."+name.Name] = pluginVarInit{expr: vs.Values[i], pkg: pkg}
					}
				}
			}
		}
	}
}

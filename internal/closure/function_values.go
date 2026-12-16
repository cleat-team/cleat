package closure

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/cleat-team/cleat/internal/analyzer"
)

type functionDeclarations map[*types.Func]string

func indexFunctionDeclarations(result *analyzer.AnalysisResult) functionDeclarations {
	decls := make(functionDeclarations, len(result.Funcs))
	for name, fd := range result.Funcs {
		if fd.Ast != nil && fd.Pkg != nil && fd.Pkg.Info != nil {
			if fn, ok := fd.Pkg.Info.Defs[fd.Ast.Name].(*types.Func); ok {
				decls[fn.Origin()] = name
			}
		}
	}
	return decls
}

// callableSyntax unwraps declared generic functions but leaves indexing of
// function-valued containers intact.
func callableSyntax(info *types.Info, expr ast.Expr) ast.Expr {
	expr = ast.Unparen(expr)
	var base ast.Expr
	switch e := expr.(type) {
	case *ast.IndexExpr:
		base = e.X
	case *ast.IndexListExpr:
		base = e.X
	default:
		return expr
	}
	base = ast.Unparen(base)
	id := referenceIdent(base)
	if id != nil {
		_, instantiated := info.Instances[id]
		if _, fn := info.Uses[id].(*types.Func); instantiated && fn {
			return base
		}
	}
	return expr
}

func referenceIdent(expr ast.Expr) *ast.Ident {
	switch e := expr.(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}
	return nil
}

func declaredFunction(info *types.Info, expr ast.Expr) *types.Func {
	if id := referenceIdent(expr); id != nil {
		if fn, ok := info.Uses[id].(*types.Func); ok {
			return fn.Origin()
		}
	}
	return nil
}

func concreteFunction(info *types.Info, expr ast.Expr) *types.Func {
	fn := declaredFunction(info, expr)
	if fn == nil {
		return nil
	}
	if selector, ok := expr.(*ast.SelectorExpr); ok {
		if sel := info.Selections[selector]; sel != nil {
			if types.IsInterface(sel.Recv()) || types.IsInterface(fn.Type().(*types.Signature).Recv().Type()) {
				return nil
			}
		}
	}
	return fn
}

// scanFunctionReferences visits both direct calls and uses as values. Marking
// the callee identifier still leaves its receiver and arguments visible.
func scanFunctionReferences(root ast.Node, info *types.Info, visit func(*types.Func, *ast.CallExpr)) {
	callees := make(map[*ast.Ident]*ast.CallExpr)
	selected := make(map[*ast.Ident]bool)
	ast.Inspect(root, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			if id := referenceIdent(callableSyntax(info, e.Fun)); id != nil {
				callees[id] = e
			}
		case *ast.SelectorExpr:
			selected[e.Sel] = true
			if fn := concreteFunction(info, e); fn != nil {
				visit(fn, callees[e.Sel])
			}
		case *ast.Ident:
			if !selected[e] {
				if fn := declaredFunction(info, e); fn != nil {
					visit(fn, callees[e])
				}
			}
		}
		return true
	})
}

func validationEligible(fd *analyzer.FuncDecl, wasmCache map[string]bool) bool {
	return fd != nil && fd.Ast != nil && fd.Ast.Body != nil &&
		(fd.RecvType == nil || !analyzer.ImplementsPluginCaller(fd.RecvType)) &&
		isWASEligible(fd, wasmCache)
}

type functionProducer struct {
	expr ast.Expr
	info *types.Info
}

type variableProducers struct {
	owner  ast.Node
	opaque bool
	values []functionProducer
}

type functionValues struct {
	decls      functionDeclarations
	validated  map[string]bool
	autoThread map[string]bool
	variables  map[*types.Var]*variableProducers
	literals   map[*ast.FuncLit]*ast.FuncLit
}

func indexFunctionValues(result *analyzer.AnalysisResult, cr *Result, decls functionDeclarations, validated map[string]bool) *functionValues {
	values := &functionValues{
		decls: decls, validated: validated,
		autoThread: make(map[string]bool),
		variables:  make(map[*types.Var]*variableProducers),
		literals:   make(map[*ast.FuncLit]*ast.FuncLit),
	}
	packages := make(map[*analyzer.Package]bool)
	packages[result.TargetPkg] = true
	for _, pkg := range result.UserPkgs {
		packages[pkg] = true
	}
	coverage := make(map[*ast.FuncDecl]*analyzer.FuncDecl)
	for name, fd := range result.Funcs {
		packages[fd.Pkg] = true
		if validated[name] {
			coverage[fd.Ast] = fd
		}
	}
	// Mirror Transform's target-package predicate. It rewrites direct call
	// sites after adding a HostCalls parameter, so a function value is unsafe.
	if result.TargetPkg != nil && findGlobalHostCalls(result) != nil {
		for name, fd := range result.Funcs {
			if fd.Pkg == result.TargetPkg && fd.RecvType == nil && !hasHostCallsParam(fd) &&
				(cr.DurableLeaves[name] || cr.DurableClosure[name]) {
				values.autoThread[name] = true
			}
		}
	}
	for pkg := range packages {
		if pkg != nil && pkg.Info != nil {
			values.indexPackage(pkg, coverage)
		}
	}
	return values
}

func (values *functionValues) sources(v *types.Var) *variableProducers {
	if v == nil || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
		return nil
	}
	if _, ok := v.Type().Underlying().(*types.Signature); !ok {
		return nil
	}
	if values.variables[v] == nil {
		values.variables[v] = &variableProducers{}
	}
	return values.variables[v]
}

func (values *functionValues) indexPackage(pkg *analyzer.Package, coverage map[*ast.FuncDecl]*analyzer.FuncDecl) {
	info := pkg.Info
	type helperCalls struct {
		calls   []*ast.CallExpr
		escaped bool
	}
	helpers := make(map[*types.Func]*helperCalls)
	// A private function has enumerable callers only if every use in its
	// package is a direct call. Inspect initializers and unreachable code too.
	for _, file := range pkg.Files {
		scanFunctionReferences(file, info, func(fn *types.Func, call *ast.CallExpr) {
			if fn.Exported() || fn.Pkg() != pkg.Types || fn.Type().(*types.Signature).Recv() != nil {
				return
			}
			if helpers[fn] == nil {
				helpers[fn] = &helperCalls{}
			}
			if call == nil {
				helpers[fn].escaped = true
			} else {
				helpers[fn].calls = append(helpers[fn].calls, call)
			}
		})
	}
	for _, file := range pkg.Files {
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok {
				fn, _ := info.Defs[fd.Name].(*types.Func)
				if fn != nil {
					if helper := helpers[fn.Origin()]; helper != nil && !helper.escaped {
						for _, call := range helper.calls {
							values.addArguments(info, fd, fn.Type().(*types.Signature), call)
						}
					}
				}
			}
		}
		values.scanProducers(file, info, coverage)
	}
}

func (values *functionValues) addArguments(info *types.Info, fd *ast.FuncDecl, sig *types.Signature, call *ast.CallExpr) {
	params := sig.Params()
	// A tuple expansion has one argument expression for multiple slots.
	n := params.Len()
	if sig.Variadic() {
		n--
	}
	for i := 0; i < n; i++ {
		src := values.sources(params.At(i))
		if src == nil {
			continue
		}
		src.owner = fd
		if i >= len(call.Args) || (len(call.Args) == 1 && isTuple(info.TypeOf(call.Args[0]))) {
			src.opaque = true
		} else {
			src.values = append(src.values, functionProducer{call.Args[i], info})
		}
	}
}

func isTuple(t types.Type) bool {
	_, ok := t.(*types.Tuple)
	return ok
}

func (values *functionValues) scanProducers(file *ast.File, info *types.Info, coverage map[*ast.FuncDecl]*analyzer.FuncDecl) {
	type context struct {
		owner   ast.Node
		covered bool
		bodies  map[*ast.FuncLit]bool
		exempt  *ast.FuncLit
	}
	stack := []context{{}}
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		ctx := stack[len(stack)-1]
		switch n := node.(type) {
		case *ast.FuncDecl:
			ctx.owner = n
			if fd := coverage[n]; fd != nil {
				ctx.covered, ctx.bodies = true, sideEffectFuncLits(fd)
			}
		case *ast.FuncLit:
			ctx.owner = n
			if ctx.bodies[n] {
				ctx.exempt = n
			}
			if ctx.covered {
				values.literals[n] = ctx.exempt
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				values.addStore(info, ctx.owner, id, n.Values, len(n.Names), i, len(n.Values) == 0)
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				values.addStore(info, ctx.owner, lhs, n.Rhs, len(n.Lhs), i, false)
			}
		case *ast.RangeStmt:
			values.addStore(info, ctx.owner, n.Key, nil, 1, 0, false)
			values.addStore(info, ctx.owner, n.Value, nil, 1, 0, false)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				values.addStore(info, ctx.owner, n.X, nil, 1, 0, false)
			}
		}
		stack = append(stack, ctx)
		return true
	})
}

func (values *functionValues) addStore(info *types.Info, owner ast.Node, lhs ast.Expr, rhs []ast.Expr, count, i int, zero bool) {
	id, ok := ast.Unparen(lhs).(*ast.Ident)
	if !ok {
		return
	}
	v, defined := info.Defs[id].(*types.Var)
	if !defined {
		v, _ = info.Uses[id].(*types.Var)
	}
	src := values.sources(v)
	if src == nil {
		return
	}
	if defined {
		src.owner = owner
	}
	if owner == nil || owner != src.owner || (!zero && len(rhs) != count) {
		src.opaque = true
	} else if !zero {
		src.values = append(src.values, functionProducer{rhs[i], info})
	}
}

// rejection follows every possible producer. Reverse edges distinguish a
// recursive forwarding chain with a known origin from an originless cycle.
func (values *functionValues) rejection(initial functionProducer, owner ast.Node) string {
	const unknown = "function-value calls cannot be statically resolved; an origin is external or cannot be verified"
	const threaded = "function-value calls cannot use a target whose signature changes through automatic HostCalls threading"
	type pending struct {
		producer functionProducer
		from     *types.Var
	}
	queue := []pending{{producer: initial}}
	dependents := make(map[*types.Var][]*types.Var)
	seen := make(map[*types.Var]bool)
	var origins []*types.Var
	reason := ""
	for len(queue) > 0 {
		item := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		p := item.producer
		expr := callableSyntax(p.info, p.expr)
		if id, ok := expr.(*ast.Ident); ok {
			if v, ok := p.info.Uses[id].(*types.Var); ok {
				src := values.variables[v]
				if src == nil || src.opaque || len(src.values) == 0 {
					return unknown
				}
				dependents[v] = append(dependents[v], item.from)
				if !seen[v] {
					seen[v] = true
					for _, source := range src.values {
						queue = append(queue, pending{source, v})
					}
				}
				continue
			}
		}
		if lit, ok := expr.(*ast.FuncLit); ok {
			exempt, covered := values.literals[lit]
			// Only the SideEffect callback itself establishes that the call
			// executes while its exemption applies. A nested closure could escape.
			if !covered || (exempt != nil && exempt != owner) {
				return unknown
			}
		} else {
			name := values.decls[concreteFunction(p.info, expr)]
			if !values.validated[name] {
				return unknown
			}
			if values.autoThread[name] {
				reason = threaded
			}
		}
		origins = append(origins, item.from)
	}
	for len(origins) > 0 {
		v := origins[len(origins)-1]
		origins = origins[:len(origins)-1]
		if seen[v] {
			delete(seen, v)
			origins = append(origins, dependents[v]...)
		}
	}
	if len(seen) > 0 {
		return unknown
	}
	return reason
}

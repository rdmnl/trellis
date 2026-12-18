package checks

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
)

// contractIface reports whether t is an interface type declared in a
// module's contract, and that module's index.
func contractIface(r *Repo, asg map[string]assignment, t types.Type) (int, *types.Named, bool) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil || !types.IsInterface(n) {
		return -1, nil, false
	}
	lp := r.Local(n.Obj().Pkg().Path())
	if lp == nil {
		return -1, nil, false
	}
	a, ok := asg[lp.Rel]
	if !ok || a.layer != layerContract {
		return -1, nil, false
	}
	return a.module, n, true
}

func typeName(r *Repo, n *types.Named) string {
	return r.Rel(n.Obj().Pkg().Path()) + "." + n.Obj().Name()
}

// checkFlow is rule 3 (value flow)'s first part and rule 3 (who makes values): outside module M, a value of M's
// contract interface is never converted to another type, and nothing is
// converted to M's contract interface.
func checkFlow(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if _, ok := asg[p.Rel]; !ok {
			continue
		}
		pmod := moduleOf(t, p.Rel)
		for _, f := range p.NonTestFiles() {
			sites(f, func(s site) {
				if !s.conversion() {
					return
				}
				pos := r.Pos(s.expr.Pos())
				srcMod, srcN, srcOK := contractIface(r, asg, s.src)
				tgtMod, tgtN, tgtOK := contractIface(r, asg, s.target)
				forwardedAsItself := tgtOK && tgtMod == srcMod && !s.assertion()
				if srcOK && srcMod != pmod && !forwardedAsItself {
					vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: pos,
						Msg: fmt.Sprintf("a value of %s, an interface of module %s's contract, is %s %s %s",
							typeName(r, srcN), t.Modules[srcMod].Dir, s.how, toOrAs(s.how), typeString(s.target)),
						Fix: "outside its module, a contract interface is only forwarded as itself: hand it to the adapter that calls it, never convert, wrap or assert it"})
				}
				fromSameModule := srcOK && srcMod == tgtMod
				if tgtOK && tgtMod != pmod && !fromSameModule {
					vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: pos,
						Msg: fmt.Sprintf("a value of %s is %s %s %s, an interface of module %s's contract; only that module makes its values",
							typeString(s.src), s.how, toOrAs(s.how), typeName(r, tgtN), t.Modules[tgtMod].Dir),
						Fix: "do not implement another module's contract interface; to tell other modules something, publish an event on the platform event bus"})
				}
			})
		}
	}
	return vs
}

func toOrAs(how string) string {
	switch how {
	case "converted", "type-asserted", "type-switched":
		return "to"
	}
	return "as"
}

// checkAssemblyFlow is rule 3 (value flow)'s second part: in module A's assembly, a value of
// another module's contract interface only reaches A's adapters.
func checkAssemblyFlow(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	for mi, m := range t.Modules {
		asm := r.Pkgs[m.Dir+"/assembly"]
		if asm == nil || asm.TestCode {
			continue
		}
		for _, f := range asm.NonTestFiles() {
			vs = append(vs, assemblyFileFlow(r, t, asg, mi, asm, f)...)
		}
	}
	return vs
}

func assemblyFileFlow(r *Repo, t Tables, asg map[string]assignment, mod int, asm *Package, f *File) []Violation {
	var vs []Violation
	info := f.Info
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(f.AST, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if len(stack) > 0 {
			parents[n] = stack[len(stack)-1]
		}
		stack = append(stack, n)
		return true
	})

	// inAdapter reports whether obj is declared in one of module mod's
	// adapter packages; inAssembly, in its assembly package.
	inAdapter := func(obj types.Object) bool {
		if obj == nil || obj.Pkg() == nil {
			return false
		}
		lp := r.Local(obj.Pkg().Path())
		if lp == nil {
			return false
		}
		a, ok := asg[lp.Rel]
		return ok && a.layer == layerAdapter && a.module == mod
	}
	inAssembly := func(obj types.Object) bool {
		return obj != nil && obj.Pkg() == asm.Types
	}
	// callee is the function or method a call calls, or nil.
	callee := func(call *ast.CallExpr) types.Object {
		switch fn := unparen(call.Fun).(type) {
		case *ast.Ident:
			return info.Uses[fn]
		case *ast.SelectorExpr:
			return info.Uses[fn.Sel]
		case *ast.IndexExpr: // explicit instantiation
			if id, ok := fn.X.(*ast.Ident); ok {
				return info.Uses[id]
			}
			if sel, ok := fn.X.(*ast.SelectorExpr); ok {
				return info.Uses[sel.Sel]
			}
		}
		return nil
	}
	isArg := func(call *ast.CallExpr, e ast.Node) bool {
		for _, a := range call.Args {
			if a == e {
				return true
			}
		}
		return false
	}
	// up climbs from n through parentheses.
	up := func(n ast.Node) (ast.Node, ast.Node) {
		for {
			p := parents[n]
			if _, ok := p.(*ast.ParenExpr); ok {
				n = p
				continue
			}
			return n, p
		}
	}
	isLocalVar := func(e ast.Expr) bool {
		id, ok := unparen(e).(*ast.Ident)
		if !ok {
			return false
		}
		v, ok := info.ObjectOf(id).(*types.Var)
		return ok && !v.IsField() && v.Parent() != nil && v.Parent() != v.Pkg().Scope()
	}
	// litAllowed: a composite literal holding the value is of a type
	// declared in an adapter, or is itself an argument of an adapter call.
	litAllowed := func(lit *ast.CompositeLit) bool {
		lt := info.TypeOf(lit)
		if p, ok := lt.(*types.Pointer); ok {
			lt = p.Elem()
		}
		if n, ok := types.Unalias(lt).(*types.Named); ok && inAdapter(n.Obj()) {
			return true
		}
		node, parent := up(lit)
		if u, ok := parent.(*ast.UnaryExpr); ok && u.Op == token.AND {
			node, parent = up(u)
		}
		if call, ok := parent.(*ast.CallExpr); ok && isArg(call, node) {
			return inAdapter(callee(call))
		}
		return false
	}

	ast.Inspect(f.AST, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		if _, ok := e.(*ast.ParenExpr); ok {
			return true
		}
		tv, ok := info.Types[e]
		if !ok || !tv.IsValue() {
			return true
		}
		other, iface, ok := contractIface(r, asg, tv.Type)
		if !ok || other == mod {
			return true
		}
		node, parent := up(e)
		if sel, ok := parent.(*ast.SelectorExpr); ok && sel.Sel == node {
			return true // the field name of x.F: the selector is the expression
		}
		if kv, ok := parent.(*ast.KeyValueExpr); ok && kv.Key == node {
			return true // a field name in a struct literal
		}
		allowed := false
		switch p := parent.(type) {
		case *ast.CallExpr:
			if isArg(p, node) {
				c := callee(p)
				allowed = info.Types[p.Fun].IsValue() && (inAdapter(c) || inAssembly(c))
			}
		case *ast.KeyValueExpr:
			if p.Value == node {
				if lit, ok := parents[p].(*ast.CompositeLit); ok {
					allowed = litAllowed(lit)
				}
			}
		case *ast.CompositeLit:
			allowed = litAllowed(p)
		case *ast.BinaryExpr:
			if p.Op == token.EQL || p.Op == token.NEQ {
				otherSide := p.X
				if p.X == node {
					otherSide = p.Y
				}
				allowed = info.Types[otherSide].IsNil()
			}
		case *ast.AssignStmt:
			for i, l := range p.Lhs {
				if l == node {
					allowed = true // being assigned to, not used
				}
				if i < len(p.Rhs) && p.Rhs[i] == node {
					allowed = isLocalVar(l)
				}
			}
		case *ast.ValueSpec:
			for i, v := range p.Values {
				if v == node && i < len(p.Names) {
					allowed = isLocalVar(p.Names[i])
				}
			}
		}
		if !allowed {
			vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: asm.Rel, Pos: r.Pos(e.Pos()),
				Msg: fmt.Sprintf("the assembly of module %s uses a value of %s, module %s's contract interface, other than by handing it to one of its adapters",
					t.Modules[mod].Dir, typeName(r, iface), t.Modules[other].Dir),
				Fix: "pass the other module's interface only to the adapter that calls it (as an argument, or a field of the adapter's type)"})
		}
		return true
	})
	return vs
}

package checks

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"

	"github.com/rdmnl/trellis/archtest/engine"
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
			vs = append(vs, instanceFlow(r, t, asg, p, pmod, f)...)
		}
	}
	return vs
}

// instanceFlow is rule 3 (value flow) for generics: outside module M, an
// interface type declared in M's contract is never a type argument of a
// generic function or type declared in the Go module outside M. The
// generic's body sees its values as a type parameter, another type, and can
// call M's methods through its own constraint, where rule 3's references do
// not reach. Outside generics (slices, sync/atomic) are left alone: they
// cannot be one of the repository's ports.
func instanceFlow(r *Repo, t Tables, asg map[string]assignment, p *Package, pmod int, f *File) []Violation {
	var vs []Violation
	ast.Inspect(f.AST, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		inst, ok := f.Info.Instances[id]
		if !ok {
			return true
		}
		generic := f.Info.Uses[id]
		if generic == nil || generic.Pkg() == nil {
			return true
		}
		var tparams *types.TypeParamList
		switch g := generic.Type().(type) {
		case *types.Signature:
			tparams = g.TypeParams()
		case *types.Named:
			tparams = g.TypeParams()
		}
		for i := 0; i < inst.TypeArgs.Len(); i++ {
			mod, n, ok := contractIface(r, asg, inst.TypeArgs.At(i))
			if !ok || mod == pmod {
				continue
			}
			lp := r.Local(generic.Pkg().Path())
			if lp == nil || engine.Under(lp.Rel, t.Modules[mod].Dir) {
				continue // an outside generic, or module M's own
			}
			param := "a type parameter"
			if tparams != nil && i < tparams.Len() {
				param = "its type parameter " + tparams.At(i).Obj().Name()
			}
			vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: r.Pos(id.Pos()),
				Msg: fmt.Sprintf("%s, an interface of module %s's contract, instantiates %s of %s, which sees its values as another type",
					typeName(r, n), t.Modules[mod].Dir, param, r.Rel(generic.Pkg().Path())+"."+generic.Name()),
				Fix: "outside its module, a contract interface is only forwarded as itself: hand it to the adapter that calls it, never pass it to a generic as a type argument"})
		}
		return true
	})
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
	vars := localVars(f)
	// calls reports whether call calls a function or method that in accepts,
	// by its name or through a local variable that holds nothing else but,
	// when literals is set, function literals: they are assembly code.
	calls := func(call *ast.CallExpr, literals bool, in func(types.Object) bool) bool {
		if _, ok := unparen(call.Fun).(*ast.FuncLit); ok {
			return false
		}
		return vars.holdsOnly(call.Fun, literals, in)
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
			return calls(call, false, inAdapter)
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
				allowed = info.Types[p.Fun].IsValue() && calls(p, true, func(fn types.Object) bool {
					return inAdapter(fn) || inAssembly(fn)
				})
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

// locals are what a file's local variables are set to, as far as its
// assignments show it.
type locals struct {
	info *types.Info
	// declared are the variables := or var declares: any other, such as a
	// parameter, starts with a value nothing here shows.
	declared map[*types.Var]bool
	// values are the values each variable is given.
	values map[*types.Var][]ast.Expr
	// unseen are the variables also set in a way values does not show: from
	// a call's several results, by a range, through a pointer.
	unseen map[*types.Var]bool
}

func localVars(f *File) locals {
	ls := locals{info: f.Info, declared: map[*types.Var]bool{}, values: map[*types.Var][]ast.Expr{}, unseen: map[*types.Var]bool{}}
	local := func(e ast.Expr) *types.Var {
		id, ok := unparen(e).(*ast.Ident)
		if !ok {
			return nil
		}
		v, _ := f.Info.ObjectOf(id).(*types.Var)
		return v
	}
	set := func(v *types.Var, i, n int, values []ast.Expr) {
		switch {
		case v == nil:
		case len(values) == n:
			ls.values[v] = append(ls.values[v], values[i])
		case len(values) > 0:
			ls.unseen[v] = true
		}
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				v := local(l)
				if id, ok := l.(*ast.Ident); ok && f.Info.Defs[id] != nil {
					ls.declared[v] = true
				}
				set(v, i, len(n.Lhs), n.Rhs)
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				v := local(id)
				if v != nil && pkgVar(v) == nil {
					ls.declared[v] = true
				}
				set(v, i, len(n.Names), n.Values)
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				if v := local(e); v != nil {
					ls.unseen[v] = true
				}
			}
		case *ast.UnaryExpr:
			if v := local(n.X); n.Op == token.AND && v != nil {
				ls.unseen[v] = true
			}
		case *ast.SelectorExpr: // a method on *T takes the variable's address
			sel := f.Info.Selections[n]
			if v := local(n.X); v != nil && sel != nil && sel.Kind() == types.MethodVal {
				if recv := sel.Obj().(*types.Func).Signature().Recv(); recv != nil {
					if _, ptr := types.Unalias(recv.Type()).(*types.Pointer); ptr {
						ls.unseen[v] = true
					}
				}
			}
		}
		return true
	})
	return ls
}

// holdsOnly reports whether the func value e is a function or method in
// accepts, a function literal when literals is set, or a local variable
// only ever set to such values and nil.
func (ls locals) holdsOnly(e ast.Expr, literals bool, in func(types.Object) bool) bool {
	seen := map[*types.Var]bool{}
	var holds func(e ast.Expr) bool
	holds = func(e ast.Expr) bool {
		var id *ast.Ident
		e = unparen(e)
		switch x := e.(type) { // explicit instantiation
		case *ast.IndexExpr:
			if !ls.info.Types[x.Index].IsType() {
				return false // an element, which values does not follow
			}
			e = unparen(x.X)
		case *ast.IndexListExpr:
			e = unparen(x.X)
		}
		switch x := e.(type) {
		case *ast.FuncLit:
			return literals
		case *ast.CallExpr: // a conversion to a named func type
			return ls.info.Types[x.Fun].IsType() && len(x.Args) == 1 && holds(x.Args[0])
		case *ast.Ident:
			id = x
		case *ast.SelectorExpr:
			id = x.Sel
		default:
			return false
		}
		switch obj := ls.info.Uses[id].(type) {
		case *types.Nil:
			return true
		case *types.Func:
			return in(obj)
		case *types.Var:
			if !ls.declared[obj] || ls.unseen[obj] {
				return false
			}
			if seen[obj] {
				return true
			}
			seen[obj] = true
			for _, v := range ls.values[obj] {
				if !holds(v) {
					return false
				}
			}
			return true
		}
		return false
	}
	return holds(e)
}

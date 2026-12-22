package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"sort"
)

// checkAssemblies is rule 2 (receives) and rule 2 (gives): what every module's assembly receives
// holds no behaviour but contract and shared platform interfaces; what it
// gives mentions no platform type; no function of an assembly becomes a
// platform type; and only platform or outside types implement a platform
// interface an assembly receives.
func checkAssemblies(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	received := map[*types.TypeName]*types.Named{} // platform interfaces some assembly receives
	for _, m := range t.Modules {
		asm := r.Pkgs[m.Dir+"/assembly"]
		if asm == nil || asm.TestCode || asm.Types == nil {
			continue
		}
		vs = append(vs, assemblyReceives(r, asg, asm, received)...)
		vs = append(vs, assemblyGives(r, asg, asm)...)
	}
	vs = append(vs, assemblyFuncsToPlatform(r, asg)...)
	vs = append(vs, platformImplementers(r, asg, received)...)
	return vs
}

// isPlatform reports whether a type name is declared in a platform package;
// shared, when that package is not under a module's internal/.
func isPlatform(r *Repo, asg map[string]assignment, obj *types.TypeName) (platform, shared bool) {
	if obj == nil || obj.Pkg() == nil {
		return false, false
	}
	lp := r.Local(obj.Pkg().Path())
	if lp == nil {
		return false, false
	}
	a, ok := asg[lp.Rel]
	if !ok || a.layer != layerPlatform {
		return false, false
	}
	return true, a.module < 0
}

// assemblyReceives is rule 2 (receives).
func assemblyReceives(r *Repo, asg map[string]assignment, asm *Package, received map[*types.TypeName]*types.Named) []Violation {
	var vs []Violation
	report := func(where, pos string, typ types.Type) {
		if why := holdsBehaviour(r, asg, typ, received); why != "" {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pos,
				Msg: fmt.Sprintf("%s receives behaviour: %s", where, why),
				Fix: "an assembly receives behaviour only as a contract interface or a shared platform interface; wrap anything else (a handler, a provider, a func) in a platform type"})
		}
	}
	params := func(where, pos string, sig *types.Signature) {
		for i := 0; i < sig.Params().Len(); i++ {
			p := sig.Params().At(i)
			report(fmt.Sprintf("%s, parameter %d (%s)", where, i+1, p.Name()), pos, p.Type())
		}
	}
	scope := asm.Types.Scope()
	for _, name := range scope.Names() {
		switch o := scope.Lookup(name).(type) {
		case *types.Func:
			if o.Exported() {
				params("function "+name, r.Pos(o.Pos()), o.Type().(*types.Signature))
			}
		case *types.TypeName:
			n, ok := o.Type().(*types.Named)
			if !ok || o.IsAlias() {
				continue
			}
			for i := 0; i < n.NumMethods(); i++ {
				if m := n.Method(i); m.Exported() {
					params("method "+name+"."+m.Name(), r.Pos(m.Pos()), m.Type().(*types.Signature))
				}
			}
			if st, ok := n.Underlying().(*types.Struct); ok {
				for i := 0; i < st.NumFields(); i++ {
					if fld := st.Field(i); fld.Exported() {
						report("field "+name+"."+fld.Name(), r.Pos(fld.Pos()), fld.Type())
					}
				}
			}
		}
	}
	return vs
}

// holdsBehaviour is rule 2 (receives)'s walk. It returns "" when t holds no behaviour, or
// why it does. Shared platform interfaces it meets are recorded in received.
func holdsBehaviour(r *Repo, asg map[string]assignment, t types.Type, received map[*types.TypeName]*types.Named) string {
	return walkBehaviour(r, asg, t, nil, typeString(t), received)
}

func walkBehaviour(r *Repo, asg map[string]assignment, t types.Type, path []types.Type, where string, received map[*types.TypeName]*types.Named) string {
	t = types.Unalias(t)
	if _, ok := t.(*types.TypeParam); ok {
		return where + " is a type parameter"
	}
	if types.Identical(t, errorType) || isContext(t) {
		return ""
	}
	for _, p := range path {
		if types.Identical(p, t) {
			return ""
		}
	}
	path = append(path, t)
	walk := func(u types.Type, w string) string { return walkBehaviour(r, asg, u, path, w, received) }

	if n, ok := t.(*types.Named); ok {
		if types.IsInterface(n) {
			if _, _, ok := contractIface(r, asg, n); ok {
				return ""
			}
			if platform, shared := isPlatform(r, asg, n.Obj()); platform && shared {
				received[n.Origin().Obj()] = n
				return ""
			}
			return where + " is an interface"
		}
		if st, ok := n.Underlying().(*types.Struct); ok {
			if r.Local(pkgPath(n.Obj())) == nil {
				return "" // the fields of an outside struct are never looked at
			}
			for i := 0; i < st.NumFields(); i++ {
				if f := st.Field(i); f.Exported() {
					if why := walk(f.Type(), where+"."+f.Name()); why != "" {
						return why
					}
				}
			}
			return ""
		}
		return walk(n.Underlying(), where)
	}
	switch u := t.(type) {
	case *types.Signature:
		return where + " is a func"
	case *types.Chan:
		return where + " is a chan"
	case *types.Interface:
		return where + " is an interface"
	case *types.Pointer:
		return walk(u.Elem(), where)
	case *types.Slice:
		return walk(u.Elem(), where+"[]")
	case *types.Array:
		return walk(u.Elem(), where+"[]")
	case *types.Map:
		if why := walk(u.Key(), where+" key"); why != "" {
			return why
		}
		return walk(u.Elem(), where+" value")
	case *types.Struct:
		for i := 0; i < u.NumFields(); i++ {
			if why := walk(u.Field(i).Type(), where+"."+u.Field(i).Name()); why != "" {
				return why
			}
		}
	}
	return ""
}

func pkgPath(o types.Object) string {
	if o.Pkg() == nil {
		return ""
	}
	return o.Pkg().Path()
}

// assemblyGives is rule 2 (gives)'s first part: the results of an assembly's exported
// functions and methods, and the exported fields of its own struct types they
// mention, mention no platform type.
func assemblyGives(r *Repo, asg map[string]assignment, asm *Package) []Violation {
	var vs []Violation
	queued := map[*types.TypeName]bool{}
	var queue []*types.Named
	reported := map[string]bool{}
	check := func(where, pos string, t types.Type) {
		mentions(t, func(n *types.Named) {
			obj := n.Obj()
			if obj.Pkg() == asm.Types {
				if _, ok := n.Underlying().(*types.Struct); ok && !queued[n.Origin().Obj()] {
					queued[n.Origin().Obj()] = true
					queue = append(queue, n.Origin())
				}
				return
			}
			if platform, _ := isPlatform(r, asg, obj); platform && !reported[where+obj.Name()] {
				reported[where+obj.Name()] = true
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pos,
					Msg: fmt.Sprintf("%s gives %s, a platform type", where, r.Rel(obj.Pkg().Path())+"."+obj.Name()),
					Fix: "an assembly gives its module as contract interfaces and its own types; the root wraps what platform needs (a lifecycle func, a handler) itself"})
			}
		})
	}
	scope := asm.Types.Scope()
	for _, name := range scope.Names() {
		switch o := scope.Lookup(name).(type) {
		case *types.Func:
			if o.Exported() {
				check("function "+name, r.Pos(o.Pos()), o.Type().(*types.Signature).Results())
			}
		case *types.TypeName:
			n, ok := o.Type().(*types.Named)
			if !ok || o.IsAlias() {
				continue
			}
			for i := 0; i < n.NumMethods(); i++ {
				if m := n.Method(i); m.Exported() {
					check("method "+name+"."+m.Name(), r.Pos(m.Pos()), m.Type().(*types.Signature).Results())
				}
			}
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		st := n.Underlying().(*types.Struct)
		for i := 0; i < st.NumFields(); i++ {
			// An embedded field's own exported fields and methods are n's too.
			if f := st.Field(i); f.Exported() || f.Embedded() {
				check("field "+n.Obj().Name()+"."+f.Name(), r.Pos(f.Pos()), f.Type())
			}
		}
	}
	return vs
}

// assemblyFuncsToPlatform is rule 2 (gives)'s second part: a function or method value
// whose function is declared in an assembly package is never converted to a
// platform type.
func assemblyFuncsToPlatform(r *Repo, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if _, ok := asg[p.Rel]; !ok {
			continue
		}
		for _, f := range p.NonTestFiles() {
			sites(f, func(s site) {
				if !s.conversion() || s.assertion() {
					return
				}
				if !types.Identical(s.src, f.Info.TypeOf(s.expr)) {
					return // a range over the function: its elements are converted
				}
				var fn types.Object
				switch e := unparen(s.expr).(type) {
				case *ast.Ident:
					fn = f.Info.Uses[e]
				case *ast.SelectorExpr:
					fn = f.Info.Uses[e.Sel]
				}
				fun, ok := fn.(*types.Func)
				if !ok || fun.Pkg() == nil {
					return
				}
				lp := r.Local(fun.Pkg().Path())
				if lp == nil {
					return
				}
				if a, ok := asg[lp.Rel]; !ok || a.layer != layerAssembly {
					return
				}
				n, ok := types.Unalias(s.target).(*types.Named)
				if !ok {
					return
				}
				if platform, _ := isPlatform(r, asg, n.Obj()); platform {
					vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: r.Pos(s.expr.Pos()),
						Msg: fmt.Sprintf("%s of the assembly %s is %s %s %s, a platform type", fun.Name(), lp.Rel, s.how, toOrAs(s.how), typeName(r, n)),
						Fix: "hand an assembly's method to platform as a plain func type (func(context.Context) error), so platform declares no type a module's behaviour becomes"})
				}
			})
		}
	}
	return vs
}

// platformImplementers is rule 2 (gives)'s third part: every type that implements a
// platform interface some assembly receives is declared in platform or
// outside the Go module.
func platformImplementers(r *Repo, asg map[string]assignment, received map[*types.TypeName]*types.Named) []Violation {
	if len(received) == 0 {
		return nil
	}
	ifaces := make([]*types.Named, 0, len(received))
	for _, n := range received {
		ifaces = append(ifaces, n)
	}
	sort.Slice(ifaces, func(i, j int) bool { return typeName(r, ifaces[i]) < typeName(r, ifaces[j]) })
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if p.TestCode || p.Types == nil {
			continue
		}
		if a, ok := asg[p.Rel]; ok && a.layer == layerPlatform {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			n, ok := tn.Type().(*types.Named)
			if !ok || types.IsInterface(n) || n.TypeParams().Len() > 0 {
				continue
			}
			for _, iface := range ifaces {
				it := iface.Underlying().(*types.Interface)
				if types.Implements(n, it) || types.Implements(types.NewPointer(n), it) {
					vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: r.Pos(tn.Pos()),
						Msg: fmt.Sprintf("type %s implements %s, a platform interface an assembly receives; only platform or outside types may", name, typeName(r, iface)),
						Fix: "a module's behaviour reaches other modules only through contracts and events; move the implementation into platform, or offer it through a contract"})
				}
			}
		}
	}
	return vs
}

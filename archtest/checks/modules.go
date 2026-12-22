package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
)

// checkModules is rule 2: where packages live, the required contract and
// assembly packages, and what an assembly's exported API may mention.
func checkModules(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	if len(t.Modules) == 0 {
		vs = append(vs, Violation{Rule: "2", Check: "modules",
			Msg: "a service lists at least one module in the Modules table",
			Fix: "add a Modules entry for each module directory"})
	}
	for _, p := range r.SortedPkgs() {
		if p.TestCode {
			continue
		}
		a, ok := asg[p.Rel]
		pos := pkgPos(r, p)
		mod := moduleOf(t, p.Rel)
		if mod >= 0 {
			dir := t.Modules[mod].Dir
			if p.Rel != dir && p.Rel != dir+"/assembly" && !strings.HasPrefix(p.Rel, dir+"/internal/") {
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("package inside module %s is neither its contract (%s), its assembly (%s/assembly), nor under %s/internal/", dir, dir, dir, dir),
					Fix: fmt.Sprintf("move it under %s/internal/", dir)})
			}
		}
		if !ok {
			continue
		}
		switch a.layer {
		case layerDomain, layerApp, layerAdapter:
			if mod < 0 {
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("%s package is inside no module's directory", a.layer),
					Fix: "move it under <module>/internal/, or list its module in Modules"})
			}
		case layerKernel, layerRoot:
			if mod >= 0 {
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("%s package is inside module %s; %s packages are inside none", a.layer, t.Modules[mod].Dir, a.layer),
					Fix: "move it out of the module directory"})
			}
		case layerPlatform, layerWire:
			if mod >= 0 && !strings.HasPrefix(p.Rel, t.Modules[mod].Dir+"/internal/") {
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("%s package is inside module %s but not under its internal/", a.layer, t.Modules[mod].Dir),
					Fix: "put it outside every module, or under that module's internal/"})
			}
		}
	}
	for _, m := range t.Modules {
		contract := r.Pkgs[m.Dir]
		if contract == nil || !contract.HasNonTest {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: m.Dir,
				Msg: fmt.Sprintf("module %s has no contract package (a non-test package in %s itself)", m.Dir, m.Dir),
				Fix: "add the contract package: the types, errors, events and interfaces the module offers"})
		}
		asm := r.Pkgs[m.Dir+"/assembly"]
		if asm == nil || !asm.HasNonTest {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: m.Dir,
				Msg: fmt.Sprintf("module %s has no assembly package (%s/assembly)", m.Dir, m.Dir),
				Fix: "add the assembly package with an exported function the composition root calls to build the module"})
			continue
		}
		if !hasExportedFunc(asm) {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pkgPos(r, asm),
				Msg: "the assembly package declares no exported function for the composition root to call",
				Fix: "add one, such as New(...)"})
		}
		vs = append(vs, assemblySurface(r, asg, asm)...)
	}
	return vs
}

func hasExportedFunc(p *Package) bool {
	for _, f := range p.NonTestFiles() {
		for _, d := range f.AST.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.IsExported() {
				return true
			}
		}
	}
	return false
}

// assemblySurface checks what an assembly's exported API mentions.
func assemblySurface(r *Repo, asg map[string]assignment, asm *Package) []Violation {
	if asm.Types == nil {
		return nil
	}
	var vs []Violation
	tpkg := asm.Types
	queued := map[*types.TypeName]bool{}
	var queue []*types.Named
	enqueue := func(n *types.Named) {
		o := n.Origin().Obj()
		if !queued[o] {
			queued[o] = true
			queue = append(queue, n.Origin())
		}
	}
	reported := map[string]bool{}
	check := func(where string, pos string, t types.Type) {
		mentions(t, func(n *types.Named) {
			obj := n.Obj()
			if obj.Pkg() == nil {
				return
			}
			if obj.Pkg() == tpkg {
				enqueue(n)
				return
			}
			if ok, layer := allowedInAssemblyAPI(r, asg, obj.Pkg().Path()); !ok {
				key := where + "|" + obj.Pkg().Path() + "." + obj.Name()
				if reported[key] {
					return
				}
				reported[key] = true
				vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pos,
					Msg: fmt.Sprintf("exported %s mentions %s.%s, a type of a %s package (%s)", where,
						r.Rel(obj.Pkg().Path()), obj.Name(), layer, r.Rel(obj.Pkg().Path())),
					Fix: "an assembly's exported API mentions only contracts, kernel, shared platform and wire, outside packages and its own types; hand the service out as a contract interface"})
			}
		})
	}
	scope := tpkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		pos := r.Pos(obj.Pos())
		switch o := obj.(type) {
		case *types.Const, *types.Var:
			check(kindOf(obj)+" "+name, pos, o.Type())
		case *types.Func:
			check("function "+name, pos, o.Type())
		case *types.TypeName:
			if o.IsAlias() {
				check("type "+name, pos, types.Unalias(o.Type()))
			} else if n, ok := o.Type().(*types.Named); ok {
				enqueue(n)
			}
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		tn := n.Obj()
		pos := r.Pos(tn.Pos())
		typeParamConstraints(n, func(m *types.Named) { check("type "+tn.Name(), pos, m) })
		switch u := n.Underlying().(type) {
		case *types.Struct:
			for i := 0; i < u.NumFields(); i++ {
				fld := u.Field(i)
				switch {
				case fld.Exported():
					check("field "+tn.Name()+"."+fld.Name(), r.Pos(fld.Pos()), fld.Type())
				case fld.Embedded(): // its exported fields and methods are n's too
					check("embedded field "+tn.Name()+"."+fld.Name(), r.Pos(fld.Pos()), fld.Type())
				}
			}
		case *types.Interface:
			for i := 0; i < u.NumExplicitMethods(); i++ {
				if m := u.ExplicitMethod(i); m.Exported() {
					check("method "+tn.Name()+"."+m.Name(), r.Pos(m.Pos()), m.Type())
				}
			}
			for i := 0; i < u.NumEmbeddeds(); i++ {
				check("type "+tn.Name(), pos, u.EmbeddedType(i))
			}
		default:
			check("type "+tn.Name(), pos, u)
		}
		for i := 0; i < n.NumMethods(); i++ {
			m := n.Method(i)
			if !m.Exported() {
				continue
			}
			mpos := r.Pos(m.Pos())
			where := "method " + tn.Name() + "." + m.Name()
			check(where, mpos, m.Type())
			vs = append(vs, assemblyMethodContracts(r, asg, asm, where, mpos, m.Type().(*types.Signature))...)
		}
	}
	return vs
}

// assemblyMethodContracts: an exported method of an assembly type mentions a
// contract type only among its results, and only a contract's interface type.
func assemblyMethodContracts(r *Repo, asg map[string]assignment, asm *Package, where, pos string, sig *types.Signature) []Violation {
	var vs []Violation
	isContract := func(n *types.Named) bool {
		if n.Obj().Pkg() == nil {
			return false
		}
		a, ok := asg[r.Rel(n.Obj().Pkg().Path())]
		return ok && r.Local(n.Obj().Pkg().Path()) != nil && a.layer == layerContract
	}
	mentions(sig.Params(), func(n *types.Named) {
		if isContract(n) {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pos,
				Msg: fmt.Sprintf("exported %s takes contract type %s.%s as a parameter", where, r.Rel(n.Obj().Pkg().Path()), n.Obj().Name()),
				Fix: "an assembly receives other modules' interfaces through its exported functions (such as New), not its methods"})
		}
	})
	mentions(sig.Results(), func(n *types.Named) {
		if isContract(n) && !types.IsInterface(n) {
			vs = append(vs, Violation{Rule: "2", Check: "modules", Pkg: asm.Rel, Pos: pos,
				Msg: fmt.Sprintf("exported %s returns contract type %s.%s, which is not an interface type", where, r.Rel(n.Obj().Pkg().Path()), n.Obj().Name()),
				Fix: "an assembly method hands out only a contract's interface type"})
		}
	})
	return vs
}

// allowedInAssemblyAPI reports whether a type of package path may be
// mentioned by an assembly's exported API, and the package's layer.
func allowedInAssemblyAPI(r *Repo, asg map[string]assignment, path string) (bool, string) {
	lp := r.Local(path)
	if lp == nil {
		return true, "outside"
	}
	if lp.TestCode {
		return false, "test code"
	}
	a, ok := asg[lp.Rel]
	if !ok {
		return false, "unlayered"
	}
	switch a.layer {
	case layerContract, layerKernel:
		return true, a.layer
	case layerPlatform, layerWire:
		return a.module < 0, a.layer + " (under a module's internal/)"
	}
	return false, a.layer
}

func kindOf(o types.Object) string {
	if _, ok := o.(*types.Const); ok {
		return "constant"
	}
	return "variable"
}

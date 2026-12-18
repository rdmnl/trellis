package checks

import (
	"fmt"
	"go/ast"
	"go/types"
)

// checkModuleImports is rule 3: a module imports nothing of another module but
// its contract, and only its adapters call another module's contract
// interfaces; root and cmd call none.
func checkModuleImports(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		a, ok := asg[p.Rel]
		if !ok {
			continue
		}
		mod := moduleOf(t, p.Rel)
		for _, f := range p.NonTestFiles() {
			if mod >= 0 {
				for _, is := range f.ImportPaths() {
					target := r.Local(is.Path)
					if target == nil {
						continue
					}
					other := moduleOf(t, target.Rel)
					if other < 0 || other == mod || target.Rel == t.Modules[other].Dir {
						continue
					}
					vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: r.Pos(is.Pos),
						Msg: fmt.Sprintf("module %s imports %s of module %s; only %s's contract (%s) may be imported",
							t.Modules[mod].Dir, target.Rel, t.Modules[other].Dir, t.Modules[other].Dir, t.Modules[other].Dir),
						Fix: "use what the other module offers through its contract, called from one of your adapters"})
				}
			}
			if mod >= 0 && a.layer == layerAdapter {
				continue
			}
			if mod < 0 && a.layer != layerRoot && a.layer != layerCmd {
				continue
			}
			eachRef(f, func(id *ast.Ident, obj types.Object) {
				other, name, ok := contractMethod(r, t, asg, obj)
				if !ok {
					return
				}
				switch {
				case a.layer == layerRoot || a.layer == layerCmd:
					vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: r.Pos(id.Pos()),
						Msg: fmt.Sprintf("%s package uses %s.%s of module %s's contract; modules are wired here, never used",
							a.layer, r.Rel(obj.Pkg().Path()), name, t.Modules[other].Dir),
						Fix: "hand the interface value to the assembly that needs it; do not call it in root or cmd"})
				case other != mod:
					vs = append(vs, Violation{Rule: "3", Check: "module_imports", Pkg: p.Rel, Pos: r.Pos(id.Pos()),
						Msg: fmt.Sprintf("%s package of module %s uses %s.%s of module %s's contract; only adapters may",
							a.layer, t.Modules[mod].Dir, r.Rel(obj.Pkg().Path()), name, t.Modules[other].Dir),
						Fix: "declare a port in your app, implement it in an adapter that calls the other module, and let the assembly hand the other module's interface to that adapter only"})
				}
			})
		}
	}
	return vs
}

// eachRef calls fn for every identifier in f that the type checker resolves
// to an object (rules.md Definitions, "Reference").
func eachRef(f *File, fn func(*ast.Ident, types.Object)) {
	ast.Inspect(f.AST, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		if obj := f.Info.Uses[id]; obj != nil {
			fn(id, obj)
		}
		return true
	})
}

// contractMethod reports whether obj is a method of an interface type
// declared in a module's contract, the module's index and a printable name.
func contractMethod(r *Repo, t Tables, asg map[string]assignment, obj types.Object) (int, string, bool) {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return 0, "", false
	}
	fn = fn.Origin()
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil || !types.IsInterface(sig.Recv().Type()) {
		return 0, "", false
	}
	lp := r.Local(fn.Pkg().Path())
	if lp == nil {
		return 0, "", false
	}
	a, ok := asg[lp.Rel]
	if !ok || a.layer != layerContract {
		return 0, "", false
	}
	name := fn.Name()
	if n, ok := types.Unalias(sig.Recv().Type()).(*types.Named); ok {
		name = n.Obj().Name() + "." + name
	}
	return a.module, name, true
}

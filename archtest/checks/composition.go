package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"regexp"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

var constructorName = regexp.MustCompile(`^New($|[A-Z0-9_])`)

// constructor is one constructor (rule 6).
type constructor struct {
	key    string
	fn     *types.Func
	pkg    *Package
	module int
	strct  *types.TypeName // the struct type its first result is or points to; nil for an interface result
}

// findConstructors lists every constructor of the Go module.
func findConstructors(r *Repo, t Tables, asg map[string]assignment) []*constructor {
	var out []*constructor
	for _, p := range r.SortedPkgs() {
		a, ok := asg[p.Rel]
		if !ok || (a.layer != layerApp && a.layer != layerAdapter) {
			continue
		}
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			for _, d := range f.AST.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Recv != nil || !fd.Name.IsExported() || !constructorName.MatchString(fd.Name.Name) {
					continue
				}
				fn, ok := f.Info.Defs[fd.Name].(*types.Func)
				if !ok {
					continue
				}
				res := fn.Type().(*types.Signature).Results()
				if res.Len() == 0 {
					continue
				}
				c := &constructor{key: declKey(p.Rel, fd.Name.Name), fn: fn, pkg: p, module: moduleOf(t, p.Rel)}
				first := types.Unalias(res.At(0).Type())
				switch {
				case types.IsInterface(first) && !types.Identical(first, errorType):
				case dependingStruct(p, first) != nil:
					c.strct = dependingStruct(p, first)
				default:
					continue
				}
				out = append(out, c)
			}
		}
	}
	return out
}

// dependingStruct returns the struct type t is or points to when it is
// declared in package p, has a method on its pointer type and a field that
// fails the data test; otherwise nil.
func dependingStruct(p *Package, t types.Type) *types.TypeName {
	if ptr, ok := t.(*types.Pointer); ok {
		t = types.Unalias(ptr.Elem())
	}
	n, ok := t.(*types.Named)
	if !ok {
		return nil
	}
	n = n.Origin()
	if n.Obj().Pkg() != p.Types {
		return nil
	}
	st, ok := n.Underlying().(*types.Struct)
	if !ok || types.NewMethodSet(types.NewPointer(n)).Len() == 0 {
		return nil
	}
	for i := 0; i < st.NumFields(); i++ {
		if dataTest(st.Field(i).Type()) != "" {
			return n.Obj()
		}
	}
	return nil
}

// declKey is the declaration key of a package-level name.
func declKey(rel, name string) string {
	if rel == "." {
		return "." + name
	}
	return rel + "." + name
}

// checkComposition is rule 6: a constructor is called, and its struct type
// built, only in its own package and its module's assembly, unless a
// Constructors entry allows it.
func checkComposition(r *Repo, t Tables, asg map[string]assignment, u *usage) []Violation {
	ctors := findConstructors(r, t, asg)
	byFunc := map[*types.Func]*constructor{}
	byStruct := map[*types.TypeName][]*constructor{}
	for _, c := range ctors {
		byFunc[c.fn] = c
		if c.strct != nil {
			byStruct[c.strct] = append(byStruct[c.strct], c)
		}
		u.ctorKeys[c.key] = true
	}
	entry := map[string]int{}
	for i, e := range t.Constructors {
		entry[e.Key] = i
	}
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if p.TestCode {
			continue
		}
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			// allowed reports whether code of p may use cs, recording the
			// entry that allows it.
			allowed := func(cs []*constructor) bool {
				for _, c := range cs {
					if p == c.pkg || (c.module >= 0 && p.Rel == t.Modules[c.module].Dir+"/assembly") {
						return true
					}
				}
				for _, c := range cs {
					if i, ok := entry[c.key]; ok {
						u.ctors[i] = true
						return true
					}
				}
				return false
			}
			refuse := func(pos, what string, c *constructor) {
				where := "outside its module"
				if c.module >= 0 {
					where = "outside " + c.pkg.Rel + " and " + t.Modules[c.module].Dir + "/assembly"
				}
				vs = append(vs, Violation{Rule: "6", Check: "composition", Pkg: p.Rel, Pos: pos,
					Msg: fmt.Sprintf("%s %s", what, where),
					Fix: "only the module's assembly builds its services and adapters: take what you need as a parameter (a port) and let the assembly build it, or add a Constructors entry with why"})
			}
			eachRef(f, func(id *ast.Ident, obj types.Object) {
				fn, ok := obj.(*types.Func)
				if !ok {
					return
				}
				if c := byFunc[fn.Origin()]; c != nil && !allowed([]*constructor{c}) {
					refuse(r.Pos(id.Pos()), "constructor "+c.key+" is used", c)
				}
			})
			ast.Inspect(f.AST, func(n ast.Node) bool {
				var typ types.Type
				switch n := n.(type) {
				case *ast.CompositeLit:
					typ = f.Info.TypeOf(n)
				case *ast.CallExpr:
					if id, ok := unparen(n.Fun).(*ast.Ident); ok && id.Name == "new" && f.Info.Types[n.Fun].IsBuiltin() && len(n.Args) == 1 {
						typ = f.Info.TypeOf(n.Args[0])
					}
				}
				if typ == nil {
					return true
				}
				if ptr, ok := typ.(*types.Pointer); ok {
					typ = ptr.Elem()
				}
				nt, ok := types.Unalias(typ).(*types.Named)
				if !ok {
					return true
				}
				if cs := byStruct[nt.Origin().Obj()]; len(cs) > 0 && !allowed(cs) {
					refuse(r.Pos(n.Pos()), fmt.Sprintf("%s.%s, which constructor %s builds, is built", cs[0].pkg.Rel, nt.Obj().Name(), cs[0].key), cs[0])
				}
				return true
			})
		}
	}
	return vs
}

// validateConstructors checks the Constructors table without loading code.
func validateConstructors(t Tables) []Violation {
	var vs []Violation
	seen := map[string]bool{}
	for _, e := range t.Constructors {
		pkgPart, name, ok := cutLastDot(e.Key)
		switch {
		case !ok || name == "" || !constructorName.MatchString(name):
			vs = append(vs, Violation{Rule: "6", Check: "composition",
				Msg: fmt.Sprintf("Constructors entry %q is not the declaration key of a constructor (pkg/path.NewThing)", e.Key),
				Fix: "name the constructor as <package pattern>.<New…>"})
		case pkgPart != "" && engine.ValidDir(pkgPart) != nil:
			vs = append(vs, Violation{Rule: "6", Check: "composition",
				Msg: fmt.Sprintf("Constructors entry %q: %v", e.Key, engine.ValidDir(pkgPart)),
				Fix: "give the package's exact path relative to the Go module root"})
		}
		if seen[e.Key] {
			vs = append(vs, Violation{Rule: "6", Check: "composition",
				Msg: fmt.Sprintf("Constructors entry %q is listed twice", e.Key), Fix: "list it once"})
		}
		seen[e.Key] = true
		if e.Why == "" {
			vs = append(vs, Violation{Rule: "tables", Check: "tables",
				Msg: fmt.Sprintf("Constructors entry %q has no Why", e.Key), Fix: "say why"})
		}
	}
	return vs
}

func cutLastDot(key string) (string, string, bool) {
	i := strings.LastIndex(key, ".")
	if i < 0 {
		return "", "", false
	}
	return key[:i], key[i+1:], true
}

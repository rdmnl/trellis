package checks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"regexp"
	"strings"
)

// objKey is obj's declaration key (rules.md Definitions): the package
// pattern for code of the Go module, the full import path for outside code;
// methods as (*T).M or T.M.
func objKey(r *Repo, obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	prefix := obj.Pkg().Path()
	if r.Local(prefix) != nil {
		prefix = r.Rel(prefix)
		if prefix == "." {
			prefix = ""
		}
	}
	if fn, ok := obj.(*types.Func); ok {
		fn = fn.Origin()
		if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
			t := types.Unalias(recv.Type())
			star := ""
			if p, ok := t.(*types.Pointer); ok {
				t, star = types.Unalias(p.Elem()), "*"
			}
			if n, ok := t.(*types.Named); ok {
				if star != "" {
					return prefix + ".(*" + n.Obj().Name() + ")." + fn.Name()
				}
				return prefix + "." + n.Obj().Name() + "." + fn.Name()
			}
			return prefix + "." + fn.Name() // an interface method
		}
		return prefix + "." + fn.Name()
	}
	return prefix + "." + obj.Name()
}

// enclosingDecl returns the declaration key of the top-level declaration of
// f that contains pos ("" if none): a function literal counts as part of the
// declaration it is written in.
func enclosingDecl(r *Repo, f *File, pos token.Pos) string {
	for _, d := range f.AST.Decls {
		if pos < d.Pos() || pos >= d.End() {
			continue
		}
		switch d := d.(type) {
		case *ast.FuncDecl:
			return objKey(r, f.Info.Defs[d.Name])
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok || pos < vs.Pos() || pos >= vs.End() {
					continue
				}
				for i, v := range vs.Values {
					if pos >= v.Pos() && pos < v.End() && i < len(vs.Names) {
						return objKey(r, f.Info.Defs[vs.Names[i]])
					}
				}
				if len(vs.Names) > 0 {
					return objKey(r, f.Info.Defs[vs.Names[0]])
				}
			}
		}
	}
	return ""
}

// pkgVar returns v when it is a package-level variable, else nil.
func pkgVar(v *types.Var) *types.Var {
	if v == nil || v.IsField() || v.Pkg() == nil || v.Parent() != v.Pkg().Scope() {
		return nil
	}
	return v
}

// rootVar is the package-level variable that is the root operand of e
// (through selectors, index, slice, dereference, type-assertion and
// parenthesised expressions), or nil.
func rootVar(info *types.Info, e ast.Expr) *types.Var {
	for {
		switch x := e.(type) {
		case *ast.ParenExpr:
			e = x.X
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if _, isPkg := info.Uses[id].(*types.PkgName); isPkg {
					v, _ := info.Uses[x.Sel].(*types.Var)
					return pkgVar(v)
				}
			}
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.SliceExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		case *ast.TypeAssertExpr:
			e = x.X
		case *ast.Ident:
			v, _ := info.Uses[x].(*types.Var)
			return pkgVar(v)
		default:
			return nil
		}
	}
}

// changes calls fn for every place in f that changes a variable
// (rules.md Definitions, "Changing a variable"), with the package-level
// variable that is its root operand.
func changes(f *File, fn func(at ast.Node, v *types.Var)) {
	info := f.Info
	root := func(at ast.Node, e ast.Expr) {
		if v := rootVar(info, e); v != nil {
			fn(at, v)
		}
	}
	ast.Inspect(f.AST, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				root(n, l)
			}
		case *ast.IncDecStmt:
			root(n, n.X)
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN {
				if n.Key != nil {
					root(n, n.Key)
				}
				if n.Value != nil {
					root(n, n.Value)
				}
			}
		case *ast.CallExpr:
			if id, ok := unparen(n.Fun).(*ast.Ident); ok && info.Types[n.Fun].IsBuiltin() && (id.Name == "delete" || id.Name == "clear") && len(n.Args) > 0 {
				root(n, n.Args[0])
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				root(n, n.X)
			}
		case *ast.SliceExpr:
			if _, ok := coreType(info.TypeOf(n.X)).(*types.Array); ok {
				root(n, n.X)
			}
		case *ast.SelectorExpr:
			sel := info.Selections[n]
			if sel == nil || sel.Kind() != types.MethodVal {
				return true
			}
			recv := sel.Obj().(*types.Func).Type().(*types.Signature).Recv()
			if recv == nil {
				return true
			}
			if _, ptrRecv := types.Unalias(recv.Type()).(*types.Pointer); !ptrRecv {
				return true
			}
			if throughPointer(info.TypeOf(n.X), sel.Index()) {
				return true
			}
			root(n, n.X)
		}
		return true
	})
}

// throughPointer reports whether the receiver of a method selected on a
// value of type t is reached through a pointer: t itself, or a field the
// method is promoted through, which index lists (types.Selection.Index).
func throughPointer(t types.Type, index []int) bool {
	for i := 0; ; i++ {
		u := coreType(t)
		if _, ok := u.(*types.Pointer); ok {
			return true
		}
		st, ok := u.(*types.Struct)
		if !ok || i >= len(index)-1 {
			return false
		}
		t = st.Field(index[i]).Type()
	}
}

// skipC4 reports whether rules 10 to 13 skip a file: test code and generated
// files.
func skipC4(p *Package, f *File) bool {
	return p.TestCode || f.Test || f.Generated
}

// rootOrCmd reports whether p is in the root or cmd layer.
func rootOrCmd(asg map[string]assignment, p *Package) bool {
	a, ok := asg[p.Rel]
	return ok && (a.layer == layerRoot || a.layer == layerCmd)
}

var generatedLine = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// generatorName returns the generator a generated file's header names: the
// first word after "Code generated by", without quotes and trailing
// punctuation; "" when the header names none.
func generatorName(f *ast.File) string {
	for _, g := range f.Comments {
		if g.Pos() >= f.Package {
			break
		}
		for _, c := range g.List {
			if !generatedLine.MatchString(c.Text) {
				continue
			}
			rest, ok := strings.CutPrefix(c.Text, "// Code generated by ")
			if !ok {
				return ""
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				return ""
			}
			return strings.TrimRight(strings.Trim(fields[0], `"`), `.;,:"`)
		}
	}
	return ""
}

// outsideGenerated reports whether an outside object is declared in a
// generated file, reading that file's header once.
type outsideGenerated struct {
	fset  *token.FileSet
	cache map[string]bool
}

func (o *outsideGenerated) is(obj types.Object) bool {
	name := o.fset.Position(obj.Pos()).Filename
	if name == "" {
		return false
	}
	if v, ok := o.cache[name]; ok {
		return v
	}
	src, err := os.ReadFile(name)
	gen := false
	if err == nil {
		if f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments); err == nil {
			gen = ast.IsGenerated(f)
		}
	}
	o.cache[name] = gen
	return gen
}

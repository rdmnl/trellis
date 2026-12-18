package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"
)

// contractMethods are the only methods a contract package declares with a
// receiver (rule 4).
var contractMethods = map[string]bool{
	"Error": true, "String": true, "Format": true, "GoString": true, "LogValue": true,
	"IsZero": true, "Equal": true, "Is": true, "As": true, "Unwrap": true,
	"MarshalJSON": true, "UnmarshalJSON": true, "MarshalText": true, "UnmarshalText": true,
	"AppendText": true, "MarshalBinary": true, "UnmarshalBinary": true, "AppendBinary": true,
}

// checkContracts is rule 4: a contract declares no function, only a fixed set
// of methods, and every method of its interface types takes a
// context.Context first and returns an error last.
func checkContracts(r *Repo, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if a, ok := asg[p.Rel]; !ok || a.layer != layerContract {
			continue
		}
		for _, f := range p.NonTestFiles() {
			for _, d := range f.AST.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				switch {
				case fd.Recv == nil && fd.Name.Name == "_" && f.Generated:
				case fd.Recv == nil:
					vs = append(vs, Violation{Rule: "4", Check: "contracts", Pkg: p.Rel, Pos: r.Pos(fd.Pos()),
						Msg: fmt.Sprintf("contract declares function %s", fd.Name.Name),
						Fix: "a contract holds no logic: move the function into the module (app or domain), or into kernel if every module needs it"})
				case !contractMethods[fd.Name.Name]:
					vs = append(vs, Violation{Rule: "4", Check: "contracts", Pkg: p.Rel, Pos: r.Pos(fd.Pos()),
						Msg: fmt.Sprintf("contract declares method %s; a contract type's methods are only Error, String, Format, GoString, LogValue, IsZero, Equal, Is, As, Unwrap and the Marshal/Unmarshal/Append ones", fd.Name.Name),
						Fix: "move the behaviour into the module; a remote client could not serve it"})
				}
			}
		}
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			it, ok := tn.Type().Underlying().(*types.Interface)
			if !ok {
				continue
			}
			for i := 0; i < it.NumMethods(); i++ {
				m := it.Method(i)
				sig := m.Type().(*types.Signature)
				pos := r.Pos(m.Pos())
				if m.Pkg() != p.Types {
					pos = r.Pos(tn.Pos())
				}
				var problems []string
				if sig.Params().Len() == 0 || !isContext(sig.Params().At(0).Type()) {
					problems = append(problems, "its first parameter is not a context.Context")
				}
				res := sig.Results()
				if res.Len() == 0 || !types.Identical(res.At(res.Len()-1).Type(), types.Universe.Lookup("error").Type()) {
					problems = append(problems, "its last result is not error")
				}
				if len(problems) > 0 {
					vs = append(vs, Violation{Rule: "4", Check: "contracts", Pkg: p.Rel, Pos: pos,
						Msg: fmt.Sprintf("method %s.%s: %s", tn.Name(), m.Name(), strings.Join(problems, " and ")),
						Fix: "a contract method can be served remotely: write it as Name(ctx context.Context, …) (…, error)"})
				}
			}
		}
	}
	return vs
}

func isContext(t types.Type) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "Context"
}

package checks

import (
	"fmt"
	"go/types"
)

// checkData is rule 4 (data test): every non-interface type a contract or kernel package
// declares, and every parameter and result of a contract interface's
// methods other than the leading context, the trailing error and a stream
// (streamParam, streamResult), passes the data test.
func checkData(r *Repo, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		a, ok := asg[p.Rel]
		if !ok || p.Types == nil || (a.layer != layerContract && a.layer != layerKernel) {
			continue
		}
		rule, check := "4", "contracts"
		if a.layer == layerKernel {
			rule, check = "1", "layers" // kernel holds value types only
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}
			it, isIface := tn.Type().Underlying().(*types.Interface)
			if !isIface {
				if why := dataTest(tn.Type()); why != "" {
					vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: r.Pos(tn.Pos()),
						Msg: fmt.Sprintf("%s type %s fails the data test: %s", a.layer, name, why),
						Fix: "a type that crosses a contract holds only data: exported fields of data types, or a type with a marshal pair; keep behaviour and state in the module"})
				}
				continue
			}
			if a.layer != layerContract {
				continue // rule 1 refuses kernel interfaces with methods
			}
			for i := 0; i < it.NumMethods(); i++ {
				m := it.Method(i)
				sig := m.Type().(*types.Signature)
				pos := r.Pos(m.Pos())
				if m.Pkg() != p.Types {
					pos = r.Pos(tn.Pos())
				}
				params, results := sig.Params(), sig.Results()
				streams := 0
				for j := 0; j < params.Len(); j++ {
					if j == 0 && isContext(params.At(j).Type()) {
						continue
					}
					if streamParam(params.At(j).Type()) {
						if streams++; streams == 2 {
							vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: pos,
								Msg: fmt.Sprintf("method %s.%s: parameter %d is a second io.Reader", name, m.Name(), j+1),
								Fix: "a call carries one stream each way: take one io.Reader, and give each of the others a call of its own"})
						}
						continue
					}
					if why := dataTest(params.At(j).Type()); why != "" {
						vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: pos,
							Msg: fmt.Sprintf("method %s.%s: parameter %d fails the data test: %s", name, m.Name(), j+1, why),
							Fix: "a contract method takes only data a remote client could send, and at most one stream, as an io.Reader parameter of its own"})
					}
				}
				streams = 0
				for j := 0; j < results.Len(); j++ {
					if j == results.Len()-1 && types.Identical(results.At(j).Type(), errorType) {
						continue
					}
					if streamResult(results.At(j).Type()) {
						if streams++; streams == 2 {
							vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: pos,
								Msg: fmt.Sprintf("method %s.%s: result %d is a second io.ReadCloser", name, m.Name(), j+1),
								Fix: "a call carries one stream each way: return one io.ReadCloser, and give each of the others a call of its own"})
						}
						continue
					}
					if why := dataTest(results.At(j).Type()); why != "" {
						vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: pos,
							Msg: fmt.Sprintf("method %s.%s: result %d fails the data test: %s", name, m.Name(), j+1, why),
							Fix: "a contract method returns only data a remote client could receive, and at most one stream, as an io.ReadCloser result of its own, which the caller closes"})
					}
				}
			}
		}
	}
	return vs
}

// streamParam reports whether t is io.Reader itself: what a caller sends
// without holding it, as a parameter of a contract's method.
func streamParam(t types.Type) bool { return isIOType(t, "Reader") }

// streamResult reports whether t is io.ReadCloser itself: what a caller
// receives without holding it, and closes. An io.Reader would be one nobody
// could close, so a caller that stops reading would leak what is under it.
func streamResult(t types.Type) bool { return isIOType(t, "ReadCloser") }

func isIOType(t types.Type, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "io" && n.Obj().Name() == name
}

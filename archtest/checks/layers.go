package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"
)

// checkLayers is rule 1: imports between packages of the Go module point
// inward, and a kernel package declares no interface type with methods.
func checkLayers(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		from, ok := asg[p.Rel]
		if !ok {
			continue // test code, or already reported as in no layer
		}
		for _, f := range p.NonTestFiles() {
			for _, is := range f.ImportPaths() {
				target := r.Local(is.Path)
				if target == nil {
					continue // outside: rule 9 (core imports)
				}
				if target.TestCode {
					continue // rule 15
				}
				to, ok := asg[target.Rel]
				if !ok {
					continue // the target is in no layer: reported there
				}
				if slices.Contains(mayImport[from.layer], to.layer) {
					continue
				}
				if target.Generated && from.entry >= 0 && from.entry == to.entry &&
					(p.Rel == "." || strings.HasPrefix(target.Rel, p.Rel+"/")) {
					continue // an adapter and the code generated for it
				}
				vs = append(vs, Violation{Rule: "1", Check: "layers", Pkg: p.Rel, Pos: r.Pos(is.Pos),
					Msg: fmt.Sprintf("%s package imports %s package %s; %s may import only %s",
						from.layer, to.layer, target.Rel, from.layer, strings.Join(mayImport[from.layer], ", ")),
					Fix: importFix(from.layer, to.layer)})
			}
		}
		if from.layer == layerKernel {
			vs = append(vs, kernelInterfaces(r, p)...)
		}
	}
	return vs
}

func importFix(from, to string) string {
	switch {
	case from == layerAdapter && to == layerAdapter:
		return "an adapter never imports another adapter: let them work together through a service (app), and put what they share technically in platform or wire"
	case to == layerAdapter || to == layerPlatform || to == layerWire:
		return fmt.Sprintf("%s must not depend on %s: declare an interface (port) in app and let an adapter implement it", from, to)
	case from == layerRoot && (to == layerDomain || to == layerApp):
		return "the composition root reaches a module only through its assembly and contract"
	case from == layerCmd:
		return "main only calls the composition root (a root package)"
	default:
		return "imports point inward; move the code to the layer that may use it"
	}
}

func kernelInterfaces(r *Repo, p *Package) []Violation {
	var vs []Violation
	for _, f := range p.NonTestFiles() {
		ast.Inspect(f.AST, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			tn, ok := f.Info.Defs[ts.Name].(*types.TypeName)
			if !ok || tn.IsAlias() {
				return true
			}
			if it, ok := tn.Type().Underlying().(*types.Interface); ok && it.NumMethods() > 0 {
				vs = append(vs, Violation{Rule: "1", Check: "layers", Pkg: p.Rel, Pos: r.Pos(ts.Pos()),
					Msg: fmt.Sprintf("kernel package declares interface type %s with methods", tn.Name()),
					Fix: "kernel holds value types only; declare the interface where it is used (an app port)"})
			}
			return true
		})
	}
	return vs
}

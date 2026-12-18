package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"sort"
	"strings"
)

// edge is why module A depends on module B: the first place found.
type edge struct {
	pos, what string
}

// checkModuleCycles is rule 5: the graph of module dependencies has no cycle.
// A depends on B when code of A references a method of an interface type of
// B's contract, or when a declaration of A's assembly mentions such a type.
func checkModuleCycles(r *Repo, t Tables, asg map[string]assignment) []Violation {
	n := len(t.Modules)
	deps := make([]map[int]edge, n)
	for i := range deps {
		deps[i] = map[int]edge{}
	}
	add := func(a, b int, pos, what string) {
		if a == b || a < 0 || b < 0 {
			return
		}
		if _, ok := deps[a][b]; !ok {
			deps[a][b] = edge{pos: pos, what: what}
		}
	}
	isContractIface := func(nm *types.Named) (int, bool) {
		if nm.Obj().Pkg() == nil || !types.IsInterface(nm) {
			return 0, false
		}
		lp := r.Local(nm.Obj().Pkg().Path())
		if lp == nil {
			return 0, false
		}
		a, ok := asg[lp.Rel]
		return a.module, ok && a.layer == layerContract
	}
	for _, p := range r.SortedPkgs() {
		a, ok := asg[p.Rel]
		if !ok || a.module < 0 {
			continue
		}
		for _, f := range p.NonTestFiles() {
			eachRef(f, func(id *ast.Ident, obj types.Object) {
				if other, name, ok := contractMethod(r, t, asg, obj); ok {
					add(a.module, other, r.Pos(id.Pos()), "uses "+r.Rel(obj.Pkg().Path())+"."+name)
				}
			})
		}
		if a.layer != layerAssembly || p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			obj := scope.Lookup(name)
			pos := r.Pos(obj.Pos())
			visit := func(nm *types.Named) {
				if other, ok := isContractIface(nm); ok {
					add(a.module, other, pos, fmt.Sprintf("assembly declaration %s mentions %s.%s", name, r.Rel(nm.Obj().Pkg().Path()), nm.Obj().Name()))
				}
			}
			tn, isType := obj.(*types.TypeName)
			if !isType {
				mentions(obj.Type(), visit)
				continue
			}
			if tn.IsAlias() {
				mentions(types.Unalias(tn.Type()), visit)
				continue
			}
			nm, ok := tn.Type().(*types.Named)
			if !ok {
				continue
			}
			typeParamConstraints(nm, visit)
			mentions(nm.Underlying(), visit)
			for i := 0; i < nm.NumMethods(); i++ {
				mentions(nm.Method(i).Type(), visit)
			}
		}
	}

	var vs []Violation
	for _, scc := range cycles(n, deps) {
		var names, why []string
		for _, m := range scc {
			names = append(names, t.Modules[m].Dir)
		}
		inSCC := map[int]bool{}
		for _, m := range scc {
			inSCC[m] = true
		}
		pos := ""
		for _, a := range scc {
			var outs []int
			for b := range deps[a] {
				if inSCC[b] {
					outs = append(outs, b)
				}
			}
			sort.Ints(outs)
			for _, b := range outs {
				e := deps[a][b]
				if pos == "" {
					pos = e.pos
				}
				why = append(why, fmt.Sprintf("%s → %s (%s: %s)", t.Modules[a].Dir, t.Modules[b].Dir, e.pos, e.what))
			}
		}
		vs = append(vs, Violation{Rule: "5", Check: "module_cycles", Pos: pos,
			Msg: fmt.Sprintf("modules depend on each other in a cycle: %s\n    %s", strings.Join(names, ", "), strings.Join(why, "\n    ")),
			Fix: "replace one call with an event the calling module publishes (declared in its own contract) and the other module's adapter subscribes to on a platform event bus, or move the port to the module that owns the data"})
	}
	return vs
}

// cycles returns the strongly connected components with more than one node.
func cycles(n int, deps []map[int]edge) [][]int {
	index := make([]int, n)
	low := make([]int, n)
	onStack := make([]bool, n)
	for i := range index {
		index[i] = -1
	}
	var stack []int
	var out [][]int
	next := 0
	var strong func(v int)
	strong = func(v int) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		onStack[v] = true
		var ws []int
		for w := range deps[v] {
			ws = append(ws, w)
		}
		sort.Ints(ws)
		for _, w := range ws {
			if index[w] < 0 {
				strong(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var scc []int
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				scc = append(scc, w)
				if w == v {
					break
				}
			}
			if len(scc) > 1 {
				sort.Ints(scc)
				out = append(out, scc)
			}
		}
	}
	for v := 0; v < n; v++ {
		if index[v] < 0 {
			strong(v)
		}
	}
	return out
}

package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// restrictedUsage records, across builds, what the Restricted entries
// matched.
type restrictedUsage struct {
	found []bool   // per entry: its declaration exists
	in    [][]bool // per entry, per In pattern: allowed a reference
	tests [][]bool // per entry, per Tests pattern: allowed a reference
}

func newRestrictedUsage(t Tables) restrictedUsage {
	u := restrictedUsage{found: make([]bool, len(t.Restricted)),
		in: make([][]bool, len(t.Restricted)), tests: make([][]bool, len(t.Restricted))}
	for i, e := range t.Restricted {
		u.in[i] = make([]bool, len(e.In))
		u.tests[i] = make([]bool, len(e.Tests))
	}
	return u
}

// declPattern reports whether an In pattern is a declaration key rather than
// a package pattern: its last element has a dot (rule 23).
func declPattern(p string) bool {
	_, name := splitDeclKey(p)
	return name != ""
}

// splitDeclKey splits a declaration key into its package and the rest:
// internal/x.(*T).M → internal/x, (*T).M. name is "" when the last path
// element has no dot, or is "...".
func splitDeclKey(k string) (pkg, name string) {
	dir, last := "", k
	if i := strings.LastIndex(k, "/"); i >= 0 {
		dir, last = k[:i+1], k[i+1:]
	}
	if last == "..." {
		return k, ""
	}
	before, after, ok := strings.Cut(last, ".")
	if !ok {
		return k, ""
	}
	return strings.TrimSuffix(dir+before, "/"), after
}

// checkRestricted is rule 23: a declaration a Restricted entry names is
// referenced outside its own package only where an entry allows it.
func checkRestricted(r *Repo, t Tables, u *usage) []Violation {
	if len(t.Restricted) == 0 {
		return nil
	}
	byKey := map[string][]int{}
	for i, e := range t.Restricted {
		byKey[e.Key] = append(byKey[e.Key], i)
	}

	// Which declarations exist, methods included.
	exists := func(key string) {
		for _, i := range byKey[key] {
			u.restricted.found[i] = true
		}
	}
	for _, p := range r.SortedPkgs() {
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			obj := scope.Lookup(name)
			exists(objKey(r, obj))
			tn, ok := obj.(*types.TypeName)
			if !ok {
				continue
			}
			if n, ok := types.Unalias(tn.Type()).(*types.Named); ok {
				for m := range n.Methods() {
					exists(objKey(r, m))
				}
				if it, ok := n.Underlying().(*types.Interface); ok {
					for m := range it.ExplicitMethods() {
						exists(objKey(r, m))
					}
				}
			}
		}
	}

	var vs []Violation
	for _, p := range r.SortedPkgs() {
		for _, f := range p.Files {
			test := f.Test || p.TestCode
			// f.Info is the whole package variant's: walk f's own syntax.
			var ids []*ast.Ident
			ast.Inspect(f.AST, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					ids = append(ids, id)
				}
				return true
			})
			for _, id := range ids {
				obj := f.Info.Uses[id]
				if obj == nil || obj.Pkg() == nil || r.Local(obj.Pkg().Path()) == nil {
					continue
				}
				if v, ok := obj.(*types.Var); ok && pkgVar(v) == nil {
					continue // a field, which has no declaration key
				}
				key := objKey(r, obj)
				entries := byKey[key]
				if len(entries) == 0 || r.Rel(obj.Pkg().Path()) == p.Rel {
					continue // not restricted, or used in its own package
				}
				allowed := false
				decl := ""
				if test {
					for _, i := range entries {
						for j, pat := range t.Restricted[i].Tests {
							if engine.Match(pat, p.Rel) {
								u.restricted.tests[i][j] = true
								allowed = true
							}
						}
					}
				} else {
					decl = enclosingDecl(r, f, id.Pos())
					for _, i := range entries {
						for j, pat := range t.Restricted[i].In {
							if (declPattern(pat) && pat == decl) || (!declPattern(pat) && engine.Match(pat, p.Rel)) {
								u.restricted.in[i][j] = true
								allowed = true
							}
						}
					}
				}
				if allowed {
					continue
				}
				where := "test code of " + p.Rel
				fix := fmt.Sprintf("do not use %s here; if this use is a real exception, add a Restricted entry for it with Tests naming %s, with why", key, p.Rel)
				if !test {
					where = decl
					if where == "" {
						where = "package " + p.Rel
					}
					fix = fmt.Sprintf("do not use %s here; if this use is a real exception, add a Restricted entry for it with In naming %s, with why", key, where)
				}
				vs = append(vs, Violation{Rule: "23", Check: "restricted", Pos: r.Pos(id.Pos()), Pkg: p.Rel,
					Msg: fmt.Sprintf("%s references %s, which is restricted, and no Restricted entry allows it here", where, key),
					Fix: fix})
			}
		}
	}
	return vs
}

// staleRestricted reports the Restricted entries that name no declaration,
// and the patterns that allow nothing.
func (u *usage) staleRestricted(t Tables) []Violation {
	var vs []Violation
	stale := func(msg string) {
		vs = append(vs, Violation{Rule: "23", Check: "restricted", Msg: msg,
			Fix: "remove it; an exception does not outlive its reason"})
	}
	for i, e := range t.Restricted {
		if !u.restricted.found[i] {
			stale(fmt.Sprintf("stale Restricted entry %q: no such declaration in the Go module", e.Key))
			continue
		}
		for j, used := range u.restricted.in[i] {
			if !used {
				stale(fmt.Sprintf("stale Restricted entry %q: nothing its In pattern %q matches references it", e.Key, e.In[j]))
			}
		}
		for j, used := range u.restricted.tests[i] {
			if !used {
				stale(fmt.Sprintf("stale Restricted entry %q: no test code its Tests pattern %q matches references it", e.Key, e.Tests[j]))
			}
		}
	}
	return vs
}

// validateRestricted checks the Restricted table without loading code.
func validateRestricted(t Tables) []Violation {
	var vs []Violation
	bad := func(msg, fix string) {
		vs = append(vs, Violation{Rule: "23", Check: "restricted", Msg: msg, Fix: fix})
	}
	for _, e := range t.Restricted {
		if pkg, name := splitDeclKey(e.Key); name == "" || strings.Contains(pkg, "*") || strings.Contains(pkg, "...") {
			bad(fmt.Sprintf("Restricted entry %q: not a declaration key", e.Key),
				"name a declaration of the Go module, such as internal/kernel/workspace.All")
		}
		for _, p := range e.In {
			if pkg, name := splitDeclKey(p); name != "" {
				if pkg != "" { // "" is the root package: .Func
					if err := engine.ValidDir(pkg); err != nil {
						bad(fmt.Sprintf("Restricted entry %q: In %q: %v", e.Key, p, err), "fix the declaration key")
					}
				}
				continue
			}
			if err := engine.ValidPattern(p, false); err != nil {
				bad(fmt.Sprintf("Restricted entry %q: %v", e.Key, err), "fix the pattern")
			}
		}
		for _, p := range e.Tests {
			if err := engine.ValidPattern(p, false); err != nil {
				bad(fmt.Sprintf("Restricted entry %q: Tests: %v", e.Key, err), "fix the pattern")
			}
		}
		if e.Why == "" {
			vs = append(vs, Violation{Rule: "tables", Check: "tables",
				Msg: fmt.Sprintf("Restricted entry %q has no Why", e.Key), Fix: "say why"})
		}
	}
	return vs
}

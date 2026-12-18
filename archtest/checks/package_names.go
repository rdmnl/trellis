package checks

import (
	"fmt"
	"strings"
)

// catchAll are rule 17's names.
var catchAll = setOf("util", "utils", "common", "misc", "helper", "helpers", "base", "shared", "lib",
	"types", "model", "models")

// checkPackageNames is rule 17: no package clause, and no last element of a
// package's import path, is a catch-all name.
func checkPackageNames(r *Repo) []Violation {
	var vs []Violation
	fix := "name the package after what it does, and move each piece to the package that owns it"
	for _, p := range r.SortedPkgs() {
		last := lastElem(r, p)
		if catchAll[last] {
			vs = append(vs, Violation{Rule: "17", Check: "package_names", Pkg: p.Rel, Pos: pkgPosAny(r, p),
				Msg: fmt.Sprintf("the package's import path ends in %q, a catch-all name", last), Fix: fix})
		}
		seen := map[string]bool{}
		for _, f := range p.Files {
			name := f.AST.Name.Name
			if f.Test {
				name = strings.TrimSuffix(name, "_test")
			}
			if !catchAll[name] || name == last || seen[name] {
				continue
			}
			seen[name] = true
			vs = append(vs, Violation{Rule: "17", Check: "package_names", Pkg: p.Rel, Pos: r.Pos(f.AST.Name.Pos()),
				Msg: fmt.Sprintf("package clause %q is a catch-all name", f.AST.Name.Name), Fix: fix})
		}
	}
	return vs
}

// pkgPosAny is the package clause of p's first non-test file, or of its
// first file.
func pkgPosAny(r *Repo, p *Package) string {
	if pos := pkgPos(r, p); pos != "" {
		return pos
	}
	if len(p.Files) > 0 {
		return r.Pos(p.Files[0].AST.Package)
	}
	return ""
}

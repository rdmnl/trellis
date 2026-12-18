package checks

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// checkCmd is rule 7: a cmd package only starts the program. With asg nil
// (a library) only "no package main outside test code" is checked.
func checkCmd(r *Repo, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		if p.TestCode {
			continue
		}
		inCmd := engine.Under(p.Rel, "cmd")
		if p.Name == "main" && (!inCmd || asg == nil) {
			vs = append(vs, Violation{Rule: "7", Check: "cmd", Pkg: p.Rel, Pos: pkgPos(r, p),
				Msg: "package main outside cmd/",
				Fix: "a program's main package is cmd/<name>; a helper binary of development goes under tools/"})
			continue
		}
		if !inCmd || asg == nil {
			continue
		}
		elems := strings.Split(p.Rel, "/")
		if len(elems) != 2 {
			vs = append(vs, Violation{Rule: "7", Check: "cmd", Pkg: p.Rel, Pos: pkgPos(r, p),
				Msg: "a package under cmd/ is exactly cmd/<name>",
				Fix: "move this code into a root package (or below) and import it from cmd/<name>"})
			continue
		}
		if p.Name != "main" {
			vs = append(vs, Violation{Rule: "7", Check: "cmd", Pkg: p.Rel, Pos: pkgPos(r, p),
				Msg: fmt.Sprintf("cmd/%s is package %s, not package main", elems[1], p.Name),
				Fix: "cmd/<name> holds only package main"})
		}
		for _, f := range p.NonTestFiles() {
			if filepath.Base(f.Name) == "main.go" {
				vs = append(vs, mainDecls(r, p, f)...)
			}
		}
	}
	if asg == nil {
		return vs
	}
	// The files on disk, whatever their build constraints.
	cmdDir := filepath.Join(r.Root, "cmd")
	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		return vs
	}
	for _, e := range entries {
		if !e.IsDir() {
			if strings.HasSuffix(e.Name(), ".go") {
				vs = append(vs, Violation{Rule: "7", Check: "cmd", Pos: "cmd/" + e.Name(),
					Msg: "a .go file directly in cmd/",
					Fix: "put the program in cmd/<name>/main.go"})
			}
			continue
		}
		sub, err := os.ReadDir(filepath.Join(cmdDir, e.Name()))
		if err != nil {
			continue
		}
		for _, s := range sub {
			n := s.Name()
			if s.IsDir() || !strings.HasSuffix(n, ".go") || n == "main.go" || n == "main_test.go" {
				continue
			}
			vs = append(vs, Violation{Rule: "7", Check: "cmd", Pkg: "cmd/" + e.Name(), Pos: "cmd/" + e.Name() + "/" + n,
				Msg: fmt.Sprintf("cmd/%s holds %s; its Go files are main.go and main_test.go only", e.Name(), n),
				Fix: "move the code into a root package, where it can be tested"})
		}
	}
	return vs
}

// mainDecls: main.go declares only func main and package-level string
// variables with no initializer.
func mainDecls(r *Repo, p *Package, f *File) []Violation {
	var vs []Violation
	bad := func(pos token.Pos, what string) {
		vs = append(vs, Violation{Rule: "7", Check: "cmd", Pkg: p.Rel, Pos: r.Pos(pos),
			Msg: "main.go declares " + what + "; it declares only func main (and link-time string variables with no initializer)",
			Fix: "move it into the composition root (a root package); main only calls root and handles its error"})
	}
	for _, d := range f.AST.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil || d.Name.Name != "main" {
				bad(d.Pos(), "function "+d.Name.Name)
			}
		case *ast.GenDecl:
			switch d.Tok {
			case token.IMPORT:
			case token.VAR:
				for _, s := range d.Specs {
					vspec := s.(*ast.ValueSpec)
					for _, id := range vspec.Names {
						obj := f.Info.Defs[id]
						isString := obj != nil && types.Identical(obj.Type(), types.Typ[types.String])
						if len(vspec.Values) > 0 || vspec.Type == nil || !isString || id.Name == "_" {
							bad(id.Pos(), "variable "+id.Name)
						}
					}
				}
			default:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						bad(s.Pos(), "type "+s.Name.Name)
					case *ast.ValueSpec:
						for _, id := range s.Names {
							bad(id.Pos(), "constant "+id.Name)
						}
					}
				}
			}
		}
	}
	return vs
}

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
)

// constImporter imports, for constValues, a stand-in for each package an
// app's constants use: package time's units (timeOnly), and a package of
// the project as its own constants and types, type checked from its source
// the same way. A job's tries may then be the domain's ("ImportAttempts =
// domain.ImportTries + 4"); a constant that uses anything else still has
// no value.
func (p *project) constImporter() types.Importer {
	return &projectConsts{p: p, pkgs: map[string]*types.Package{}}
}

type projectConsts struct {
	p    *project
	pkgs map[string]*types.Package
}

func (c *projectConsts) Import(path string) (*types.Package, error) {
	if path == "time" {
		return timeOnly{}.Import(path)
	}
	rel, ok := strings.CutPrefix(path, c.p.modPath+"/")
	if !ok {
		return nil, fmt.Errorf("only time's units and the project's own constants are known")
	}
	if pkg, ok := c.pkgs[path]; ok {
		if pkg == nil {
			return nil, fmt.Errorf("%s imports itself", path)
		}
		return pkg, nil
	}
	c.pkgs[path] = nil // an import cycle stops here
	names, err := filepath.Glob(filepath.Join(c.p.root, filepath.FromSlash(rel), "*.go"))
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		decls := &ast.File{Name: f.Name}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && (g.Tok == token.IMPORT || g.Tok == token.CONST || g.Tok == token.TYPE) {
				decls.Decls = append(decls.Decls, g)
			}
		}
		files = append(files, decls)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no Go files in %s", rel)
	}
	conf := types.Config{Importer: c, Error: func(error) {}}
	// The files hold only constants and types, so some do not check (a type
	// using a package that is not known): what does not check has no value,
	// and the rest keep theirs.
	pkg, err := conf.Check(path, fset, files, nil)
	if pkg == nil {
		return nil, fmt.Errorf("type check %s: %w", path, err)
	}
	pkg.MarkComplete()
	c.pkgs[path] = pkg
	return pkg, nil
}

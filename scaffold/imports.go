package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// groupImports returns a Go file with the imports of its one import block
// in the groups and the order the shared lint configuration wants (gci):
// the standard library's, other modules', then the project's own, modPath,
// each sorted by path. Templates list a module's imports in a fixed order,
// and the overlay's are sorted for this module's path and the word tenant:
// neither is the order of every project. A file with more than one import
// declaration, or with comments among its imports, is left as it is.
func groupImports(src []byte, modPath string) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if len(f.Decls) != 1 || len(f.Imports) < 2 {
		return src, nil
	}
	block := f.Decls[0].(*ast.GenDecl)
	for _, c := range f.Comments {
		if c.Pos() > block.Pos() && c.Pos() < block.End() {
			return src, nil
		}
	}
	var groups [3][]*ast.ImportSpec
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			return nil, err
		}
		first, _, _ := strings.Cut(path, "/")
		switch {
		case path == modPath || strings.HasPrefix(path, modPath+"/"):
			groups[2] = append(groups[2], imp)
		case strings.Contains(first, "."):
			groups[1] = append(groups[1], imp)
		default:
			groups[0] = append(groups[0], imp)
		}
	}
	var b bytes.Buffer
	b.Write(src[:fset.Position(block.Pos()).Offset])
	b.WriteString("import (\n")
	for i, g := range groups {
		slices.SortStableFunc(g, func(x, y *ast.ImportSpec) int { return strings.Compare(x.Path.Value, y.Path.Value) })
		if len(g) > 0 && i > 0 {
			b.WriteString("\n")
		}
		for _, imp := range g {
			if imp.Name != nil {
				b.WriteString(imp.Name.Name + " ")
			}
			b.WriteString(imp.Path.Value + "\n")
		}
	}
	b.WriteString(")")
	b.Write(src[fset.Position(block.End()).Offset:])
	out, err := format.Source(b.Bytes())
	if err != nil {
		return nil, fmt.Errorf("group the imports: %w", err)
	}
	return out, nil
}

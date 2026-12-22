package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A stand-in is a local implementation of a gateway's port, in
// adapter/gateway/<g>/standin: what STANDINS puts in the gateway's place, to
// run a use case without the outside service. The port's one test,
// adapter/gateway/<g>/<g>test, is run by the gateway's tests and the
// stand-in's, so the two cannot drift apart.

// standinData is what the stand-in templates see.
type standinData struct {
	Imp, M, G string
	Port      string   // the port's name in app
	Std       []string // the stand-in's standard-library imports, besides log/slog
	Others    []string // its imports of other modules
	Local     []string // its imports of this module, besides app
	Methods   string   // the port's methods, as stubs
	NewCall   string   // how a test builds the gateway: New(…)
	NewErr    bool     // the gateway's New returns an error too
	External  bool     // the gateway's test file is package <g>_test
}

// addStandin gives gateway g of module m a stand-in.
func (p *project) addStandin(m, g string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	gwDir := p.moduleFile(m, "internal", "adapter", "gateway", g)
	if !exists(gwDir) {
		return fmt.Errorf("module %s has no gateway %s (scaffold gateway %s %s adds one)", m, g, m, g)
	}
	dir := filepath.Join(gwDir, "standin")
	if exists(dir) {
		return fmt.Errorf("gateway %s of module %s already has a stand-in", g, m)
	}
	gw, err := gatewayNewOf(gwDir, m, g, false)
	if err != nil {
		return seeDocs("gateways", err)
	}
	port, err := gatewayPort(p.moduleFile(m, "internal", "app"), m, g)
	if err != nil {
		return seeDocs("gateways", err)
	}
	d := standinData{Imp: p.modPath, M: m, G: g, Port: port, NewErr: gw.Err}
	imports, methods, err := portStubs(p.moduleFile(m, "internal", "app"), d.Port)
	if err != nil {
		return seeDocs("gateways", err)
	}
	d.Methods = methods
	d.Std, d.Others, d.Local = importGroups(imports, p.modPath)
	args := "slog.New(slog.DiscardHandler)"
	switch {
	case gw.ownParam:
		args = "Settings{}, " + args
	case gw.Settings:
		args = "app.Settings{}, " + args
	}
	d.NewCall = "New(" + args + ")"
	if err := p.create(filepath.Join(dir, "standin.go"), "standin", tmplStandin, d); err != nil {
		return err
	}
	if err := p.create(filepath.Join(dir, "standin_test.go"), "standin_test", tmplStandinTest, d); err != nil {
		return err
	}
	if suite := filepath.Join(gwDir, g+"test", g+"test.go"); !exists(suite) {
		if err := p.create(suite, "porttest", tmplPortTest, d); err != nil {
			return err
		}
	}
	if err := p.addGatewayPortTest(gwDir, d); err != nil {
		return err
	}
	for _, name := range []string{filepath.Join(dir, "standin.go")} {
		if err := p.formatFile(name); err != nil {
			return err
		}
	}
	return p.sync()
}

// addGatewayPortTest makes the gateway's tests run the port's test: it
// writes <g>_test.go, or adds TestPort to it.
func (p *project) addGatewayPortTest(gwDir string, d standinData) error {
	name := filepath.Join(gwDir, d.G+"_test.go")
	if !exists(name) {
		return p.create(name, "gateway_test", tmplGatewayPortTest, d)
	}
	ok, err := callsPortTest(gwDir, d.G)
	if err != nil || ok {
		return err
	}
	f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly)
	if err != nil {
		return err
	}
	d.External = strings.HasSuffix(f.Name.Name, "_test")
	if d.External {
		d.NewCall = d.G + "." + d.NewCall
		d.NewCall = strings.Replace(d.NewCall, "(Settings{}", "("+d.G+".Settings{}", 1)
	}
	text, err := render("gateway_porttest", tmplGatewayPortTestFunc, d)
	if err != nil {
		return err
	}
	src, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err := p.writeFile(name, append(append(src, '\n'), text...)); err != nil {
		return err
	}
	imports := []string{"testing", "log/slog", d.Imp + "/internal/modules/" + d.M + "/internal/app",
		d.Imp + "/internal/modules/" + d.M + "/internal/adapter/gateway/" + d.G + "/" + d.G + "test"}
	if d.External {
		imports = append(imports, d.Imp+"/internal/modules/"+d.M+"/internal/adapter/gateway/"+d.G)
	}
	if err := p.addImports(name, imports...); err != nil {
		return err
	}
	p.note("updated", name)
	return nil
}

// importGroups splits import paths into the linter's groups (gci's
// standard, default and localmodule sections): the standard library's,
// other modules', and those of the module local.
func importGroups(paths []string, local string) (std, others, own []string) {
	for _, spec := range paths {
		path := strings.Trim(spec[strings.Index(spec, `"`)+1:], `"`)
		switch {
		case path == local || strings.HasPrefix(path, local+"/"):
			own = append(own, spec)
		case strings.Contains(strings.Split(path, "/")[0], "."):
			others = append(others, spec)
		default:
			std = append(std, spec)
		}
	}
	return std, others, own
}

// addImports adds paths to the imports of the Go file name, and rewrites
// its import block in the linter's groups: the standard library's, other
// modules', then the project's own.
func (p *project) addImports(name string, paths ...string) error {
	src, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
	if err != nil {
		return err
	}
	specs := map[string]string{} // path: its spec, with its name
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value) //nolint:errcheck // the parser checked it
		specs[path] = imp.Path.Value
		if imp.Name != nil {
			specs[path] = imp.Name.Name + " " + imp.Path.Value
		}
	}
	for _, path := range paths {
		if _, ok := specs[path]; !ok {
			specs[path] = strconv.Quote(path)
		}
	}
	std, others, own := importGroups(slices.Sorted(maps.Keys(specs)), p.modPath)
	var groups []string
	for _, g := range [][]string{std, others, own} {
		if len(g) == 0 {
			continue
		}
		lines := make([]string, len(g))
		for i, path := range g {
			lines[i] = "\t" + specs[path]
		}
		groups = append(groups, strings.Join(lines, "\n"))
	}
	block := "import (\n" + strings.Join(groups, "\n\n") + "\n)"
	from := fset.Position(f.Name.End()).Offset
	to := from
	if n := len(f.Decls); n > 0 {
		from, to = fset.Position(f.Decls[0].Pos()).Offset, fset.Position(f.Decls[n-1].End()).Offset
		block = strings.TrimLeft(block, "\n")
	} else {
		block = "\n\n" + block
	}
	out := append(append(append([]byte(nil), src[:from]...), block...), src[to:]...)
	if err := p.writeFile(name, out); err != nil {
		return err
	}
	return p.formatFile(name)
}

// portStubs finds the interface port in the app package in dir, and writes
// a stub of each of its methods for the stand-in: it logs the call and
// returns zero values. The methods of the interfaces it embeds that the app
// package declares are its own; an interface of another package's
// (io.Closer) is refused. It returns the imports the stubs need.
func portStubs(dir, port string) ([]string, string, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return nil, "", err
	}
	ifaces := map[string]appInterface{} // the app's interfaces, by name
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, "", err
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				it, ok := ts.Type.(*ast.InterfaceType)
				if !ok {
					if ts.Name.Name == port {
						return nil, "", fmt.Errorf("app.%s is not an interface: a gateway's port is", port)
					}
					continue
				}
				ifaces[ts.Name.Name] = appInterface{fset: fset, file: f, it: it}
			}
		}
	}
	if _, ok := ifaces[port]; !ok {
		return nil, "", fmt.Errorf("the app declares no port %s (scaffold gateway declares it in internal/app/ports.go)", port)
	}
	var methods []portMethod
	seen := map[string]bool{}
	if err := collectMethods(ifaces, port, []string{port}, seen, &methods); err != nil {
		return nil, "", err
	}
	return stubsOf(methods)
}

// appInterface is an interface type the app package declares, with the
// file that declares it.
type appInterface struct {
	fset *token.FileSet
	file *ast.File
	it   *ast.InterfaceType
}

// portMethod is a method of a port, with the file that declares it, whose
// imports its signature uses.
type portMethod struct {
	fset  *token.FileSet
	file  *ast.File
	field *ast.Field
}

// collectMethods appends the methods of the app's interface name, and of
// the app's interfaces it embeds, to methods; path is how name was reached
// from the port, for the errors.
func collectMethods(ifaces map[string]appInterface, name string, path []string, seen map[string]bool, methods *[]portMethod) error {
	ai := ifaces[name]
	for _, m := range ai.it.Methods.List {
		if _, ok := m.Type.(*ast.FuncType); ok && len(m.Names) == 1 {
			if !seen[m.Names[0].Name] {
				seen[m.Names[0].Name] = true
				*methods = append(*methods, portMethod{fset: ai.fset, file: ai.file, field: m})
			}
			continue
		}
		id, ok := m.Type.(*ast.Ident)
		if _, declared := ifaces[nodeText(ai.fset, m.Type)]; !ok || !declared {
			return fmt.Errorf("the port embeds %s, which is not an interface the app declares: write the stand-in's methods of it by hand, or list them in the port", nodeText(ai.fset, m.Type))
		}
		if slices.Contains(path, id.Name) {
			return fmt.Errorf("the port embeds %s in itself (%s)", id.Name, strings.Join(append(path, id.Name), " embeds "))
		}
		if err := collectMethods(ifaces, id.Name, append(slices.Clone(path), id.Name), seen, methods); err != nil {
			return err
		}
	}
	return nil
}

func stubsOf(methods []portMethod) ([]string, string, error) {
	used := map[string]string{} // a package's name: its path
	var b bytes.Buffer
	for _, pm := range methods {
		fset, m := pm.fset, pm.field
		pkgs := map[string]string{} // an import's name in the method's file: its path
		for _, imp := range pm.file.Imports {
			path, _ := strconv.Unquote(imp.Path.Value) //nolint:errcheck // the parser checked it
			n := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				n = imp.Name.Name
			}
			pkgs[n] = path
		}
		ft, ok := m.Type.(*ast.FuncType)
		if !ok {
			continue // collectMethods keeps only methods
		}
		var ctx *ast.Ident
		for _, prm := range ft.Params.List {
			if len(prm.Names) == 0 {
				prm.Names = []*ast.Ident{ast.NewIdent("_")}
			}
			if sel, ok := prm.Type.(*ast.SelectorExpr); ok && nodeText(fset, sel) == "context.Context" && prm.Names[0].Name != "_" {
				ctx = prm.Names[0]
			}
		}
		if ft.Results != nil {
			for _, r := range ft.Results.List {
				if len(r.Names) == 0 {
					r.Names = []*ast.Ident{ast.NewIdent("_")}
				}
			}
		}
		freeReceiver(ft)
		mentioned := map[string]bool{}
		qualify(ft, mentioned)
		for n := range mentioned {
			path, ok := pkgs[n]
			if !ok {
				return nil, "", fmt.Errorf("the port's method %s mentions %s, which its file does not import", m.Names[0].Name, n)
			}
			if other, ok := used[n]; ok && other != path {
				return nil, "", fmt.Errorf("the port's methods name two packages %s (%s and %s): write the stand-in's methods by hand", n, other, path)
			}
			used[n] = path
		}
		sig := nodeText(fset, ft)
		fmt.Fprintf(&b, "\n// %s logs the call and returns zero values: write what stands in for\n// the service.\n", m.Names[0].Name)
		fmt.Fprintf(&b, "func (s *Standin) %s%s {\n", m.Names[0].Name, strings.TrimPrefix(sig, "func"))
		if ctx != nil {
			fmt.Fprintf(&b, "\ts.logger.InfoContext(%s, %q)\n", ctx.Name, "stand-in: "+m.Names[0].Name)
		} else {
			fmt.Fprintf(&b, "\ts.logger.Info(%q)\n", "stand-in: "+m.Names[0].Name)
		}
		b.WriteString("\treturn\n}\n")
	}
	var imports []string // specs: a name, when it is not the path's last element, and the path
	for _, n := range slices.SortedFunc(maps.Keys(used), func(a, b string) int { return strings.Compare(used[a], used[b]) }) {
		spec := strconv.Quote(used[n])
		if n != used[n][strings.LastIndex(used[n], "/")+1:] {
			spec = n + " " + spec
		}
		imports = append(imports, spec)
	}
	return imports, b.String(), nil
}

// freeReceiver renames a parameter or result of ft named s, the stand-in's
// receiver: a method may not declare both.
func freeReceiver(ft *ast.FuncType) {
	taken := map[string]bool{}
	var s *ast.Ident
	for _, l := range []*ast.FieldList{ft.Params, ft.Results} {
		if l == nil {
			continue
		}
		for _, f := range l.List {
			for _, n := range f.Names {
				taken[n.Name] = true
				if n.Name == "s" {
					s = n
				}
			}
		}
	}
	if s == nil {
		return
	}
	for i := 1; taken[s.Name]; i++ {
		s.Name = fmt.Sprintf("s%d", i)
	}
}

// qualify rewrites, in ft, each exported name of the app package to app.Name,
// and records the packages ft mentions.
func qualify(ft *ast.FuncType, used map[string]bool) {
	var expr func(e ast.Expr) ast.Expr
	fields := func(l *ast.FieldList) {
		if l == nil {
			return
		}
		for _, f := range l.List {
			f.Type = expr(f.Type)
		}
	}
	expr = func(e ast.Expr) ast.Expr {
		switch t := e.(type) {
		case *ast.Ident:
			if ast.IsExported(t.Name) {
				return &ast.SelectorExpr{X: ast.NewIdent("app"), Sel: t}
			}
		case *ast.SelectorExpr:
			if id, ok := t.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		case *ast.StarExpr:
			t.X = expr(t.X)
		case *ast.ArrayType:
			t.Elt = expr(t.Elt)
		case *ast.Ellipsis:
			t.Elt = expr(t.Elt)
		case *ast.MapType:
			t.Key, t.Value = expr(t.Key), expr(t.Value)
		case *ast.ChanType:
			t.Value = expr(t.Value)
		case *ast.FuncType:
			fields(t.Params)
			fields(t.Results)
		case *ast.IndexExpr:
			t.X, t.Index = expr(t.X), expr(t.Index)
		case *ast.IndexListExpr:
			t.X = expr(t.X)
			for i := range t.Indices {
				t.Indices[i] = expr(t.Indices[i])
			}
		}
		return e
	}
	fields(ft.Params)
	fields(ft.Results)
}

func nodeText(fset *token.FileSet, n ast.Node) string {
	var b bytes.Buffer
	printer.Fprint(&b, fset, n)
	return b.String()
}

const tmplStandin = `// Package standin stands in for the {{.M}} module's {{.G}} gateway: it
// implements app.{{.Port}} without the outside service, so that a use case
// runs on a laptop or in a command with STANDINS={{.M}}/{{.G}}. Each method
// logs its call and returns zero values until written: write to a local
// folder, answer from canned data, never reach the service. It passes the
// port's test, {{.G}}test.Port, as the gateway does.
//
// What a stand-in is, and where it runs: go tool scaffold docs gateways.
package standin

import (
	"log/slog"
{{- range .Std}}
	{{.}}
{{- end}}
{{- if .Others}}
{{range .Others}}
	{{.}}
{{- end}}
{{- end}}

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
{{- range .Local}}
	{{.}}
{{- end}}
)

// Standin is the {{.G}} gateway's stand-in.
type Standin struct {
	logger *slog.Logger
}

var _ app.{{.Port}} = (*Standin)(nil)

// New returns the Standin. Like a gateway's, New may take Settings of this
// package's own (a folder to write to, read from
// {{upper .M}}_{{upper .G}}_STANDIN_<FIELD>), and return an error.
func New(logger *slog.Logger) *Standin {
	return &Standin{logger: logger}
}
{{.Methods}}`

const tmplStandinTest = `package standin

import (
	"log/slog"
	"testing"

	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/gateway/{{.G}}/{{.G}}test"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// TestPort: the stand-in keeps the port's promises, as the gateway does.
func TestPort(t *testing.T) {
	{{.G}}test.Port(t, func(t *testing.T) app.{{.Port}} {
		return New(slog.New(slog.DiscardHandler))
	})
}
`

const tmplPortTest = `// Package {{.G}}test is the test of the {{.M}} module's {{.Port}} port: what
// every implementation of it promises, so that the {{.G}} gateway and its
// stand-in behave alike. The tests of both run Port; sync refuses a
// stand-in when either does not.
package {{.G}}test

import (
	"testing"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// Port tests the implementation newPort builds, a new one for each case.
// Test what the app relies on (what a call returns, the errors it reports,
// such as an unknown ID), never how the service is reached.
func Port(t *testing.T, newPort func(t *testing.T) app.{{.Port}}) {
	t.Helper()
	t.Run("builds", func(t *testing.T) {
		if newPort(t) == nil {
			t.Fatal("newPort built nil")
		}
	})
}
`

const tmplGatewayPortTest = `package {{.G}}

import (
	"log/slog"
	"testing"

	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/gateway/{{.G}}/{{.G}}test"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)
` + tmplGatewayPortTestFunc

const tmplGatewayPortTestFunc = `
// TestPort: the gateway keeps the port's promises, as its stand-in does.
// Point its settings at a fake of the service (httptest.NewServer) or a
// sandbox of it.
func TestPort(t *testing.T) {
	{{.G}}test.Port(t, func(t *testing.T) app.{{.Port}} {
{{- if .NewErr}}
		g, err := {{.NewCall}}
		if err != nil {
			t.Fatal(err)
		}
		return g
{{- else}}
		return {{.NewCall}}
{{- end}}
	})
}
`

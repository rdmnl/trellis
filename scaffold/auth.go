package main

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The auth capability: a platform middleware verifies each request's token
// and puts its caller (kernel/caller) in the context; every route says who
// may call it (auth.Required, auth.Public or auth.Anonymous); modules
// declare the scopes their routes require. Enabling it creates internal/platform/auth; that
// directory is what says it is enabled.

// jwx is the JWT library internal/platform/auth verifies tokens with, at the
// version the overlay is tested with (the scaffold's go.mod requires the
// same: TestJWXVersion).
const (
	jwxModule  = "github.com/lestrrat-go/jwx/v4"
	jwxVersion = "v4.7.2"
)

func (p *project) auth() bool {
	return exists(p.file("internal", "platform", "auth"))
}

// enableAuth turns the auth capability on.
func (p *project) enableAuth() error {
	if p.auth() {
		return fmt.Errorf("auth is already enabled")
	}
	if err := p.checkArchtestTest(); err != nil {
		return err
	}
	if err := os.MkdirAll(p.file("internal", "platform", "auth"), 0o755); err != nil {
		return err
	}
	// sync raises archtest to the version whose rule 23 (Restricted) the
	// generated tables use.
	if err := p.goCmd("get", jwxModule+"@"+jwxVersion); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", p.file("go.mod"))
	return nil
}

// checkArchtestTest refuses an internal/archtest/archtest_test.go that does
// not run the scaffold's generated checks: one made by an older scaffold.
func (p *project) checkArchtestTest() error {
	name := p.file("internal", "archtest", "archtest_test.go")
	src, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		return nil // sync creates it
	}
	if err != nil {
		return err
	}
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	uses := false
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "generatedChecks" {
			uses = true
		}
		return !uses
	})
	if !uses {
		return fmt.Errorf("internal/archtest/archtest_test.go does not run the scaffold's generated checks "+
			"(every code a client sees is declared; with postgres, a module's SQL stays in its role; with auth, every route says who may call it): "+
			"pass them to archtest.Run, as in\n\n\t%s",
			"archtest.Run(t, archtest.Merge(generated, own), append(generatedChecks, checks...)...)")
	}
	return nil
}

// syncScopes writes internal/kernel/scopes: every scope of every module, as
// a kernel constant, which any module may import. A module that grants the
// scopes of others (a token issuer, below the modules that declare them,
// whose contracts it may not import) names them so, never by text.
func (p *project) syncScopes(mods []string) error {
	type kernelScope struct{ Name, Value, Module, Const, Doc string }
	var all []kernelScope
	seen := map[string]string{}
	for _, m := range mods {
		scopes, err := p.scopesOf(m)
		if err != nil {
			return err
		}
		for _, s := range scopes {
			name := kernelScopeName(m, s.Value)
			if other, ok := seen[name]; ok {
				return fmt.Errorf("scopes %s and %s would both be scopes.%s in internal/kernel/scopes: rename one", other, s.Value, name)
			}
			seen[name] = s.Value
			all = append(all, kernelScope{Name: name, Value: s.Value, Module: m, Const: s.Const, Doc: s.Doc})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Value < all[j].Value })
	return p.generate(p.file("internal", "kernel", "scopes", "scopes_gen.go"), "kernel_scopes", tmplKernelScopes, struct {
		Imp    string
		Scopes []kernelScope
	}{p.modPath, all})
}

// kernelScopeName is the name of scope value of module m in
// internal/kernel/scopes: orders:read is OrdersRead.
func kernelScopeName(m, value string) string {
	return exported(m) + strings.TrimPrefix(scopeConst(strings.TrimPrefix(value, m+":")), "Scope")
}

const tmplKernelScopes = `// Package scopes lists every scope the service's modules declare, as
// written in their contracts (scaffold scope), for a module that grants
// them: a token issuer sits below the modules whose scopes it grants, and
// may not import their contracts, but may import the kernel. scaffold sync
// keeps it in step with the contracts.
package scopes

import "{{.Imp}}/internal/kernel/caller"
{{- if .Scopes}}

// Every scope of the service's modules.
const (
{{- range .Scopes}}
	// {{.Name}} is {{.Module}}.{{.Const}}{{if .Doc}}: {{.Doc}}{{end}}
	{{.Name}} caller.Scope = {{quote .Value}}
{{- end}}
)
{{- end}}

// All returns every scope of the service's modules, in order.
func All() []caller.Scope {
	return []caller.Scope{
{{- range .Scopes}}
		{{.Name}},
{{- end}}
	}
}
`

var scopeName = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)

// scopeConst names the contract's constant of scope name: read-all is
// ScopeReadAll.
func scopeConst(name string) string {
	var b strings.Builder
	b.WriteString("Scope")
	for part := range strings.SplitSeq(name, "-") {
		b.WriteString(exported(part))
	}
	return b.String()
}

// scopeInfo is a scope a module's contract declares: a constant of type
// caller.Scope whose value is "<module>:<name>".
type scopeInfo struct {
	Module, Const, Value, Doc string
	File                      string // declaring it, from the project's root, with /
}

// scopesOf lists the scopes module m's contract declares, in every
// non-test file of its package, and checks each is named after m.
func (p *project) scopesOf(m string) ([]scopeInfo, error) {
	files, err := filepath.Glob(p.moduleFile(m, "*.go"))
	if err != nil {
		return nil, err
	}
	var out []scopeInfo
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				sel, ok := vs.Type.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Scope" || fmt.Sprint(sel.X) != "caller" {
					continue
				}
				for i, id := range vs.Names {
					if i >= len(vs.Values) {
						return nil, fmt.Errorf("module %s: scope %s: give each scope its value, \"%s:<name>\"", m, id.Name, m)
					}
					var value string
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if ok && lit.Kind == token.STRING {
						value, err = strconv.Unquote(lit.Value)
					}
					if !ok || lit.Kind != token.STRING || err != nil {
						return nil, fmt.Errorf("module %s: scope %s: its value is a string literal, \"%s:<name>\"", m, id.Name, m)
					}
					rest, ok := strings.CutPrefix(value, m+":")
					if !ok || !scopeName.MatchString(rest) {
						return nil, fmt.Errorf("module %s: scope %s is %q; a module's scopes are named \"%s:<name>\", lower-case words joined by -",
							m, id.Name, value, m)
					}
					doc := vs.Doc
					if doc == nil {
						doc = gd.Doc
					}
					s := scopeInfo{Module: m, Const: id.Name, Value: value, File: p.rel(name)}
					if doc != nil {
						s.Doc = strings.Join(strings.Fields(doc.Text()), " ")
					}
					out = append(out, s)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
	for i := 1; i < len(out); i++ {
		if out[i].Value == out[i-1].Value {
			return nil, fmt.Errorf("module %s: scopes %s and %s are both %q", m, out[i-1].Const, out[i].Const, out[i].Value)
		}
	}
	return out, nil
}

// addScope declares scope name of module m: a constant Scope<Name> of type
// caller.Scope, "<m>:<name>", in the contract's scopes.go.
func (p *project) addScope(m, name string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	if !p.auth() {
		return fmt.Errorf("scopes are checked by the auth middleware: enable auth first")
	}
	if !scopeName.MatchString(name) {
		return fmt.Errorf("scope name %q: use lower-case words joined by - saying what it lets a caller do (read, write, manage-members)", name)
	}
	scopes, err := p.scopesOf(m)
	if err != nil {
		return err
	}
	d := struct {
		M, Name, Const, Value string
	}{m, name, scopeConst(name), m + ":" + name}
	for _, s := range scopes {
		if s.Value == d.Value || s.Const == d.Const {
			return fmt.Errorf("module %s already has a scope %s (%s)", m, s.Value, s.Const)
		}
	}
	file := p.moduleFile(m, "scopes.go")
	if !exists(file) {
		if err := p.create(file, "scopes", tmplScopesFile, data{Imp: p.modPath, M: m}); err != nil {
			return err
		}
	}
	if err := p.appendTo(file, "scope", tmplScope, d); err != nil {
		return err
	}
	return p.sync()
}

// printScopes writes every scope of the service and what it allows: what
// the issuer's configuration maps roles to. form is "" for a line a scope
// with its doc's first sentence, "-v" for every doc in full, "--json" for
// tools and agents.
func (p *project) printScopes(form string) error {
	mods, err := p.modules()
	if err != nil {
		return err
	}
	var all []scopeInfo
	for _, m := range mods {
		scopes, err := p.scopesOf(m)
		if err != nil {
			return err
		}
		all = append(all, scopes...)
	}
	bold := isTerminal(os.Stdout) && os.Getenv("NO_COLOR") == ""
	switch form {
	case "--json":
		return writeScopesJSON(os.Stdout, all)
	case "-v":
		writeScopesFull(os.Stdout, all, bold)
	default:
		writeScopes(os.Stdout, all, bold)
	}
	return nil
}

// allows is a scope's doc without the constant's name it begins with
// ("ScopeRead lets a caller …" is "Lets a caller …").
func (s scopeInfo) allows() string {
	doc, ok := strings.CutPrefix(s.Doc, s.Const+" ")
	if !ok || doc == "" {
		return s.Doc
	}
	return strings.ToUpper(doc[:1]) + doc[1:]
}

// summary is the first sentence of the scope's doc, as go doc reads it.
func (s scopeInfo) summary() string {
	return new(doc.Package).Synopsis(s.allows())
}

// writeScopes writes a line a scope: its value (bold, with bold) and the
// first sentence of its doc, wrapped to 80 columns in a column of its own.
func writeScopes(w io.Writer, scopes []scopeInfo, bold bool) {
	col := 0
	for _, s := range scopes {
		col = max(col, utf8.RuneCountInString(s.Value))
	}
	col += 2
	for _, s := range scopes {
		lines := wrap(s.summary(), max(80-col, 40))
		if len(lines) == 0 {
			lines = []string{"(no doc)"}
		}
		pad := strings.Repeat(" ", col-utf8.RuneCountInString(s.Value))
		fmt.Fprintf(w, "%s%s%s\n", emphasize(s.Value, bold), pad, lines[0])
		for _, line := range lines[1:] {
			fmt.Fprintf(w, "%s%s\n", strings.Repeat(" ", col), line)
		}
	}
}

// writeScopesFull writes each scope as a block: its value (bold, with
// bold) and constant, then its whole doc wrapped to 80 columns under it.
func writeScopesFull(w io.Writer, scopes []scopeInfo, bold bool) {
	for i, s := range scopes {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s  %s.%s\n", emphasize(s.Value, bold), s.Module, s.Const)
		lines := wrap(s.allows(), 80-4)
		if len(lines) == 0 {
			lines = []string{"(no doc)"}
		}
		for _, line := range lines {
			fmt.Fprintf(w, "    %s\n", line)
		}
	}
}

// writeScopesJSON writes the scopes as a JSON array, everything about each:
// where it is declared, the names code uses for it and its doc.
func writeScopesJSON(w io.Writer, scopes []scopeInfo) error {
	type scopeJSON struct {
		Scope    string `json:"scope"`
		Module   string `json:"module"`
		Constant string `json:"constant"` // in the module's contract
		Kernel   string `json:"kernel"`   // in internal/kernel/scopes, for a module granting it
		File     string `json:"file"`
		Summary  string `json:"summary"`
		Doc      string `json:"doc"`
	}
	out := make([]scopeJSON, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, scopeJSON{
			Scope:    s.Value,
			Module:   s.Module,
			Constant: s.Module + "." + s.Const,
			Kernel:   "scopes." + kernelScopeName(s.Module, s.Value),
			File:     s.File,
			Summary:  s.summary(),
			Doc:      s.allows(),
		})
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// emphasize makes s bold on a terminal, with bold.
func emphasize(s string, bold bool) string {
	if !bold {
		return s
	}
	return "\x1b[1m" + s + "\x1b[0m"
}

// wrap breaks text into lines of at most width runes, between words; a
// word longer than width has a line of its own.
func wrap(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		switch {
		case line == "":
			line = word
		case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) <= width:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// isTerminal reports whether f is a terminal rather than a pipe or file.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// authVars are the variables the auth capability reads, as scaffold env
// lists them. They are reserved whether auth is enabled or not, so that
// enabling it never takes a module's setting.
func authVars() []settingInfo {
	return []settingInfo{
		{Var: "AUTH_JWKS_URL", Type: "string", HasDefault: true, Doc: "The issuer's JWK set URL (https://…/.well-known/jwks.json); http only on localhost, 127.0.0.1 or ::1. Set it, or AUTH_PUBLIC_KEY."},
		{Var: "AUTH_PUBLIC_KEY", Type: "string", HasDefault: true, Doc: "A static public key, PEM or JWK, instead of AUTH_JWKS_URL: for local runs."},
		{Var: "AUTH_ISSUER", Type: "string", Doc: "The iss every token must have, exactly."},
		{Var: "AUTH_AUDIENCE", Type: "string", Doc: "This service's name in tokens: one of a token's aud must be it."},
		{Var: "AUTH_ALGORITHMS", Type: "[]string", Doc: "The signature algorithms accepted, comma-separated: RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, ES512, EdDSA, Ed25519."},
		{Var: "AUTH_SCOPE_CLAIM", Type: "string", Default: "scope", HasDefault: true, Doc: "The claim holding a token's scopes: a space-separated string, or an array (scp)."},
		{Var: "AUTH_COOKIE", Type: "string", HasDefault: true, Doc: "A cookie to read the token from when a request has no Authorization header; unset, none is read."},
		{Var: "AUTH_TOKEN_TYPE", Type: "string", HasDefault: true, Doc: "The typ every token's header must have, such as at+jwt, so that an ID token is not taken for an access token; unset, any."},
		{Var: "AUTH_RESOURCE", Type: "string", HasDefault: true, Doc: "The service's resource identifier, the https URL clients call it at; set, the service publishes its OAuth metadata (RFC 9728) at /.well-known/oauth-protected-resource plus the URL's path, and every 401 and 403 points to it, as MCP clients expect."},
	}
}

const tmplScopesFile = `package {{.M}}

import "{{.Imp}}/internal/kernel/caller"

// This file declares the {{.M}} module's scopes: the permissions a token
// grants for the module's routes, each "{{.M}}:<name>". A route requires
// them with auth.Required; the issuer maps a user's roles to them
// (scaffold scopes lists every scope of the service).
`

const tmplScope = `// {{.Const}} lets a caller … (say what it allows, in this first sentence:
// scaffold scopes shows it; who gets it and how routes use it after).
const {{.Const}} caller.Scope = "{{.Value}}"
`

// The generated check that routes fail closed, run by
// internal/archtest/archtest_test.go through generatedChecks.
const tmplRoutesCheck = `package archtest

import (
	"go/ast"
	"go/types"

	"github.com/rdmnl/trellis/archtest/engine"
)

// routesSayWhoMayCall is the scaffold's check of the auth capability: every
// route registered on a ServeMux, outside generated files, says who may call
// it, through auth.Required, auth.Public, auth.Optional, auth.Anonymous or
// auth.InTenant, maybe inside auth.Resource or auth.WithHeaders. So a route is
// never served to everyone by mistake. (The auth middleware also refuses,
// at run time, a route that is none of them.)
func routesSayWhoMayCall(r *engine.Repo) []engine.Violation {
	authPkg := r.ModPath + "/internal/platform/auth"
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			ast.Inspect(f.AST, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				fn := calledFunc(f.Info, call.Fun)
				if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "net/http" || (fn.Name() != "Handle" && fn.Name() != "HandleFunc") {
					return true
				}
				recv := fn.Signature().Recv()
				if recv != nil && types.TypeString(recv.Type(), nil) != "*net/http.ServeMux" {
					return true
				}
				if fn.Name() == "Handle" && recv != nil && len(call.Args) == 2 && guards(f.Info, authPkg, call.Args[1]) {
					return true
				}
				vs = append(vs, engine.Violation{Rule: "scaffold-auth", Check: "routes", Pkg: p.Rel, Pos: r.Pos(call.Pos()),
					Msg: "a route registered without saying who may call it",
					Fix: "register it with mux.Handle(pattern, auth.Required(handler, scopes...)), auth.Public(handler) for every caller, auth.Optional(handler) for a page that must answer whatever the token, auth.Anonymous(handler) for a route that takes no credential of the service's, or auth.InTenant(handler, param, scopes...) for a tenant the path names; any but Anonymous and Optional may be inside auth.Resource, and any inside auth.WithHeaders (go tool scaffold docs auth)"})
				return true
			})
		}
	}
	return vs
}

// guards reports whether e is a call of one of the auth package's route
// wrappers, maybe inside auth.Resource or auth.WithHeaders.
func guards(info *types.Info, authPkg string, e ast.Expr) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	g := calledFunc(info, call)
	if g == nil || g.Pkg() == nil || g.Pkg().Path() != authPkg {
		return false
	}
	switch g.Name() {
	case "Required", "Public", "Optional", "Anonymous", "InTenant":
		return true
	case "WithHeaders":
		return len(call.Args) == 2 && guards(info, authPkg, call.Args[1])
	case "Resource":
		if len(call.Args) != 2 || !guards(info, authPkg, call.Args[1]) {
			return false
		}
		name := calledFunc(info, ast.Unparen(call.Args[1])).Name()
		return name != "Anonymous" && name != "Optional"
	}
	return false
}

// calledFunc is the function or method e calls, when e is a call or a
// function expression; nil otherwise.
func calledFunc(info *types.Info, e ast.Expr) *types.Func {
	if call, ok := e.(*ast.CallExpr); ok {
		e = call.Fun
	}
	var id *ast.Ident
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		id = e
	case *ast.SelectorExpr:
		id = e.Sel
	default:
		return nil
	}
	fn, _ := info.Uses[id].(*types.Func)
	return fn
}
`

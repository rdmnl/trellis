package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The codes clients see (go tool scaffold docs errors). A module declares
// them in its contract, a kernel package may declare shared ones, and the
// platform has its own (internal/kernel/problem): a refusal is a sentinel
// made by one of problem's kind constructors, the code of a field is a
// constant of type problem.Code. Beside them, a reason (why something ended as
// it did, a constant of type problem.Reason) is no answer's code, but clients
// act on it too. The generated check problemCodesDeclared
// keeps every code to those declarations, so syncErrors, reading them from
// the source alone, lists every code in api/errors.yaml.

// errorsFile is where sync writes the codes, for the service's clients.
const errorsFile = "api/errors.yaml"

// kindStatus is the HTTP status of each kind of refusal, as httpjson.Status
// answers it (TestKindStatusMatchesHTTPJSON keeps them equal).
var kindStatus = map[string]int{
	"Invalid": 422, "NotFound": 404, "Conflict": 409, "Forbidden": 403,
	"Unauthenticated": 401, "PaymentRequired": 402, "RateLimited": 429, "Unavailable": 503,
}

// kindName is the name of a kind constructor's kind, as problem.Kind spells
// it: NotFound is not_found.
func kindName(constructor string) string {
	var b strings.Builder
	for i, r := range constructor {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// platformCodes are the codes the platform answers with itself, with their
// statuses, and the capability a code needs ("" for every service). Every
// other code of internal/kernel/problem is a field's.
var platformCodes = map[string]struct {
	status int
	needs  string
}{
	"invalid_input":          {422, ""},
	"internal":               {500, ""},
	"malformed_request":      {400, ""},
	"malformed_body":         {400, ""},
	"body_too_large":         {413, ""},
	"unsupported_media_type": {415, ""},
	"not_ready":              {503, ""},
	"route_not_found":        {404, ""},
	"method_not_allowed":     {405, ""},
	"token_required":         {401, "auth"},
	"invalid_token":          {401, "auth"},
	"missing_scope":          {403, "auth"},
	"auth_unavailable":       {503, "auth"},
	"wrong_tenant":           {403, "tenancy"},
	"tenant_read_only":       {403, "tenant-gate"},
}

var codeSyntax = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// errorCode is one code of api/errors.yaml.
type errorCode struct {
	code   string
	status int
	kind   string          // a refusal's kind, as problem.Kind spells it; "" for the platform's and fields'
	in     map[string]bool // "problem": a problem's own code; "field": the code of a field at fault
	by     map[string]bool // who declares it: platform, a module, kernel/<package>
	means  string
	where  string // the first declaration, for errors
}

// codeDecl is a code one package declares.
type codeDecl struct {
	code, kind, means, where string
	field                    bool
	reason                   bool // a problem.Reason, listed by who declares it
}

// syncErrors writes api/errors.yaml, every code the service declares.
func (p *project) syncErrors(mods []string) error {
	codes := map[string]*errorCode{}
	add := func(by string, d codeDecl, status int) error {
		if !codeSyntax.MatchString(d.code) {
			return seeDocs("errors", fmt.Errorf("%s: the code %q is not snake_case", d.where, d.code))
		}
		in := "problem"
		if d.field {
			in = "field"
		}
		c, ok := codes[d.code]
		if !ok {
			c = &errorCode{code: d.code, status: status, kind: d.kind, in: map[string]bool{}, by: map[string]bool{}, means: d.means, where: d.where}
			codes[d.code] = c
		}
		if c.status != status || (c.kind != "" && d.kind != "" && c.kind != d.kind) {
			return seeDocs("errors", fmt.Errorf("the code %s is a %d at %s and a %d at %s: a code has one status and one meaning, so give one of them another code",
				d.code, c.status, c.where, status, d.where))
		}
		if c.kind == "" {
			c.kind = d.kind
		}
		if c.means == "" {
			c.means = d.means
		}
		c.in[in] = true
		c.by[by] = true
		return nil
	}

	// The platform's own codes, and the fields' codes every service has.
	kernel := p.file("internal", "kernel")
	own, err := codesIn(filepath.Join(kernel, "problem"), "", true)
	if err != nil {
		return err
	}
	for _, d := range own {
		status := 422
		if pc, ok := platformCodes[d.code]; ok {
			if (pc.needs == "auth" && !p.auth()) || (pc.needs == "tenancy" && p.tenant == "") || (pc.needs == "tenant-gate" && !p.gate) {
				continue
			}
			status, d.field = pc.status, false
		}
		if err := add("platform", d, status); err != nil {
			return err
		}
	}

	// The kernel's other packages and the modules' contracts.
	problemPath := p.modPath + "/internal/kernel/problem"
	dirs := map[string]string{}
	if entries, err := os.ReadDir(kernel); err == nil {
		for _, e := range entries {
			if e.IsDir() && e.Name() != "problem" {
				dirs["kernel/"+e.Name()] = filepath.Join(kernel, e.Name())
			}
		}
	}
	for _, m := range mods {
		dirs[m] = p.moduleFile(m)
	}
	reasons := map[string]map[string]codeDecl{} // by who declares it, then by value
	for _, by := range slices.Sorted(func(yield func(string) bool) {
		for k := range dirs {
			if !yield(k) {
				return
			}
		}
	}) {
		decls, err := codesIn(dirs[by], problemPath, false)
		if err != nil {
			return err
		}
		for _, d := range decls {
			if d.reason {
				if !codeSyntax.MatchString(d.code) {
					return seeDocs("errors", fmt.Errorf("%s: the reason %q is not snake_case", d.where, d.code))
				}
				if other, ok := reasons[by][d.code]; ok {
					return seeDocs("errors", fmt.Errorf("the reason %s is declared at %s and at %s: declare it once", d.code, other.where, d.where))
				}
				if reasons[by] == nil {
					reasons[by] = map[string]codeDecl{}
				}
				reasons[by][d.code] = d
				continue
			}
			status := 422
			if !d.field {
				status = kindStatus[d.kind]
				d.kind = kindName(d.kind)
			}
			if err := add(by, d, status); err != nil {
				return err
			}
		}
	}

	var b bytes.Buffer
	b.WriteString(genHeaderHash)
	b.WriteString(`# Every code the service answers with: the code of a problem
# (application/problem+json), or of a field at fault in its errors. A client
# acts on the code, and the status that comes with it; "means" is for
# developers. scaffold sync writes this file from the codes the service
# declares (go tool scaffold docs errors).
codes:
`)
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range codes {
			if !yield(k) {
				return
			}
		}
	}) {
		c := codes[name]
		fmt.Fprintf(&b, "  %s:\n    status: %d\n", c.code, c.status)
		if c.kind != "" {
			fmt.Fprintf(&b, "    kind: %s\n", c.kind)
		}
		fmt.Fprintf(&b, "    in: [%s]\n    by: [%s]\n", strings.Join(sortedKeys(c.in), ", "), strings.Join(sortedKeys(c.by), ", "))
		if c.means != "" {
			fmt.Fprintf(&b, "    means: %s\n", strconv.Quote(c.means))
		}
	}
	if len(reasons) > 0 {
		b.WriteString(`# Why something ended as it did, by the module that declares it: the values of
# a field kept or sent with it (failure_reason), which a client acts on too.
reasons:
`)
		for _, by := range slices.Sorted(maps.Keys(reasons)) {
			fmt.Fprintf(&b, "  %s:\n", by)
			for _, r := range slices.Sorted(maps.Keys(reasons[by])) {
				fmt.Fprintf(&b, "    %s: %s\n", r, strconv.Quote(reasons[by][r].means))
			}
		}
	}
	return p.writeGenerated(p.file(filepath.FromSlash(errorsFile)), b.Bytes())
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// codesIn reads the codes a package declares in its non-test files: each
// constant of type problem.Code with its value written in it (a field's
// code) or problem.Reason, and each sentinel made by a kind constructor with its code and
// detail written in it (a refusal, its kind the constructor's name). In the
// problem package itself (self), the constants only. problemPath is the
// problem package's import path.
func codesIn(dir, problemPath string, self bool) ([]codeDecl, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []codeDecl
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		alias := ""
		if !self {
			for _, is := range f.Imports {
				if strings.Trim(is.Path.Value, `"`) != problemPath {
					continue
				}
				alias = "problem"
				if is.Name != nil {
					alias = is.Name.Name
				}
			}
			if alias == "" {
				continue
			}
		}
		// isProblem reports whether e names the problem package's sel.
		isProblem := func(e ast.Expr, sel func(string) bool) (string, bool) {
			switch e := e.(type) {
			case *ast.Ident:
				return e.Name, self && sel(e.Name)
			case *ast.SelectorExpr:
				x, ok := e.X.(*ast.Ident)
				return e.Sel.Name, ok && !self && x.Name == alias && sel(e.Sel.Name)
			}
			return "", false
		}
		isCode := func(s string) bool { return s == "Code" || (s == "Reason" && !self) }
		isKind := func(s string) bool { _, ok := kindStatus[s]; return ok }
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					where := fmt.Sprintf("%s:%d", relPath(path), fset.Position(n.Pos()).Line)
					switch gd.Tok {
					case token.CONST:
						if vs.Type == nil {
							continue
						}
						typ, ok := isProblem(vs.Type, isCode)
						if !ok {
							continue
						}
						v, ok := stringLit(vs.Values[i])
						if !ok {
							continue
						}
						out = append(out, codeDecl{code: v, field: typ == "Code", reason: typ == "Reason", means: meaning(n.Name, vs, gd), where: where})
					case token.VAR:
						call, ok := vs.Values[i].(*ast.CallExpr)
						if self || !ok || len(call.Args) != 2 {
							continue
						}
						kind, ok := isProblem(call.Fun, isKind)
						if !ok {
							continue
						}
						code, ok1 := stringLit(call.Args[0])
						detail, ok2 := stringLit(call.Args[1])
						if ok1 && ok2 {
							out = append(out, codeDecl{code: code, kind: kind, means: detail, where: where})
						}
					}
				}
			}
		}
	}
	return out, nil
}

// relPath is path from internal/ on, for messages.
func relPath(path string) string {
	if i := strings.Index(filepath.ToSlash(path), "internal/"); i >= 0 {
		return filepath.ToSlash(path)[i:]
	}
	return path
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// meaning is what a constant's comment says: its line comment, else its doc
// comment (the group's, for a group of one), without the leading name.
func meaning(name string, vs *ast.ValueSpec, gd *ast.GenDecl) string {
	var text string
	switch {
	case vs.Comment != nil:
		text = vs.Comment.Text()
	case vs.Doc != nil:
		text = vs.Doc.Text()
	case gd.Doc != nil && len(gd.Specs) == 1:
		text = gd.Doc.Text()
	}
	text = strings.Join(strings.Fields(text), " ")
	if rest, ok := strings.CutPrefix(text, name); ok && (rest == "" || rest[0] == ' ' || rest[0] == ':') {
		text = strings.TrimLeft(rest, ": ")
		for _, verb := range []string{"is ", "means "} {
			text = strings.TrimPrefix(text, verb)
		}
	}
	return strings.TrimSpace(text)
}

// The generated check that every code a client sees is declared, run by
// internal/archtest/archtest_test.go through generatedChecks.
const tmplProblemsCheck = `package archtest

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/rdmnl/trellis/archtest/engine"
)

// problemCodesDeclared is the scaffold's check of the codes clients see
// (go tool scaffold docs errors). Every code is declared in a contract or a
// kernel package, in a form scaffold sync reads to list it in
// api/errors.yaml: a refusal as a sentinel made by one of problem's kind
// constructors, with its code and detail written in it
// (var ErrNotFound = problem.NotFound("order_not_found", "…")), and the code
// of a field as a constant with a comment saying what it means
// (const CodeTooManyLines problem.Code = "too_many_lines" // …). Anywhere
// else, a code is one of those, never written or made on the spot, and an
// HTTP adapter answers with httpjson.Fail, so a client never sees a code
// api/errors.yaml does not list. A problem.Reason is declared and used the
// same way, but the empty one, which is none, may be written anywhere, and a
// stored one converted back.
func problemCodesDeclared(r *engine.Repo) []engine.Violation {
	path := r.ModPath + "/internal/kernel/problem"
	pp := r.Local(path)
	if pp == nil || pp.Types == nil {
		return nil
	}
	codeName, _ := pp.Types.Scope().Lookup("Code").(*types.TypeName)
	errName, _ := pp.Types.Scope().Lookup("Error").(*types.TypeName)
	reasonName, _ := pp.Types.Scope().Lookup("Reason").(*types.TypeName)
	if codeName == nil || errName == nil || reasonName == nil {
		return nil
	}
	code, reason, refusal := codeName.Type(), reasonName.Type(), errName.Type()
	// kindOf is what a value of type t is: a code, a reason or neither ("").
	kindOf := func(t types.Type) string {
		switch {
		case t != nil && types.Identical(t, code):
			return "code"
		case t != nil && types.Identical(t, reason):
			return "reason"
		}
		return ""
	}
	goName := map[string]string{"code": "Code", "reason": "Reason"}
	httpjsonError := r.ModPath + "/internal/platform/httpjson.Error"
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
		if p.Path == path {
			continue
		}
		declares := p.Layer == "contract" || p.Layer == "kernel"
		report := func(pos token.Pos, msg, fix string) {
			vs = append(vs, engine.Violation{Rule: "scaffold-errors", Check: "codes", Pkg: p.Rel, Pos: r.Pos(pos),
				Msg: msg, Fix: fix + " (go tool scaffold docs errors)"})
		}
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			declared := map[ast.Node]bool{}
			for _, d := range f.AST.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || (gd.Tok != token.CONST && gd.Tok != token.VAR) {
					continue
				}
				for _, spec := range gd.Specs {
					vspec := spec.(*ast.ValueSpec)
					for i, name := range vspec.Names {
						var value ast.Expr
						if i < len(vspec.Values) {
							value = vspec.Values[i]
						}
						if gd.Tok == token.CONST {
							c, _ := f.Info.Defs[name].(*types.Const)
							if c == nil || kindOf(c.Type()) == "" {
								continue
							}
							kind := kindOf(c.Type())
							lit, ok := value.(*ast.BasicLit)
							switch {
							case !declares:
								report(name.Pos(), "declares the "+kind+" "+name.Name+" outside a contract",
									"declare it in the module's contract: the "+kind+"s clients see are part of it")
							case vspec.Type == nil || !ok || lit.Kind != token.STRING:
								report(name.Pos(), "declares the "+kind+" "+name.Name+" in a form scaffold sync cannot read",
									"write it "+name.Name+" problem."+goName[kind]+" = \"<"+kind+">\"")
							case vspec.Doc == nil && vspec.Comment == nil && (gd.Doc == nil || len(gd.Specs) > 1):
								report(name.Pos(), "declares the "+kind+" "+name.Name+" without saying what it means",
									"add a comment saying what it means: api/errors.yaml gives it to clients")
							}
							if ok {
								declared[lit] = true
							}
							continue
						}
						call, ok := value.(*ast.CallExpr)
						if !ok || !problemKind(f.Info, call, path) {
							continue
						}
						declared[call] = true
						switch {
						case !declares:
							report(name.Pos(), "declares the refusal "+name.Name+" outside a contract",
								"declare it in the module's contract, beside its other errors")
						case len(call.Args) != 2 || !problemString(call.Args[0]) || !problemString(call.Args[1]):
							report(name.Pos(), "declares the refusal "+name.Name+" without its code and detail written in it",
								"write both in it: problem.NotFound(\"<code>\", \"<what went wrong, for developers>\")")
						}
						for _, a := range call.Args {
							declared[a] = true
						}
					}
				}
			}
			ast.Inspect(f.AST, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if problemKind(f.Info, n, path) && !declared[n] {
						report(n.Pos(), "makes a refusal where it is used",
							"declare it as a sentinel in the contract (var ErrX = problem.<Kind>(\"<code>\", \"…\")) and use that")
						return false
					}
					if tv, ok := f.Info.Types[n.Fun]; ok && tv.IsType() && types.Identical(tv.Type, code) {
						report(n.Pos(), "converts a value to problem.Code",
							"use a code the contract declares: a constant, or a sentinel's")
						return false
					}
					if fn := problemFunc(f.Info, n.Fun); fn != nil && fn.Pkg() != nil && (fn.Pkg().Path()+"."+fn.Name() == httpjsonError || fn.Pkg().Path()+"."+fn.Name() == httpjsonError+"With") && p.Layer != "platform" {
						report(n.Pos(), "answers with httpjson."+fn.Name(),
							"answer with httpjson.Fail and a refusal the contract declares, so api/errors.yaml lists its code with its status")
						return false
					}
				case *ast.CompositeLit:
					if tv, ok := f.Info.Types[n]; ok && types.Identical(tv.Type, refusal) {
						report(n.Pos(), "builds a problem.Error",
							"declare it as a sentinel in the contract (var ErrX = problem.<Kind>(\"<code>\", \"…\")) and use that")
						return false
					}
				case *ast.Ident:
					return false
				case ast.Expr:
					tv, ok := f.Info.Types[n]
					if !ok || tv.Value == nil || declared[n] {
						return true
					}
					kind := kindOf(tv.Type)
					if kind == "" || (kind == "reason" && tv.Value.ExactString() == "\"\"") {
						return true
					}
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if c, ok := f.Info.Uses[sel.Sel].(*types.Const); ok && kindOf(c.Type()) == kind {
							return false
						}
					}
					if kind == "reason" {
						report(n.Pos(), "writes the reason "+tv.Value.ExactString()+" where it is used",
							"use a constant the contract declares (const ReasonX problem.Reason = \"…\" // what it means)")
						return false
					}
					report(n.Pos(), "writes the code "+tv.Value.ExactString()+" where it is used",
						"use a constant the contract declares (const CodeX problem.Code = \"…\" // what it means) or a sentinel")
					return false
				}
				return true
			})
			// An identifier naming a constant: one of type problem.Code is
			// declared (checked above); an untyped one is a code written on
			// the spot.
			for id, obj := range f.Info.Uses {
				c, ok := obj.(*types.Const)
				if !ok || kindOf(c.Type()) != "" {
					continue
				}
				if tv, ok := f.Info.Types[id]; ok && kindOf(tv.Type) != "" && id.Pos() >= f.AST.FileStart && id.Pos() < f.AST.FileEnd {
					kind := kindOf(tv.Type)
					report(id.Pos(), "uses the untyped constant "+id.Name+" as a "+kind,
						"declare it of type problem."+goName[kind]+" in the contract, with a comment saying what it means")
				}
			}
		}
	}
	return vs
}

// problemKind reports whether call calls one of problem's kind
// constructors (NotFound, Conflict, …).
func problemKind(info *types.Info, call *ast.CallExpr, path string) bool {
	fn := problemFunc(info, call.Fun)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != path || fn.Signature().Recv() != nil {
		return false
	}
	switch fn.Name() {
	case "Invalid", "NotFound", "Conflict", "Forbidden", "Unauthenticated", "PaymentRequired", "RateLimited", "Unavailable":
		return true
	}
	return false
}

// problemFunc is the function e names, or nil.
func problemFunc(info *types.Info, e ast.Expr) *types.Func {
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

// problemString reports whether e is a string literal.
func problemString(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}
`

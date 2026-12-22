package checks

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"regexp"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// configRefs are the references rule 10 restricts, by declaration key.
var configRefs = setOf("os.Getenv", "os.LookupEnv", "os.Environ", "os.ExpandEnv", "os.Setenv", "os.Unsetenv",
	"os.Clearenv", "os.UserHomeDir", "os.UserConfigDir", "os.UserCacheDir", "syscall.Getenv", "syscall.Setenv",
	"syscall.Unsetenv", "syscall.Clearenv", "syscall.Environ", "os.Args")

// exitNames are the names of outside functions and methods rule 11 treats as
// ending the process.
var exitNames = setOf("Fatal", "Fatalf", "Fatalln", "Fatalw", "Panic", "Panicf", "Panicln", "Panicw", "DPanic", "Exit", "Exitf")

// processWide are the outside functions rule 12 lets only root and cmd call.
var processWide = setOf("os/signal.Notify", "os/signal.NotifyContext", "os/signal.Ignore", "os/signal.Reset",
	"os.Chdir", "runtime.GOMAXPROCS", "mime.AddExtensionType", "syscall.Umask", "syscall.Setrlimit",
	"syscall.Setuid", "syscall.Setgid", "syscall.Setsid", "os.Setenv", "os.Unsetenv", "os.Clearenv",
	"syscall.Setenv", "syscall.Unsetenv", "syscall.Clearenv", "math/rand.Seed", "go.uber.org/zap.ReplaceGlobals",
	"expvar.NewInt", "expvar.NewFloat", "expvar.NewMap", "expvar.NewString")

// notProcessWide are named like setters but change no process-wide state.
var notProcessWide = setOf("runtime.SetFinalizer", "runtime.AddCleanup", "net/http.SetCookie",
	"google.golang.org/grpc.SetHeader", "google.golang.org/grpc.SetTrailer", "google.golang.org/grpc.SetSendCompressor",
	"google.golang.org/protobuf/proto.SetExtension", "go.opentelemetry.io/otel.Handle")

const promauto = "github.com/prometheus/client_golang/prometheus/promauto"

var setterName = regexp.MustCompile(`^(Must)?(Set|Register|Publish|Handle)([A-Z0-9_]|$)`)
var sentinelName = regexp.MustCompile(`^[Ee]rr[A-Z0-9]`)

func setOf(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

func outside(r *Repo, obj types.Object) bool {
	return obj != nil && obj.Pkg() != nil && r.Local(obj.Pkg().Path()) == nil
}

// checkProcess runs rules 10 to 13. asg is nil in a library.
func checkProcess(r *Repo, t Tables, asg map[string]assignment, u *usage) []Violation {
	var vs []Violation
	og := &outsideGenerated{fset: r.Fset, cache: map[string]bool{}}
	readers := map[string]int{}
	for i, c := range t.ConfigReaders {
		readers[c.Pkg] = i
	}
	panics := indexKeys(t.Panics, func(p Panic) string { return p.Key })
	globals := indexKeys(t.Globals, func(g Global) string { return g.Key })
	goroutines := indexKeys(t.Goroutines, func(g Goroutine) string { return g.Key })

	for _, p := range r.SortedPkgs() {
		privileged := rootOrCmd(asg, p)
		a := asg[p.Rel]
		for _, f := range p.Files {
			if skipC4(p, f) {
				continue
			}
			info := f.Info
			report := func(rule, check string, pos token.Pos, msg, fix string) {
				vs = append(vs, Violation{Rule: rule, Check: check, Pkg: p.Rel, Pos: r.Pos(pos), Msg: msg, Fix: fix})
			}
			// config marks a use rule 10 restricts.
			config := func(pos token.Pos, what string) {
				if i, ok := readers[p.Rel]; ok {
					u.configReaders[i] = true
					return
				}
				report("10", "config", pos, fmt.Sprintf("reads configuration (%s) outside the packages ConfigReaders names", what),
					"read configuration once, in the composition root, and pass the values down; or add a ConfigReaders entry with why")
			}

			// Imports: flag, Config: true libraries, blank imports.
			for _, is := range f.ImportPaths() {
				if r.Local(is.Path) != nil || r.Unloaded(f, is.Path) {
					continue
				}
				if is.Path == "flag" {
					config(is.Pos, "imports flag")
				} else if idx := applies(t, is.Path); idx >= 0 && t.Libraries[idx].Config {
					config(is.Pos, "imports "+is.Path+", a Config: true library")
				}
			}
			for _, spec := range f.Source.Imports {
				if spec.Name == nil || spec.Name.Name != "_" {
					continue
				}
				path := strings.Trim(spec.Path.Value, `"`)
				if r.Local(path) != nil || r.Unloaded(f, path) || path == "embed" || privileged {
					continue
				}
				if !setterAllows(t, u, path, p.Rel) {
					report("12", "globals", spec.Pos(), fmt.Sprintf("imports %s blank; its init changes process-wide state", path),
						"only the composition root installs process-wide state; or add a Setters entry (the package path) with why")
				}
			}

			// Declarations: init, package-level variables, linkname.
			for _, cg := range f.Source.Comments {
				for _, c := range cg.List {
					if strings.HasPrefix(c.Text, "//go:linkname") {
						report("12", "globals", c.Pos(), "has a //go:linkname directive", "use the package's API; linkname reaches into another package's state")
					}
				}
			}
			after := f.AST.Name.End() // the end of the declaration before
			for _, d := range f.AST.Decls {
				from := after
				after = d.End()
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil && d.Name.Name == "init" {
						report("12", "globals", d.Pos(), "declares an init function", "set things up where they are used, called from the composition root")
					}
				case *ast.GenDecl:
					if d.Tok != token.VAR {
						continue
					}
					if len(d.Specs) > 1 {
						from = d.Pos()
					}
					for _, spec := range d.Specs {
						vspec := spec.(*ast.ValueSpec)
						embedded := hasEmbed(f.AST.Comments, from, vspec.Pos())
						from = vspec.End()
						vs = append(vs, checkVarSpec(r, t, asg, u, p, a, f, vspec, embedded, globals)...)
					}
				}
			}

			// References: config, exits, panic, setters, goroutines.
			eachRef(f, func(id *ast.Ident, obj types.Object) {
				if b, ok := obj.(*types.Builtin); ok && b.Name() == "panic" && obj.Parent() == types.Universe {
					key := enclosingDecl(r, f, id.Pos())
					u.panicDecls[key] = true
					if i, ok := panics[key]; ok {
						u.panics[i] = true
						return
					}
					report("11", "exit", id.Pos(), fmt.Sprintf("calls panic in %s, which no Panics entry names", orTop(key)),
						"return an error; panic only for a Must… helper, an unreachable state or re-panicking, with a Panics entry")
					return
				}
				if v, ok := obj.(*types.Var); ok && pkgVar(v) != nil && objKey(r, v) == "os.Args" {
					config(id.Pos(), "os.Args")
					return
				}
				fn, ok := obj.(*types.Func)
				if !ok || !outside(r, fn) {
					return
				}
				key := objKey(r, fn)
				if configRefs[key] {
					config(id.Pos(), key)
				}
				if exitNames[fn.Name()] || key == "runtime.Goexit" {
					inCmd := asg != nil && a.layer == layerCmd
					if !inCmd && !exitAllows(t, u, key, p.Rel) {
						report("11", "exit", id.Pos(), fmt.Sprintf("uses %s, which ends the process, outside cmd", key),
							"return an error up to main; if this declaration does not end the process, add an Exits entry with why")
					}
				}
				if fn.Name() == "Go" || fn.Name() == "TryGo" || fn.Name() == "AfterFunc" {
					goroutine(r, f, u, goroutines, id.Pos(), "uses "+key, report)
				}
				if privileged || notProcessWide[key] {
					return
				}
				recv := fn.Type().(*types.Signature).Recv()
				if recv == nil && (processWide[key] || (setterName.MatchString(fn.Name()) && !og.is(fn)) ||
					(fn.Pkg().Path() == promauto && fn.Name() != "With")) {
					if !setterAllows(t, u, key, p.Rel) {
						report("12", "globals", id.Pos(), fmt.Sprintf("uses %s, which changes process-wide state, outside root and cmd", key),
							"only the composition root installs process-wide state; or add a Setters entry with why")
					}
				}
			})
			ast.Inspect(f.AST, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.GoStmt:
					goroutine(r, f, u, goroutines, n.Pos(), "a go statement", report)
				case *ast.SelectorExpr:
					// A setter method called on an outside package's variable.
					if privileged {
						return true
					}
					sel := info.Selections[n]
					if sel == nil || sel.Kind() != types.MethodVal || !setterName.MatchString(sel.Obj().Name()) {
						return true
					}
					if v := rootVar(info, n.X); v != nil && outside(r, v) {
						key := objKey(r, sel.Obj())
						if !notProcessWide[key] && !setterAllows(t, u, key, p.Rel) {
							report("12", "globals", n.Sel.Pos(), fmt.Sprintf("calls %s on %s, a package-level variable of %s, outside root and cmd",
								sel.Obj().Name(), v.Name(), v.Pkg().Path()),
								"only the composition root installs process-wide state; or add a Setters entry with why")
						}
					}
				}
				return true
			})

			// Changes of package-level variables.
			changes(f, func(at ast.Node, v *types.Var) {
				key := objKey(r, v)
				if outside(r, v) {
					if !privileged && !setterAllows(t, u, key, p.Rel) {
						report("12", "globals", at.Pos(), fmt.Sprintf("changes %s, a package-level variable of an outside package, outside root and cmd", key),
							"only the composition root changes process-wide state; or add a Setters entry with why")
					}
					return
				}
				if withinDecl(f, v, at.Pos()) {
					return
				}
				if i, ok := globals[key]; ok && t.Globals[i].Mutable {
					u.globalsChanged[i] = true
					return
				}
				report("12", "globals", at.Pos(), fmt.Sprintf("changes the package-level variable %s outside its declaration", key),
					"pass state explicitly instead; if the variable must change, mark its Globals entry Mutable and say what changes it")
			})
		}
	}
	return vs
}

func orTop(key string) string {
	if key == "" {
		return "a top-level expression"
	}
	return key
}

func goroutine(r *Repo, f *File, u *usage, goroutines map[string]int, pos token.Pos, what string, report func(string, string, token.Pos, string, string)) {
	key := enclosingDecl(r, f, pos)
	u.goroutineDecls[key] = true
	if i, ok := goroutines[key]; ok {
		u.goroutines[i] = true
		return
	}
	report("13", "goroutines", pos, fmt.Sprintf("starts a goroutine (%s) in %s, which no Goroutines entry names", what, orTop(key)),
		"make it a job, or a call; if it must be a goroutine, add a Goroutines entry saying who owns it and how it stops")
}

func indexKeys[T any](entries []T, key func(T) string) map[string]int {
	m := map[string]int{}
	for i, e := range entries {
		m[key(e)] = i
	}
	return m
}

func exitAllows(t Tables, u *usage, key, rel string) bool {
	ok := false
	for i, e := range t.Exits {
		if e.Key != key {
			continue
		}
		for j, pat := range e.In {
			if engine.Match(pat, rel) {
				u.exits[i][j] = true
				ok = true
			}
		}
	}
	return ok
}

func setterAllows(t Tables, u *usage, key, rel string) bool {
	ok := false
	for i, s := range t.Setters {
		if s.Key != key {
			continue
		}
		for j, pat := range s.In {
			if engine.Match(pat, rel) {
				u.setters[i][j] = true
				ok = true
			}
		}
	}
	return ok
}

// withinDecl: a change written inside the variable's own declaration (its
// initializer, in the same file) is not a change outside its declaration.
func withinDecl(f *File, v *types.Var, pos token.Pos) bool {
	for _, d := range f.AST.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || v.Pos() < gd.Pos() || v.Pos() >= gd.End() {
			continue
		}
		for _, spec := range gd.Specs { // each of a group's is a declaration
			if v.Pos() >= spec.Pos() && v.Pos() < spec.End() {
				return pos >= spec.Pos() && pos < spec.End()
			}
		}
	}
	return false
}

// checkVarSpec is rule 12's package-level variables part, for one spec.
func checkVarSpec(r *Repo, t Tables, asg map[string]assignment, u *usage, p *Package, a assignment, f *File, spec *ast.ValueSpec, embedded bool, globals map[string]int) []Violation {
	var vs []Violation
	info := f.Info
	for i, name := range spec.Names {
		var value ast.Expr
		if len(spec.Values) == len(spec.Names) {
			value = spec.Values[i]
		}
		obj, _ := info.Defs[name].(*types.Var)
		if name.Name == "_" {
			if isInterfaceAssertion(info, spec, value) {
				continue
			}
			vs = append(vs, Violation{Rule: "12", Check: "globals", Pkg: p.Rel, Pos: r.Pos(name.Pos()),
				Msg: "declares a blank package-level variable that is not an interface assertion (var _ I = (*T)(nil))",
				Fix: "remove it, or write it as an interface assertion"})
			continue
		}
		if obj == nil {
			continue
		}
		key := objKey(r, obj)
		idx, hasEntry := globals[key]
		if hasEntry {
			u.globalsExist[idx] = true
		}
		sentinel := sentinelName.MatchString(name.Name) && implementsError(obj.Type())
		// Allowed since archtest v0.4.0: an entry made for one before is not
		// stale, so a project that passed passes still.
		since040 := (sentinel && isSentinelAlias(r, asg, p, info, value)) || (embedded && readOnlyEmbed(obj.Type()))
		allowed := (sentinel && isSentinelValue(r, asg, info, value)) || isCompiledPattern(info, value) || since040
		switch {
		case since040 && hasEntry:
			u.globalsNeeded[idx] = true
		case allowed && hasEntry:
			// stale: needs no entry (reported with the stale entries)
		case allowed:
		case hasEntry:
			u.globalsNeeded[idx] = true
			if t.Globals[idx].Mutable && (a.layer == layerContract || a.layer == layerKernel) {
				vs = append(vs, Violation{Rule: "12", Check: "globals", Pkg: p.Rel, Pos: r.Pos(name.Pos()),
					Msg: fmt.Sprintf("Globals entry %q is Mutable, but a %s package's variables cannot be", key, a.layer),
					Fix: "keep the value read-only, or move the state into the module"})
			}
		default:
			vs = append(vs, Violation{Rule: "12", Check: "globals", Pkg: p.Rel, Pos: r.Pos(name.Pos()),
				Msg: fmt.Sprintf("declares the package-level variable %s, which is not a sentinel error, an interface assertion, a compiled pattern or an //go:embed file system or string, and no Globals entry names", name.Name),
				Fix: "pass the value to what needs it; if it is a read-only table, an //go:embed of another type or a link-time variable, add a Globals entry with why"})
		}
	}
	return vs
}

// hasEmbed reports whether an //go:embed directive is between from, the end
// of the declaration before a variable's, and to, the variable's: go lets
// blank lines and other comments follow the directive.
func hasEmbed(comments []*ast.CommentGroup, from, to token.Pos) bool {
	for _, cg := range comments {
		for _, c := range cg.List {
			if c.Pos() >= from && c.Pos() < to && (c.Text == "//go:embed" || strings.HasPrefix(c.Text, "//go:embed ")) {
				return true
			}
		}
	}
	return false
}

// readOnlyEmbed reports whether t is a type an //go:embed variable cannot
// change through: embed.FS, which has no method that writes, and string.
// A []byte's contents can be changed, so it takes a Globals entry.
func readOnlyEmbed(t types.Type) bool {
	if n, ok := t.(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "embed" && n.Obj().Name() == "FS" {
		return true
	}
	b, ok := t.(*types.Basic)
	return ok && b.Kind() == types.String
}

// isSentinelAlias reports whether value names another sentinel error, the
// same value under the package's own name (var ErrNotFound =
// refusal.ErrNotFound): a package-level variable of an outside package of
// type error (net.ErrClosed), or a sentinel, by name and type, of a kernel
// package of the Go module or of the package itself, which this rule checks
// where it is declared.
func isSentinelAlias(r *Repo, asg map[string]assignment, p *Package, info *types.Info, value ast.Expr) bool {
	var id *ast.Ident
	switch v := unparen(value).(type) {
	case *ast.Ident:
		id = v
	case *ast.SelectorExpr:
		id = v.Sel
	}
	if id == nil {
		return false
	}
	v, _ := info.Uses[id].(*types.Var)
	if pkgVar(v) == nil {
		return false
	}
	if outside(r, v) {
		return types.Identical(v.Type(), errorType)
	}
	if !sentinelName.MatchString(v.Name()) || !implementsError(v.Type()) {
		return false
	}
	from := r.Local(v.Pkg().Path())
	if from == nil {
		return false
	}
	if from.Rel == p.Rel {
		return true
	}
	a, ok := asg[from.Rel]
	return ok && a.layer == layerKernel
}

func isInterfaceAssertion(info *types.Info, spec *ast.ValueSpec, value ast.Expr) bool {
	if spec.Type == nil || value == nil || !types.IsInterface(info.TypeOf(spec.Type)) {
		return false
	}
	switch v := unparen(value).(type) {
	case *ast.CompositeLit:
		return len(v.Elts) == 0
	case *ast.UnaryExpr:
		lit, ok := unparen(v.X).(*ast.CompositeLit)
		return v.Op == token.AND && ok && len(lit.Elts) == 0
	case *ast.CallExpr:
		if !info.Types[v.Fun].IsType() || len(v.Args) != 1 {
			return false
		}
		tv := info.Types[v.Args[0]]
		return tv.IsNil() || tv.Value != nil
	}
	return false
}

func calledFunc(info *types.Info, e ast.Expr) (*types.Func, *ast.CallExpr) {
	call, ok := unparen(e).(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	var id *ast.Ident
	switch fn := unparen(call.Fun).(type) {
	case *ast.Ident:
		id = fn
	case *ast.SelectorExpr:
		id = fn.Sel
	}
	if id == nil {
		return nil, nil
	}
	f, _ := info.Uses[id].(*types.Func)
	return f, call
}

func isSentinelValue(r *Repo, asg map[string]assignment, info *types.Info, value ast.Expr) bool {
	fn, call := calledFunc(info, value)
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	if kernelConstructor(r, asg, info, fn, call) {
		return true
	}
	switch fn.Pkg().Path() + "." + fn.Name() {
	case "errors.New":
		return true
	case "fmt.Errorf":
		if len(call.Args) == 0 || info.Types[call.Args[0]].Value == nil || info.Types[call.Args[0]].Value.Kind() != constant.String {
			return false
		}
		for _, arg := range call.Args[1:] {
			var id *ast.Ident
			switch a := unparen(arg).(type) {
			case *ast.Ident:
				id = a
			case *ast.SelectorExpr:
				id = a.Sel
			}
			if id == nil {
				return false
			}
			v, _ := info.Uses[id].(*types.Var)
			if pkgVar(v) == nil {
				return false
			}
			if outside(r, v) {
				if !types.Identical(v.Type(), errorType) {
					return false
				}
			} else if !sentinelName.MatchString(v.Name()) || !implementsError(v.Type()) {
				return false
			}
		}
		return true
	}
	return false
}

// kernelConstructor reports whether call calls a function (not a method)
// declared in a kernel package of the Go module with constant arguments
// only: a kernel package does no I/O and holds no state, so such a value is
// the same every time, like errors.New's.
func kernelConstructor(r *Repo, asg map[string]assignment, info *types.Info, fn *types.Func, call *ast.CallExpr) bool {
	if fn.Signature().Recv() != nil || call.Ellipsis.IsValid() {
		return false
	}
	p := r.Local(fn.Pkg().Path())
	if p == nil {
		return false
	}
	if a, ok := asg[p.Rel]; !ok || a.layer != layerKernel {
		return false
	}
	for _, arg := range call.Args {
		if info.Types[arg].Value == nil {
			return false
		}
	}
	return true
}

func isCompiledPattern(info *types.Info, value ast.Expr) bool {
	fn, call := calledFunc(info, value)
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == "regexp" && fn.Name() == "MustCompile" &&
		len(call.Args) == 1 && info.Types[call.Args[0]].Value != nil
}

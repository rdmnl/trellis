package checks

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// ioFuncs are rule 9's I/O functions, by declaration key: package-level
// functions as path.Name, methods as (*path.Type).Name. Every debug/...
// package's Open and ReadFile are matched by ioFunc itself.
var ioFuncs = func() map[string]bool {
	m := map[string]bool{}
	add := func(pkg string, names ...string) {
		for _, n := range names {
			m[pkg+"."+n] = true
		}
	}
	add("fmt", "Print", "Printf", "Println", "Scan", "Scanf", "Scanln")
	add("log/slog", "Debug", "DebugContext", "Info", "InfoContext", "Warn", "WarnContext", "Error",
		"ErrorContext", "Log", "LogAttrs", "With", "Default", "SetDefault", "SetLogLoggerLevel")
	add("go.opentelemetry.io/otel", "Tracer", "Meter", "GetTracerProvider", "GetMeterProvider", "GetTextMapPropagator")
	add("path/filepath", "Abs", "EvalSymlinks", "Glob", "Walk", "WalkDir")
	for _, tp := range []string{"text/template", "html/template"} {
		add(tp, "ParseFiles", "ParseGlob")
		m["(*"+tp+".Template).ParseFiles"] = true
		m["(*"+tp+".Template).ParseGlob"] = true
	}
	add("archive/zip", "OpenReader")
	add("go/parser", "ParseFile", "ParseDir")
	add("mime", "TypeByExtension", "ExtensionsByType")
	m["(*mime/multipart.Reader).ReadForm"] = true
	m["(*mime/multipart.FileHeader).Open"] = true
	add("crypto/x509", "SystemCertPool")
	add("time", "LoadLocation")
	add("net/textproto", "Dial")
	add("runtime/debug", "WriteHeapDump", "SetTraceback", "SetGCPercent", "SetMemoryLimit", "SetMaxStack",
		"SetMaxThreads", "SetPanicOnFault", "SetCrashOutput", "FreeOSMemory", "PrintStack")
	return m
}()

// ioFunc returns the declaration key of obj when it is one of rule 9's I/O
// functions, or "".
func ioFunc(obj types.Object) string {
	if b, ok := obj.(*types.Builtin); ok {
		if b.Name() == "print" || b.Name() == "println" {
			return b.Name()
		}
		return ""
	}
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return ""
	}
	fn = fn.Origin()
	pkg := fn.Pkg().Path()
	sig := fn.Type().(*types.Signature)
	if sig.Recv() == nil {
		key := pkg + "." + fn.Name()
		if ioFuncs[key] || (strings.HasPrefix(pkg, "debug/") && (fn.Name() == "Open" || fn.Name() == "ReadFile")) {
			return key
		}
		return ""
	}
	recv := types.Unalias(sig.Recv().Type())
	star := ""
	if p, ok := recv.(*types.Pointer); ok {
		recv, star = types.Unalias(p.Elem()), "*"
	}
	n, ok := recv.(*types.Named)
	if !ok {
		return ""
	}
	key := "(" + star + pkg + "." + n.Obj().Name() + ")." + fn.Name()
	if ioFuncs[key] {
		return key
	}
	return ""
}

// checkIO is rule 9: an IO: true entry allows only packages of the outer
// layers, and the core references none of the I/O functions.
func checkIO(r *Repo, t Tables, asg map[string]assignment) []Violation {
	var vs []Violation
	for _, l := range t.Libraries {
		if !l.IO {
			continue
		}
		for _, pat := range l.In {
			if pat == "*" {
				vs = append(vs, Violation{Rule: "9", Check: "io",
					Msg: fmt.Sprintf("Libraries entry %q has IO: true and the In pattern *, which lets the core do I/O", l.Path),
					Fix: "list only platform, adapter, assembly, root and cmd packages"})
				continue
			}
			for _, p := range r.SortedPkgs() {
				a, ok := asg[p.Rel]
				if !ok || p.TestCode || !engine.Match(pat, p.Rel) || !isCore(t, p, a) {
					continue
				}
				vs = append(vs, Violation{Rule: "9", Check: "io", Pkg: p.Rel, Pos: pkgPos(r, p),
					Msg: fmt.Sprintf("Libraries entry %q has IO: true, and its In pattern %q matches this %s package", l.Path, pat, a.layer),
					Fix: "narrow the pattern to platform, adapter, assembly, root or cmd packages; the core does no I/O"})
			}
		}
	}
	for _, p := range r.SortedPkgs() {
		a, ok := asg[p.Rel]
		if !ok || p.TestCode || !isCore(t, p, a) {
			continue
		}
		for _, f := range p.NonTestFiles() {
			eachRef(f, func(id *ast.Ident, obj types.Object) {
				if key := ioFunc(obj); key != "" {
					vs = append(vs, Violation{Rule: "9", Check: "io", Pkg: p.Rel, Pos: r.Pos(id.Pos()),
						Msg: fmt.Sprintf("%s package uses %s, which does I/O", a.layer, key),
						Fix: ioFix(key)})
				}
			})
		}
	}
	return vs
}

func ioFix(key string) string {
	switch {
	case strings.HasPrefix(key, "log/slog."):
		return "log through a *slog.Logger the package is given, never the global logger"
	case strings.HasPrefix(key, "go.opentelemetry.io/otel."):
		return "trace and measure through providers the module is given, wrapped in a platform type"
	case strings.HasPrefix(key, "fmt.") || key == "print" || key == "println":
		return "return the value or an error; printing is an adapter's job"
	}
	return "the core does no I/O: declare a port in app and do this in an adapter"
}

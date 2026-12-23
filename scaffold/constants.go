package main

// tmplConstantsCheck is the archtest check of what leaves the service with
// no allow-list to go through: log messages, and the names of spans and of
// their events.
const tmplConstantsCheck = `package archtest

import (
	"go/ast"
	"go/token"
	"go/types"
{{- if .Ejecting}}
	"strings"
{{- end}}

	"github.com/rdmnl/trellis/archtest/engine"
)

// constantNames is the scaffold's check that a log record's message, at any
// level, a span's name and a span event's are constants
// (go tool scaffold docs observability): they are sent to the error tracker and the collector
// as they are, which may be outside the region the service's data stays in.
// What varies goes in an attribute, which is withheld unless its key is
// known to be safe. A variable passes when all it is given are constants.
{{- if .Ejecting}}
// The platform's own names are made of routes, job kinds and event types.
{{- end}}
func constantNames(r *engine.Repo) []engine.Violation {
	var vs []engine.Violation
	for _, p := range r.SortedPkgs() {
{{- if .Ejecting}}
		if p.Rel == "internal/root" || strings.HasPrefix(p.Rel, "internal/platform/") {
			continue
		}
{{- end}}
		for _, f := range p.NonTestFiles() {
			if f.Generated {
				continue
			}
			ast.Inspect(f.AST, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				what, at := namedBy(f.Info, call)
				if what == "" || at >= len(call.Args) || constantText(p, f.Info, call.Args[at]) {
					return true
				}
				vs = append(vs, engine.Violation{Rule: "scaffold-telemetry", Check: "constants", Pkg: p.Rel, Pos: r.Pos(call.Args[at].Pos()),
					Msg: what + " is not a constant",
					Fix: "write it as a constant, and what varies as an attribute (go tool scaffold docs observability)"})
				return true
			})
		}
	}
	return vs
}

// namedBy says what the call names, if it logs a record or names a span or
// one of its events, and which argument the name is.
func namedBy(info *types.Info, call *ast.CallExpr) (what string, at int) {
	var id *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.SelectorExpr:
		id = fun.Sel
	case *ast.Ident:
		id = fun
	default:
		return "", 0
	}
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil {
		return "", 0
	}
	switch fn.Pkg().Path() {
	case "log/slog":
		switch fn.Name() {
		case "Debug", "Info", "Warn", "Error":
			return "a log message", 0
		case "DebugContext", "InfoContext", "WarnContext", "ErrorContext":
			return "a log message", 1
		case "Log", "LogAttrs":
			return "a log message", 2
		}
	case "go.opentelemetry.io/otel/trace":
		switch fn.Name() {
		case "Start":
			return "a span's name", 1
		case "SetName":
			return "a span's name", 0
		case "AddEvent":
			return "a span event's name", 0
		}
	}
	return "", 0
}

// constantText reports whether x is a constant, or a variable of a function
// that is only ever given constants.
func constantText(p *engine.Package, info *types.Info, x ast.Expr) bool {
	if info.Types[x].Value != nil {
		return true
	}
	id, ok := ast.Unparen(x).(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := info.Uses[id].(*types.Var)
	if !ok || v.IsField() || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
		return false
	}
	given, constant := 0, true
	is := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && (info.Defs[id] == v || info.Uses[id] == v)
	}
	for _, f := range p.NonTestFiles() {
		ast.Inspect(f.AST, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if !is(lhs) {
						continue
					}
					given++
					if len(n.Lhs) != len(n.Rhs) || info.Types[n.Rhs[i]].Value == nil {
						constant = false
					}
				}
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if !is(name) {
						continue
					}
					given++
					if len(n.Values) > 0 && (len(n.Values) != len(n.Names) || info.Types[n.Values[i]].Value == nil) {
						constant = false
					}
				}
			case *ast.RangeStmt:
				if n.Key != nil && is(n.Key) || n.Value != nil && is(n.Value) {
					constant = false
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND && is(n.X) {
					constant = false
				}
			}
			return true
		})
	}
	return given > 0 && constant
}
`

package checks

import (
	"fmt"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
	"github.com/rdmnl/trellis/archtest/stdlib"
)

// isStd reports whether an import path is of the standard library: its first
// element has no dot. cgo's "C" is not.
func isStd(path string) bool {
	if path == "C" {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// applies returns the index of the Libraries entry that applies to an import
// path, or -1: an exact Path before a /... one, and among /... ones the one
// with the most path elements.
func applies(t Tables, path string) int {
	best, bestLen := -1, -1
	for i, l := range t.Libraries {
		if l.Path == path {
			return i
		}
		if prefix, ok := strings.CutSuffix(l.Path, "/..."); ok && engine.Under(path, prefix) {
			if n := strings.Count(prefix, "/") + 1; n > bestLen {
				best, bestLen = i, n
			}
		}
	}
	return best
}

func inPatterns(in []string, rel string) bool {
	for _, p := range in {
		if engine.Match(p, rel) {
			return true
		}
	}
	return false
}

const otel = "go.opentelemetry.io/otel"

func otelSDK(path string) bool {
	return engine.Under(path, otel+"/sdk") || engine.Under(path, otel+"/exporters")
}

func otelAPI(path string) bool {
	return engine.Under(path, otel) && !otelSDK(path)
}

// isCore: domain, app, contract and kernel packages, and wire packages
// except a generated wire package under a module's internal/.
func isCore(t Tables, p *Package, a assignment) bool {
	switch a.layer {
	case layerDomain, layerApp, layerContract, layerKernel:
		return true
	case layerWire:
		if p.Generated && a.module >= 0 && strings.HasPrefix(p.Rel, t.Modules[a.module].Dir+"/internal/") {
			return false
		}
		return true
	}
	return false
}

// checkCoreIO is rule 9 (core imports): the core imports only computing standard library
// packages and outside packages a Libraries entry allows with IO: false.
// With asg nil (a library) only the OpenTelemetry checks run. What every
// entry allows, for stale entries, is recorded by checkLibraries.
func checkCoreIO(r *Repo, t Tables, asg map[string]assignment, _ *usage) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		a, layered := asg[p.Rel]
		core := layered && !p.TestCode && isCore(t, p, a)
		for _, f := range p.Files {
			for _, is := range f.ImportPaths() {
				if r.Local(is.Path) != nil || r.Unloaded(f, is.Path) { // rule 8 reports an unloaded one
					continue
				}
				idx := applies(t, is.Path)
				if idx >= 0 {
					l := t.Libraries[idx]
					if l.IO && otelAPI(is.Path) {
						vs = append(vs, Violation{Rule: "9", Check: "io", Pos: r.Pos(is.Pos), Pkg: p.Rel,
							Msg: fmt.Sprintf("Libraries entry %q says IO: true, but the OpenTelemetry API %s is IO: false", l.Path, is.Path),
							Fix: "set IO: false; the API only computes, the SDK and exporters do I/O"})
					}
					if !l.IO && otelSDK(is.Path) {
						vs = append(vs, Violation{Rule: "9", Check: "io", Pos: r.Pos(is.Pos), Pkg: p.Rel,
							Msg: fmt.Sprintf("Libraries entry %q says IO: false, but the OpenTelemetry SDK or exporter %s is IO: true", l.Path, is.Path),
							Fix: "set IO: true, and keep the import out of the core"})
					}
				}
				if !core || f.Test {
					continue
				}
				if v, bad := coreImport(r, t, p, a, is, idx); bad {
					vs = append(vs, v)
				}
			}
		}
	}
	return vs
}

func coreImport(r *Repo, t Tables, p *Package, a assignment, is ImportSpec, idx int) (Violation, bool) {
	v := Violation{Rule: "9", Check: "io", Pkg: p.Rel, Pos: r.Pos(is.Pos)}
	fix := "the core does no I/O: declare a port (an interface) in app and implement it in an adapter, which may import it"
	switch {
	case is.Path == "C":
		v.Msg = fmt.Sprintf("%s package imports cgo's C, which is I/O", a.layer)
		v.Fix = fix
		return v, true
	case isStd(is.Path):
		io, ok := stdlib.Classified(is.Path)
		if !ok {
			v.Msg = fmt.Sprintf("imports %s: not classified: needs a newer archtest (classified from %s)", is.Path, stdlib.GoVersion)
			v.Fix = "upgrade the archtest module"
			return v, true
		}
		if !io && is.Path != "unsafe" {
			return v, false
		}
		if idx >= 0 && !t.Libraries[idx].IO && inPatterns(t.Libraries[idx].In, p.Rel) {
			return v, false
		}
		if io {
			v.Msg = fmt.Sprintf("%s package imports %s, a standard library I/O package", a.layer, is.Path)
			v.Fix = fix
		} else {
			v.Msg = fmt.Sprintf("%s package imports unsafe without a Libraries entry", a.layer)
			v.Fix = "add a Libraries entry for unsafe with IO: false, an In pattern for this package, and why"
		}
		return v, true
	}
	if idx >= 0 && !t.Libraries[idx].IO && inPatterns(t.Libraries[idx].In, p.Rel) {
		return v, false
	}
	switch {
	case idx < 0:
		v.Msg = fmt.Sprintf("%s package imports %s, which no Libraries entry allows", a.layer, is.Path)
		v.Fix = "if it only computes in memory, add a Libraries entry with IO: false, an In pattern for this package, and why; if it does I/O, " + fix[len("the core does no I/O: "):]
	case t.Libraries[idx].IO:
		v.Msg = fmt.Sprintf("%s package imports %s, which Libraries entry %q marks IO: true", a.layer, is.Path, t.Libraries[idx].Path)
		v.Fix = fix
	default:
		v.Msg = fmt.Sprintf("%s package imports %s, but no In pattern of Libraries entry %q matches %s", a.layer, is.Path, t.Libraries[idx].Path, p.Rel)
		v.Fix = "add an In pattern for this package to the entry, with why"
	}
	return v, true
}

// validateLibraries checks the Libraries table itself (rule 9 (core imports)).
func validateLibraries(t Tables) []Violation {
	var vs []Violation
	bad := func(msg, fix string) {
		vs = append(vs, Violation{Rule: "8", Check: "libraries", Msg: msg, Fix: fix})
	}
	seen := map[string]engine.Library{}
	for _, l := range t.Libraries {
		if l.Path == "" {
			bad("Libraries entry without a Path", "give the import path")
			continue
		}
		if o, ok := seen[l.Path]; ok {
			if o.IO != l.IO || o.Config != l.Config || o.File != l.File {
				bad(fmt.Sprintf("two Libraries entries have the Path %q and disagree on IO, Config or File", l.Path),
					"make them agree: IO and Config describe the package, and File limits every In pattern of its entry")
			} else {
				bad(fmt.Sprintf("two Libraries entries have the Path %q", l.Path), "merge them into one")
			}
		} else {
			seen[l.Path] = l
		}
		if l.Why == "" {
			bad(fmt.Sprintf("Libraries entry %q has no Why", l.Path), "say why")
		}
		for _, p := range l.In {
			if err := engine.ValidPattern(p, true); err != nil {
				bad(fmt.Sprintf("Libraries entry %q: %v", l.Path, err), "fix the pattern")
			}
		}
		path := l.Path
		if l.Path == "C" {
			if !l.IO {
				bad(`Libraries entry "C" says IO: false; cgo's C is I/O`, "set IO: true")
			}
			continue
		}
		if prefix, ok := strings.CutSuffix(path, "/..."); ok {
			if isStd(prefix) {
				bad(fmt.Sprintf("Libraries entry %q: a standard library Path is always exact", l.Path), "list each package")
			}
			continue
		}
		if !isStd(path) {
			continue
		}
		io, ok := stdlib.Classified(path)
		switch {
		case !ok:
			bad(fmt.Sprintf("Libraries entry %q: not a classified standard library package (needs a newer archtest?)", l.Path), "check the path")
		case io != l.IO:
			bad(fmt.Sprintf("Libraries entry %q says IO: %v; the archtest module classifies it as IO: %v", l.Path, l.IO, io),
				fmt.Sprintf("set IO: %v", io))
		case !io && path != "unsafe" && !rule15(path):
			bad(fmt.Sprintf("Libraries entry %q allows a computing standard library package, which needs no entry", l.Path), "remove the entry")
		}
	}
	return vs
}

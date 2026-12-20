package checks

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
	"github.com/rdmnl/trellis/archtest/stdlib"
)

// archtestModule is the Go module of these checks: test code of
// internal/archtest imports it under the built-in entry (rule 8).
const archtestModule = "github.com/rdmnl/trellis/archtest"

// rule15 reports whether path is one of rules.md 15's packages, which the
// built-in entry allows only in test code.
func rule15(path string) bool {
	return path == "testing" || engine.Under(path, "testing") || path == "net/http/httptest"
}

// builtinAllows is rule 8's built-in entry.
func builtinAllows(p *Package, imp string, testCode bool) bool {
	if imp == "C" || imp == "unsafe" {
		return false
	}
	if isStd(imp) {
		io, ok := stdlib.Classified(imp)
		if !ok {
			return false
		}
		return testCode || (!io && !rule15(imp))
	}
	return testCode && engine.Under(p.Rel, "internal/archtest") && engine.Under(imp, archtestModule)
}

// checkLibraries is rule 8: every import of an outside package is allowed by
// the built-in entry or by the Libraries entry that applies to it. It also
// records what every entry's In and Tests patterns allow, for stale entries.
// An import in the core that rule 9 (core imports) already refuses is not reported again.
func checkLibraries(r *Repo, t Tables, asg map[string]assignment, u *usage) []Violation {
	var vs []Violation
	for _, p := range r.SortedPkgs() {
		a, layered := asg[p.Rel]
		core := asg != nil && layered && !p.TestCode && isCore(t, p, a)
		for _, f := range p.Files {
			testCode := f.Test || p.TestCode
			for _, is := range f.ImportPaths() {
				if r.Local(is.Path) != nil {
					continue
				}
				if r.Unloaded(f, is.Path) {
					vs = append(vs, unloadedImport(r, t, u, p, is)...)
					continue
				}
				if isStd(is.Path) {
					if _, ok := stdlib.Classified(is.Path); !ok {
						if coreFile := core && !f.Test; !coreFile { // in the core, rule 9 (core imports) reports it
							vs = append(vs, Violation{Rule: "8", Check: "libraries", Pkg: p.Rel, Pos: r.Pos(is.Pos),
								Msg: fmt.Sprintf("imports %s: not classified: needs a newer archtest (classified from %s)", is.Path, stdlib.GoVersion),
								Fix: "upgrade the archtest module"})
						}
						continue
					}
				}
				idx := applies(t, is.Path)
				allowed, onlyTests, fileMiss := false, false, false
				if idx >= 0 {
					l := t.Libraries[idx]
					for j, pat := range l.In {
						if !engine.Match(pat, p.Rel) {
							continue
						}
						if testCode || l.File == "" || fileMatches(l.File, f.Name) {
							u.libs[idx][j] = true
							allowed = true
						} else {
							fileMiss = true
						}
					}
					for j, pat := range l.Tests {
						if engine.Match(pat, p.Rel) {
							if testCode {
								u.libTests[idx][j] = true
								allowed = true
							} else {
								onlyTests = true
							}
						}
					}
				}
				if allowed || builtinAllows(p, is.Path, testCode) {
					continue
				}
				if rule15(is.Path) {
					continue // outside test code: rule 15 reports it
				}
				if core && !f.Test {
					if _, bad := coreImport(r, t, p, a, is, idx); bad {
						continue // rule 9 (core imports) reports it
					}
				}
				v := Violation{Rule: "8", Check: "libraries", Pkg: p.Rel, Pos: r.Pos(is.Pos)}
				switch {
				case idx < 0:
					v.Msg = fmt.Sprintf("imports %s, which no Libraries entry allows", is.Path)
					v.Fix = "add a Libraries entry with the Path, In patterns for the packages that may import it, IO, and why"
				case onlyTests:
					v.Msg = fmt.Sprintf("imports %s, which Libraries entry %q allows here only in test code (Tests)", is.Path, t.Libraries[idx].Path)
					v.Fix = "import it only from _test.go files, or add an In pattern with why"
				case fileMiss:
					v.Msg = fmt.Sprintf("imports %s in %s, but Libraries entry %q allows it here only in files named %q",
						is.Path, filepath.Base(f.Name), t.Libraries[idx].Path, t.Libraries[idx].File)
					v.Fix = "move the code that uses it into a file whose name matches, or change the entry's File with why"
				default:
					v.Msg = fmt.Sprintf("imports %s, but no In pattern of Libraries entry %q matches %s", is.Path, t.Libraries[idx].Path, p.Rel)
					v.Fix = "add an In pattern for this package to the entry, with why, or use the library where the entry allows it"
				}
				vs = append(vs, v)
			}
		}
	}
	return vs
}

// unloadedImport is rule 8 for an import of a package of this Go module that
// ./... does not load: it fails, and no Libraries entry allows it; an entry
// that would apply to it is itself wrong.
func unloadedImport(r *Repo, t Tables, u *usage, p *Package, is ImportSpec) []Violation {
	vs := []Violation{{Rule: "8", Check: "libraries", Pkg: p.Rel, Pos: r.Pos(is.Pos),
		Msg: fmt.Sprintf("imports %s, a package of this Go module that ./... does not load (it is under a testdata directory, or a directory whose name starts with _ or .), so no check sees its code", is.Path),
		Fix: "move the package out of testdata/ and out of directories whose name starts with _ or ., where ./... loads it and every rule checks it"}}
	if idx := applies(t, is.Path); idx >= 0 {
		u.libsBad[idx] = true
		vs = append(vs, unloadedEntry(t.Libraries[idx].Path))
	}
	return vs
}

// unloadedEntry is the finding for a Libraries entry that names a package of
// this Go module that ./... does not load.
func unloadedEntry(path string) Violation {
	return Violation{Rule: "8", Check: "libraries",
		Msg: fmt.Sprintf("Libraries entry %q names a package of this Go module that ./... does not load; no entry allows one", path),
		Fix: "remove the entry, and move the package where ./... loads it"}
}

// validateUnloadedEntries finds, without loading code, the Libraries entries
// whose Path is in this Go module's path under a testdata directory or a
// directory whose name starts with _ or .: a package ./... does not load.
func validateUnloadedEntries(modPath string, t Tables) []Violation {
	var vs []Violation
	for _, l := range t.Libraries {
		if unloadedPath(modPath, l.Path) {
			vs = append(vs, unloadedEntry(l.Path))
		}
	}
	return vs
}

// unloadedPath reports whether an import path (or a Path ending in /...) is
// in modPath under a directory ./... leaves out.
func unloadedPath(modPath, p string) bool {
	rel, ok := strings.CutPrefix(strings.TrimSuffix(p, "/..."), modPath+"/")
	if !ok {
		return false
	}
	for elem := range strings.SplitSeq(rel, "/") {
		if elem == "testdata" || strings.HasPrefix(elem, "_") || strings.HasPrefix(elem, ".") {
			return true
		}
	}
	return false
}

func fileMatches(pattern, name string) bool {
	ok, err := path.Match(pattern, filepath.Base(name))
	return err == nil && ok
}

// validateLibraryFields checks the File, Tests, IO and Config fields of the
// Libraries table without loading code.
func validateLibraryFields(t Tables) []Violation {
	var vs []Violation
	bad := func(msg, fix string) {
		vs = append(vs, Violation{Rule: "8", Check: "libraries", Msg: msg, Fix: fix})
	}
	for _, l := range t.Libraries {
		if l.File != "" {
			if _, err := path.Match(l.File, ""); err != nil || strings.Contains(l.File, "/") {
				bad(fmt.Sprintf("Libraries entry %q: File %q is not a file name pattern", l.Path, l.File), "give a base-name pattern such as *_http.go")
			}
		}
		for _, p := range l.Tests {
			if err := engine.ValidPattern(p, false); err != nil {
				bad(fmt.Sprintf("Libraries entry %q: Tests: %v", l.Path, err), "fix the pattern")
			}
		}
		if l.Config && !l.IO {
			bad(fmt.Sprintf("Libraries entry %q says Config: true and IO: false; Config: true requires IO: true", l.Path), "set IO: true")
		}
		if (isStd(l.Path) || l.Path == "C") && l.Config {
			bad(fmt.Sprintf("Libraries entry %q says Config: true; a standard library package is Config: false", l.Path), "set Config: false")
		}
		if isStd(l.Path) && l.Path != "unsafe" && len(l.In) == 0 && len(l.Tests) > 0 {
			bad(fmt.Sprintf("Libraries entry %q allows only test code, which the built-in entry already allows every standard library package", l.Path), "remove the entry")
		}
	}
	return vs
}

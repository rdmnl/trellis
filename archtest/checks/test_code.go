package checks

import (
	"fmt"
	"regexp"
)

// majorSuffix is a module path's /vN suffix.
var majorSuffix = regexp.MustCompile(`/v[0-9]+$`)

// isArchtestModule reports whether modPath, without a /vN suffix, is the
// archtest module's path (rules.md Definitions).
func isArchtestModule(modPath string) bool {
	return majorSuffix.ReplaceAllString(modPath, "") == majorSuffix.ReplaceAllString(archtestModule, "")
}

// checkTestCode is rule 15: rule 15's packages are imported only by test code
// (and, in the archtest module, where a Libraries entry allows), and code
// that is not test code never imports test code of the Go module.
func checkTestCode(r *Repo, t Tables) []Violation {
	var vs []Violation
	archtest := isArchtestModule(r.ModPath)
	for _, p := range r.SortedPkgs() {
		for _, f := range p.Files {
			if f.Test || p.TestCode {
				continue
			}
			for _, is := range f.ImportPaths() {
				if target := r.Local(is.Path); target != nil {
					if target.TestCode {
						vs = append(vs, Violation{Rule: "15", Check: "test_code", Pkg: p.Rel, Pos: r.Pos(is.Pos),
							Msg: fmt.Sprintf("imports %s, which is test code", target.Rel),
							Fix: "code that is not test code never imports test code; move what it needs out of the test package"})
					}
					continue
				}
				if !rule15(is.Path) {
					continue
				}
				if archtest {
					if idx := applies(t, is.Path); idx >= 0 && inPatterns(t.Libraries[idx].In, p.Rel) {
						continue
					}
				}
				vs = append(vs, Violation{Rule: "15", Check: "test_code", Pkg: p.Rel, Pos: r.Pos(is.Pos),
					Msg: fmt.Sprintf("imports %s outside test code", is.Path),
					Fix: "use it only in _test.go files or a test-support package (<pkg>test beside <pkg>)"})
			}
		}
	}
	return vs
}

// validateTestCode is rule 15's part of the Libraries table: an entry that
// allows one of rule 15's packages outside test code is accepted only in
// the archtest module.
func validateTestCode(modPath string, t Tables) []Violation {
	if isArchtestModule(modPath) {
		return nil
	}
	var vs []Violation
	for _, l := range t.Libraries {
		if len(l.In) > 0 && (rule15(l.Path) || l.Path == "testing/...") {
			vs = append(vs, Violation{Rule: "15", Check: "test_code",
				Msg: fmt.Sprintf("Libraries entry %q allows a test package outside test code; only the archtest module may have such an entry", l.Path),
				Fix: "remove the entry: test code imports it without one"})
		}
	}
	return vs
}

package checks

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// lintConfigNames are the files golangci-lint reads as its configuration.
var lintConfigNames = setOf(".golangci.yml", ".golangci.yaml", ".golangci.toml", ".golangci.json")

// checkLintConfig is rule 21: no lint configuration of its own anywhere in the
// Go module (nested Go modules, .git and the top-level vendor/ aside: vendored
// libraries carry configurations the project cannot change). A directory merely
// named vendor deeper down is still checked. It runs once per Go module.
func checkLintConfig(root string) ([]Violation, error) {
	var vs []Violation
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			if d.Name() == ".git" || p == filepath.Join(root, "vendor") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir // a nested Go module checks itself
			}
			return nil
		}
		if lintConfigNames[d.Name()] {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			vs = append(vs, Violation{Rule: "21", Check: "lint_config", Pos: filepath.ToSlash(rel),
				Msg: fmt.Sprintf("%s is a lint configuration of the repository's own", filepath.ToSlash(rel)),
				Fix: "remove it: golangci-lint runs with the archtest module's golangci/config.yml, and a lint exception is a //nolint with why"})
		}
		return nil
	})
	return vs, err
}

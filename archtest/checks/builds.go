package checks

import (
	"fmt"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// checkBuilds is build coverage: every .go file of the Go module is in at least one
// listed build. It runs once per Go module, across all its builds.
func checkBuilds(root string, builds []Build) ([]Violation, error) {
	var vs []Violation
	names := make([]string, len(builds))
	for i, b := range builds {
		names[i] = engine.BuildName(b)
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == root {
				return nil
			}
			n := d.Name()
			if n == "vendor" || n == "testdata" || strings.HasPrefix(n, "_") || strings.HasPrefix(n, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir // a nested Go module checks itself
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		ignored, err := markedIgnore(p)
		if err != nil {
			return err
		}
		if ignored {
			return nil
		}
		dir, name := filepath.Split(p)
		cgo, err := importsC(p)
		if err != nil {
			return err
		}
		for _, b := range builds {
			if cgo && !b.CGO {
				continue // go/build leaves cgo files out without cgo
			}
			in, err := inBuild(b, dir, name)
			if err != nil {
				return err
			}
			if in {
				return nil
			}
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		vs = append(vs, Violation{Rule: "builds", Check: "builds", Pos: rel,
			Msg: fmt.Sprintf("%s is in none of the listed builds (%s), so no check sees it", rel, strings.Join(names, "; ")),
			Fix: "add a Builds entry, with why, for the platform or tags it is for; or remove the file. A tool dependency goes in go.mod's tool directive, not a //go:build tools file"})
		return nil
	})
	return vs, err
}

// inBuild reports whether a file is in build b (rules.md Definitions):
// cgo aside, with the running toolchain's go1.N tags, or, when only a newer toolchain
// would build it, with every go1.N tag.
func inBuild(b Build, dir, name string) (bool, error) {
	ctx := build.Default
	ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = b.GOOS, b.GOARCH, b.CGO
	ctx.BuildTags = b.Tags
	in, err := ctx.MatchFile(dir, name)
	if err != nil || in {
		return in, err
	}
	ctx.ReleaseTags = allReleaseTags
	return ctx.MatchFile(dir, name)
}

// allReleaseTags is every go1.N tag a toolchain of this major version could
// set.
var allReleaseTags = func() []string {
	tags := make([]string, 0, 1000)
	for i := 1; i <= 1000; i++ {
		tags = append(tags, fmt.Sprintf("go1.%d", i))
	}
	return tags
}()

// importsC reports whether a file imports cgo's "C". A file that does not
// parse is left to MatchFile and the loader.
func importsC(p string) (bool, error) {
	f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
	if err != nil {
		return false, nil // the build that loads it reports the syntax error
	}
	for _, is := range f.Imports {
		if is.Path.Value == `"C"` {
			return true, nil
		}
	}
	return false, nil
}

// markedIgnore reports whether a file's //go:build expression is the single
// tag ignore.
func markedIgnore(p string) (bool, error) {
	src, err := os.ReadFile(p)
	if err != nil {
		return false, err
	}
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			return false, nil
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return false, nil // not "ignore": MatchFile reports the malformed line
		}
		tag, ok := expr.(*constraint.TagExpr)
		return ok && tag.Tag == "ignore", nil
	}
	return false, nil
}

package checks

import (
	"fmt"
	"go/ast"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/rdmnl/trellis/archtest/engine"
)

// knownOS and knownArch are Go's own lists (internal/syslist), which
// go/build uses to read a file name's build suffix.
var knownOS = setOf("aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js",
	"linux", "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos")

var knownArch = setOf("386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64",
	"mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le", "ppc", "ppc64", "ppc64le",
	"riscv", "riscv64", "s390", "s390x", "sparc", "sparc64", "wasm")

// stripBuildSuffix drops a _GOOS, _GOARCH or _GOOS_GOARCH suffix from a
// file's base name without its extension (rules.md Definitions).
func stripBuildSuffix(name string) string {
	parts := strings.Split(name, "_")
	n := len(parts)
	switch {
	case n >= 3 && knownOS[parts[n-2]] && knownArch[parts[n-1]]:
		return strings.Join(parts[:n-2], "_")
	case n >= 2 && (knownOS[parts[n-1]] || knownArch[parts[n-1]]):
		return strings.Join(parts[:n-1], "_")
	}
	return name
}

// lastElem is the last element of a package's import path; for the root
// package, of the module path without its /vN suffix.
func lastElem(r *Repo, p *Package) string {
	if p.Rel == "." {
		return path.Base(majorSuffix.ReplaceAllString(r.ModPath, ""))
	}
	return path.Base(p.Path)
}

// goFilesOnDisk lists a directory's .go files, split into test files and
// the others, whatever build they belong to.
func goFilesOnDisk(dir string) (tests, others []string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") {
			continue
		}
		if strings.HasSuffix(n, "_test.go") {
			tests = append(tests, n)
		} else {
			others = append(others, n)
		}
	}
	return tests, others
}

// declaresOnlyTestMain reports whether a file declares nothing but a
// function TestMain (imports aside).
func declaresOnlyTestMain(f *ast.File) bool {
	found := false
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			if d.Tok.String() != "import" {
				return false
			}
		case *ast.FuncDecl:
			if d.Recv != nil || d.Name.Name != "TestMain" {
				return false
			}
			found = true
		default:
			return false
		}
	}
	return found
}

// testNamePasses applies rule 16 to one test file, without the TestFiles table.
func testNamePasses(r *Repo, p *Package, f *File) bool {
	dir := filepath.Dir(f.Name)
	relDir := "."
	if rel, err := filepath.Rel(r.Root, dir); err == nil {
		relDir = filepath.ToSlash(rel)
	}
	if engine.Under(relDir, "test") || engine.Under(relDir, "tools") {
		return true
	}
	_, others := goFilesOnDisk(dir)
	if len(others) == 0 {
		return true
	}
	base := filepath.Base(f.Name)
	if base == "export_test.go" || base == "example_test.go" || strings.HasPrefix(base, "example_") {
		return true
	}
	if base == "main_test.go" && declaresOnlyTestMain(f.AST) {
		return true
	}
	x := stripBuildSuffix(strings.TrimSuffix(base, "_test.go"))
	if x == lastElem(r, p) {
		return true
	}
	for _, o := range others {
		if stripBuildSuffix(strings.TrimSuffix(o, ".go")) == x {
			return true
		}
	}
	return false
}

// checkTestNames is rule 16: a test file is named after the file it tests, or
// is a TestFiles entry. Generated test files are not judged.
func checkTestNames(r *Repo, t Tables, u *usage) []Violation {
	var vs []Violation
	entries := map[string]int{}
	for i, e := range t.TestFiles {
		entries[e.Path] = i
	}
	for _, p := range r.SortedPkgs() {
		for _, f := range p.Files {
			if !f.Test {
				continue
			}
			rel, err := filepath.Rel(r.Root, f.Name)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			i, listed := entries[rel]
			if f.Generated || testNamePasses(r, p, f) {
				continue
			}
			if listed {
				u.testFilesNeeded[i] = true
				continue
			}
			x := stripBuildSuffix(strings.TrimSuffix(filepath.Base(f.Name), "_test.go"))
			vs = append(vs, Violation{Rule: "16", Check: "test_names", Pkg: p.Rel, Pos: r.Pos(f.AST.Package),
				Msg: fmt.Sprintf("test file %s is named after %s.go, which is not in its directory", filepath.Base(f.Name), x),
				Fix: "name the test file after the file it tests (x.go → x_test.go), or add a TestFiles entry with why"})
		}
	}
	return vs
}

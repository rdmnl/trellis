package engine

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// Repo is one Go module loaded for one build.
type Repo struct {
	Root    string // absolute directory of go.mod
	ModPath string // module path from go.mod
	Service bool   // has cmd/ at its root
	Fset    *token.FileSet
	Pkgs    map[string]*Package // by rel path
	ByPath  map[string]*Package // by import path

	// Tables are the repository's tables, set before its own checks run.
	Tables Tables
}

// Package is one package of the Go module, its test variants merged into it.
type Package struct {
	Rel, Path, Name string
	Files           []*File
	Types           *types.Package // of the non-test variant; nil if it has no non-test files
	Info            *types.Info    // of the non-test variant
	HasNonTest      bool
	TestCode        bool // the whole package is test code
	Generated       bool // a generated package: its non-test files are all generated

	// Layer and Module are set by the shared checks before a repository's
	// own checks run: the package's layer (rule 1: domain, app, adapter,
	// contract, assembly, kernel, platform, wire, root, cmd), and the
	// directory of the module it belongs to. Both are "" for test code, for
	// a package in no layer or no module, and in a library.
	Layer, Module string
}

// File is one source File, with the typed syntax of the variant it came from.
type File struct {
	Pkg  *Package
	Name string // absolute: the file of GoFiles, as written
	AST  *ast.File
	// Source is the file as written, for its imports, comments and header:
	// AST itself, except for a file that imports "C", whose AST is cgo's
	// rewrite of it (no import "C", imports of its own, positions mapped
	// back to Name by //line directives).
	Source    *ast.File
	Info      *types.Info
	Test      bool // a _test.go file
	Generated bool
	Imports   map[string]*packages.Package
}

func (f *File) ImportPaths() []ImportSpec {
	var out []ImportSpec
	for _, is := range f.Source.Imports {
		p, err := strconv.Unquote(is.Path.Value)
		if err != nil {
			continue
		}
		out = append(out, ImportSpec{Path: p, Pos: is.Pos()})
	}
	return out
}

type ImportSpec struct {
	Path string
	Pos  token.Pos
}

// NonTestFiles are the files of p that are not test code.
func (p *Package) NonTestFiles() []*File {
	if p.TestCode {
		return nil
	}
	var out []*File
	for _, f := range p.Files {
		if !f.Test {
			out = append(out, f)
		}
	}
	return out
}

func ReadModulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "//"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if rest, ok := strings.CutPrefix(line, "module"); ok && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
			mp := strings.TrimSpace(rest)
			if uq, err := strconv.Unquote(mp); err == nil {
				mp = uq
			}
			if mp != "" {
				return mp, nil
			}
		}
	}
	return "", fmt.Errorf("%s/go.mod: no module directive", root)
}

func Load(root string, b Build) (*Repo, error) {
	modPath, err := ReadModulePath(root)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(filepath.Join(root, "cmd"))
	r := &Repo{
		Root:    root,
		ModPath: modPath,
		Service: err == nil && st.IsDir(),
		Fset:    token.NewFileSet(),
		Pkgs:    map[string]*Package{},
		ByPath:  map[string]*Package{},
	}
	cgo := "0"
	if b.CGO {
		cgo = "1"
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles |
			packages.NeedImports | packages.NeedTypes | packages.NeedTypesInfo |
			packages.NeedSyntax | packages.NeedModule | packages.NeedForTest,
		Dir:   root,
		Tests: true,
		Fset:  r.Fset,
		Env: append(os.Environ(),
			"GOWORK=off", "GOOS="+b.GOOS, "GOARCH="+b.GOARCH, "CGO_ENABLED="+cgo,
			"GOFLAGS=-mod=readonly"),
	}
	if len(b.Tags) > 0 {
		cfg.BuildFlags = []string{"-tags=" + strings.Join(b.Tags, ",")}
	}
	loaded, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, fmt.Errorf("build %s: %w", BuildName(b), err)
	}

	// Non-test variants first, so a file shared by a package and its test
	// variant is read from the non-test one.
	sort.SliceStable(loaded, func(i, j int) bool {
		return loaded[i].ForTest == "" && loaded[j].ForTest != ""
	})
	tested := map[string]bool{} // the packages with tests
	for _, lp := range loaded {
		tested[lp.ForTest] = true
	}
	var loadErrs []string
	seen := map[string]bool{}
	for _, lp := range loaded {
		if under, ok := strings.CutSuffix(lp.ID, ".test"); ok && tested[under] {
			continue // the test main go generated, not a package named x.test
		}
		base := lp.PkgPath
		if lp.ForTest != "" {
			base = lp.ForTest
		}
		if lp.Module != nil && lp.Module.Path != modPath {
			continue
		}
		for _, e := range lp.Errors {
			if strings.Contains(e.Msg, "no non-test Go files") {
				continue
			}
			loadErrs = append(loadErrs, e.Error())
		}
		p := r.ByPath[base]
		if p == nil {
			p = &Package{Path: base, Rel: r.Rel(base)}
			r.ByPath[base] = p
			r.Pkgs[p.Rel] = p
		}
		goFiles := map[string]bool{}
		for _, f := range lp.GoFiles {
			goFiles[f] = true
		}
		if lp.ForTest == "" {
			p.Name = lp.Name
			p.Types = lp.Types
			p.Info = lp.TypesInfo
		}
		for i, syn := range lp.Syntax {
			if i >= len(lp.CompiledGoFiles) {
				break
			}
			name, src, err := r.sourceOf(lp.CompiledGoFiles[i], syn, goFiles)
			if err != nil {
				loadErrs = append(loadErrs, err.Error())
				continue
			}
			if name == "" || seen[name] { // cgo's own output, or already read
				continue
			}
			seen[name] = true
			f := &File{
				Pkg:       p,
				Name:      name,
				AST:       syn,
				Source:    src,
				Info:      lp.TypesInfo,
				Test:      strings.HasSuffix(name, "_test.go"),
				Generated: ast.IsGenerated(src),
				Imports:   lp.Imports,
			}
			p.Files = append(p.Files, f)
		}
	}
	if len(loadErrs) > 0 {
		sort.Strings(loadErrs)
		return nil, fmt.Errorf("build %s: the Go module does not load:\n  %s", BuildName(b), strings.Join(dedupe(loadErrs), "\n  "))
	}
	for _, p := range r.Pkgs {
		nonTest, gen := 0, 0
		for _, f := range p.Files {
			if !f.Test {
				nonTest++
				if f.Generated {
					gen++
				}
			}
		}
		p.HasNonTest = nonTest > 0
		p.Generated = nonTest > 0 && gen == nonTest
		p.TestCode = r.isTestCode(p)
		if !p.HasNonTest {
			p.Types, p.Info = nil, nil
		}
	}
	return r, nil
}

// sourceOf maps a file of CompiledGoFiles, and its typed syntax, to the file
// of GoFiles it was compiled from, and returns that file as written. A file
// of GoFiles is itself. With cgo, a file that imports "C" is compiled from
// cgo's rewrite of it, in the build cache: its package clause maps back to
// the hand-written file through cgo's //line directives, and the hand-written
// file is parsed again so that its imports (import "C" among them) and
// header are read as written. cgo's other output maps to no file of GoFiles:
// its name is "".
func (r *Repo) sourceOf(compiled string, syn *ast.File, goFiles map[string]bool) (string, *ast.File, error) {
	if goFiles[compiled] {
		return compiled, syn, nil
	}
	name := r.Fset.PositionFor(syn.Package, true).Filename
	if !goFiles[name] {
		return "", nil, nil
	}
	src, err := parser.ParseFile(r.Fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", name, err)
	}
	return name, src, nil
}

// Rel is the package path relative to the Go module root.
func (r *Repo) Rel(importPath string) string {
	if importPath == r.ModPath {
		return "."
	}
	return strings.TrimPrefix(importPath, r.ModPath+"/")
}

// isTestCode applies the Definitions' "Test code" to a whole package.
func (r *Repo) isTestCode(p *Package) bool {
	if !p.HasNonTest {
		return true
	}
	if Under(p.Rel, "test") || Under(p.Rel, "tools") {
		return true
	}
	if p.Rel == "." {
		return false
	}
	parent := path.Dir(p.Rel)
	parentLast := path.Base(parent)
	if parent == "." {
		parentLast = path.Base(r.ModPath)
	}
	return path.Base(p.Rel) == parentLast+"test"
}

func (r *Repo) Pos(p token.Pos) string {
	if !p.IsValid() {
		return ""
	}
	position := r.Fset.Position(p)
	name := position.Filename
	if rel, err := filepath.Rel(r.Root, name); err == nil {
		name = filepath.ToSlash(rel)
	}
	return fmt.Sprintf("%s:%d", name, position.Line)
}

// Local returns the package of the Go module at import path p, or nil.
func (r *Repo) Local(p string) *Package { return r.ByPath[p] }

// Unloaded reports whether f imports, at import path p, a package of this
// Go module that ./... does not load: one under a testdata directory or a
// directory whose name starts with _ or . (the go command leaves those out
// of ./... but builds them when imported). No check sees such a package's
// code, so it is neither local nor outside. A nested Go module is outside,
// whatever its path.
func (r *Repo) Unloaded(f *File, p string) bool {
	if r.ByPath[p] != nil {
		return false
	}
	ip := f.Imports[p]
	if ip == nil {
		return false
	}
	if ip.Module != nil {
		return ip.Module.Path == r.ModPath
	}
	return p == r.ModPath || strings.HasPrefix(p, r.ModPath+"/")
}

func (r *Repo) SortedPkgs() []*Package {
	out := make([]*Package, 0, len(r.Pkgs))
	for _, p := range r.Pkgs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })
	return out
}

func BuildName(b Build) string {
	s := b.GOOS + "/" + b.GOARCH
	if b.CGO {
		s += " cgo"
	}
	if len(b.Tags) > 0 {
		s += " tags=" + strings.Join(b.Tags, ",")
	}
	return s
}

func dedupe(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

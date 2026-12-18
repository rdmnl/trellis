package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// build is one entry of archtest's Builds table: an operating system, an
// architecture, cgo and build tags the service's code is built with.
type build struct {
	goos, goarch string
	cgo          bool
	tags         []string
}

func (b build) String() string {
	s := b.goos + "/" + b.goarch
	if b.cgo {
		s += " with cgo"
	}
	if len(b.tags) > 0 {
		s += " tags " + strings.Join(b.tags, ",")
	}
	return s
}

// lint runs golangci-lint with archtest's configuration once for each build
// the project's archtest checks, so that code behind a build tag is linted
// too, as CI must (rules.md, How the rules are applied).
func (p *project) lint(stdout, stderr io.Writer) error {
	builds, err := buildsOf(p.file("internal", "archtest"))
	if err != nil {
		return seeDocs("tests", err)
	}
	dir, err := p.archtestDir()
	if err != nil {
		return err
	}
	pinned, err := os.ReadFile(filepath.Join(dir, "golangci", "VERSION"))
	if err != nil {
		return err
	}
	version := strings.TrimSpace(string(pinned))
	bin, err := exec.LookPath("golangci-lint")
	if err != nil {
		return fmt.Errorf("golangci-lint is not on PATH: install %s (go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v%s)", version, version)
	}
	if out, err := exec.Command(bin, "version", "--short").Output(); err != nil {
		return fmt.Errorf("golangci-lint version: %w", err)
	} else if have := strings.TrimPrefix(strings.TrimSpace(string(out)), "v"); have != version {
		fmt.Fprintf(stderr, "golangci-lint is %s; the rules are checked with %s, whose findings may differ\n", have, version)
	}
	var failed []string
	for _, b := range builds {
		if b.cgo && (b.goos != runtime.GOOS || b.goarch != runtime.GOARCH) {
			// Its C code needs that system's compiler and headers.
			fmt.Fprintf(stdout, "%s: not linted on %s/%s, which cannot build it: run scaffold lint there too\n", b, runtime.GOOS, runtime.GOARCH)
			continue
		}
		fmt.Fprintf(stdout, "%s:\n", b)
		args := []string{"run", "--config", filepath.Join(dir, "golangci", "config.yml")}
		if len(b.tags) > 0 {
			args = append(args, "--build-tags", strings.Join(b.tags, ","))
		}
		cgo := "0"
		if b.cgo {
			cgo = "1"
		}
		cmd := exec.Command(bin, append(args, "./...")...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = p.root, stdout, stderr
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOOS="+b.goos, "GOARCH="+b.goarch, "CGO_ENABLED="+cgo)
		if err := cmd.Run(); err != nil {
			if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) {
				return fmt.Errorf("golangci-lint: %w", err)
			}
			failed = append(failed, b.String())
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("lint failed for %s", strings.Join(failed, "; "))
	}
	return nil
}

// archtestDir is where the Go command keeps the archtest module the project
// requires, downloaded when it is not there yet.
func (p *project) archtestDir() (string, error) {
	run := func(args ...string) (string, error) {
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env, cmd.Stderr = p.root, append(os.Environ(), "GOWORK=off"), os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	list := []string{"list", "-mod=readonly", "-m", "-f", "{{.Dir}}", archtestModule}
	dir, err := run(list...)
	if err != nil || dir != "" {
		return dir, err
	}
	if _, err := run("mod", "download", archtestModule); err != nil {
		return "", err
	}
	return run(list...)
}

// buildsOf reads the Builds of the archtest tables the test files of dir
// declare, each once: every archtest.Build written there. None is what
// archtest checks then, linux/amd64 without cgo.
func buildsOf(dir string) ([]build, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		return nil, err
	}
	var out []build
	for _, name := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		var bad error
		add := func(e ast.Expr) {
			lit, ok := e.(*ast.CompositeLit)
			if !ok {
				bad = fmt.Errorf("%s: write each archtest.Build in the table itself, for scaffold lint to read", fset.Position(e.Pos()))
				return
			}
			b, err := buildLit(lit)
			if err != nil {
				bad = fmt.Errorf("%s: %w", fset.Position(lit.Pos()), err)
				return
			}
			if !slices.ContainsFunc(out, func(o build) bool { return o.String() == b.String() }) {
				out = append(out, b)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || bad != nil {
				return bad == nil
			}
			if isBuild(lit.Type) {
				add(lit)
				return false
			}
			if a, ok := lit.Type.(*ast.ArrayType); ok && isBuild(a.Elt) {
				for _, e := range lit.Elts {
					add(e)
				}
				return false
			}
			return true
		})
		if bad != nil {
			return nil, bad
		}
	}
	if len(out) == 0 {
		out = []build{{goos: "linux", goarch: "amd64"}}
	}
	return out, nil
}

// isBuild reports whether e is the type archtest.Build.
func isBuild(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Build" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && (x.Name == "archtest" || x.Name == "engine")
}

func buildLit(lit *ast.CompositeLit) (build, error) {
	var b build
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return b, errors.New("name the fields of an archtest.Build, for scaffold lint to read")
		}
		key, _ := kv.Key.(*ast.Ident)
		if key == nil {
			continue
		}
		ok = true
		switch key.Name {
		case "GOOS":
			b.goos, ok = stringLit(kv.Value)
		case "GOARCH":
			b.goarch, ok = stringLit(kv.Value)
		case "CGO":
			id, isIdent := kv.Value.(*ast.Ident)
			ok = isIdent && (id.Name == "true" || id.Name == "false")
			b.cgo = ok && id.Name == "true"
		case "Tags":
			tags, isLit := kv.Value.(*ast.CompositeLit)
			if ok = isLit; ok {
				for _, t := range tags.Elts {
					tag, isString := stringLit(t)
					ok = ok && isString
					b.tags = append(b.tags, tag)
				}
			}
		}
		if !ok {
			return b, fmt.Errorf("write the %s of an archtest.Build as a literal, for scaffold lint to read", strconv.Quote(key.Name))
		}
	}
	return b, nil
}

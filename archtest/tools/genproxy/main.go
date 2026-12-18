// Command genproxy writes a module proxy that GOPROXY=file://<out> serves,
// from module source directories named <module path>@<version> under src:
//
//	go run ./tools/genproxy -src testdata/proxy-src -out testdata/proxy
//
// The fixtures load their outside modules from testdata/proxy. With -module,
// -version and -dir it adds one module instead, such as this one, so that the
// scaffold's tests can require this working tree's archtest:
//
//	go run ./tools/genproxy -module github.com/rdmnl/trellis/archtest -version v0.1.0 -dir . -out /tmp/proxy
package main

import (
	"bytes"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/zip"
)

func main() {
	src := flag.String("src", "", "directory holding <module path>@<version> source directories")
	out := flag.String("out", "", "proxy directory to write")
	mod := flag.String("module", "", "with -version and -dir: the one module to add")
	version := flag.String("version", "", "the module's version")
	dir := flag.String("dir", "", "the module's source directory")
	flag.Parse()
	if err := run(*src, *out, *mod, *version, *dir); err != nil {
		fmt.Fprintln(os.Stderr, "genproxy:", err)
		os.Exit(1)
	}
}

func run(src, out, mod, version, dir string) error {
	if out == "" {
		return fmt.Errorf("-out is required")
	}
	if mod != "" {
		return add(out, module.Version{Path: mod, Version: version}, dir)
	}
	if src == "" {
		return fmt.Errorf("give -src, or -module, -version and -dir")
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() || !strings.Contains(d.Name(), "@") {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		path, version, _ := strings.Cut(filepath.ToSlash(rel), "@")
		if err := add(out, module.Version{Path: path, Version: version}, p); err != nil {
			return err
		}
		return filepath.SkipDir
	})
}

// add writes one module version into the proxy at out.
func add(out string, mv module.Version, dir string) error {
	if err := module.Check(mv.Path, mv.Version); err != nil {
		return err
	}
	esc, err := module.EscapePath(mv.Path)
	if err != nil {
		return err
	}
	vdir := filepath.Join(out, filepath.FromSlash(esc), "@v")
	if err := os.MkdirAll(vdir, 0o755); err != nil {
		return err
	}
	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return err
	}
	var z bytes.Buffer
	if err := zip.CreateFromDir(&z, mv, dir); err != nil {
		return err
	}
	files := map[string][]byte{
		mv.Version + ".mod":  gomod,
		mv.Version + ".zip":  z.Bytes(),
		mv.Version + ".info": fmt.Appendf(nil, "{\"Version\":%q,\"Time\":\"2026-01-01T00:00:00Z\"}\n", mv.Version),
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(vdir, name), data, 0o644); err != nil {
			return err
		}
	}
	return writeList(vdir, mv.Version)
}

// writeList adds version to the @v/list file.
func writeList(vdir, version string) error {
	listPath := filepath.Join(vdir, "list")
	seen := map[string]bool{version: true}
	if data, err := os.ReadFile(listPath); err == nil {
		for v := range strings.FieldsSeq(string(data)) {
			seen[v] = true
		}
	}
	var vs []string
	for v := range seen {
		vs = append(vs, v)
	}
	sort.Strings(vs)
	return os.WriteFile(listPath, []byte(strings.Join(vs, "\n")+"\n"), 0o644)
}

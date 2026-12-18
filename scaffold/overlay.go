package main

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// overlay holds the code that is the same in every project, as real Go
// packages of this module, compiled and tested here. overlay/base mirrors a
// project's layout. Its packages are in every project, except the
// directories a capability owns (capabilityDirs), which only enabling it
// writes: one tree, since Go's internal rule keeps the packages of one
// overlay tree from another's.
//
// scaffold writes each file into the project as a generated file (name.go
// becomes name_gen.go) with its imports rewritten to the project's module
// path, and sync rewrites them all, which is how a newer scaffold upgrades
// a project. Files already named _gen.go or _gen_test.go are stand-ins for
// files sync generates from the project's directories: they let the overlay
// compile here and are never copied.
//
// A file constrained to the tenancy build tag is written only to a project
// with tenancy, one constrained to !tenancy only to one without, both
// without the constraint: go test -tags tenancy tests the overlay as a
// project with tenancy has it. With tenancy, the kernel package tenant is
// written as the project's own word for a tenant (renameTenant).
//
//go:embed overlay
var overlay embed.FS

var overlayImport = regexp.MustCompile(`"github\.com/rdmnl/trellis/scaffold/overlay/[a-z0-9]+/`)

// capabilityDirs are the directories of overlay/base that a capability
// owns: written only when it is enabled.
var capabilityDirs = map[string][]string{
	"postgres": {"internal/platform/postgres", "internal/platform/jobqueue", "internal/kernel/retry", "internal/kernel/jobstats"},
	"auth":     {"internal/kernel/caller", "internal/platform/auth"},
	"tenancy":  {"internal/kernel/tenant", "internal/kernel/ticketerr", "internal/platform/ticket"},
	"storage":  {"internal/platform/storage"},
	"sentry":   {"internal/platform/sentry"},
	"openapi":  {"internal/platform/openapi"},
}

// writeOverlay writes the files of overlay/base into the project, but for
// the directories capabilities own, or, for a capability, its directories.
func (p *project) writeOverlay(name string) error {
	dirs, ok := capabilityDirs[name]
	if !ok {
		if err := p.roomForKernel(); err != nil {
			return err
		}
		return p.writeOverlayDir("overlay/"+name, "", true)
	}
	for _, d := range dirs {
		if err := p.writeOverlayDir("overlay/base", d, false); err != nil {
			return err
		}
	}
	return nil
}

// roomForKernel stops a sync that would write one of the kernel's packages
// into the project's own of the same name (internal/kernel/paging, written
// before the scaffold had one): two packages would be in one directory.
func (p *project) roomForKernel() error {
	const root = "overlay/base/internal/kernel"
	packages, err := overlay.ReadDir(root)
	if err != nil {
		return err
	}
	for _, d := range packages {
		if ownedByCapability("internal/kernel/" + d.Name()) {
			continue
		}
		own, err := filepath.Glob(p.file("internal", "kernel", d.Name(), "*.go"))
		if err != nil {
			return err
		}
		if len(own) == 0 || exists(p.file("internal", "kernel", d.Name(), d.Name()+"_gen.go")) {
			continue
		}
		return fmt.Errorf("internal/kernel/%s is a package of yours, and of the scaffold's from this version on: rename yours (the directory, its package and the imports of it), then run go tool scaffold sync again", d.Name())
	}
	return nil
}

// writeOverlayDir writes the files of root/sub into the project, at sub.
// skipOwned leaves out the directories a capability owns.
func (p *project) writeOverlayDir(root, sub string, skipOwned bool) error {
	dir := root
	if sub != "" {
		dir += "/" + sub
	}
	return fs.WalkDir(overlay, dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := strings.TrimPrefix(path, root+"/")
		if d.IsDir() {
			if skipOwned && ownedByCapability(rel) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_gen.go") || strings.HasSuffix(path, "_gen_test.go") {
			return nil
		}
		if strings.HasSuffix(rel, "_test.go") && !projectTests[rel] && !p.platformTests() {
			return nil // the platform's own test: Trellis runs it, a project does not
		}
		switch {
		case strings.HasSuffix(rel, "_test.go"):
			rel = strings.TrimSuffix(rel, "_test.go") + "_gen_test.go"
		case strings.HasSuffix(rel, ".go"):
			rel = strings.TrimSuffix(rel, ".go") + "_gen.go"
		}
		src, err := overlay.ReadFile(path)
		if err != nil {
			return err
		}
		src, keep := p.variant(src)
		if !keep {
			return nil
		}
		src = overlayImport.ReplaceAll(src, []byte(`"`+p.modPath+`/`))
		if p.tenant != "" {
			rel, src = renameTenant(p.tenant, rel, src)
		}
		return p.writeGenerated(p.file(filepath.FromSlash(rel)), append([]byte(genHeader), src...))
	})
}

var buildConstraint = regexp.MustCompile(`\A//go:build (!?tenancy)\n\n`)

// variant returns src without its build constraint, and whether the
// project has it: a file for tenancy only when tenancy is enabled, one for
// !tenancy only when it is not. A file with another constraint is a bug of
// the overlay's, which TestOverlayConstraints catches.
func (p *project) variant(src []byte) ([]byte, bool) {
	m := buildConstraint.FindSubmatch(src)
	if m == nil {
		return src, true
	}
	want := "!tenancy"
	if p.tenant != "" {
		want = "tenancy"
	}
	return src[len(m[0]):], string(m[1]) == want
}

var (
	tenantImport    = regexp.MustCompile(`(/internal/kernel/)tenant(/tenanttest)?"`)
	tenantPackage   = regexp.MustCompile(`(?m)^package tenant(test)?(_test)?$`)
	tenantQualifier = regexp.MustCompile(`\btenant(test)?\.([A-Z])`)
)

// renameTenant writes the overlay's kernel package tenant, and the code
// using it, in the project's own word for a tenant, name: the package
// internal/kernel/<name> and its test helper <name>test, imported and
// referred to by those names. The word tenant elsewhere, in prose, stays:
// it is the generic name of what <name> is.
func renameTenant(name, rel string, src []byte) (string, []byte) {
	inKernel := false
	if rest, ok := strings.CutPrefix(rel, "internal/kernel/tenant/"); ok {
		if file, ok := strings.CutPrefix(rest, "tenanttest/"); ok {
			if f, ok := strings.CutPrefix(file, "tenanttest"); ok {
				file = name + "test" + f
			}
			rest = name + "test/" + file
		}
		rel, inKernel = "internal/kernel/"+name+"/"+rest, true
		src = tenantPackage.ReplaceAll(src, []byte("package "+name+"$1$2"))
	}
	if !inKernel && !tenantImport.Match(src) {
		return rel, src
	}
	src = tenantImport.ReplaceAllFunc(src, func(b []byte) []byte {
		m := tenantImport.FindSubmatch(b)
		out := string(m[1]) + name
		if len(m[2]) > 0 {
			out += "/" + name + "test"
		}
		return []byte(out + `"`)
	})
	return rel, tenantQualifier.ReplaceAll(src, []byte(name+"$1.$2"))
}

// projectTests are the overlay's tests that test the project, not the
// platform: the root's, which build every module of the project with
// ConfigForTest and start it. Every other overlay test tests the platform's
// or the kernel's code, which Trellis tests in its own repository: a
// project gets them only when it ejects, and owns that code.
var projectTests = map[string]bool{"internal/root/root_test.go": true}

// platformTests reports whether the overlay's tests of the platform and the
// kernel are written too: when the project ejects, and in the projects the
// scaffold's own tests make (SCAFFOLD_PLATFORM_TESTS=1), which check the
// copies as projects have them (the tenant renamed, the tenancy variants).
func (p *project) platformTests() bool {
	return p.ejecting || os.Getenv("SCAFFOLD_PLATFORM_TESTS") == "1"
}

// ownedByCapability reports whether rel, a directory of overlay/base, is a
// capability's.
func ownedByCapability(rel string) bool {
	for _, dirs := range capabilityDirs {
		for _, d := range dirs {
			if rel == d {
				return true
			}
		}
	}
	return false
}

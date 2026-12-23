package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// archtestModule is the Go module of the shared architecture checks
// (rules.md); every project requires it and runs them in internal/archtest.
const archtestModule = "github.com/rdmnl/trellis/archtest"

// archtestVersion is the version of archtestModule a project requires: the
// archtest release this scaffold is released with (archtest/vX.Y.Z, tagged
// first). SCAFFOLD_ARCHTEST_VERSION names another, for the scaffold's own
// tests, which serve this working tree's archtest from a local module proxy.
const archtestVersion = "v0.8.0"

func archtestVersionToUse() string {
	if v := os.Getenv("SCAFFOLD_ARCHTEST_VERSION"); v != "" {
		return v
	}
	return archtestVersion
}

// syncArchtest gives the project its architecture test: the test file the
// developer owns (created once), the tables the scaffold's own code needs
// (rewritten by every sync), and the require of the archtest module, at
// least at archtestVersion (see requireArchtest).
func (p *project) syncArchtest() error {
	dir := p.file("internal", "archtest")
	if test := filepath.Join(dir, "archtest_test.go"); !exists(test) {
		if err := p.create(test, "archtest_test", tmplArchtestTest, data{Imp: p.modPath}); err != nil {
			return err
		}
	}
	if err := p.checkArchtestTest(); err != nil {
		return err
	}
	if err := p.generate(filepath.Join(dir, "problems_gen_test.go"), "problems_check", tmplProblemsCheck, nil); err != nil {
		return err
	}
	if err := p.generate(filepath.Join(dir, "constants_gen_test.go"), "constants_check", tmplConstantsCheck, data{Ejecting: p.ejecting}); err != nil {
		return err
	}
	auth := p.auth()
	if auth {
		if err := p.generate(filepath.Join(dir, "routes_gen_test.go"), "routes_check", tmplRoutesCheck, nil); err != nil {
			return err
		}
	}
	if p.postgres() {
		if err := p.generate(filepath.Join(dir, "sql_gen_test.go"), "sql_check", tmplSQLCheck, data{Tenant: p.tenant}); err != nil {
			return err
		}
	}
	if p.storage() {
		if err := p.generate(filepath.Join(dir, "objects_gen_test.go"), "objects_check", tmplStorageCheck, data{Tenant: p.tenant}); err != nil {
			return err
		}
	}
	if p.sentry() {
		if err := p.generate(filepath.Join(dir, "sentry_gen_test.go"), "sentry_check", tmplSentryCheck, nil); err != nil {
			return err
		}
	}
	if p.openapi() {
		if err := p.generate(filepath.Join(dir, "openapi_gen_test.go"), "openapi_check", tmplOpenAPICheck, data{Imp: p.modPath}); err != nil {
			return err
		}
	}
	src, err := p.archtestTables(auth)
	if err != nil {
		return err
	}
	if err := p.writeGenerated(filepath.Join(dir, "tables_gen_test.go"), src); err != nil {
		return err
	}
	return p.requireArchtest()
}

// requireArchtest makes the project require archtest at archtestVersion or
// later: the generated tables and checks may use what that release added, so
// upgrading the scaffold upgrades archtest with it. It never lowers a newer
// require: within one module path, a newer archtest release never turns a
// passing build red (rules.md, Changing a rule).
func (p *project) requireArchtest() error {
	name := p.file("go.mod")
	gomod, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	f, err := modfile.ParseLax(name, gomod, nil)
	if err != nil {
		return err
	}
	want, have := archtestVersionToUse(), ""
	for _, r := range f.Require {
		if r.Mod.Path == archtestModule {
			have = r.Mod.Version
		}
	}
	if have != "" && semver.Compare(have, want) >= 0 {
		return nil
	}
	// go get alone marks it indirect: only a test imports it.
	if err := p.goCmd("get", archtestModule+"@"+want); err != nil {
		return err
	}
	if err := p.goCmd("mod", "tidy"); err != nil {
		return err
	}
	p.note("updated", name)
	return nil
}

const tmplArchtestTest = `// Package archtest runs the shared architecture checks (rules.md) on this
// repository, with the tables the scaffold generates (tables_gen_test.go)
// and this repository's own entries and checks below.
package archtest

import (
	"testing"

	"github.com/rdmnl/trellis/archtest"
	"github.com/rdmnl/trellis/archtest/engine"
)

// own are this repository's table entries, each with why: what its code
// needs beyond what the scaffold's code does. go run github.com/rdmnl/trellis/archtest/tools/describe
// lists every table.
var own = archtest.Tables{}

// checks are this repository's own checks, stricter than the shared ones
// (see engine.Check). generatedChecks are the scaffold's, for the
// capabilities the repository has enabled.
var checks []engine.Check

func TestArchitecture(t *testing.T) {
	archtest.Run(t, archtest.Merge(generated, own), append(generatedChecks, checks...)...)
}
`

// A layer, library or module entry the scaffold's own code may need.
type layerEntry struct{ pattern, layer, why string }

type libraryEntry struct {
	path      string
	in, tests []string
	io        bool
	why       string
}

// scaffoldLayers are the layers of every project; each is written only
// when a package that is not test code is in it.
var scaffoldLayers = []layerEntry{
	{"internal/modules/*/internal/domain", "domain", "a module's entities and rules"},
	{"internal/modules/*/internal/app", "app", "a module's use cases and the ports they need"},
	{"internal/modules/*/internal/adapter/...", "adapter", "a module's adapters: HTTP, store, worker, gateways, events, jobs"},
	{"internal/kernel/...", "kernel", "value types every module shares"},
	{"internal/platform/...", "platform", "the technical code every module shares"},
	{"internal/wire/...", "wire", "wire formats every module's adapters share: the API specs, in JSON (generated)"},
	{"internal/modules/*/internal/platform/...", "platform", "a module's own technical code, for that module alone (a browser driver, a protocol only it speaks)"},
	{"internal/root", "root", "the composition root"},
}

// scaffoldLibraries are the outside packages the scaffold's code uses,
// where it uses them; each pattern is written only when a package it matches
// imports the library, so no generated entry is ever stale.
var scaffoldLibraries = []libraryEntry{
	{"net/http", []string{"internal/platform/...", "internal/modules/*/internal/adapter/...", "internal/modules/*/assembly", "internal/root"}, nil, true,
		"HTTP: the server and middleware in platform, handlers in adapters, routes registered by assemblies and the root"},
	{"net", []string{"internal/root", "internal/platform/httpjson", "internal/platform/drain", "internal/platform/publichttp", "internal/modules/*/internal/adapter/store/sqlcdb"}, nil, true,
		"the root listens; httpjson's writer hands a WebSocket its connection, which drain follows; publichttp checks each address its client connects to; sqlc's code has a macaddr column's type from it"},
	{"database/sql/driver", []string{"internal/modules/*/internal/adapter/store/sqlcdb"}, nil, true,
		"sqlc's code reads and writes an ENUM's values with it"},
	{"os", []string{"internal/root", "cmd/*", "internal/modules/*/internal/adapter/cli"}, nil, true,
		"the root reads the environment, the binaries exit, and a module's commands read the files they are given"},
	{"os/signal", []string{"internal/root"}, nil, true, "the root stops on SIGINT and SIGTERM"},
	{"syscall", []string{"internal/root", "internal/platform/publichttp"}, nil, true,
		"the root names SIGTERM; publichttp's dialer check takes a raw connection"},
	{"go.opentelemetry.io/otel/...", []string{"internal/platform/...", "internal/modules/*/internal/adapter/..."}, nil, false,
		"the OpenTelemetry API: platform traces queries, jobs, events and requests; an adapter traces a step of its own"},
	{"go.opentelemetry.io/otel/sdk/...", []string{"internal/platform/telemetry"}, []string{"internal/platform/..."}, true,
		"the SDK builds the providers; platform tests record spans with it"},
	{"go.opentelemetry.io/otel/exporters/...", []string{"internal/platform/telemetry"}, nil, true, "OTLP export"},
	{"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp", []string{"internal/platform/telemetry", "internal/platform/publichttp"}, nil, true,
		"HTTP instrumentation: the server's and clients' spans"},
	{"go.opentelemetry.io/contrib/bridges/otelslog", []string{"internal/platform/telemetry"}, nil, true,
		"the log records' bridge: the service's logger exports them over OTLP"},
	{"github.com/jackc/pgx/v5/...", []string{"internal/platform/...", "internal/modules/*/internal/adapter/...", "internal/modules/*/assembly"}, nil, true,
		"PostgreSQL: pools in platform, built by assemblies, used by stores and inboxes"},
	{"github.com/riverqueue/river/...", []string{"internal/platform/...", "internal/modules/*/internal/adapter/..."}, nil, true,
		"River: jobs and inboxes in platform, inserted by adapters"},
	{"github.com/pressly/goose/v3/...", []string{"internal/platform/postgres"}, nil, true, "migrations"},
	{jwxModule + "/...", []string{"internal/platform/auth"}, []string{"internal/platform/auth/authtest"}, true,
		"JWT: the auth middleware verifies tokens and fetches the issuer's keys; authtest signs test tokens"},
	{"github.com/aws/aws-sdk-go-v2/...", []string{"internal/platform/storage"}, []string{"internal/platform/storage/..."}, true,
		"the object store (S3 and S3-compatible): only the platform's storage package talks to it"},
	{"github.com/aws/smithy-go/...", []string{"internal/platform/storage"}, nil, true, "the object store SDK's errors"},
	{"github.com/santhosh-tekuri/jsonschema/v6/...", []string{"internal/platform/openapi"}, nil, true,
		"JSON Schema: the platform's openapi package checks request bodies against the API specs' schemas"},
	{"github.com/getsentry/sentry-go/...", []string{"internal/platform/sentry"}, nil, true,
		"Sentry: only the platform's sentry package reports, every record logged at ERROR"},
}

// restrictedEntry is a Restricted entry (rule 23) the scaffold's code
// needs: with neither in nor tests, it marks key restricted.
type restrictedEntry struct {
	key       string
	in, tests []string
	why       string
}

// authRestricted fences setting the caller (rule 23): only the auth
// middleware does it, and authtest for tests. Setting who started a job or
// an event's handling is fenced too; with tenancy, the platform does it.
var authRestricted = []restrictedEntry{
	{"internal/kernel/caller.With", nil, nil, "setting the caller is authenticating: only the auth middleware does it"},
	{"internal/kernel/caller.With", []string{"internal/platform/auth"}, nil, "the middleware sets the caller of a token it verified"},
	{"internal/kernel/caller.With", nil, []string{"internal/platform/auth/authtest"}, "authtest.WithCaller sets a caller for an app's tests"},
	{"internal/kernel/caller.WithOrigin", nil, nil, "who started a job or a handler's work is recorded by the platform, never chosen"},
}

// generatorEntry trusts the files a generator the scaffold runs writes,
// where it writes them (rules.md, Definitions, "Generated file"); written only
// when such a file exists.
type generatorEntry struct {
	name string
	in   []string
	why  string
}

var scaffoldGenerators = []generatorEntry{
	{"scaffold", []string{"internal/..."}, "scaffold sync writes and owns every _gen.go file, and removes any it no longer produces"},
	{"sqlc", []string{"internal/modules/*/internal/adapter/..."}, "sqlc writes a store's queries (sqlcdb) from its queries/*.sql, run by scaffold sync"},
}

// scannedPkg is what the tables need to know of one package directory.
type scannedPkg struct {
	nonTest    bool            // has a .go file that is not a _test.go file
	imports    map[string]bool // of every file
	testImps   map[string]bool // of test code: _test.go files, or every file of a test-code package
	generators map[string]bool // the generators its files' headers name
}

// archtestTables renders tables_gen_test.go from what the project holds;
// auth says the auth capability is enabled, and p.tenant tenancy.
func (p *project) archtestTables(auth bool) ([]byte, error) {
	pkgs, err := p.scanPackages()
	if err != nil {
		return nil, err
	}
	mods, err := p.modules()
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString(genHeader)
	b.WriteString("package archtest\n\nimport (\n\"github.com/rdmnl/trellis/archtest\"\n\"github.com/rdmnl/trellis/archtest/engine\"\n)\n\n")
	b.WriteString("// generatedChecks are the scaffold's own checks, for the capabilities the\n")
	b.WriteString("// repository has enabled.\n")
	checks := []string{"problemCodesDeclared", "constantNames"}
	if p.postgres() {
		checks = append(checks, "sqlStaysInItsRole")
	}
	if auth {
		checks = append(checks, "routesSayWhoMayCall")
	}
	if p.storage() {
		checks = append(checks, "objectsStayInStorage")
	}
	if p.sentry() {
		checks = append(checks, "errorsReachSentryByLogging")
	}
	if p.openapi() {
		checks = append(checks, "routesMatchTheSpecs")
	}
	fmt.Fprintf(&b, "var generatedChecks = []engine.Check{%s}\n\n", strings.Join(checks, ", "))
	if p.ejecting {
		b.WriteString("// generated are the entries the scaffold's code needed when the service\n")
		b.WriteString("// left the scaffold (scaffold eject); keep them in step with that code.\n")
	} else {
		b.WriteString("// generated are the entries the scaffold's own code needs, from what the\n")
		b.WriteString("// repository holds; every scaffold command rewrites them. Add yours to own.\n")
	}
	b.WriteString("var generated = archtest.Tables{\n")

	b.WriteString("Layers: []archtest.Layer{\n")
	for _, l := range scaffoldLayers {
		for rel, sp := range pkgs {
			if sp.nonTest && !testCodeDir(rel) && matchPattern(l.pattern, rel) {
				fmt.Fprintf(&b, "{Pattern: %q, Layer: %q, Why: %q},\n", l.pattern, l.layer, l.why)
				break
			}
		}
	}
	b.WriteString("},\n")

	if len(mods) > 0 {
		b.WriteString("Modules: []archtest.Module{\n")
		for _, m := range mods {
			fmt.Fprintf(&b, "{Dir: %q, Why: %q},\n", "internal/modules/"+m, "module "+m)
		}
		b.WriteString("},\n")
	}

	b.WriteString("Libraries: []archtest.Library{\n")
	for i, l := range scaffoldLibraries {
		in := usedPatterns(pkgs, i, l.in, false)
		tests := usedPatterns(pkgs, i, l.tests, true)
		if len(in) == 0 && len(tests) == 0 {
			continue
		}
		fmt.Fprintf(&b, "{Path: %q, In: %s", l.path, goStrings(in))
		if len(tests) > 0 {
			fmt.Fprintf(&b, ", Tests: %s", goStrings(tests))
		}
		fmt.Fprintf(&b, ", IO: %v, Why: %q},\n", l.io, l.why)
	}
	if p.ejecting {
		b.WriteString(ejectLibraries)
		if p.openapi() {
			b.WriteString(ejectSpecLibrary)
		}
	}
	b.WriteString("},\n")
	// A module's commands parse their own arguments (rule 10), where they
	// import flag.
	var readers []string
	for _, rel := range slices.Sorted(maps.Keys(pkgs)) {
		if matchPattern("internal/modules/*/internal/adapter/cli", rel) && pkgs[rel].imports["flag"] {
			readers = append(readers, fmt.Sprintf("{Pkg: %q, Why: %q},", rel,
				"the module's commands parse the arguments the service's binary gives them"))
		}
	}
	// A module's end-to-end tests go in internal/root, named after the
	// module (rule 16 pairs a test file with a file of its name, and root
	// has none).
	var testFiles []string
	for _, m := range mods {
		if m == "root" || !exists(p.file("internal", "root", m+"_test.go")) || exists(p.file("internal", "root", m+".go")) {
			continue // root_test.go and a file's own test pass without an entry
		}
		testFiles = append(testFiles, fmt.Sprintf("{Path: %q, Why: %q},", "internal/root/"+m+"_test.go",
			"the "+m+" module's end-to-end tests, through root.NewHandler"))
	}
	if p.ejecting {
		p.ejectTables(&b, pkgs, readers, testFiles)
	} else {
		if len(readers) > 0 {
			fmt.Fprintf(&b, "ConfigReaders: []archtest.ConfigReader{\n%s\n},\n", strings.Join(readers, "\n"))
		}
		if len(testFiles) > 0 {
			fmt.Fprintf(&b, "TestFiles: []archtest.TestFile{\n%s\n},\n", strings.Join(testFiles, "\n"))
		}
	}

	b.WriteString("Generators: []archtest.Generator{\n")
	for _, g := range scaffoldGenerators {
		if p.ejecting && g.name == "scaffold" {
			continue // its files are the service's own now
		}
		var in []string
		for _, pat := range g.in {
			for rel, sp := range pkgs {
				if sp.generators[g.name] && matchPattern(pat, rel) {
					in = append(in, pat)
					break
				}
			}
		}
		if len(in) > 0 {
			fmt.Fprintf(&b, "{Name: %q, In: %s, Why: %q},\n", g.name, goStrings(in), g.why)
		}
	}
	if p.ejecting {
		b.WriteString(ejectGenerators)
	}
	b.WriteString("},\n")
	if auth {
		entries := authRestricted
		if p.tenant != "" {
			registry := p.registry
			if registry != "" {
				enters, err := callsIn(p.moduleFile(registry, "internal", "app"), p.tenant, "With")
				if err != nil {
					return nil, err
				}
				if !enters { // an entry allowing nothing is stale
					registry = ""
				}
			}
			entries = append(slices.Clip(entries), tenancyRestricted(p.tenant, registry)...)
		}
		b.WriteString("Restricted: []archtest.Restricted{\n")
		for _, r := range entries {
			fmt.Fprintf(&b, "{Key: %q", r.key)
			if r.in != nil {
				fmt.Fprintf(&b, ", In: %s", goStrings(r.in))
			}
			if r.tests != nil {
				fmt.Fprintf(&b, ", Tests: %s", goStrings(r.tests))
			}
			fmt.Fprintf(&b, ", Why: %q},\n", r.why)
		}
		b.WriteString("},\n")
	}
	b.WriteString("}\n")
	return format.Source(b.Bytes())
}

// usedPatterns keeps the patterns that match a package importing library i
// (by its test code alone, when tests is set), as archtest counts a use.
func usedPatterns(pkgs map[string]*scannedPkg, i int, patterns []string, tests bool) []string {
	var out []string
	for _, pat := range patterns {
		for rel, sp := range pkgs {
			imps := sp.imports
			if tests {
				imps = sp.testImps
			}
			if !matchPattern(pat, rel) || !importsLibrary(imps, i) {
				continue
			}
			out = append(out, pat)
			break
		}
	}
	return out
}

// importsLibrary reports whether one of imps is a package whose most
// specific scaffold entry is entry i.
func importsLibrary(imps map[string]bool, i int) bool {
	for imp := range imps {
		if libraryOf(imp) == i {
			return true
		}
	}
	return false
}

// libraryOf returns the scaffold entry that applies to an import path,
// as archtest picks it: an exact path first, then the longest /... prefix.
func libraryOf(imp string) int {
	best, bestLen := -1, -1
	for i, l := range scaffoldLibraries {
		if l.path == imp {
			return i
		}
		if prefix, ok := strings.CutSuffix(l.path, "/..."); ok && (imp == prefix || strings.HasPrefix(imp, prefix+"/")) {
			if n := strings.Count(prefix, "/"); n > bestLen {
				best, bestLen = i, n
			}
		}
	}
	return best
}

// scanPackages reads the imports of every package directory of the project,
// as archtest sees them: nested Go modules, vendor, testdata and directories
// starting with _ or . left out.
func (p *project) scanPackages() (map[string]*scannedPkg, error) {
	pkgs := map[string]*scannedPkg{}
	err := filepath.WalkDir(p.root, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name == p.root {
				return nil
			}
			n := d.Name()
			if n == "vendor" || n == "testdata" || strings.HasPrefix(n, "_") || strings.HasPrefix(n, ".") || exists(filepath.Join(name, "go.mod")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		rel, err := filepath.Rel(p.root, filepath.Dir(name))
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		sp := pkgs[rel]
		if sp == nil {
			sp = &scannedPkg{imports: map[string]bool{}, testImps: map[string]bool{}, generators: map[string]bool{}}
			pkgs[rel] = sp
		}
		test := strings.HasSuffix(name, "_test.go")
		if !test {
			sp.nonTest = true
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			return err
		}
		if ast.IsGenerated(f) {
			sp.generators[generatorOf(f)] = true
		}
		for _, is := range f.Imports {
			path, err := strconv.Unquote(is.Path.Value)
			if err != nil || path == p.modPath || strings.HasPrefix(path, p.modPath+"/") {
				continue
			}
			sp.imports[path] = true
			if test || testCodeDir(rel) {
				sp.testImps[path] = true
			}
		}
		return nil
	})
	return pkgs, err
}

// testCodeDir reports whether every package in a directory is test code by
// where it is (rules.md, Definitions): under test/ or tools/, or a
// test-support package <pkg>test inside <pkg>.
func testCodeDir(rel string) bool {
	if rel == "test" || rel == "tools" || strings.HasPrefix(rel, "test/") || strings.HasPrefix(rel, "tools/") {
		return true
	}
	parent, last := filepath.Dir(rel), filepath.Base(rel)
	return parent != "." && last == filepath.Base(parent)+"test"
}

// matchPattern is archtest's pattern match: an exact package path, a
// trailing /... for it and everything under it, * for one path element.
func matchPattern(pattern, rel string) bool {
	if pattern == rel {
		return true
	}
	pe := strings.Split(pattern, "/")
	re := strings.Split(rel, "/")
	if pe[len(pe)-1] == "..." {
		pe = pe[:len(pe)-1]
		if len(re) < len(pe) {
			return false
		}
		re = re[:len(pe)]
	} else if len(re) != len(pe) {
		return false
	}
	for i := range pe {
		if pe[i] != "*" && pe[i] != re[i] {
			return false
		}
	}
	return true
}

// generatorOf is the generator a generated file's header names, as archtest
// reads it: the first word after "Code generated by", without quotes and
// trailing punctuation.
func generatorOf(f *ast.File) string {
	for _, g := range f.Comments {
		if g.Pos() >= f.Package {
			break
		}
		for _, c := range g.List {
			if rest, ok := strings.CutPrefix(c.Text, "// Code generated by "); ok {
				if fields := strings.Fields(rest); len(fields) > 0 {
					return strings.TrimRight(strings.Trim(fields[0], `"`), `.;,:"`)
				}
			}
		}
	}
	return ""
}

func goStrings(s []string) string {
	q := make([]string, len(s))
	for i, v := range s {
		q[i] = strconv.Quote(v)
	}
	return "[]string{" + strings.Join(q, ", ") + "}"
}

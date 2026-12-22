package archtest

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The fixtures are in testdata/<check>/<case>/: each a small Go module that
// breaks <check> (testdata/clean breaks nothing), with want.txt listing every
// finding it must produce, one "rule N: <part of the message>" per line
// ("generated", "builds" or "tables" in place of "rule N" for those). Every
// fixture runs against every check, so a finding nobody listed fails it.

func baseTables() Tables {
	return Tables{
		Layers: []Layer{
			{Pattern: "internal/modules/*/internal/domain", Layer: "domain", Why: "w"},
			{Pattern: "internal/modules/*/internal/app", Layer: "app", Why: "w"},
			{Pattern: "internal/modules/*/internal/adapter/...", Layer: "adapter", Why: "w"},
			{Pattern: "internal/kernel/...", Layer: "kernel", Why: "w"},
			{Pattern: "internal/root", Layer: "root", Why: "w"},
		},
		Modules: []Module{
			{Dir: "internal/modules/orders", Why: "w"},
			{Dir: "internal/modules/billing", Why: "w"},
		},
		Libraries: []Library{
			{Path: "net/http", In: []string{"internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"},
		},
		Globals: []Global{
			{Key: "cmd/app.version", Why: "set at link time"},
		},
		Generators: []Generator{
			{Name: "oapi-codegen", In: []string{"internal/modules/*/internal/adapter/..."}, Why: "w"},
		},
	}
}

func withPlatform(t *Tables) {
	t.Layers = append(t.Layers, Layer{Pattern: "internal/platform/...", Layer: "platform", Why: "w"})
}

// fixtureTables changes baseTables for a fixture, keyed by its directory
// under testdata. A fixture not listed runs with baseTables as they are.
var fixtureTables = map[string]func(t *Tables){
	"restricted/marked-and-allowed": func(t *Tables) {
		const with = "internal/kernel/tenant.With"
		t.Restricted = []Restricted{
			{Key: "internal/kernel/tenant.All", Why: "bypasses the tenant"},
			{Key: with, Why: "sets the tenant"},
			{Key: "internal/kernel/tenant.(*Guard).Open", Why: "a restricted method"},
			{Key: "internal/kernel/tenant.Missing", Why: "no such declaration"},
			{Key: with, In: []string{"internal/modules/orders/internal/adapter/httpapi.(*Handler).ServeHTTP"}, Why: "one method"},
			{Key: with, In: []string{"internal/root"}, Why: "a whole package"},
			{Key: with, In: []string{"internal/modules/billing/..."}, Why: "allows nothing"},
			{Key: with, Tests: []string{"internal/modules/orders/internal/app"}, Why: "tests set up tenants"},
		}
	},
	"restricted/bad-entries": func(t *Tables) {
		t.Restricted = []Restricted{
			{Key: "internal/kernel/money", Why: "a package, not a declaration"},
			{Key: "internal/kernel/money.Nope", In: []string{"./x"}, Why: "a bad pattern"},
			{Key: "internal/kernel/money.Gone"},
		}
	},
	"restricted/field-of-the-same-name": func(t *Tables) {
		t.Restricted = []Restricted{
			{Key: "internal/kernel/tenant.All", Why: "bypasses the tenant"},
			{Key: "internal/kernel/tenant.All", In: []string{"internal/modules/billing/..."}, Why: "only a field is used"},
		}
	},
	"layers/stale-entry": func(t *Tables) {
		t.Layers = append(t.Layers, Layer{Pattern: "internal/platform/...", Layer: "platform", Why: "w"})
	},
	"modules/missing-assembly": func(t *Tables) { t.Modules = append(t.Modules, Module{Dir: "internal/modules/shipping", Why: "w"}) },
	"core_io/unsafe-with-entry": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "unsafe", In: []string{"internal/modules/orders/internal/domain"}, IO: false, Why: "w"})
	},
	"core_io/bad-entries": func(t *Tables) {
		t.Libraries = []Library{
			{Path: "strings", In: []string{"*"}, Why: "w"},
			{Path: "net/http", In: []string{"internal/modules/*/internal/adapter/..."}, IO: false, Why: "w"},
			{Path: "encoding/...", In: []string{"*"}, Why: "w"},
			{Path: "net/http", In: []string{"internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"},
		}
	},
	"assembly/platform-interface-and-plain-func": withPlatform,
	"assembly/gives-platform":                    withPlatform,
	"assembly/embedded-gives-platform":           withPlatform,
	"assembly/range-over-own-iterator":           withPlatform,
	"composition/entry-and-stale": func(t *Tables) {
		t.Constructors = []Constructor{
			{Key: "internal/modules/orders/internal/app.New", Why: "w"},
			{Key: "internal/modules/orders/internal/app.NewGone", Why: "w"},
			{Key: "internal/modules/orders/internal/adapter/payments.New", Why: "w"},
		}
	},
	"composition/generated-and-plain-values": func(t *Tables) {
		t.Generators = append(t.Generators, Generator{Name: "fx", In: []string{"internal/modules/*/internal/adapter/..."}, Why: "w"})
	},
	"libraries/outside-import-without-entry": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "example.com/acme/sdk", In: []string{"internal/modules/billing/internal/adapter/..."}, IO: true, Why: "w"})
	},
	"libraries/file-and-tests": func(t *Tables) {
		t.Libraries[0].In = append(t.Libraries[0].In, "internal/root")
		t.Libraries[0].File = "*_http.go"
		t.Libraries[0].Tests = []string{"internal/kernel/...", "test/..."}
	},
	"libraries/bad-fields": func(t *Tables) {
		t.Libraries = append(t.Libraries,
			Library{Path: "os", Tests: []string{"internal/root"}, IO: true, Why: "w"},
			Library{Path: "example.com/conf", In: []string{"internal/root"}, Config: true, Why: "w"},
			Library{Path: "example.com/x", In: []string{"internal/root"}, File: "a/b.go", IO: true, Why: "w"},
		)
	},
	"io/entry-reaches-core": func(t *Tables) {
		t.Libraries[0].In = []string{"internal/modules/..."}
		t.Libraries = append(t.Libraries, Library{Path: "os", In: []string{"*"}, IO: true, Why: "w"})
	},
	"config/env-outside-readers": func(t *Tables) {
		t.Libraries[0].In = append(t.Libraries[0].In, "internal/root")
		t.Libraries = append(t.Libraries, Library{Path: "os", In: []string{"internal/root", "internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"})
		t.ConfigReaders = []ConfigReader{{Pkg: "internal/root", Why: "the root reads the configuration"}, {Pkg: "internal/kernel/money", Why: "w"}}
	},
	"config/root-package": func(t *Tables) {
		t.Layers = append(t.Layers, Layer{Pattern: ".", Layer: "platform", Why: "w"})
		t.Libraries = append(t.Libraries, Library{Path: "os", In: []string{"."}, IO: true, Why: "w"})
		t.ConfigReaders = []ConfigReader{{Pkg: ".", Why: "the root package reads the configuration"}}
	},
	"exit/fatal-and-panic": func(t *Tables) {
		t.Libraries = append(t.Libraries,
			Library{Path: "os", In: []string{"cmd/*", "internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"},
			Library{Path: "log", In: []string{"internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"})
		t.Panics = []Panic{{Key: "internal/root.mustPositive", Why: "a Must helper"}, {Key: "internal/root.Main", Why: "w"}}
	},
	"globals/hidden-state": func(t *Tables) {
		t.Globals = append(t.Globals,
			Global{Key: "internal/modules/orders/internal/domain.transitions", Why: "read-only lookup table"},
			Global{Key: "internal/modules/orders/internal/domain.cache", Mutable: true, Why: "w"},
			Global{Key: "internal/modules/orders/internal/domain.ErrClosed", Why: "w"},
			Global{Key: "internal/modules/orders/internal/domain.listed", Why: "an embed, listed before archtest v0.4.0"},
		)
	},
	"globals/groups-embeds-receivers": func(t *Tables) {
		const domain = "internal/modules/orders/internal/domain."
		for _, name := range []string{"count", "next", "add", "builder", "deep", "through", "embedded", "aliased"} {
			t.Globals = append(t.Globals, Global{Key: domain + name, Why: "w"})
		}
		t.Globals = append(t.Globals, Global{Key: domain + "total", Mutable: true, Why: "add counts"})
	},
	"globals/setters-and-blank-imports": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "net/http/pprof", In: []string{"internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"})
		t.Setters = []Setter{
			{Key: "net/http/pprof", In: []string{"internal/modules/orders/internal/adapter/payments"}, Why: "w"},
			{Key: "log/slog.SetLogLoggerLevel", In: []string{"internal/modules/*/internal/adapter/...", "internal/kernel/..."}, Why: "w"},
		}
	},
	"goroutines/go-and-errgroup-like": func(t *Tables) {
		t.Goroutines = []Goroutine{
			{Key: "internal/modules/orders/internal/adapter/payments.fanOut", Why: "fan-out, waited for before returning"},
			{Key: "internal/modules/orders/internal/adapter/payments.gone", Why: "w"},
		}
	},
	"generators/fake-header": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "os", In: []string{"internal/modules/*/internal/adapter/..."}, IO: true, Why: "w"})
		t.Generators = append(t.Generators, Generator{Name: "scaffold", In: []string{"internal/root"}, Why: "w"})
	},
	"test_code/imports": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "testing", In: []string{"internal/root"}, Why: "w"})
	},
	"test_names/unpaired": func(t *Tables) {
		t.TestFiles = []TestFile{
			{Path: "internal/root/fuzz_test.go", Why: "fuzzes the whole root"},
			{Path: "internal/root/root_test.go", Why: "w"},
			{Path: "internal/modules/orders/internal/app/service_test.go", Why: "w"},
			{Path: "internal/root/root.go", Why: "w"},
		}
	},
	"libraries/cgo-file": withHostCgo,
	"libraries/own-package-skipped": func(t *Tables) {
		t.Libraries = append(t.Libraries, Library{Path: "example.com/fx/internal/kernel/money/testdata/evil", In: []string{"internal/modules/orders/internal/domain"}, Why: "w"})
	},
	"builds/listed-build-covers": func(t *Tables) {
		t.Builds = []Build{
			{GOOS: "linux", GOARCH: "amd64", Why: "production"},
			{GOOS: "windows", GOARCH: "amd64", Why: "developers' machines"},
		}
	},
}

// withHostCgo checks a fixture in one build, with cgo, for the host's GOOS
// and GOARCH, the one cgo build every host with a C compiler can load.
func withHostCgo(t *Tables) {
	t.Builds = []Build{{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, CGO: true, Why: "cgo files are checked"}}
}

// skipWithoutCC skips a fixture whose tables list a cgo build when the host
// has no C compiler to load it with.
func skipWithoutCC(t *testing.T, tables Tables) {
	t.Helper()
	cgo := false
	for _, b := range tables.Builds {
		cgo = cgo || b.CGO
	}
	if !cgo {
		return
	}
	out, err := exec.Command("go", "env", "CC").Output()
	cc := strings.Fields(strings.TrimSpace(string(out)))
	if err != nil || len(cc) == 0 {
		t.Skip("no C compiler: go env CC names none")
	}
	if _, err := exec.LookPath(cc[0]); err != nil {
		t.Skipf("no C compiler: %s is not on PATH", cc[0])
	}
}

// fixtureEnv is how every fixture is loaded: outside modules only from
// testdata/proxy, nothing from the network, nothing written.
func fixtureEnv(t *testing.T) {
	t.Helper()
	proxy, err := filepath.Abs(filepath.Join("testdata", "proxy"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy))
	t.Setenv("GOFLAGS", "-mod=readonly")
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
}

// fixtureDirs lists every fixture directory under testdata/<root>: those
// holding a want.txt.
func fixtureDirs(t *testing.T, root string) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(filepath.Join("testdata", root), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == "want.txt" {
			rel, err := filepath.Rel("testdata", filepath.Dir(p))
			if err != nil {
				return err
			}
			dirs = append(dirs, filepath.ToSlash(rel))
			return fs.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

func readWant(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(dir), "want.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for line := range strings.SplitSeq(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			want = append(want, line)
		}
	}
	return want
}

func TestFixtures(t *testing.T) {
	fixtureEnv(t)
	seen := map[string]bool{}
	for _, dir := range fixtureDirs(t, ".") {
		if dir == "lint" || strings.HasPrefix(dir, "lint/") {
			continue
		}
		seen[dir] = true
		t.Run(dir, func(t *testing.T) {
			tables := baseTables()
			if change := fixtureTables[dir]; change != nil {
				change(&tables)
			}
			skipWithoutCC(t, tables)
			want := readWant(t, dir)
			vs, err := Check(filepath.Join("testdata", filepath.FromSlash(dir)), tables)
			if err != nil {
				t.Fatal(err)
			}
			matched := make([]bool, len(want))
			for _, v := range vs {
				ok := false
				for i, w := range want {
					rule, sub, _ := strings.Cut(w, ": ")
					rule = strings.TrimPrefix(rule, "rule ")
					if v.Rule == rule && strings.Contains(v.Msg, sub) {
						matched[i], ok = true, true
					}
				}
				if !ok {
					t.Errorf("unexpected violation:\n%s", v)
				}
			}
			for i, w := range want {
				if !matched[i] {
					t.Errorf("missing violation: %s", w)
				}
			}
		})
	}
	for dir := range fixtureTables {
		if !seen[dir] {
			t.Errorf("fixtureTables names %s, which is not a fixture under testdata", dir)
		}
	}
}

// A file that imports "C" is compiled from cgo's rewrite of it, in the build
// cache; its findings are reported at the file as written.
func TestCgoFilePositions(t *testing.T) {
	fixtureEnv(t)
	tables := baseTables()
	withHostCgo(&tables)
	skipWithoutCC(t, tables)
	vs, err := Check(filepath.Join("testdata", "libraries", "cgo-file"), tables)
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) == 0 {
		t.Fatal("no violations: the cgo files were not checked")
	}
	for _, v := range vs {
		if !strings.HasSuffix(strings.SplitN(v.Pos, ":", 2)[0], "/native.go") {
			t.Errorf("finding not at the hand-written cgo file:\n%s", v)
		}
	}
}

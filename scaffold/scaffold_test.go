package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"go/format"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestMain serves the archtest module, which every project requires, from a
// local module proxy built from ../archtest, so the projects the tests make
// are checked by this working tree's rules. Its version is a hash of its
// files, so the module cache never serves an older copy.
func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		// The fast tier: no project is built, so no archtest proxy.
		os.Exit(m.Run())
	}
	code, err := withArchtestProxy(m)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(code)
}

// archtestOlder is an older version of the same archtest the proxy serves,
// for the tests of how sync raises a project's archtest.
var archtestOlder string

func withArchtestProxy(m *testing.M) (int, error) {
	src, err := filepath.Abs(filepath.Join("..", "archtest"))
	if err != nil {
		return 0, err
	}
	h := sha256.New()
	err = filepath.WalkDir(src, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(name)
		fmt.Fprintf(h, "%s %d\n", name, len(data))
		h.Write(data)
		return err
	})
	if err != nil {
		return 0, err
	}
	version := fmt.Sprintf("v0.0.0-20260101000000-%x", h.Sum(nil)[:6])
	archtestOlder = fmt.Sprintf("v0.0.0-20250101000000-%x", h.Sum(nil)[:6])
	proxy, err := os.MkdirTemp("", "archtest-proxy")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(proxy)
	for _, v := range []string{archtestOlder, version} {
		cmd := exec.Command("go", "run", "./tools/genproxy", "-module", archtestModule, "-version", v, "-dir", ".", "-out", proxy)
		cmd.Dir = src
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			return 0, fmt.Errorf("build the archtest proxy: %w\n%s", err, out)
		}
	}
	upstream, err := exec.Command("go", "env", "GOPROXY").Output()
	if err != nil {
		return 0, err
	}
	os.Setenv("GOPROXY", "file://"+filepath.ToSlash(proxy)+","+strings.TrimSpace(string(upstream)))
	// GONOPROXY=none: a GOPRIVATE naming archtest's repository would send go
	// there instead, which has no such version.
	os.Setenv("GONOPROXY", "none")
	os.Setenv("GONOSUMDB", archtestModule)
	os.Setenv("SCAFFOLD_ARCHTEST_VERSION", version)
	return m.Run(), nil
}

// newEmpty writes, in a temporary directory, what a project is before init:
// a go.mod with its go directive, as when init runs in an empty directory.
func newEmpty(t *testing.T) *project {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a project: run without -short")
	}
	dir := t.TempDir()
	gomod := "module example.com/app\n\ngo 1.27.5\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := openProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// newProject is a project after init.
func newProject(t *testing.T) *project {
	t.Helper()
	p := newEmpty(t)
	if err := p.initRepo("github.com/acme/shop", "shop"); err != nil {
		t.Fatal(err)
	}
	p.changes = nil
	return p
}

// kill stops a process a test started, which may have exited already, and
// reaps it.
func kill(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill %s: %v", cmd.Path, err)
	}
	_ = cmd.Wait() //nolint:errcheck // Wait reports the kill itself (or that it was reaped already); only reaping matters
}

func goCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// checkRules runs every rule of rules.md on a project, as its CI does: its
// architecture test, go.mod tidy, and golangci-lint with the shared
// configuration, at the version the archtest module pins. Without
// golangci-lint on PATH the lint part is skipped, and logged.
func checkRules(t *testing.T, dir string) {
	t.Helper()
	goCmd(t, dir, "test", "-count=1", "./internal/archtest")
	goCmd(t, dir, "mod", "tidy", "-diff")

	bin, err := exec.LookPath("golangci-lint")
	if err != nil {
		t.Log("golangci-lint is not on PATH: lint rules not checked")
		return
	}
	cmd := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", archtestModule)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("locate %s: %v", archtestModule, err)
	}
	mod := strings.TrimSpace(string(out))
	want, err := os.ReadFile(filepath.Join(mod, "golangci", "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.Command(bin, "version", "--short").Output()
	if err != nil {
		t.Fatalf("golangci-lint version: %v", err)
	}
	if g, w := strings.TrimSpace(string(got)), strings.TrimSpace(string(want)); g != w {
		t.Fatalf("golangci-lint %s on PATH (%s); projects are linted with %s (archtest's golangci/VERSION)", g, bin, w)
	}
	lint := exec.Command(bin, "run", "--config", filepath.Join(mod, "golangci", "config.yml"), "--show-stats=false", "./...")
	lint.Dir = dir
	lint.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	if out, err := lint.CombinedOutput(); err != nil {
		t.Fatalf("golangci-lint: %v\n%s", err, out)
	}
}

func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(name)
		files[name] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestScaffoldBuildsAWiredProject(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("billing"))
	must(p.addAdapter("billing", "httpapi"))
	must(p.addAdapter("billing", "store"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "httpapi"))
	must(p.addAdapter("orders", "store"))
	must(p.addDep("orders", "billing"))
	must(p.addEvent("orders", "OrderPaid"))
	must(p.addEvent("orders", "OrderCancelled"))
	must(p.newModule("notifications"))
	must(p.addAdapter("notifications", "worker"))
	must(p.addSubscription("notifications", "orders", "OrderPaid"))
	must(p.addSubscription("notifications", "orders", "OrderCancelled"))
	must(p.newModule("shipping"))
	must(p.addDep("shipping", "orders"))
	must(p.addDep("shipping", "billing"))

	// The guide's layouts pass the rules with no entry of the service's
	// own: an end-to-end test of one module in internal/root, named after
	// it, and a command that reads the file it is given.
	must(p.addAdapter("orders", "cli"))
	cli := p.moduleFile("orders", "internal", "adapter", "cli")
	text, err := os.ReadFile(filepath.Join(cli, "cli.go"))
	must(err)
	must(os.WriteFile(filepath.Join(cli, "cli.go"), []byte(strings.Replace(string(text),
		`// "import": c.importFile,`, `"import": c.importFile,`, 1)), 0o644))
	must(os.WriteFile(filepath.Join(cli, "importfile.go"), []byte(`package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
)

func (c *CLI) importFile(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	file := fs.String("file", "", "the CSV file to import")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%d bytes\n", len(b))
	return err
}
`), 0o644))
	must(os.WriteFile(p.file("internal", "root", "orders_test.go"), []byte(`package root_test

import "testing"

func TestOrders(t *testing.T) {
	t.Skip("the orders module's routes, through root.NewHandler")
}
`), 0o644))
	must(p.sync())
	tables, err := os.ReadFile(p.file("internal", "archtest", "tables_gen_test.go"))
	must(err)
	for _, want := range []string{`{Path: "internal/root/orders_test.go", Why: "the orders module's end-to-end tests, through root.NewHandler"}`,
		`"internal/modules/*/internal/adapter/cli"}, IO: true`} {
		if !strings.Contains(string(tables), want) {
			t.Errorf("tables_gen_test.go has no %s", want)
		}
	}
	if strings.Contains(string(tables), "billing_test.go") {
		t.Error("tables_gen_test.go names a test file that does not exist")
	}

	refused := map[string]error{
		"a dependency cycle":        p.addDep("billing", "shipping"),
		"a reserved module name":    p.newModule("store"),
		"an adapter-like name":      p.newModule("ordersclient"),
		"a bad event name":          p.addEvent("orders", "paid"),
		"a duplicate event":         p.addEvent("orders", "OrderPaid"),
		"a self subscription":       p.addSubscription("orders", "orders", "OrderPaid"),
		"an undeclared event":       p.addSubscription("billing", "orders", "Nope"),
		"a duplicate adapter":       p.addAdapter("orders", "store"),
		"an unknown adapter kind":   p.addAdapter("orders", "grpc"),
		"a self dependency":         p.addDep("orders", "orders"),
		"a duplicate module":        p.newModule("orders"),
		"a dependency on no module": p.addDep("orders", "nothing"),
		"a duplicate dependency":    p.addDep("orders", "billing"),
		"a duplicate subscription":  p.addSubscription("notifications", "orders", "OrderPaid"),
		"a module named worker":     p.newModule("worker"),
		"a second init":             p.initRepo("github.com/acme/other", "other"),
	}
	for what, err := range refused {
		if err == nil {
			t.Errorf("scaffold accepted %s", what)
		}
	}

	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("sync changed files right after the commands that ran it: it is not idempotent")
	}

	root, err := os.ReadFile(p.file("internal", "root", "modules_gen.go"))
	must(err)
	order := []string{"billingMod :=", "ordersMod :=", "shippingMod :="}
	for i := 1; i < len(order); i++ {
		if strings.Index(string(root), order[i-1]) > strings.Index(string(root), order[i]) {
			t.Errorf("modules_gen.go builds %q before %q, which it depends on", order[i], order[i-1])
		}
	}

	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)
}

func TestInit(t *testing.T) {
	p := newEmpty(t)
	if err := p.initRepo("github.com/acme/shop", "Shop"); err == nil {
		t.Error("init accepted an upper-case service name")
	}
	if err := p.initRepo("github.com/acme/shop", "shop"); err != nil {
		t.Fatal(err)
	}
	if err := p.initRepo("github.com/acme/shop", "shop"); err == nil {
		t.Error("init ran twice")
	}
	for _, f := range []string{"cmd/shop/main.go", "internal/root/root_gen.go", "internal/root/modules_gen.go",
		"internal/platform/telemetry/telemetry_gen.go", "internal/root/root_gen_test.go"} {
		if !exists(p.file(filepath.FromSlash(f))) {
			t.Errorf("init did not write %s", f)
		}
	}
	// The platform's and the root's own tests are Trellis's, not the
	// project's: only the root's test of the project itself is written.
	for _, f := range []string{"internal/platform/eventbus/eventbus_gen_test.go", "internal/root/process_gen_test.go", "internal/kernel/problem/problem_gen_test.go"} {
		if exists(p.file(filepath.FromSlash(f))) {
			t.Errorf("init wrote the platform's own test %s", f)
		}
	}
	if err := p.newModule("orders"); err != nil {
		t.Fatal(err)
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
}

func TestSyncRemovesWhatItNoLongerGenerates(t *testing.T) {
	p := newProject(t)
	stale := p.file("internal", "platform", "gone", "gone_gen.go")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte(genHeader+"package gone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mine := p.file("internal", "platform", "mine", "mine.go")
	if err := os.MkdirAll(filepath.Dir(mine), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mine, []byte("package mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Dir(stale)) {
		t.Error("sync kept a generated file it no longer produces, or its directory")
	}
	if !exists(mine) {
		t.Error("sync removed a file the developer owns")
	}
}

// TestOverlayStandIns checks that the root's stand-ins in the overlay are
// what sync generates for a project without modules, so that the overlay
// compiles and is tested as the code projects get.
func TestOverlayStandIns(t *testing.T) {
	d := data{Imp: "github.com/rdmnl/trellis/scaffold/overlay/base", DBMods: map[string]bool{}}
	for name, tmpl := range map[string]string{"modules_gen.go": tmplRootGen, "platform_gen.go": tmplRootPlatformGen,
		"settings_gen.go": tmplRootSettingsGen, "configfortest_gen_test.go": tmplRootConfigForTestGen} {
		want, err := render(name, genHeader+tmpl, d)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("overlay", "base", "internal", "root", name)
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			if os.Getenv("SCAFFOLD_UPDATE") != "" {
				if err := os.WriteFile(path, want, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			t.Errorf("%s is not what sync generates for an empty project; run with SCAFFOLD_UPDATE=1", path)
		}
	}
}

func TestSyncRemovesThePublisherWithTheLastEvent(t *testing.T) {
	p := newProject(t)
	if err := p.newModule("orders"); err != nil {
		t.Fatal(err)
	}
	if err := p.addEvent("orders", "OrderPaid"); err != nil {
		t.Fatal(err)
	}
	pub := p.moduleFile("orders", "internal", "adapter", "publisher")
	if !exists(pub) {
		t.Fatal("no publisher after the first event")
	}
	if err := os.Remove(p.moduleFile("orders", "events.go")); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if exists(pub) {
		t.Error("the publisher outlived the module's last event")
	}
	goCmd(t, p.root, "build", "./...")
}

func TestSyncRefusesAnUnknownAdapter(t *testing.T) {
	p := newProject(t)
	if err := p.newModule("orders"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(p.moduleFile("orders", "internal", "adapter", "kafka"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(); err == nil {
		t.Error("sync accepted an adapter directory it does not know")
	}
}

func TestPostgres(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		must(os.WriteFile(name, []byte(text), 0o644))
	}
	must(p.newModule("billing"))
	must(p.addAdapter("billing", "store"))
	if err := p.enable("postgres"); err == nil {
		t.Error("enable postgres accepted a project whose stores keep data in memory")
	}
	must(os.RemoveAll(p.moduleFile("billing", "internal", "adapter", "store")))
	must(os.WriteFile(p.moduleFile("billing", "internal", "app", "ports.go"), []byte("package app\n"), 0o644))
	must(p.enable("postgres"))
	if err := p.enable("postgres"); err == nil {
		t.Error("enable postgres ran twice")
	}
	if err := p.enable("redis"); err == nil {
		t.Error("enable accepted an unknown capability")
	}
	must(p.addAdapter("billing", "store"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "store"))
	must(p.addDep("orders", "billing"))

	schema := p.moduleFile("orders", "internal", "adapter", "store", "schema")
	write(filepath.Join(schema, "00002_create_orders.sql"),
		"-- +goose Up\nCREATE TABLE orders (id text PRIMARY KEY, invoice_id text);\n\n-- +goose Down\nDROP TABLE orders;\n")
	queries := p.moduleFile("orders", "internal", "adapter", "store", "queries", "orders.sql")
	data, err := os.ReadFile(queries)
	must(err)
	write(queries, string(data)+"\n-- name: GetOrder :one\nSELECT * FROM orders WHERE id = $1;\n")
	must(p.sync())
	sqlcdb := p.moduleFile("orders", "internal", "adapter", "store", "sqlcdb", "orders.sql.go")
	if !exists(sqlcdb) {
		t.Fatal("sync did not run sqlc on the orders module's queries")
	}

	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}

	for name, sql := range map[string]string{
		"a foreign key into another module":  "-- +goose Up\nALTER TABLE orders ADD FOREIGN KEY (invoice_id) REFERENCES billing.invoices (id);\n",
		"a role change":                      "-- +goose Up\nSET ROLE postgres;\n",
		"a role change written as a setting": "-- +goose Up\nSET role = 'postgres';\n",
		"a role change after an update":      "-- +goose Up\nUPDATE orders SET id = id;\nSET ROLE postgres;\n",
	} {
		bad := filepath.Join(schema, "00003_bad.sql")
		write(bad, sql)
		if err := p.sync(); err == nil {
			t.Errorf("sync accepted %s", name)
		}
		must(os.Remove(bad))
	}
	write(filepath.Join(schema, "00003_ok.sql"), "-- +goose Up\n-- billing.invoices is billing's; we keep only its ID.\nSELECT 1;\n")
	// A column named role, which an UPDATE sets: not the connection's role.
	write(filepath.Join(schema, "00004_roles.sql"), `-- +goose Up
CREATE TABLE members (id uuid PRIMARY KEY, role text NOT NULL);
INSERT INTO members (id, role) VALUES ('00000000-0000-0000-0000-000000000001', 'viewer')
	ON CONFLICT (id) DO UPDATE SET role = excluded.role;
UPDATE members SET role = 'admin' WHERE role = 'viewer';
UPDATE ONLY members AS m SET role = 'owner' WHERE m.role = 'admin';
`)
	must(p.sync())

	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	// The store tests run against PostgreSQL: TEST_DATABASE_URL or Docker,
	// and skip without either.
	goCmd(t, p.root, "test", "-count=1", "./internal/...")
	checkRules(t, p.root)
}

func TestJobsAndInboxes(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("orders"))
	must(p.addEvent("orders", "OrderPaid"))
	must(p.newModule("notifications"))
	must(p.addSubscription("notifications", "orders", "OrderPaid"))
	if err := p.addJob("notifications", "SendDigest", "", false); err == nil {
		t.Error("job accepted a project without postgres")
	}
	must(p.enable("postgres"))
	must(p.addAdapter("orders", "store"))
	must(p.addJob("notifications", "SendReceipt", "", false))
	must(p.addJob("notifications", "SendDigest", "24h", false))

	for what, err := range map[string]error{
		"a lower-case job name":    p.addJob("notifications", "sendDigest", "", false),
		"a job name ending Every":  p.addJob("notifications", "DigestEvery", "", false),
		"a duplicate job":          p.addJob("notifications", "SendDigest", "", false),
		"an interval under 1s":     p.addJob("notifications", "Ping", "10ms", false),
		"an interval of no length": p.addJob("notifications", "Ping", "daily", false),
		"a job of no module":       p.addJob("nothing", "Ping", "", false),
	} {
		if err == nil {
			t.Errorf("job accepted %s", what)
		}
	}

	read := func(elem ...string) string {
		t.Helper()
		data, err := os.ReadFile(p.moduleFile("notifications", elem...))
		must(err)
		return string(data)
	}
	if s := read("internal", "app", "jobs.go"); !strings.Contains(s, "const SendDigestEvery = 24 * time.Hour") {
		t.Errorf("jobs.go lacks the schedule of SendDigest:\n%s", s)
	}
	if s := read("internal", "adapter", "ordersevents", "subscribe_gen.go"); !strings.Contains(s, "jobQueue.Insert") ||
		!strings.Contains(s, "eventbus.WithID(ctx, job.Args.EventID)") {
		t.Errorf("with postgres, the subscriber does not deliver through the inbox, with the event's ID:\n%s", s)
	}
	if s := read("internal", "app", "ports_gen.go"); !strings.Contains(s, "type Once interface") {
		t.Errorf("a module with a database has no Once port:\n%s", s)
	}
	if s := read("internal", "adapter", "jobs", "jobs_gen.go"); !strings.Contains(s, "queue.Every(every.SendDigest, sendDigestArgs{})") {
		t.Errorf("jobs_gen.go does not schedule SendDigest:\n%s", s)
	}
	migrate, err := os.ReadFile(p.file("internal", "root", "migrate_gen.go"))
	must(err)
	if !strings.Contains(string(migrate), `{"notifications", nil, postgres.Tables{}}`) {
		t.Errorf("a module without a store but with an inbox gets no schema:\n%s", migrate)
	}

	// Run<Name> methods without a job's signature are not jobs.
	must(os.WriteFile(p.moduleFile("notifications", "internal", "app", "other.go"),
		[]byte("package app\n\nfunc (s *Service) RunReport() error { return nil }\n"), 0o644))

	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}

	jobs := filepath.Join(p.moduleFile("notifications", "internal", "app"), "jobs.go")
	must(os.Remove(jobs))
	must(p.sync())
	if exists(p.moduleFile("notifications", "internal", "adapter", "jobs")) {
		t.Error("sync kept the jobs adapter of a module that declares no jobs")
	}
	must(p.addJob("notifications", "SendDigest", "1h30m", false))
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	// Every test of the project, the root's included: Run starts the inbox
	// and the jobs, which connect to PostgreSQL (TEST_DATABASE_URL or
	// Docker; failing without either).
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)
}

// TestInAWorkspace: a go.work that does not list the project's modules, or
// only its first, does not keep the commands from running go.
func TestInAWorkspace(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	work := func(text string) { must(os.WriteFile(p.file("go.work"), []byte("go 1.27.5\n"+text), 0o644)) }
	work("\nuse .\n")
	must(p.enable("postgres")) // runs go in tools/sqlc, a module of its own
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "store"))
	store := p.storeDir("orders")
	must(os.MkdirAll(filepath.Join(store, "queries"), 0o755))
	must(os.WriteFile(filepath.Join(store, "queries", "orders.sql"), []byte("-- name: One :one\nSELECT 1::int AS n;\n"), 0o644))
	must(p.sync())
	if !exists(filepath.Join(store, "sqlcdb", "orders.sql.go")) {
		t.Error("sync did not run sqlc")
	}
	work("")
	must(p.enable("auth"))
	if src, err := os.ReadFile(p.file("go.work")); err != nil || string(src) != "go 1.27.5\n" {
		t.Errorf("the workspace's file is changed: %q (%v)", src, err)
	}
	if _, _, err := p.archtestSource(); err != nil {
		t.Errorf("eject does not find archtest: %v", err)
	}
}

// TestSubscriberHelpers: a function named convert<Name> beside an event's
// converter is a helper, unless it takes an event nothing converts.
func TestSubscriberHelpers(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("orders"))
	must(p.addEvent("orders", "Paid"))
	must(p.newModule("mail"))
	must(p.addSubscription("mail", "orders", "Paid"))
	dir := p.moduleFile("mail", "internal", "adapter", "ordersevents")
	helpers := filepath.Join(dir, "helpers.go")
	must(os.WriteFile(helpers, []byte(`package ordersevents

import (
	"strconv"

	contract "`+p.modPath+`/internal/modules/orders"
)

func convertMoney(cents int64) string { return strconv.FormatInt(cents, 10) }

func convertLines(contract.Paid) []string { return []string{convertMoney(1)} }

func convertedNote(contract.Note) string { return "" }

func convert(contract.Note) string { return "" }

var _, _, _ = convertLines, convertedNote, convert
`), 0o644))
	// A type an event holds is no event.
	contract := p.moduleFile("orders", "events.go")
	events, err := os.ReadFile(contract)
	must(err)
	must(os.WriteFile(contract, append(events, "\n// Note is part of an event.\ntype Note struct{ Text string }\n"...), 0o644))
	must(p.sync())
	src, err := os.ReadFile(filepath.Join(dir, "subscribe_gen.go"))
	must(err)
	if s := string(src); !strings.Contains(s, "convertPaid(") || strings.Contains(s, "Money") || strings.Contains(s, "Lines") {
		t.Errorf("Subscribe handles other events than Paid:\n%s", s)
	}
	goCmd(t, p.root, "build", "./...")

	misnamed := filepath.Join(dir, "note.go")
	must(os.WriteFile(misnamed, []byte("package ordersevents\n\nimport contract \""+p.modPath+"/internal/modules/orders\"\n\nfunc convertnote(contract.Note) string { return \"\" }\n"), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "name the event's converter convertNote") {
		t.Errorf("a converter named in lower case: %v", err)
	}
	must(os.Remove(misnamed))

	paid := filepath.Join(dir, "paid.go")
	src, err = os.ReadFile(paid)
	must(err)
	must(os.WriteFile(paid, []byte(strings.ReplaceAll(string(src), "convertPaid", "convertPayed")), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "takes the event orders.Paid, which no convertPaid converts") {
		t.Errorf("a misnamed converter: %v", err)
	}
}

// TestEventsOfAModuleWithoutAStore: with postgres, a module that only
// publishes has an outbox too once another module handles its events, as every subscriber's inbox takes only events
// with an outbox's ID: published in-process, they would be dropped.
func TestEventsOfAModuleWithoutAStore(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.newModule("mail"))
	must(p.addEvent("orders", "Paid"))
	must(os.WriteFile(p.moduleFile("orders", "internal", "app", "limits.go"),
		[]byte("package app\n\n// Limits is the module's own type.\ntype Limits struct{ Items int }\n"), 0o644))
	must(p.sync())
	// Events no module handles need no outbox, which only a worker empties.
	if src := readFile(t, p.file("internal", "root", "migrate_gen.go")); strings.Contains(src, `{"orders"`) {
		t.Errorf("a module whose events no other handles gets a schema:\n%s", src)
	}
	goCmd(t, p.root, "vet", "./...")
	must(p.addSubscription("mail", "orders", "Paid"))

	migrate, err := os.ReadFile(p.file("internal", "root", "migrate_gen.go"))
	must(err)
	if !strings.Contains(string(migrate), `{"orders", nil, postgres.Tables{}}`) {
		t.Errorf("a module with events alone gets no schema, and so no outbox:\n%s", migrate)
	}

	// What orders publishes reaches a subscriber with the ID an inbox needs.
	const test = `package publisher

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"MODULE/internal/modules/orders"
	"MODULE/internal/platform/eventbus"
	"MODULE/internal/platform/postgres/postgrestest"
)

func TestPaidIsRelayed(t *testing.T) {
	db := postgrestest.New(t, "orders", nil)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	bus := eventbus.New(nil)
	got := ""
	eventbus.Subscribe(bus, func(ctx context.Context, _ orders.Paid) error {
		got, _ = eventbus.ID(ctx)
		stop()
		return nil
	})
	if err := New(db).PublishPaid(ctx, orders.Paid{}); err != nil {
		t.Fatal(err)
	}
	if err := Relay(ctx, db, bus, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if got != "orders/1" {
		t.Errorf("the event was delivered with ID %q, want orders/1", got)
	}
}
`
	name := p.moduleFile("orders", "internal", "adapter", "publisher", "publisher_gen_test.go")
	must(os.WriteFile(name, []byte(strings.ReplaceAll(test, "MODULE", p.modPath)), 0o644))
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	must(os.Remove(name))
	checkRules(t, p.root)
}

// TestJobRetries: <Job>Attempts and <Job>RetryAfter constants reach
// River through the generated code, which states each job's retries; a
// value that is not one is refused.
func TestJobRetries(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("hooks"))
	must(p.addJob("hooks", "Deliver", "", false))
	must(p.addJob("hooks", "Sweep", "", false))
	retries := p.moduleFile("hooks", "internal", "app", "retries.go")
	write := func(consts string) error {
		src := []byte("package app\n\nimport \"time\"\n\nconst (\n" + consts + ")\n")
		if formatted, err := format.Source(src); err == nil {
			src = formatted
		}
		must(os.WriteFile(retries, src, 0o644))
		return p.sync()
	}
	must(write("\tdeliverBase = 30 * time.Second\n\tDeliverAttempts = 12\n\tDeliverRetryAfter = 2 * deliverBase\n"))
	gen, err := os.ReadFile(p.moduleFile("hooks", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	for _, want := range []string{
		"// Deliver is tried 12 times in all, a failure retried after 1m, doubling each time, at most a day (±10%): its last try starts up to 1d10h7m after the first fails",
		"MaxAttempts: app.DeliverAttempts,",
		"return jobqueue.NextRetry(job.JobRow, app.DeliverRetryAfter)",
		"// Sweep is tried 25 times in all, a failure retried River's attempt⁴ seconds: its last try starts up to 20d9h43m40s after the first fails",
	} {
		if !strings.Contains(string(gen), want) {
			t.Errorf("jobs_gen.go lacks %q:\n%s", want, gen)
		}
	}
	if strings.Count(string(gen), "InsertOpts()") != 1 || strings.Count(string(gen), "Worker) NextRetry(") != 1 {
		t.Errorf("a job without constants got retry methods:\n%s", gen)
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)

	for consts, want := range map[string]string{
		"\tDeliverAttempts = 0\n":                           "DeliverAttempts is 0",
		"\tDeliverAttempts = 2.5\n":                         "DeliverAttempts is",
		"\tDeliverAttempts = 3 * time.Second\n":             "DeliverAttempts is",
		"\tDeliverRetryAfter = 60\n":                        "write a time.Duration",
		"\tDeliverRetryAfter = -time.Minute\n":              "write a time.Duration",
		"\tDeliverRetryAfter = time.Duration(len(\"x\"))\n": "",
	} {
		err := write(consts)
		if want == "" {
			continue // a constant the type checker works out: accepted
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with %q = %v, want %q", consts, err, want)
		}
	}

	// Constants of the project's own packages count: a job's tries may
	// follow the domain's.
	domain := p.moduleFile("hooks", "internal", "domain", "tries.go")
	must(os.MkdirAll(filepath.Dir(domain), 0o755))
	must(os.WriteFile(domain, []byte("package domain\n\nimport \"time\"\n\n// Tries is how often a delivery is tried before it is given up.\nconst Tries = 3\n\n// Pause is how long a delivery waits before it is tried again.\nconst Pause = 2 * time.Minute\n"), 0o644))
	src := "package app\n\nimport \"github.com/acme/shop/internal/modules/hooks/internal/domain\"\n\nconst (\n\tDeliverAttempts = domain.Tries + 4\n\tDeliverRetryAfter = domain.Pause\n)\n"
	must(os.WriteFile(retries, []byte(src), 0o644))
	must(p.sync())
	gen, err = os.ReadFile(p.moduleFile("hooks", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	if want := "// Deliver is tried 7 times in all, a failure retried after 2m, doubling each time"; !strings.Contains(string(gen), want) {
		t.Errorf("jobs_gen.go with the domain's constants lacks %q:\n%s", want, gen)
	}
	goCmd(t, p.root, "build", "./...")
	must(os.WriteFile(retries, []byte("package app\n\nimport \"os\"\n\nvar n = len(os.Args)\n\nconst DeliverAttempts = len(\"abc\") + 1\n\nconst DeliverRetryAfter = n\n"), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "DeliverRetryAfter is not a constant sync can work out") {
		t.Errorf("sync with a constant from outside the project: %v", err)
	}
}

// TestJobOptions: <Job>Timeout, <Job>UniqueFor and <Job>Delayed reach
// River through the generated code, and a periodic job's interval is a
// setting, <Every> by default; a value that is not one is refused.
func TestJobOptions(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("hooks"))
	must(p.addJob("hooks", "Deliver", "", false))
	must(p.addJob("hooks", "Sweep", "15m", false))
	// A day: its default is written as time.ParseDuration reads it, which
	// the root's tests load.
	must(p.addJob("hooks", "Rollup", "24h", false))
	for name, err := range map[string]error{
		"a job named …Timeout":           p.addJob("hooks", "CallTimeout", "", false),
		"a job named …UniqueFor":         p.addJob("hooks", "MailUniqueFor", "", false),
		"a job named …Delayed":           p.addJob("hooks", "SendDelayed", "", false),
		"a job named …UniqueWhileQueued": p.addJob("hooks", "MailUniqueWhileQueued", "", false),
	} {
		if err == nil {
			t.Errorf("scaffold accepted %s", name)
		}
	}
	options := p.moduleFile("hooks", "internal", "app", "options.go")
	write := func(consts string) error {
		src := []byte("package app\n\nimport \"time\"\n\nconst (\n" + consts + ")\n")
		if formatted, err := format.Source(src); err == nil {
			src = formatted
		}
		must(os.WriteFile(options, src, 0o644))
		return p.sync()
	}
	must(write("\tDeliverTimeout = 5 * time.Minute\n\tDeliverUniqueFor = time.Minute\n\tDeliverDelayed = true\n"))
	read := func(parts ...string) string {
		t.Helper()
		b, err := os.ReadFile(p.moduleFile("hooks", parts...))
		must(err)
		return strings.Join(strings.Fields(string(b)), " ")
	}
	gen := read("internal", "adapter", "jobs", "jobs_gen.go")
	for _, want := range []string{
		"Job app.Deliver `json:\"job\" river:\"unique\"`",
		"UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: app.DeliverUniqueFor},",
		"func (w *deliverWorker) Timeout(*river.Job[deliverArgs]) time.Duration { return app.DeliverTimeout }",
		"func (j *Jobs) EnqueueDeliverAt(ctx context.Context, job app.Deliver, at time.Time) error { return j.queue.InsertAt(ctx, deliverArgs{Job: job}, at) }",
		"type Every struct { Rollup time.Duration // HOOKS_ROLLUP_EVERY Sweep time.Duration // HOOKS_SWEEP_EVERY }",
		"jobqueue.Remember(queue, app.DeliverUniqueFor)",
		"func Register(queue *jobqueue.Queue, svc *app.Service, every Every) {",
		"queue.Every(every.Sweep, sweepArgs{})",
	} {
		if !strings.Contains(gen, want) {
			t.Errorf("jobs_gen.go lacks %q:\n%s", want, gen)
		}
	}
	if strings.Count(gen, "InsertOpts()") != 1 || strings.Count(gen, "Worker) Timeout(") != 1 || strings.Contains(gen, "EnqueueSweepAt") {
		t.Errorf("a job without constants got options:\n%s", gen)
	}
	if ports := read("internal", "app", "ports_gen.go"); !strings.Contains(ports, "EnqueueDeliverAt(ctx context.Context, j Deliver, at time.Time) error") {
		t.Errorf("the Jobs port lacks EnqueueDeliverAt:\n%s", ports)
	}
	settings := read("assembly", "settings_gen.go")
	for _, want := range []string{"jobsEvery jobs.Every", `Sweep: env.Default(r, "HOOKS_SWEEP_EVERY", "15m", env.PositiveDuration),`,
		`Rollup: env.Default(r, "HOOKS_ROLLUP_EVERY", "24h", env.PositiveDuration),`} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings_gen.go lacks %q:\n%s", want, settings)
		}
	}
	if asm := read("assembly", "assembly_gen.go"); !strings.Contains(asm, "jobs.Register(queue, svc, res.Settings.jobsEvery)") {
		t.Errorf("the assembly does not give the jobs their intervals:\n%s", asm)
	}
	env, err := p.envFile()
	must(err)
	if !strings.Contains(env, "# HOOKS_SWEEP_EVERY=15m") {
		t.Errorf("scaffold env does not list the job's interval:\n%s", env)
	}
	// Unique while queued: the port looks for an equal job waiting first.
	must(write("\tDeliverTimeout = time.Minute\n\tDeliverUniqueWhileQueued = true\n\tDeliverDelayed = true\n"))
	gen = read("internal", "adapter", "jobs", "jobs_gen.go")
	for _, want := range []string{
		"{ return j.queue.InsertUnlessWaiting(ctx, deliverArgs{Job: job}) }",
		"{ return j.queue.InsertAtUnlessWaiting(ctx, deliverArgs{Job: job}, at) }",
		"{ return j.queue.Insert(ctx, sweepArgs{Job: job}, false) }",
	} {
		if !strings.Contains(gen, want) {
			t.Errorf("jobs_gen.go lacks %q:\n%s", want, gen)
		}
	}
	if strings.Contains(gen, "river:\"unique\"") || strings.Contains(gen, "InsertOpts()") {
		t.Errorf("a job unique while queued is unique to River too:\n%s", gen)
	}
	goCmd(t, p.root, "vet", "./internal/modules/hooks/...")
	// The app queues a delayed job, and its test fakes the port.
	must(os.WriteFile(p.moduleFile("hooks", "internal", "app", "later.go"), []byte(`package app

import (
	"context"
	"time"
)

// Later delivers in an hour.
func (s *Service) Later(ctx context.Context) error {
	return s.ports.Jobs.EnqueueDeliverAt(ctx, Deliver{}, time.Now().Add(time.Hour))
}
`), 0o644))
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	for consts, want := range map[string]string{
		"\tDeliverTimeout = 0\n":            "DeliverTimeout is 0",
		"\tDeliverTimeout = 30\n":           "write a time.Duration",
		"\tDeliverUniqueFor = -time.Hour\n": "write a time.Duration",
		"\tDeliverUniqueFor = time.Hour\n\tDeliverUniqueWhileQueued = true\n": "has DeliverUniqueFor and DeliverUniqueWhileQueued: keep one",
	} {
		if err := write(consts); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with %q = %v, want %q", consts, err, want)
		}
	}
	must(write(""))
	edit := p.moduleFile("hooks", "internal", "app", "jobs.go")
	src, err := os.ReadFile(edit)
	must(err)
	must(os.WriteFile(edit, []byte(strings.Replace(string(src), "const SweepEvery = 15 * time.Minute", "const SweepEvery = 0", 1)), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "SweepEvery is 0") {
		t.Errorf("sync with a zero interval: %v", err)
	}
}

func TestInitInAnEmptyDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds projects: run without -short")
	}
	scaffold := filepath.Join(t.TempDir(), "scaffold")
	goCmd(t, ".", "build", "-o", scaffold, ".")
	run := func(dir string, args ...string) error {
		cmd := exec.Command(scaffold, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w\n%s", err, out)
		}
		return nil
	}

	// A directory inside the scaffold's module is not taken for a project.
	self, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := run(filepath.Join(self, "overlay"), "module", "orders"); err == nil {
		t.Error("scaffold ran on its own module")
	}

	dir := t.TempDir()
	if err := run(dir, "init", "github.com/acme/shop", "shop"); err != nil {
		t.Fatal(err)
	}
	gomod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil || !strings.HasPrefix(string(gomod), "module github.com/acme/shop\n") {
		t.Fatalf("go.mod = %q, %v", gomod, err)
	}
	if err := run(dir, "module", "orders"); err != nil {
		t.Fatal(err)
	}
	goCmd(t, dir, "build", "./...")
}

func TestSettings(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		must(os.WriteFile(name, []byte(text), 0o644))
	}
	must(p.newModule("notifications"))
	must(p.newModule("orders"))
	must(p.newModule("otel"))
	must(p.addSetting("notifications", "SMTPHost", "string", "", false))
	must(p.addSetting("notifications", "Timeout", "time.Duration", "30s", true))
	must(p.addSetting("notifications", "Retries", "int", "3", true))
	must(p.addSetting("notifications", "Debug", "bool", "false", true))
	must(p.addSetting("notifications", "Hosts", "[]string", "", true))
	must(p.addSetting("notifications", "Ratio", "float64", "0.5", true))
	must(p.addSetting("notifications", "Quota", "int64", "", false))
	must(p.addSetting("orders", "MaxItems", "int", "10", true))

	for what, err := range map[string]error{
		"an unsupported type":       p.addSetting("orders", "Limit", "uint", "", false),
		"a default of another type": p.addSetting("orders", "Limit", "int", "ten", true),
		"an empty int default":      p.addSetting("orders", "Limit", "int", "", true),
		"a lower-case name":         p.addSetting("orders", "limit", "int", "", false),
		"a backquote in a default":  p.addSetting("orders", "Note", "string", "a`b", true),
		"a duplicate setting":       p.addSetting("orders", "MaxItems", "int", "", false),
		"a setting of no module":    p.addSetting("nothing", "Limit", "int", "", false),
		"a platform variable":       p.addSetting("otel", "Endpoint", "string", "", false),
		"a job named Settings":      p.addJob("orders", "Settings", "", false),
		"a module named env":        p.newModule("env"),
		"a module named settings":   p.newModule("settings"),
	} {
		if err == nil {
			t.Errorf("scaffold accepted %s", what)
		}
	}
	// A refused setting leaves the module as it was.
	if _, err := os.Stat(p.moduleFile("otel", "internal", "app", "settings.go")); err == nil {
		data, err := os.ReadFile(p.moduleFile("otel", "internal", "app", "settings.go"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "Endpoint") {
			t.Error("a refused setting stayed in settings.go")
		}
		must(os.Remove(p.moduleFile("otel", "internal", "app", "settings.go")))
	}
	must(p.sync())

	// The app reads its settings; Validate checks them together.
	ordersApp := p.moduleFile("orders", "internal", "app")
	settings, err := os.ReadFile(filepath.Join(ordersApp, "settings.go"))
	must(err)
	write(filepath.Join(ordersApp, "settings.go"), strings.Replace(string(settings),
		"func (s Settings) Validate() error {\n\treturn nil\n}",
		"func (s Settings) Validate() error {\n\tif s.MaxItems > 100 {\n\t\treturn errors.New(\"MaxItems above 100\")\n\t}\n\treturn nil\n}", 1))
	must(p.ensureImport(filepath.Join(ordersApp, "settings.go"), "errors"))
	write(filepath.Join(ordersApp, "limits.go"),
		"package app\n\n// MaxItems is how many items an order may have.\nfunc (s *Service) MaxItems() int { return s.ports.Settings.MaxItems }\n")
	must(p.sync())

	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}

	envFile, err := p.envFile()
	must(err)
	for _, want := range []string{"\nNOTIFICATIONS_SMTP_HOST=\n", "\n# NOTIFICATIONS_TIMEOUT=30s\n", "\nNOTIFICATIONS_QUOTA=\n",
		"\n# ORDERS_MAX_ITEMS=10\n", "# notifications: Settings.Timeout, time.Duration, default \"30s\".\n", "\n# HTTP_ADDR=:8080\n", "\n# PROCESS=all\n"} {
		if !strings.Contains(envFile, want) {
			t.Errorf("scaffold env lacks %q:\n%s", want, envFile)
		}
	}

	// Mistakes a developer can make by hand in settings.go, which sync refuses.
	notifApp := p.moduleFile("notifications", "internal", "app")
	good, err := os.ReadFile(filepath.Join(notifApp, "settings.go"))
	must(err)
	for what, field := range map[string]string{
		"an unsupported type":            "\tTags map[string]string\n",
		"an unexported field":            "\tsecret string\n",
		"two fields on one line":         "\tA, B string\n",
		"an embedded field":              "\tfmt.Stringer\n",
		"another tag":                    "\tName string `json:\"name\"`\n",
		"a bad default":                  "\tLimit int `default:\"many\"`\n",
		"an empty default of a duration": "\tWait time.Duration `default:\"\"`\n",
		"two fields of one variable":     "\tAPIKey string\n\tApiKey string\n",
		"a field named Validate":         "\tValidate bool\n",
	} {
		write(filepath.Join(notifApp, "settings.go"), strings.Replace(string(good), "type Settings struct {\n", "type Settings struct {\n"+field, 1))
		if err := p.sync(); err == nil {
			t.Errorf("sync accepted %s in Settings", what)
		}
	}
	write(filepath.Join(notifApp, "settings.go"), strings.Replace(string(good),
		"func (s Settings) Validate() error {", "func (s Settings) Validate(strict bool) error {", 1))
	if err := p.sync(); err == nil {
		t.Error("sync accepted a Validate with parameters")
	}
	write(filepath.Join(notifApp, "settings.go"), string(good))
	must(p.sync())

	// How the generated code reads the settings, in the generated project.
	write(p.file("internal", "root", "settings_gen_test.go"), `package root

import (
	"strings"
	"testing"
)

func TestModuleSettings(t *testing.T) {
	vars := map[string]string{"ORDERS_MAX_ITEMS": "500", "NOTIFICATIONS_TIMEOUT": "soon", "NOTIFICATIONS_QUOTA": "s3cr3t"}
	_, err := LoadConfig(func(k string) string { return vars[k] })
	want := "config: NOTIFICATIONS_SMTP_HOST is not set; NOTIFICATIONS_TIMEOUT: not a duration (such as 30s, 5m or 1h30m); " +
		"NOTIFICATIONS_QUOTA: not a 64-bit integer; orders settings: MaxItems above 100"
	if err == nil || err.Error() != want {
		t.Fatalf("LoadConfig = %v\nwant           %s", err, want)
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Error("an error repeats a value")
	}

	vars = map[string]string{"NOTIFICATIONS_SMTP_HOST": "smtp.example.com", "NOTIFICATIONS_QUOTA": "7",
		"NOTIFICATIONS_HOSTS": "a, b", "ORDERS_MAX_ITEMS": "20"}
	cfg, err := LoadConfig(func(k string) string { return vars[k] })
	if err != nil {
		t.Fatal(err)
	}
	mods, err := buildModules(t.Context(), cfg, nil, nil, nil)
	if err == nil {
		mods.close()
	}
}
`)
	write(p.moduleFile("notifications", "assembly", "settings_gen_test.go"), `package assembly

import (
	"slices"
	"testing"
	"time"

	"github.com/acme/shop/internal/platform/env"
)

func TestLoadSettings(t *testing.T) {
	vars := map[string]string{"NOTIFICATIONS_SMTP_HOST": "smtp.example.com", "NOTIFICATIONS_QUOTA": "7",
		"NOTIFICATIONS_HOSTS": "a, b", "NOTIFICATIONS_DEBUG": "true"}
	s, err := LoadSettings(env.NewReader(func(k string) string { return vars[k] }), nil, false, false)
	if err != nil {
		t.Fatal(err)
	}
	a := s.app
	if a.SMTPHost != "smtp.example.com" || a.Timeout != 30*time.Second || a.Retries != 3 || !a.Debug ||
		!slices.Equal(a.Hosts, []string{"a", "b"}) || a.Ratio != 0.5 || a.Quota != 7 {
		t.Errorf("settings = %+v", a)
	}
}
`)
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "-run", "TestModuleSettings|TestLoadSettings", "./internal/root/", "./internal/modules/notifications/assembly/")
	checkRules(t, p.root)
}

func TestGateways(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(text), 0o644))
	}
	must(p.newModule("billing"))
	must(p.newModule("notifications"))
	must(p.addGateway("notifications", "mailer"))
	must(p.addDep("notifications", "billing"))

	for what, err := range map[string]error{
		"a duplicate gateway":                    p.addGateway("notifications", "mailer"),
		"a gateway named like a dependency":      p.addGateway("notifications", "billing"),
		"a dependency named like a gateway":      func() error { must(p.newModule("mailer")); return p.addDep("notifications", "mailer") }(),
		"a gateway named after a structure port": p.addGateway("notifications", "store"),
		"a gateway named Settings":               p.addGateway("notifications", "settings"),
		"a gateway named Tx":                     p.addGateway("notifications", "tx"),
		"an upper-case gateway name":             p.addGateway("notifications", "Mailer"),
		"a gateway name ending like an adapter":  p.addGateway("notifications", "smsclient"),
		"a gateway of no module":                 p.addGateway("nothing", "mailer"),
	} {
		if err == nil {
			t.Errorf("scaffold accepted %s", what)
		}
	}

	// The app asks for an email in its own terms; the gateway owns the
	// template and the outside service's API, configured by the settings.
	app := p.moduleFile("notifications", "internal", "app")
	ports, err := os.ReadFile(filepath.Join(app, "ports.go"))
	must(err)
	write(filepath.Join(app, "ports.go"), strings.Replace(string(ports),
		"type Mailer interface {\n\t// Add the methods the Service needs, ctx first and error last.\n}",
		"type Mailer interface {\n\tSendReceipt(ctx context.Context, r Receipt) error\n}\n\n// Receipt is what a receipt email says.\ntype Receipt struct {\n\tTo    string\n\tTotal int64\n}", 1))
	must(p.ensureImport(filepath.Join(app, "ports.go"), "context"))
	write(filepath.Join(app, "receipts.go"), `package app

import "context"

// SendReceipt emails a receipt.
func (s *Service) SendReceipt(ctx context.Context, to string, total int64) error {
	return s.ports.Mailer.SendReceipt(ctx, Receipt{To: to, Total: total})
}
`)
	gw := p.moduleFile("notifications", "internal", "adapter", "gateway", "mailer")
	src, err := os.ReadFile(filepath.Join(gw, "mailer.go"))
	must(err)
	if !strings.Contains(string(src), "func New(settings Settings, logger *slog.Logger) *Gateway") {
		t.Fatalf("the gateway's New is not the one assembly calls:\n%s", src)
	}
	// The gateway's own setting, read from NOTIFICATIONS_MAILER_MAIL_API.
	write(filepath.Join(gw, "mailer.go"), strings.Replace(string(src), "type Settings struct {\n}",
		"type Settings struct {\n\t// MailAPI is the mail API's URL.\n\tMailAPI string\n}", 1))
	write(filepath.Join(gw, "templates", "receipt.txt"), "Thank you! You paid {{.Total}} cents.\n")
	write(filepath.Join(gw, "send.go"), `package mailer

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"net/http"
	"os"
	"text/template"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/acme/shop/internal/modules/notifications/internal/app"
	"github.com/acme/shop/internal/platform/telemetry"
)

//go:embed templates
var files embed.FS

var templates = template.Must(template.ParseFS(files, "templates/*.txt"))

// SendReceipt renders the receipt and posts it to the mail API.
func (g *Gateway) SendReceipt(ctx context.Context, r app.Receipt) error {
	ctx, span := otel.Tracer("notifications").Start(ctx, "render receipt")
	var body bytes.Buffer
	err := templates.ExecuteTemplate(&body, "receipt.txt", r)
	span.End()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.settings.MailAPI+"/send?to="+r.To, &body)
	if err != nil {
		return err
	}
	if host, err := os.Hostname(); err == nil {
		req.Header.Set("X-Sent-By", host)
	}
	resp, err := telemetry.HTTPClient(10 * time.Second).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mail API: %s", resp.Status)
	}
	return nil
}
`)
	write(filepath.Join(gw, "send_test.go"), `package mailer

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/shop/internal/modules/notifications/internal/app"
)

func TestSendReceipt(t *testing.T) {
	var got string
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		got = r.URL.Query().Get("to") + ": " + string(b)
	}))
	defer api.Close()
	g := New(Settings{MailAPI: api.URL}, slog.New(slog.DiscardHandler))
	if err := g.SendReceipt(t.Context(), app.Receipt{To: "ada@example.com", Total: 4200}); err != nil {
		t.Fatal(err)
	}
	if want := "ada@example.com: Thank you! You paid 4200 cents.\n"; got != want {
		t.Errorf("sent %q, want %q", got, want)
	}
}
`)
	must(p.sync())
	asm, err := os.ReadFile(p.moduleFile("notifications", "assembly", "assembly_gen.go"))
	must(err)
	if flat := strings.Join(strings.Fields(string(asm)), " "); !strings.Contains(flat, "mailerGateway := mailergateway.New(res.Settings.mailerGateway, res.Logger)") ||
		!strings.Contains(flat, "Mailer: mailerGateway,") {
		t.Errorf("the assembly does not build the gateway:\n%s", asm)
	}

	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}

	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/modules/notifications/...")
	// The generated otel entry allows an adapter to trace a step of its own.
	tables, err := os.ReadFile(p.file("internal", "archtest", "tables_gen_test.go"))
	must(err)
	if !strings.Contains(string(tables), `{Path: "go.opentelemetry.io/otel/...", In: []string{"internal/platform/...", "internal/modules/*/internal/adapter/..."}`) {
		t.Errorf("the generated otel entry does not allow the gateway that traces:\n%s", tables)
	}

	// The developer's own entries, for what the gateway's code needs beyond
	// the scaffold's: an own entry for os widens the generated one.
	archtestFile := p.file("internal", "archtest", "archtest_test.go")
	own, err := os.ReadFile(archtestFile)
	must(err)
	const mailer = "internal/modules/notifications/internal/adapter/gateway/mailer."
	entries := `var own = archtest.Tables{
	Globals: []archtest.Global{
		{Key: "` + mailer + `files", Why: "the receipt templates, embedded"},
		{Key: "` + mailer + `templates", Why: "the receipt templates, parsed once and only read"},
	},
	Libraries: []archtest.Library{
		{Path: "os", In: []string{"internal/modules/notifications/internal/adapter/gateway/mailer"}, IO: true, Why: "the mailer names the host that sent a receipt"},
	},
}`
	if !strings.Contains(string(own), "var own = archtest.Tables{}") {
		t.Fatalf("archtest_test.go has no empty own tables:\n%s", own)
	}
	write(archtestFile, strings.Replace(string(own), "var own = archtest.Tables{}", entries, 1))
	checkRules(t, p.root)

	// Mistakes made by hand, which sync refuses.
	stray := filepath.Join(p.moduleFile("notifications", "internal", "adapter", "gateway"), "util.go")
	write(stray, "package gateway\n")
	if err := p.sync(); err == nil {
		t.Error("sync accepted a file directly in adapter/gateway")
	}
	must(os.Remove(stray))
	mailerFile := filepath.Join(gw, "mailer.go")
	saved, err := os.ReadFile(mailerFile)
	must(err)
	write(mailerFile, strings.NewReplacer("type Settings struct {", "type Config struct {", "func (s Settings) Validate", "func (s Config) Validate").Replace(string(saved)))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "New takes Settings, which its package does not declare") {
		t.Errorf("sync with a New taking Settings no one declares: %v", err)
	}
	write(mailerFile, string(saved))
	must(p.sync())
}

// TestConfigForTestSet: a test of the whole service sets a module's
// setting, or one of the service's own, for itself; a variable nothing
// reads, or a value that is none, fails it.
func TestConfigForTestSet(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.addJob("orders", "Sweep", "1h", false))
	must(p.addSetting("orders", "MaxItems", "int", "10", true))
	write := func(set string) {
		must(os.WriteFile(p.file("internal", "root", "orders_test.go"), []byte(`package root_test

import (
	"testing"
	"time"

	"`+p.modPath+`/internal/root"
)

func TestSet(t *testing.T) {
	cfg := root.ConfigForTest(t, `+set+`)
	if cfg.Process != root.ProcessWorker || cfg.Stopping.Timeout != 3*time.Second || cfg.Platform.DatabaseTimeouts.Statement != time.Second || cfg.Timeouts.Read != 30*time.Second {
		t.Errorf("the configuration is %+v", cfg)
	}
}
`), 0o644))
	}
	const set = `root.Set("PROCESS", "worker"), root.Set("SHUTDOWN_TIMEOUT", "3s"), root.Set("DATABASE_STATEMENT_TIMEOUT", "1s")`
	write(set + `, root.Set("ORDERS_MAX_ITEMS", "3"), root.Set("ORDERS_SWEEP_EVERY", "5s")`)
	must(p.sync()) // names the test file after its module, in the archtest tables
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	checkRules(t, p.root)
	for extra, want := range map[string]string{
		`, root.Set("ORDERS_MAX_ITMES", "3")`:     "ORDERS_MAX_ITMES",
		`, root.Set("ORDERS_MAX_ITEMS", "three")`: "ORDERS_MAX_ITEMS",
		`, root.Set("SHUTDOWN_DELAY", "soon")`:    "SHUTDOWN_DELAY",
	} {
		write(set + extra)
		cmd := exec.Command("go", "test", "-count=1", "-run", "TestSet", "./internal/root")
		cmd.Dir, cmd.Env = p.root, append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), want) {
			t.Errorf("with %s: %v, want a failure naming %s:\n%s", extra, err, want, out)
		}
	}
}

// TestHTTPAPIOfTheApp: an httpapi package's New may take the module's app,
// for a route streaming what no contract method can give; sync's refusal of
// any other says so.
func TestHTTPAPIOfTheApp(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("reports"))
	must(p.addAdapter("reports", "httpapi"))
	must(os.WriteFile(p.moduleFile("reports", "internal", "app", "lines.go"), []byte(`package app

import "context"

// Lines gives each line of a report to yield as it is made.
func (s *Service) Lines(ctx context.Context, yield func(line string) error) error {
	return yield("total: 0")
}
`), 0o644))
	api := p.moduleFile("reports", "internal", "adapter", "httpapi", "httpapi.go")
	src := func(svc string) []byte {
		return []byte(`package httpapi

import (
	"io"
	"log/slog"
	"net/http"

	"` + p.modPath + `/internal/modules/reports/internal/app"
)

// Handler serves the reports module's endpoints.
type Handler struct {
	svc    *app.Service
	logger *slog.Logger
}

// New returns a Handler serving svc.
func New(svc ` + svc + `, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /reports/lines", h.lines)
}

func (h *Handler) lines(w http.ResponseWriter, r *http.Request) {
	err := h.svc.Lines(r.Context(), func(line string) error {
		_, err := io.WriteString(w, line+"\n")
		return err
	})
	if err != nil {
		h.logger.ErrorContext(r.Context(), "stream the report", "error", err)
	}
}
`)
	}
	must(os.WriteFile(api, src("*app.Service"), 0o644))
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)
	must(os.WriteFile(api, src("app.Service"), 0o644))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "or svc *app.Service for what the contract cannot have") {
		t.Errorf("sync with a New taking another type: %v", err)
	}
}

// TestSyncAddsArchtest syncs a project made before the scaffold brought the
// archtest module: sync adds internal/archtest and a direct require, which
// leaves go.mod tidy (rule 18), and the architecture test passes.
func TestSyncAddsArchtest(t *testing.T) {
	p := newProject(t)
	if err := p.newModule("orders"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(p.file("internal", "archtest")); err != nil {
		t.Fatal(err)
	}
	goCmd(t, p.root, "mod", "edit", "-droprequire", archtestModule)
	goCmd(t, p.root, "mod", "tidy")
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	goCmd(t, p.root, "mod", "tidy", "-diff")
	goCmd(t, p.root, "test", "-count=1", "./internal/archtest")
}

// TestSyncRaisesArchtest: sync raises a project's archtest to the version
// the scaffold ships with, which a scaffold upgrade needs, and never lowers a
// newer one.
func TestSyncRaisesArchtest(t *testing.T) {
	p := newProject(t)
	require := func() string {
		t.Helper()
		cmd := exec.Command("go", "list", "-m", "-f", "{{.Version}}", archtestModule)
		cmd.Dir = p.root
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list -m %s: %v", archtestModule, err)
		}
		return strings.TrimSpace(string(out))
	}
	current := archtestVersionToUse()

	goCmd(t, p.root, "mod", "edit", "-require", archtestModule+"@"+archtestOlder)
	goCmd(t, p.root, "mod", "tidy")
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if got := require(); got != current {
		t.Errorf("after sync, archtest is %s, want %s raised from %s", got, current, archtestOlder)
	}
	goCmd(t, p.root, "mod", "tidy", "-diff")

	t.Setenv("SCAFFOLD_ARCHTEST_VERSION", archtestOlder) // a scaffold shipping an older archtest
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if got := require(); got != current {
		t.Errorf("sync lowered archtest to %s, want %s kept", got, current)
	}
}

// TestSyncRemovesAStaleHashHeaderedFile: a generated file whose comments
// start with # (genHeaderHash, a byte shorter than genHeader) is recognised
// as scaffold's, so sync removes it once it no longer produces it.
func TestSyncRemovesAStaleHashHeaderedFile(t *testing.T) {
	p := newProject(t)
	stale := p.file("stale.yaml")
	if err := os.WriteFile(stale, []byte(genHeaderHash+"x: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	kept := p.file("mine.yaml")
	if err := os.WriteFile(kept, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(); err != nil {
		t.Fatal(err)
	}
	if exists(stale) {
		t.Error("sync kept a stale file with scaffold's # header")
	}
	if !exists(kept) {
		t.Error("sync removed a file it does not own")
	}
}

// TestProcesses runs a project's root as an api process, then as a worker,
// on one database: the api process serves the module's route and queues a
// job, but works neither it nor a periodic job; the worker serves no module
// route and works both. Needs PostgreSQL (TEST_DATABASE_URL or Docker);
// skipped without.
func TestProcesses(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, src string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(src), 0o644))
	}
	edit := func(name, old, new string) {
		t.Helper()
		src, err := os.ReadFile(name)
		must(err)
		if !strings.Contains(string(src), old) {
			t.Fatalf("%s has no %q:\n%s", name, old, src)
		}
		write(name, strings.Replace(string(src), old, new, 1))
	}
	must(p.enable("postgres"))
	must(p.newModule("notifications"))
	must(p.addAdapter("notifications", "httpapi"))
	must(p.addJob("notifications", "SendReceipt", "", false))
	must(p.addJob("notifications", "Tick", "1s", false))

	// The developer's code: POST /receipts queues a SendReceipt.
	contract := p.moduleFile("notifications", "notifications.go")
	edit(contract, "package notifications\n", "package notifications\n\nimport \"context\"\n")
	edit(contract, "\t// Add the module's operations here; implement them in internal/app.\n",
		"\t// QueueReceipt queues a receipt, sent in the background.\n\tQueueReceipt(ctx context.Context) error\n")
	write(p.moduleFile("notifications", "internal", "app", "receipts.go"), `package app

import "context"

// QueueReceipt queues a receipt, sent in the background.
func (s *Service) QueueReceipt(ctx context.Context) error {
	return s.ports.Jobs.EnqueueSendReceipt(ctx, SendReceipt{})
}
`)
	api := p.moduleFile("notifications", "internal", "adapter", "httpapi", "httpapi.go")
	src, err := os.ReadFile(api)
	must(err)
	s := regexp.MustCompile(`(?s)func \(h \*Handler\) Register\(mux \*http.ServeMux\) \{.*?\n\}\n`).ReplaceAllString(string(src),
		"func (h *Handler) Register(mux *http.ServeMux) {\n\tmux.HandleFunc(\"POST /receipts\", h.queueReceipt)\n}\n\n"+
			"func (h *Handler) queueReceipt(w http.ResponseWriter, r *http.Request) {\n"+
			"\tif err := h.svc.QueueReceipt(r.Context()); err != nil {\n\t\thttpjson.ServerError(w, r, h.logger, err)\n\t\treturn\n\t}\n"+
			"\tw.WriteHeader(http.StatusAccepted)\n}\n")
	s = strings.Replace(s, "\t\"github.com/acme/shop/internal/modules/notifications\"\n",
		"\t\"github.com/acme/shop/internal/modules/notifications\"\n\t\"github.com/acme/shop/internal/platform/httpjson\"\n", 1)
	write(api, s)
	must(p.sync())

	write(p.file("internal", "root", "modules_gen_test.go"), `package root

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/acme/shop/internal/platform/postgres"
)

func TestProcessesWithJobs(t *testing.T) {
	cfg := ConfigForTest(t)
	logger := slog.New(slog.DiscardHandler)
	pool, err := postgres.Open(t.Context(), cfg.Platform.DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := pool.Module("notifications")
	// jobs counts the module's jobs of kind, in state (any, when empty).
	jobs := func(kind, state string) int {
		t.Helper()
		var n int
		err := db.QueryRow(t.Context(),
			"SELECT count(*) FROM notifications.river_job WHERE kind = $1 AND ($2 = '' OR state::text = $2)", kind, state).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	call := func(method, url string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode
	}
	start := func(p Process) (url string, stop func()) {
		t.Helper()
		cfg := cfg
		cfg.Process = p
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- runOn(ctx, cfg, logger, ln) }()
		url = "http://" + ln.Addr().String()
		if got := call("GET", url+"/healthz"); got != http.StatusOK {
			t.Fatalf("%s process: GET /healthz: %d", p, got)
		}
		return url, func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("%s process: %v", p, err)
			}
		}
	}

	url, stop := start(ProcessAPI)
	if got := call("POST", url+"/receipts"); got != http.StatusAccepted {
		t.Fatalf("api process: POST /receipts: %d, want 202", got)
	}
	time.Sleep(3 * time.Second) // Tick runs every second where background work runs
	stop()
	if n := jobs("notifications.SendReceipt", "available"); n != 1 {
		t.Errorf("after the api process: %d SendReceipt jobs available, want 1 (queued, not worked)", n)
	}
	if n := jobs("notifications.Tick", ""); n != 0 {
		t.Errorf("the api process queued the periodic Tick %d times", n)
	}

	url, stop = start(ProcessWorker)
	defer stop()
	if got := call("POST", url+"/receipts"); got != http.StatusNotFound {
		t.Errorf("worker process: POST /receipts: %d, want 404 (no module routes)", got)
	}
	deadline := time.Now().Add(30 * time.Second)
	for jobs("notifications.SendReceipt", "completed") != 1 || jobs("notifications.Tick", "completed") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the worker did not work the jobs: SendReceipt completed %d, Tick %d",
				jobs("notifications.SendReceipt", "completed"), jobs("notifications.Tick", ""))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// TestConfigErrorsInOneRecord: an unknown PROCESS is reported with the other
// configuration problems, in one record on stderr, and nothing starts.
func TestConfigErrorsInOneRecord(t *testing.T) {
	var stderr bytes.Buffer
	vars := map[string]string{"PROCESS": "both"}
	if code := mainWith(func(k string) string { return vars[k] }, nil, &stderr, &stderr); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
	out := stderr.String()
	if strings.Count(out, "\n") != 1 || !strings.Contains(out, "PROCESS") || !strings.Contains(out, "DATABASE_URL") {
		t.Errorf("stderr = %q, want one record naming PROCESS and DATABASE_URL", out)
	}
}
`)
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)
	cmd := exec.Command("go", "test", "-count=1", "-v", "-run", "TestProcessesWithJobs|TestConfigErrorsInOneRecord", "./internal/root/")
	cmd.Dir = p.root
	cmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: TestConfigErrorsInOneRecord") {
		t.Fatalf("TestConfigErrorsInOneRecord did not pass:\n%s", out)
	}
	if strings.Contains(string(out), "--- SKIP: TestProcessesWithJobs") {
		t.Skipf("no PostgreSQL: the processes were not run\n%s", out)
	}
	if !strings.Contains(string(out), "--- PASS: TestProcessesWithJobs") {
		t.Fatalf("TestProcessesWithJobs did not pass:\n%s", out)
	}
}

// TestEnvDuration: a setting's default duration is written as
// time.ParseDuration reads it, days included.
func TestEnvDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		24 * time.Hour: "24h", 36 * time.Hour: "36h", 90 * time.Minute: "1h30m", 15 * time.Minute: "15m",
		90 * time.Second: "1m30s", 30 * time.Second: "30s", 500 * time.Millisecond: "500ms", time.Hour + time.Second: "1h0m1s",
	} {
		got := envDuration(d)
		back, err := time.ParseDuration(got)
		if got != want || err != nil || back != d {
			t.Errorf("envDuration(%v) = %q (parses as %v, %v), want %q", d, got, back, err, want)
		}
	}
}

// TestModuleNamesOfPlatformPackages: a module may not take the name of a
// package of the platform or the kernel, or of a test helper of one, which
// generated files would import beside it.
func TestModuleNamesOfPlatformPackages(t *testing.T) {
	for _, n := range []string{"storage", "storagetest", "problem", "sse", "readiness", "delivery", "txmode", "ticket", "ticketerr", "openapi", "postgrestest"} {
		if err := checkModuleName(n); err == nil || !strings.Contains(err.Error(), "the platform or the kernel has") && !strings.Contains(err.Error(), "reserved") {
			t.Errorf("module name %q: %v, want it refused", n, err)
		}
	}
	for _, n := range []string{"files", "orders", "billing"} {
		if err := checkModuleName(n); err != nil {
			t.Errorf("module name %q refused: %v", n, err)
		}
	}
}

// TestJobLimitsAndSettings: <Job>MaxRunning gives a job a queue of its
// own, limited; a method of Settings sets a job's timeout or limit from
// the module's settings; a job may not have both forms of one.
func TestJobLimitsAndSettings(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.newModule("notes"))
	must(p.addJob("notes", "Write", "", false))
	must(p.addJob("notes", "Sweep", "", false))
	options := p.moduleFile("notes", "internal", "app", "options.go")
	write := func(src string) error {
		must(os.WriteFile(options, []byte(src), 0o644))
		return p.sync()
	}
	const methods = "\n// WriteTimeout outlasts the model call a Write makes.\nfunc (s Settings) WriteTimeout() time.Duration { return s.ModelTimeout + time.Minute }\n\n" +
		"// WriteMaxRunning is how many Writes call the model at once.\nfunc (s Settings) WriteMaxRunning() int { return s.Writers }\n"
	if err := write("package app\n\nimport \"time\"\n" + methods); err == nil || !strings.Contains(err.Error(), "takes an option from Settings, which the app does not declare") {
		t.Errorf("a job's option from Settings in a module without them: %v", err)
	}
	must(os.Remove(options))
	must(p.addSetting("notes", "ModelTimeout", "time.Duration", "30m", true))
	must(p.addSetting("notes", "Writers", "int", "3", true))
	must(write("package app\n\nimport \"time\"\n\n// SweepMaxRunning keeps sweeps one at a time.\nconst SweepMaxRunning = 1\n" + methods))
	gen, err := os.ReadFile(p.moduleFile("notes", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	for _, want := range []string{
		`Queue: "notes_sweep",`, `Queue: "notes_write",`,
		`jobqueue.Limit(queue, "notes_sweep", app.SweepMaxRunning)`,
		`jobqueue.Limit(queue, "notes_write", settings.WriteMaxRunning())`,
		`&writeWorker{svc: svc, timeout: settings.WriteTimeout()}`,
		"func Register(queue *jobqueue.Queue, svc *app.Service, settings app.Settings) {",
	} {
		if !strings.Contains(string(gen), want) {
			t.Errorf("jobs_gen.go lacks %q:\n%s", want, gen)
		}
	}
	must(p.addAdapter("notes", "worker"))
	asm, err := os.ReadFile(p.moduleFile("notes", "assembly", "assembly_gen.go"))
	must(err)
	if !strings.Contains(string(asm), "return m.worker.Run(postgres.Background(ctx))") {
		t.Errorf("the worker adapter does not run as background work:\n%s", asm)
	}
	if !strings.Contains(string(asm), "jobs.Register(queue, svc, res.Settings.app)") {
		t.Errorf("the assembly does not give the jobs the settings:\n%s", asm)
	}
	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	checkRules(t, p.root)

	for src, want := range map[string]string{
		"package app\n\nimport \"time\"\n\nconst WriteTimeout = time.Minute\n" + methods:       "WriteTimeout is a constant and a method of Settings",
		"package app\n\nimport \"time\"\n\nconst WriteMaxRunning = 2\n" + methods:              "WriteMaxRunning is a constant and a method of Settings",
		"package app\n\nimport \"time\"\n\nconst SweepMaxRunning = 0\n\nvar _ = time.Second\n": "SweepMaxRunning is 0",
	} {
		if err := write(src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("sync with\n%s\n= %v, want %q", src, err, want)
		}
	}
}

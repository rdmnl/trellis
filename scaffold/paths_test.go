package main

import (
	"bytes"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOddPaths: a project whose path holds what a glob pattern gives a
// meaning, and a link to nothing at its root, is read like any other.
func TestOddPaths(t *testing.T) {
	first := newProject(t)
	root := filepath.Join(t.TempDir(), "shop [v2] *")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Rename(first.root, root))
	must(os.Symlink("user@host.1234", filepath.Join(root, ".#README.md")))
	p, err := openProject(root)
	must(err)
	must(p.enable("postgres"))
	must(p.enable("auth"))
	must(p.enable("openapi"))
	must(p.enableTenancy("workspace"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "store"))
	must(p.addAdapter("orders", "httpapi"))
	must(p.addSetting("orders", "MaxItems", "int", "10", true))
	must(p.addJob("orders", "Sweep", "1h", false))
	if p, err = openProject(root); err != nil || p.tenant != "workspace" {
		t.Errorf("tenancy is not seen: %q, %v", p.tenant, err)
	}
	src, err := os.ReadFile(p.moduleFile("orders", "internal", "adapter", "jobs", "jobs_gen.go"))
	must(err)
	if !strings.Contains(string(src), "EnqueueSweep(") {
		t.Errorf("the job is not seen:\n%s", src)
	}
	goCmd(t, root, "build", "./...")
	checkRules(t, root)
}

// TestCRLFCheckout: generated files a checkout gave CRLF line ends are still
// scaffold's: sync writes them, and removes the ones it no longer generates.
func TestCRLFCheckout(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.enable("postgres"))
	must(p.enable("auth"))
	must(p.enableTenancy("workspace"))
	must(p.newModule("accounts"))
	must(p.setTenantRegistry("accounts"))
	must(p.newModule("orders"))
	must(p.addEvent("orders", "Paid"))
	before := snapshot(t, p.root)
	n := 0
	must(filepath.WalkDir(p.root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		src, err := os.ReadFile(name)
		if err != nil || !generatedSource(src) {
			return err
		}
		n++
		return os.WriteFile(name, bytes.ReplaceAll(src, []byte("\n"), []byte("\r\n")), 0o644)
	}))
	if n == 0 {
		t.Fatal("the project has no generated file")
	}
	p, err := openProject(p.root)
	must(err)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Errorf("a sync does not give the project back: %q", p.changes)
	}
	publisher := p.moduleFile("orders", "internal", "adapter", "publisher", "publisher_gen.go")
	src, err := os.ReadFile(publisher)
	must(err)
	must(os.WriteFile(publisher, bytes.ReplaceAll(src, []byte("\n"), []byte("\r\n")), 0o644))
	must(os.Remove(p.moduleFile("orders", "events.go")))
	must(p.sync())
	if exists(publisher) {
		t.Error("sync kept a generated file with CRLF that it no longer generates")
	}
}

// TestNamesOfGeneratedCode: a name that generated code uses for something
// else beside it is refused when it is given, not when the project is built.
func TestNamesOfGeneratedCode(t *testing.T) {
	for _, n := range []string{"append", "ctx", "deliver", "int64"} {
		if err := checkModuleName(n); err == nil {
			t.Errorf("a module may be named %s, which generated code cannot import", n)
		}
		if err := checkGatewayName(n); err != nil {
			t.Errorf("a gateway of that name builds: %v", err)
		}
	}
	for name, c := range map[string]struct {
		jobs []jobInfo
		want string
	}{
		"a delayed job and its At":     {[]jobInfo{{Name: "Sync", Delayed: true}, {Name: "SyncAt"}}, "EnqueueSyncAt"},
		"a per-tenant job and Each":    {[]jobInfo{{Name: "SyncEach"}, {Name: "Sync", PerTenant: true}}, "syncEachArgs"},
		"the module's list of tenants": {[]jobInfo{{Name: "Sync", PerTenant: true}, {Name: "TenantAdded"}}, "tenantAddedWorker"},
		"jobs of near names":           {[]jobInfo{{Name: "Sync"}, {Name: "SyncAt"}, {Name: "SyncEach"}, {Name: "TenantAdded"}}, ""},
	} {
		err := checkJobNames("orders", c.jobs, "workspace", "accounts")
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// TestStandinOfAParameterNamedS: a port's method may name a parameter or a
// result as the stand-in names itself.
func TestStandinOfAParameterNamedS(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ports.go"), []byte(`package app

import "context"

type Mailer interface {
	Send(ctx context.Context, s string, s1 int) error
	Read(s context.Context) (n int, err error)
	Next() (s string)
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stubs, err := portStubs(dir, "Mailer")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"func (s *Standin) Send(ctx context.Context, s2 string, s1 int) (_ error) {",
		"func (s *Standin) Read(s1 context.Context) (n int, err error) {\n\ts.logger.InfoContext(s1, ",
		"func (s *Standin) Next() (s1 string) {",
	} {
		if !strings.Contains(stubs, want) {
			t.Errorf("the stubs lack %q:\n%s", want, stubs)
		}
	}
}

// TestDeclaresAny: a module's own Tx, Once or Limits is seen whatever it is.
func TestDeclaresAny(t *testing.T) {
	for src, want := range map[string]bool{
		"type Limits struct{}": true, "type Tx = int": true, "const Limits = 3": true, "func Once() {}": true, "var a, Tx = 1, 2": true,
		"type limits struct{}\n\nfunc (limits) Once() {}": false,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\n"+src+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := declaresAny(dir, "Tx", "Once", "Limits"); err != nil || got != want {
			t.Errorf("%s: %t, %v, want %t", src, got, err, want)
		}
	}
}

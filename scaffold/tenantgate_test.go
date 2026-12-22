package main

import (
	"os"
	"strings"
	"testing"
)

// TestTenantGate: scaffold tenant-gate needs a registry and the API specs;
// it gives the registry's contract ReadOnly, a stub and a failing test, and
// the root asks it through the registry's assembly; when the registry moves,
// the new one answers it too.
func TestTenantGate(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	refused := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error saying %q", what, err, want)
		}
	}
	contains := func(name string, wants ...string) {
		t.Helper()
		src, err := os.ReadFile(name)
		must(err)
		for _, want := range wants {
			if !strings.Contains(string(src), want) {
				t.Errorf("%s lacks %q:\n%s", name, want, src)
			}
		}
	}
	refused("the gate without tenancy", p.enableTenantGate(), "enable tenancy")
	must(p.enable("postgres"))
	must(p.enable("auth"))
	must(p.enableTenancy("workspace"))
	must(p.newModule("docs"))
	must(p.addAdapter("docs", "store"))
	refused("the gate without a registry", p.enableTenantGate(), "scaffold tenants")
	must(p.setTenantRegistry("docs"))
	refused("the gate without the API specs", p.enableTenantGate(), "enable openapi")
	must(p.enable("openapi"))
	must(p.enableTenantGate())
	refused("the gate twice", p.enableTenantGate(), "on already")

	contains(p.moduleFile("docs", "docs.go"), "ReadOnly(ctx context.Context, id uuid.UUID) error")
	contains(p.moduleFile("docs", "internal", "app", "readonly.go"), "func (s *Service) ReadOnly(ctx context.Context, id uuid.UUID) error")
	contains(p.moduleFile("docs", "internal", "app", "readonly_test.go"), "t.Fatal(")
	contains(p.moduleFile("docs", "assembly", "assembly_gen.go"), "func (m *Module) ReadOnly(ctx context.Context, id uuid.UUID) error")
	contains(p.file("internal", "root", "modules_gen.go"), "built.readOnly = docsMod.ReadOnly")
	contains(p.file("internal", "root", "platform_gen.go"), "openapi.OpenWhenReadOnly(apispec.Specs())", "a.GateWrites(readOnly, open)")
	contains(p.file("api", "errors.yaml"), "  tenant_read_only:\n    status: 403\n")
	goCmd(t, p.root, "build", "./...")

	// Another registry answers the gate too.
	must(p.newModule("accounts"))
	must(p.addAdapter("accounts", "store"))
	must(p.setTenantRegistry("accounts"))
	contains(p.moduleFile("accounts", "accounts.go"), "ReadOnly(ctx context.Context, id uuid.UUID) error")
	contains(p.moduleFile("accounts", "internal", "app", "readonly.go"), "func (s *Service) ReadOnly(")
	contains(p.file("internal", "root", "modules_gen.go"), "built.readOnly = accountsMod.ReadOnly")
	goCmd(t, p.root, "build", "./...")
	checkRules(t, p.root)

	// The registry removed, a command says so, and making another the
	// registry keeps the gate on.
	must(p.newModule("members"))
	must(os.RemoveAll(p.moduleFile("accounts")))
	p, err := openProject(p.root) // as the next command does
	must(err)
	const gone = "accounts (internal/root/tenants_gen.go), does not exist: make another the registry"
	refused("sync without the registry's module", p.sync(), gone)
	refused("the gate without the registry's module", p.enableTenantGate(), gone)
	p.changes = nil
	must(p.setTenantRegistry("members"))
	contains(p.moduleFile("members", "members.go"), "ReadOnly(ctx context.Context, id uuid.UUID) error")
	contains(p.file("internal", "root", "modules_gen.go"), "built.readOnly = membersMod.ReadOnly")
	contains(p.file("internal", "root", "platform_gen.go"), "a.GateWrites(readOnly, open)")
	if c := strings.Join(p.changes, "\n"); strings.Contains(c, "accounts no longer lists") {
		t.Errorf("a removed module is said to have code left:\n%s", c)
	}
	goCmd(t, p.root, "build", "./...")
}

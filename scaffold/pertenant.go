package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Per-tenant jobs. With tenancy, nothing in the running service sees every
// tenant's rows, so work across every tenant runs once in each: a job
// declared with <Job>PerTenant = true (scaffold job --per-tenant) is queued
// for every tenant by a fan-out job, which lists them through the registry,
// the module whose contract's Service has Tenants (scaffold tenants). The
// registry is recorded in internal/root/tenants_gen.go.

var registryConst = regexp.MustCompile(`(?m)^const tenantRegistry = "([a-z][a-z0-9]*)"$`)

// tenantRegistry returns the module listing the tenants, or "" when none
// does yet.
func (p *project) tenantRegistry() (string, error) {
	src, err := os.ReadFile(p.file("internal", "root", "tenants_gen.go"))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	m := registryConst.FindSubmatch(src)
	if m == nil {
		return "", fmt.Errorf("internal/root/tenants_gen.go names no registry module: run scaffold tenants <module>")
	}
	return string(m[1]), nil
}

// setTenantRegistry makes module m the registry: its contract's Service
// gets Tenants, its app a stub of it and a test that fails until it is
// implemented.
func (p *project) setTenantRegistry(m string) error {
	tenant, err := p.tenancyName()
	if err != nil {
		return err
	}
	if tenant == "" {
		return fmt.Errorf("the registry lists the tenants of per-tenant jobs: enable tenancy first (scaffold enable tenancy <name>)")
	}
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	current, err := p.tenantRegistry()
	if err != nil {
		return err
	}
	if current == m {
		return fmt.Errorf("module %s already lists the %ss", m, tenant)
	}
	d := data{Imp: p.modPath, M: m, Tenant: tenant}
	if err := p.addTenantsMethod(p.moduleFile(m, m+".go"), d); err != nil {
		return err
	}
	// The tenant gate asks the registry: the new one answers it too.
	p.tenant, p.registry = tenant, current
	if gate, err := p.tenantGate(); err != nil {
		return err
	} else if gate {
		if err := p.addReadOnly(m); err != nil {
			return err
		}
	}
	if err := p.addTenantEvents(m, tenant); err != nil {
		return err
	}
	appDir := p.moduleFile(m, "internal", "app")
	has, err := hasServiceMethod(appDir, "Tenants")
	if err != nil {
		return err
	}
	if !has {
		if err := p.create(filepath.Join(appDir, "tenants.go"), "tenants", tmplTenantsStub, d); err != nil {
			return err
		}
		if err := p.create(filepath.Join(appDir, "tenants_test.go"), "tenants_test", tmplTenantsTest, d); err != nil {
			return err
		}
	}
	p.registry = m
	if err := p.sync(); err != nil {
		return err
	}
	if current != "" && p.isModule(current) {
		p.changes = append(p.changes, fmt.Sprintf("note: module %s no longer lists the %ss; its Tenants (in its contract and app) is its own code now: remove it if nothing else uses it", current, tenant))
	}
	return nil
}

// addTenantEvents declares, in module m's events.go, the events the
// registry publishes, unless it does.
func (p *project) addTenantEvents(m, tenant string) error {
	events, err := p.events(m)
	if err != nil {
		return err
	}
	name := p.moduleFile(m, "events.go")
	for _, ev := range tenantEvents(tenant) {
		if slices.Contains(events, ev) {
			continue
		}
		if !exists(name) {
			if err := p.create(name, "events", tmplEventsFile, data{Imp: p.modPath, M: m}); err != nil {
				return err
			}
		}
		d := data{Imp: p.modPath, M: m, Ev: ev, Tenant: tenant, G: strings.TrimPrefix(ev, exported(tenant)), Job: announceJob(tenant)}
		if err := p.appendTo(name, "tenant_event", tmplTenantEvent, d); err != nil {
			return err
		}
		if err := p.ensureImport(name, "uuid"); err != nil {
			return err
		}
	}
	return nil
}

// addTenantsMethod adds Tenants to the Service interface of the contract
// file name, unless it has it.
func (p *project) addTenantsMethod(name string, d data) error {
	return p.addServiceMethod(name, "Tenants", "tenants_method", tmplTenantsMethod, d)
}

// serviceInterface parses the contract file name and returns its Service
// interface.
func serviceInterface(name string) (*token.FileSet, []byte, *ast.InterfaceType, error) {
	src, err := os.ReadFile(name)
	if err != nil {
		return nil, nil, nil, err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, nil, err
	}
	var iface *ast.InterfaceType
	ast.Inspect(f, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok && ts.Name.Name == "Service" {
			iface, _ = ts.Type.(*ast.InterfaceType)
			return false
		}
		return iface == nil
	})
	if iface == nil {
		return nil, nil, nil, fmt.Errorf("%s declares no Service interface", name)
	}
	return fset, src, iface, nil
}

// serviceHas reports whether the Service interface of the contract file
// name has the method.
func serviceHas(name, method string) (bool, error) {
	_, _, iface, err := serviceInterface(name)
	if err != nil {
		return false, err
	}
	for _, field := range iface.Methods.List {
		for _, n := range field.Names {
			if n.Name == method {
				return true, nil
			}
		}
	}
	return false, nil
}

// addServiceMethod adds the method tmpl renders to the Service interface
// of the contract file name, unless it has one of that name.
func (p *project) addServiceMethod(name, methodName, tmplName, tmpl string, d data) error {
	if has, err := serviceHas(name, methodName); err != nil || has {
		return err
	}
	fset, src, iface, err := serviceInterface(name)
	if err != nil {
		return err
	}
	method, err := render(tmplName, tmpl, d)
	if err != nil {
		return err
	}
	at := fset.Position(iface.Methods.Closing).Offset
	var b bytes.Buffer
	b.Write(src[:at])
	if !bytes.HasSuffix(src[:at], []byte("\n")) {
		b.WriteString("\n")
	}
	b.Write(method)
	b.Write(src[at:])
	if err := p.writeFile(name, b.Bytes()); err != nil {
		return err
	}
	for _, imp := range []string{"context", "uuid"} {
		if err := p.ensureImport(name, imp); err != nil {
			return err
		}
	}
	p.note("updated", name)
	return nil
}

// hasServiceMethod reports whether a hand-written file of an app directory
// declares the method name on Service.
func hasServiceMethod(dir, name string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || strings.HasSuffix(file, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv != nil && receiverIs(fd.Recv, "Service") && fd.Name.Name == name {
				return true, nil
			}
		}
	}
	return false, nil
}

const tmplTenantsMethod = `
	// Tenants lists the {{.Tenant}}s work runs for, in ID order: those after
	// after (the zero ID: from the first), at most limit. Every module's
	// per-tenant jobs run once for each (scaffold tenants made this module
	// the registry). It decides which: leave out a suspended or deleted
	// {{.Tenant}} whose work should stop (it does within minutes, and starts
	// again once the {{.Tenant}} is listed again).
	Tenants(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error)
`

const tmplTenantsStub = `package app

import (
	"context"
	"uuid"
)

// Tenants lists the {{.Tenant}}s work runs for (see the contract). Keep them
// in a table of the store that GlobalTables declares: it belongs to no
// {{.Tenant}}, and its ID column is not {{.Tenant}}_id, so it is read with no
// {{.Tenant}} set. Until it lists them, per-tenant jobs run for none, and
// tenants_test.go fails.
//
// Where the module adds a {{.Tenant}}, it publishes {{exported .Tenant}}Added; where it
// removes one, for good, {{exported .Tenant}}Removed: the other modules with
// per-tenant jobs keep their lists of {{.Tenant}}s from them.
func (s *Service) Tenants(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	return nil, nil
}
`

const tmplTenantsTest = `package app

import "testing"

// TestTenants fails until Tenants lists the {{.Tenant}}s: replace it with a
// test that creates {{.Tenant}}s and pages through them in ID order (after,
// limit), leaving out those work should not run for.
func TestTenants(t *testing.T) {
	t.Fatal("Tenants (tenants.go) is the stub scaffold tenants wrote: per-tenant jobs run for no {{.Tenant}} until it lists them")
}
`

const tmplRootTenantsGen = `package root

// tenantRegistry is the module listing the {{.Tenant}}s that per-tenant jobs
// run for (scaffold tenants <module> makes another the registry): every
// module with per-tenant jobs gets its contract in Deps, and gives its
// Tenants to the jobs' fan-out.
const tenantRegistry = "{{.Registry}}"
`

// tenantEvents are the events the registry publishes: a tenant added, and
// a tenant removed, for good.
func tenantEvents(tenant string) []string {
	return []string{exported(tenant) + "Added", exported(tenant) + "Removed"}
}

// announceJob is the registry's job announcing every tenant again.
func announceJob(tenant string) string {
	if tenant == "" {
		return ""
	}
	return "Announce" + exported(tenant) + "s"
}

const tmplTenantEvent = `// {{.Ev}} is published by the registry when a {{.Tenant}} {{if eq .G "Added"}}is added: modules
// with per-tenant jobs run them for it from then on. It is published again,
// daily, for every {{.Tenant}} Tenants lists ({{.Job}}).{{else}}is removed, for
// good: modules with per-tenant jobs never run them for it again, even when
// it is announced after. A {{.Tenant}} ID is never reused.{{end}}
type {{.Ev}} struct {
	ID uuid.UUID
}
`

// tmplAnnounceGen is the registry's re-announce job, in its app: generated,
// since it only pages Tenants and publishes.
const tmplAnnounceGen = `package app

import (
	"context"
	"time"
	"uuid"

	"{{.Imp}}/internal/modules/{{.M}}"
)

// {{.Announce}} publishes {{exported .Tenant}}Added for every {{.Tenant}} Tenants lists, every
// {{.Announce}}Every: a module that keeps something for each {{.Tenant}} learns
// those it missed. One run announces a page, the {{.Tenant}}s after After, and
// queues the next, so it ends however many there are.
type {{.Announce}} struct {
	After uuid.UUID
}

// {{.Announce}}Every is how often {{.Announce}} runs.
const {{.Announce}}Every = 24 * time.Hour

// announcePage is how many {{.Tenant}}s a run of {{.Announce}} announces.
const announcePage = 500

// Run{{.Announce}} does the {{.Announce}} job. A page's events and the next page's
// job commit together, so a run tried again announces none twice.
func (s *Service) Run{{.Announce}}(ctx context.Context, j {{.Announce}}) error {
	ids, err := s.Tenants(ctx, j.After, announcePage)
	if err != nil || len(ids) == 0 {
		return err
	}
	return s.ports.Tx.Do(ctx, func(ctx context.Context) error {
		for _, id := range ids {
			if err := s.ports.Events.Publish{{exported .Tenant}}Added(ctx, {{.M}}.{{exported .Tenant}}Added{ID: id}); err != nil {
				return err
			}
		}
		if len(ids) < announcePage {
			return nil
		}
		return s.ports.Jobs.Enqueue{{.Announce}}(ctx, {{.Announce}}{After: ids[len(ids)-1]})
	})
}
`

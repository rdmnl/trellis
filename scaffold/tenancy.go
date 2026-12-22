package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The tenancy capability: each request, job and event works for one
// tenant, and the database shows it only that tenant's rows. Every table of
// a module has a <name>_id column, under a row-level security policy that
// cmd/migrate applies, or is declared global, with why, in its store's
// GlobalTables. Enabling it creates internal/kernel/<name>, <name> being the
// service's word for a tenant (workspace, org); its tenancy_gen.go is what
// says it is enabled, and as what.

// tenancyName returns the service's word for a tenant, or "" without
// tenancy.
func (p *project) tenancyName() (string, error) {
	packages, err := filesIn(p.file("internal", "kernel"), "*")
	if err != nil {
		return "", err
	}
	var files []string
	for _, dir := range packages {
		if name := filepath.Join(dir, "tenancy_gen.go"); exists(name) {
			files = append(files, name)
		}
	}
	switch len(files) {
	case 0:
		return "", nil
	case 1:
		return filepath.Base(filepath.Dir(files[0])), nil
	}
	return "", fmt.Errorf("two kernel packages say they hold the tenant (%s): keep one", strings.Join(files, ", "))
}

var tenantName = regexp.MustCompile(`^[a-z][a-z0-9]{0,29}$`)

// checkTenantName checks the word a service gives its tenants: a Go
// package name, an SQL identifier's start, not a name the structure or a
// module uses.
func (p *project) checkTenantName(n string) error {
	switch {
	case !tenantName.MatchString(n):
		return fmt.Errorf("tenant name %q: one lower-case word, letters and digits, of at most 30 (workspace, org, tenant)", n)
	case reserved[n]:
		return fmt.Errorf("tenant name %q is reserved by the structure; use the business's word for a tenant (workspace, org, tenant)", n)
	case p.isModule(n):
		return fmt.Errorf("tenant name %q is a module's: the kernel package internal/kernel/%s would share its name; "+
			"name the module after what it does with them (%ss), or the tenant otherwise", n, n, n)
	case exists(p.file("internal", "kernel", n)):
		return fmt.Errorf("internal/kernel/%s already exists", n)
	}
	used, err := overlayNames()
	if err != nil {
		return err
	}
	if used[n] {
		return fmt.Errorf("tenant name %q is a name the platform's code gives a variable, which would hide the kernel package %s there; use another word of the business's (workspace, org, tenant)", n, n)
	}
	return nil
}

// overlayNames are the lower-case names the overlay's files that use the
// kernel package tenant declare, at any level: a tenant's word that is one
// would name a package and a variable in one scope.
func overlayNames() (map[string]bool, error) {
	names := map[string]bool{}
	add := func(ids ...*ast.Ident) {
		for _, id := range ids {
			names[id.Name] = true
		}
	}
	err := fs.WalkDir(overlay, "overlay/base", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		src, err := overlay.ReadFile(path)
		if err != nil || !tenantImport.Match(src) {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		add(topLevel(f)...)
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if p = p[strings.LastIndex(p, "/")+1:]; p != "tenant" {
				names[p] = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.DEFINE {
					for _, l := range n.Lhs {
						if id, ok := l.(*ast.Ident); ok {
							add(id)
						}
					}
				}
			case *ast.RangeStmt:
				for _, e := range []ast.Expr{n.Key, n.Value} {
					if id, ok := e.(*ast.Ident); ok {
						add(id)
					}
				}
			case *ast.ValueSpec:
				add(n.Names...)
			case *ast.FuncType:
				for _, l := range []*ast.FieldList{n.Params, n.Results} {
					if l != nil {
						for _, field := range l.List {
							add(field.Names...)
						}
					}
				}
			case *ast.FuncDecl:
				if n.Recv != nil {
					for _, field := range n.Recv.List {
						add(field.Names...)
					}
				}
			}
			return true
		})
		return nil
	})
	delete(names, "tenant") // the overlay's own word for it: its code compiles with that
	return names, err
}

// enableTenancy turns the tenancy capability on, calling a tenant name.
func (p *project) enableTenancy(name string) error {
	current, err := p.tenancyName()
	if err != nil {
		return err
	}
	switch {
	case current != "":
		return fmt.Errorf("tenancy is already enabled, as %s", current)
	case !p.postgres():
		return fmt.Errorf("tenancy keeps tenants apart in PostgreSQL: enable postgres first")
	case !p.auth():
		return fmt.Errorf("tenancy takes a request's tenant from its token: enable auth first")
	}
	if err := p.checkTenantName(name); err != nil {
		return err
	}
	p.tenant = name
	if err := p.writeOverlay("tenancy"); err != nil {
		return err
	}
	return p.sync()
}

// declaresFunc reports whether the package in dir declares function fn, in
// a hand-written file.
func declaresFunc(dir, fn string) (bool, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return false, err
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.Name == fn {
					return true, nil
				}
			case *ast.GenDecl: // a variable holding one is called alike
				for _, spec := range d.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok && slices.ContainsFunc(v.Names, func(n *ast.Ident) bool { return n.Name == fn }) {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// syncTenancy writes the tenancy capability's files: the kernel package,
// and, in each store and objects adapter that has none, its declaration of
// what belongs to no tenant, for the developer to fill in.
func (p *project) syncTenancy(storeMods, objMods []string) error {
	if err := p.writeOverlay("tenancy"); err != nil {
		return err
	}
	d := data{Imp: p.modPath, Tenant: p.tenant}
	if err := p.generate(p.file("internal", "kernel", p.tenant, "name_gen.go"), "tenant_name", tmplTenantName, d); err != nil {
		return err
	}
	for _, m := range storeMods {
		d.M = m
		if err := p.ensureGlobal(p.storeDir(m), "GlobalTables", "tables", "global_tables", tmplGlobalTables, d); err != nil {
			return err
		}
	}
	for _, m := range objMods {
		d.M = m
		if err := p.ensureGlobal(p.moduleFile(m, "internal", "adapter", "objects"), "Global", "objects", "objects_global", tmplObjectsGlobal, d); err != nil {
			return err
		}
	}
	return nil
}

// ensureGlobal writes global.go in the adapter in dir, with the function fn
// naming the adapter's things (tables, objects) of no tenant, unless the
// adapter declares fn already.
func (p *project) ensureGlobal(dir, fn, things, tmplName, tmpl string, d data) error {
	ok, err := declaresFunc(dir, fn)
	if err != nil || ok {
		return err
	}
	name := filepath.Join(dir, "global.go")
	if exists(name) {
		return fmt.Errorf("module %s: its %s adapter declares no %s, which tenancy needs: "+
			"declare func %s() map[string]string (its %s of no %s, with why)", d.M, filepath.Base(dir), fn, fn, things, p.tenant)
	}
	return p.create(name, tmplName, tmpl, d)
}

// tenancyVars are the variables the tenancy capability reads. They are
// reserved whether it is enabled or not.
func tenancyVars(name string) []settingInfo {
	return []settingInfo{
		{Var: "AUTH_TENANT_CLAIM", Type: "string", Default: name + "_id", HasDefault: true,
			Doc: "The claim naming the " + name + " a token is for, a UUID; a token without it is for none."},
	}
}

// tenancyRestricted are the Restricted entries (rule 23) of the tenancy
// capability: setting a context's tenant, or its origin, and working
// across every tenant are fenced; the platform does the first two, and
// <name>test lets tests set a tenant. The registry, when a module is one
// (scaffold tenants), enters the tenants it lists.
func tenancyRestricted(name, registry string) []restrictedEntry {
	kernel := "internal/kernel/" + name
	tests := []string{kernel + "/" + name + "test"}
	entries := []restrictedEntry{
		{kernel + ".With", nil, nil, "setting the " + name + " is choosing whose rows a query sees: only the platform does it, and the code an entry allows"},
		{kernel + ".With", []string{"internal/platform/auth.withTenant"}, nil, "the auth middleware sets the " + name + " of a token it verified"},
		{kernel + ".With", []string{"internal/platform/postgres.restore"}, nil, "an event is delivered in the " + name + " it was published in"},
		{kernel + ".With", []string{"internal/platform/jobqueue.restore"}, nil, "a job runs in the " + name + " it was queued in"},
		{kernel + ".With", []string{"internal/platform/ticket.(*Tickets).Open"}, nil, "a ticket brings work back to the " + name + " it was sealed in, by the service, with its key"},
		{kernel + ".With", nil, tests, name + "test.With sets a " + name + " for tests"},
		{"internal/kernel/caller.WithOrigin", []string{"internal/platform/postgres.restore"}, nil, "an event is delivered started by who published it"},
		{"internal/kernel/caller.WithOrigin", []string{"internal/platform/jobqueue.restore"}, nil, "a job runs started by who queued it"},
	}
	if registry != "" {
		entries = append(entries, restrictedEntry{kernel + ".With", []string{"internal/modules/" + registry + "/internal/app"}, nil,
			"the registry (scaffold tenants) enters the " + name + "s it lists: much of its work names its " + name + " rather than arriving in it (creating one, a sign-up, an invitation, a deleted account's memberships)"})
	}
	return entries
}

var (
	sqlSetsSetting = regexp.MustCompile(`(?i)(\bset_config\s*\(|\b(set|reset)\s+(local\s+|session\s+)?"?app\.)`)
	sqlPolicy      = regexp.MustCompile(`(?i)\b(row\s+level\s+security|(create|alter|drop)\s+policy|bypassrls)\b`)
)

// checkTenancySQL refuses, in a module's SQL, what would let it leave its
// tenant: setting the platform's app.* settings, and row-level security of
// its own.
func checkTenancySQL(rel string, code []byte) error {
	if loc := sqlSetsSetting.FindIndex(code); loc != nil {
		return fmt.Errorf("%s: %q: the app.* settings say which tenant a connection works for; only the platform sets them",
			rel, code[loc[0]:loc[1]])
	}
	if loc := sqlPolicy.FindIndex(code); loc != nil {
		return fmt.Errorf("%s: %q: cmd/migrate gives every table with the tenant column the platform's policy, and keeps it; a module's SQL adds none",
			rel, code[loc[0]:loc[1]])
	}
	return nil
}

const tmplTenantName = `package {{.Tenant}}

// Name is the service's word for a tenant: its rows carry a Name_id column,
// and its connections the app.Name_id setting.
const Name = "{{.Tenant}}"
`

const tmplGlobalTables = `package store

// GlobalTables are the {{.M}} module's tables that belong to no {{.Tenant}},
// each with why it does (a registry of {{.Tenant}}s, a catalogue every
// {{.Tenant}} shares). cmd/migrate leaves them alone. A table whose rows each
// name a {{.Tenant}} but that is read across {{.Tenant}}s (memberships, listed by
// user) is declared in a CrossTenantTables function of the store instead
// (go tool scaffold docs tenancy). Every other table of the module has
// a {{.Tenant}}_id uuid NOT NULL column, and the database shows a query only
// the rows of its context's {{.Tenant}}: cmd/migrate stops at a table that
// has neither. Queries on a global table filter by what they are given (the
// caller's subject), never by a {{.Tenant}}.
func GlobalTables() map[string]string {
	return map[string]string{}
}
`

const tmplPostgresStoreTestTenancy = `package store

import (
	"testing"
	"uuid"

	"{{.Imp}}/internal/kernel/{{.Tenant}}/{{.Tenant}}test"
	"{{.Imp}}/internal/platform/postgres/postgrestest"
)

// TestMigrations applies the module's migrations to a new database. Test
// each Store method the same way, on New(postgrestest.New(t, "{{.M}}", Migrations(), postgrestest.Global(GlobalTables()))),
// in a {{.Tenant}}: a query whose context names no {{.Tenant}} sees no rows.
func TestMigrations(t *testing.T) {
	db := postgrestest.New(t, "{{.M}}", Migrations(), postgrestest.Global(GlobalTables()))
	ctx := {{.Tenant}}test.With(t.Context(), uuid.NewV7())
	if err := db.Ping(ctx); err != nil {
		t.Fatal(err)
	}
}
`

// callsIn reports whether the code of the package in dir, not its tests,
// refers to pkg.name (a package's name as imported, unrenamed).
func callsIn(dir, pkg, name string) (bool, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return false, err
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
					found = true
				}
			}
			return !found
		})
		if found {
			return true, nil
		}
	}
	return false, nil
}

// addTickets lets module m seal tickets: its app gets tickets.go, where
// it lists their purposes, and sync gives its Service the Tickets port.
func (p *project) addTickets(m string) error {
	if p.tenant == "" {
		return fmt.Errorf("a ticket brings work back to the tenant it was sealed in: enable tenancy first (scaffold enable tenancy <name>)")
	}
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	file := p.moduleFile(m, "internal", "app", "tickets.go")
	if exists(file) {
		return fmt.Errorf("module %s already seals tickets (internal/app/tickets.go)", m)
	}
	if err := p.create(file, "tickets", tmplTickets, data{Imp: p.modPath, M: m, Tenant: p.tenant}); err != nil {
		return err
	}
	return p.sync()
}

const tmplTickets = `package app

// The {{.M}} module's ticket purposes: what each ticket it seals is for. A
// ticket opens only for the purpose it was sealed for, in this module:
// s.ports.Tickets.Seal(ctx, ticketDownload, []byte(key), 15*time.Minute)
// in a {{.Tenant}}; s.ports.Tickets.Open(ctx, ticketDownload, t) where the
// work comes back, in no {{.Tenant}} or another, returns ctx in the ticket's
// (go tool scaffold docs tickets).
const (
	// ticketDownload = "download"
)
`

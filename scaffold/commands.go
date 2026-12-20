package main

import (
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// initRepo makes the directory a project: it names its Go module
// and its binary (cmd/<service>), writes the code every project shares, and
// generates the wiring.
func (p *project) initRepo(modPath, service string) error {
	if err := module.CheckPath(modPath); err != nil {
		return fmt.Errorf("module path %q: give a Go module path such as github.com/acme/shop (%w)", modPath, err)
	}
	if !serviceName.MatchString(service) {
		return fmt.Errorf("service name %q: use lower-case letters, digits and -", service)
	}
	if service == "migrate" {
		return fmt.Errorf("service name migrate: cmd/migrate is the binary that migrates the database (enable postgres); name the service after what it is")
	}
	if exists(p.file("internal", "root")) || exists(p.file("cmd")) {
		return fmt.Errorf("the repository is initialized already")
	}
	gomod := p.file("go.mod")
	src, err := os.ReadFile(gomod)
	if err != nil {
		return err
	}
	f, err := modfile.Parse(gomod, src, nil)
	if err != nil {
		return err
	}
	if err := f.AddModuleStmt(modPath); err != nil {
		return err
	}
	out, err := f.Format()
	if err != nil {
		return err
	}
	if err := os.WriteFile(gomod, out, 0o644); err != nil {
		return err
	}
	p.note("updated", gomod)
	p.modPath = modPath
	if err := p.create(p.file("cmd", service, "main.go"), "main", tmplMain, data{Imp: modPath, Service: service}); err != nil {
		return err
	}
	if err := p.sync(); err != nil {
		return err
	}
	return p.goCmd("mod", "tidy")
}

// newModule adds a module: its contract, domain, app and ports, then its
// generated assembly.
func (p *project) newModule(m string) error {
	if err := checkModuleName(m); err != nil {
		return err
	}
	if tenant, err := p.tenancyName(); err != nil {
		return err
	} else if m == tenant {
		return fmt.Errorf("module name %q is the service's word for a tenant, the kernel package internal/kernel/%s: "+
			"name the module after what it does with them (%ss)", m, m, m)
	}
	if exists(p.moduleFile(m)) {
		return fmt.Errorf("module %s already exists", m)
	}
	d := data{Imp: p.modPath, M: m}
	steps := []struct{ name, tmpl, text string }{
		{p.moduleFile(m, m+".go"), "contract", tmplContract},
		{p.moduleFile(m, "internal", "domain", "domain.go"), "domain", tmplDomain},
		{p.moduleFile(m, "internal", "app", "service.go"), "service", tmplService},
		{p.moduleFile(m, "internal", "app", "ports.go"), "ports", tmplPorts},
	}
	for _, s := range steps {
		if err := p.create(s.name, s.tmpl, s.text, d); err != nil {
			return err
		}
	}
	return p.sync()
}

// addAdapter adds an httpapi, store or worker adapter to module m.
func (p *project) addAdapter(m, kind string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	d := data{Imp: p.modPath, M: m}
	dir := p.moduleFile(m, "internal", "adapter", kind)
	if exists(dir) {
		return fmt.Errorf("module %s already has a %s adapter", m, kind)
	}
	switch kind {
	case "httpapi":
		d.Auth = p.auth()
		if err := p.create(filepath.Join(dir, "httpapi.go"), "httpapi", tmplHTTPAPI, d); err != nil {
			return err
		}
	case "store":
		// A Store port left from an adapter removed by hand is kept: the new
		// adapter implements it.
		at, err := declaredIn(p.moduleFile(m, "internal", "app"), "Store")
		if err != nil {
			return err
		}
		if at == "" {
			if err := p.appendTo(p.moduleFile(m, "internal", "app", "ports.go"), "storeport", tmplStorePort, d); err != nil {
				return err
			}
		}
		if p.postgres() {
			if err := p.addPostgresStore(m); err != nil {
				return err
			}
		} else if err := p.create(filepath.Join(dir, "store.go"), "store", tmplStore, d); err != nil {
			return err
		}
	case "worker":
		if err := p.create(filepath.Join(dir, "worker.go"), "worker", tmplWorker, d); err != nil {
			return err
		}
	case "cli":
		if err := p.create(filepath.Join(dir, "cli.go"), "cli", tmplCLI, d); err != nil {
			return err
		}
	case "objects":
		tenant, err := p.tenancyName()
		if err != nil {
			return err
		}
		p.tenant = tenant
		if err := p.addObjects(m); err != nil {
			return err
		}
	default:
		return fmt.Errorf("adapter kind %q: use httpapi, store, objects, worker or cli (dep, event and subscribe add the others)", kind)
	}
	return p.sync()
}

// addDep lets module from call module to: a port in from's app, a <to>client
// adapter implementing it, and a Deps field the root fills in.
func (p *project) addDep(from, to string) error {
	for _, m := range []string{from, to} {
		if !p.isModule(m) {
			return fmt.Errorf("no module %s", m)
		}
	}
	if from == to {
		return fmt.Errorf("a module does not depend on itself")
	}
	dir := p.moduleFile(from, "internal", "adapter", to+"client")
	if exists(dir) {
		return fmt.Errorf("module %s already depends on %s", from, to)
	}
	if exists(p.moduleFile(from, "internal", "adapter", "gateway", to)) {
		return fmt.Errorf("module %s has a gateway named %s, whose port %s a dependency on module %s would take too: rename the gateway",
			from, to, exported(to), to)
	}
	g, err := p.graph()
	if err != nil {
		return err
	}
	if path := g.path(to, from); path != nil {
		return fmt.Errorf("%s → %s would make a cycle (%s → %s); modules do not depend on each other in a cycle: "+
			"have %s publish an event %s subscribes to instead (scaffold event, scaffold subscribe)",
			from, to, from, strings.Join(path, " → "), to, from)
	}
	d := data{Imp: p.modPath, M: from, To: to}
	if err := p.appendTo(p.moduleFile(from, "internal", "app", "ports.go"), "depport", tmplDepPort, d); err != nil {
		return err
	}
	if err := p.create(filepath.Join(dir, to+"client.go"), "client", tmplClient, d); err != nil {
		return err
	}
	return p.sync()
}

// addEvent declares an event of module m in its contract's events.go.
func (p *project) addEvent(m, ev string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	if err := checkEventName(ev); err != nil {
		return err
	}
	events, err := p.events(m)
	if err != nil {
		return err
	}
	if slices.Contains(events, ev) {
		return fmt.Errorf("module %s already declares event %s", m, ev)
	}
	if taken, err := declaredIn(p.moduleFile(m), ev); err != nil {
		return err
	} else if taken != "" {
		return fmt.Errorf("event name %q: module %s's contract declares it already (%s)", ev, m, taken)
	}
	d := data{Imp: p.modPath, M: m, Ev: ev}
	name := p.moduleFile(m, "events.go")
	if !exists(name) {
		if err := p.create(name, "events", tmplEventsFile, d); err != nil {
			return err
		}
	}
	if err := p.appendTo(name, "event", tmplEvent, d); err != nil {
		return err
	}
	return p.sync()
}

// addSubscription lets module m react to event ev of module from: a handler
// in m's app and a subscriber in m's <from>events adapter.
func (p *project) addSubscription(m, from, ev string) error {
	for _, x := range []string{m, from} {
		if !p.isModule(x) {
			return fmt.Errorf("no module %s", x)
		}
	}
	if m == from {
		return fmt.Errorf("a module does not subscribe to its own events; call its app directly")
	}
	events, err := p.events(from)
	if err != nil {
		return err
	}
	if !slices.Contains(events, ev) {
		return fmt.Errorf("module %s declares no event %s (scaffold event %s %s first)", from, ev, from, ev)
	}
	d := data{Imp: p.modPath, M: m, From: from, Ev: ev}
	file := p.moduleFile(m, "internal", "adapter", from+"events", strings.ToLower(ev)+".go")
	if exists(file) {
		return fmt.Errorf("module %s already subscribes to %s.%s", m, from, ev)
	}
	handlers := p.moduleFile(m, "internal", "app", "handlers.go")
	if !exists(handlers) {
		if err := p.create(handlers, "handlers", tmplHandlersFile, d); err != nil {
			return err
		}
	}
	if err := p.appendTo(handlers, "handler", tmplHandler, d); err != nil {
		return err
	}
	if err := p.create(file, "subscriber", tmplSubscriber, d); err != nil {
		return err
	}
	return p.sync()
}

// addJob declares a background job of module m: its input type and its Run
// method in the app's jobs.go. With every, a duration such as 1h, the job
// also runs on that schedule. With perTenant, it runs once for every tenant
// the registry lists.
func (p *project) addJob(m, name, every string, perTenant bool) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	if !p.postgres() {
		return fmt.Errorf("jobs run on River, in PostgreSQL: enable postgres first")
	}
	tenant, err := p.tenancyName()
	if err != nil {
		return err
	}
	if perTenant {
		if tenant == "" {
			return fmt.Errorf("a per-tenant job runs once for every tenant: enable tenancy first (scaffold enable tenancy <name>)")
		}
		registry, err := p.tenantRegistry()
		if err != nil {
			return err
		}
		if registry == "" {
			return fmt.Errorf("a per-tenant job runs once for every %s the registry lists: make a module the registry first (scaffold tenants <module>)", tenant)
		}
	}
	if err := checkJobName(name); err != nil {
		return err
	}
	appDir := p.moduleFile(m, "internal", "app")
	jobs, err := p.jobsOf(appDir)
	if err != nil {
		return err
	}
	for _, j := range jobs {
		if j.Name == name {
			return fmt.Errorf("module %s already has a job %s", m, name)
		}
	}
	if taken, err := declaredIn(appDir, name, "Run"+name); err != nil {
		return err
	} else if taken != "" {
		return fmt.Errorf("job name %q: module %s's app declares it already (%s); name the job after what it does", name, m, taken)
	}
	var expr string
	if every != "" {
		d, err := time.ParseDuration(every)
		if err != nil || d < time.Second {
			return fmt.Errorf("interval %q: give a duration of at least 1s, such as 30s, 15m or 24h", every)
		}
		expr = goDuration(d)
	}
	file := filepath.Join(appDir, "jobs.go")
	if !exists(file) {
		if err := p.create(file, "jobs", tmplJobsFile, data{M: m}); err != nil {
			return err
		}
	}
	if err := p.appendTo(file, "job", tmplJob, data{M: m, Job: name, Every: expr, PerTenant: perTenant, Tenant: tenant}); err != nil {
		return err
	}
	if expr != "" {
		if err := ensureImport(file, "time"); err != nil {
			return err
		}
	}
	return p.sync()
}

// goDuration writes d as a Go expression: 24 * time.Hour.
func goDuration(d time.Duration) string {
	for _, u := range []struct {
		d    time.Duration
		name string
	}{{time.Hour, "Hour"}, {time.Minute, "Minute"}, {time.Second, "Second"}} {
		if d%u.d == 0 {
			return fmt.Sprintf("%d * time.%s", d/u.d, u.name)
		}
	}
	return fmt.Sprintf("%d * time.Millisecond", d/time.Millisecond)
}

// ensureImport adds an import of path to a Go file that lacks it.
func ensureImport(name, path string) error {
	src, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, parser.ImportsOnly)
	if err != nil {
		return err
	}
	for _, imp := range f.Imports {
		if imp.Path.Value == strconv.Quote(path) {
			return nil
		}
	}
	var out []byte
	switch n := len(f.Decls); {
	case n == 0:
		at := fset.Position(f.Name.End()).Offset
		out = append(append(append([]byte(nil), src[:at]...), "\n\nimport "+strconv.Quote(path)+"\n"...), src[at:]...)
	case f.Decls[n-1].(*ast.GenDecl).Lparen.IsValid():
		at := fset.Position(f.Decls[n-1].(*ast.GenDecl).Rparen).Offset
		out = append(append(append([]byte(nil), src[:at]...), "\t"+strconv.Quote(path)+"\n"...), src[at:]...)
	default: // import "x": make it a block
		d := f.Decls[n-1].(*ast.GenDecl)
		from, to := fset.Position(d.Pos()).Offset, fset.Position(d.End()).Offset
		spec := string(src[fset.Position(d.Specs[0].Pos()).Offset:to])
		out = append([]byte(nil), src[:from]...)
		out = append(out, "import (\n\t"+spec+"\n\t"+strconv.Quote(path)+"\n)"...)
		out = append(out, src[to:]...)
	}
	formatted, err := format.Source(out)
	if err != nil {
		return err
	}
	return os.WriteFile(name, formatted, 0o644)
}

// addGateway gives module m a gateway to a service outside this one: a port
// named after it in the app, and its adapter in adapter/gateway/<name>,
// configured by the module's settings.
func (p *project) addGateway(m, name string) error {
	if !p.isModule(m) {
		return fmt.Errorf("no module %s", m)
	}
	port := exported(name)
	if lower := strings.ToLower(name); lower != name {
		if !token.IsIdentifier(name) || !ast.IsExported(name) {
			return fmt.Errorf("gateway name %q: write its port's name as Go does (OpenAI), or in lower case", name)
		}
		if appTypes[name] {
			return fmt.Errorf("gateway name %q: its port would be the name of a type the app has, or gets with a capability; name the gateway after what it does for the module", name)
		}
		name = lower
	}
	if err := checkGatewayName(name); err != nil {
		return err
	}
	if exists(p.moduleFile(m, "internal", "adapter", "gateway", name)) {
		return fmt.Errorf("module %s already has a gateway %s", m, name)
	}
	if exists(p.moduleFile(m, "internal", "adapter", name+"client")) {
		return fmt.Errorf("module %s depends on a module %s, whose port %s the gateway would take too: name the gateway after what it does", m, name, port)
	}
	appDir := p.moduleFile(m, "internal", "app")
	d := data{Imp: p.modPath, M: m, G: name, Port: port}
	if err := p.appendTo(filepath.Join(appDir, "ports.go"), "gatewayport", tmplGatewayPort, d); err != nil {
		return err
	}
	if err := p.create(p.moduleFile(m, "internal", "adapter", "gateway", name, name+".go"), "gateway", tmplGateway, d); err != nil {
		return err
	}
	return p.sync()
}

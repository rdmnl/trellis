package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// moduleInfo is what a module's directories say about it.
type moduleInfo struct {
	name        string
	http, store bool
	worker      bool
	cliInput    bool          // its commands read standard input
	cli         bool          // it has a cli adapter: commands the service's binary runs
	objects     bool          // it has an objects adapter (storage)
	tickets     bool          // its app seals tickets: it has internal/app/tickets.go (tenancy)
	jobStats    bool          // its app reads every module's job queue: it has internal/app/jobstats.go
	crossTenant bool          // its store declares CrossTenantTables (tenancy)
	jobs        []jobInfo     // the background jobs its app declares
	settings    *settingsInfo // its app's Settings; nil when it declares none
	gateways    []adapterNew  // its adapter/gateway packages
	workerNew   adapterNew    // its worker's New, when it has a worker
	httpNew     adapterNew    // its httpapi's New, when it has one
	jobSettings *settingsInfo // its periodic jobs' intervals, each a setting; nil when it has none
	events      []string      // declared in events.go, in order
	deps        []string      // modules with a <m>client adapter here
	subs        []string      // modules with a <m>events adapter here
}

// inspect reads a module's shape from its directories.
func (p *project) inspect(m string, modules []string) (moduleInfo, error) {
	info := moduleInfo{name: m}
	if err := p.noOwnPools(m); err != nil {
		return info, err
	}
	adapters, err := os.ReadDir(p.moduleFile(m, "internal", "adapter"))
	if err != nil && !os.IsNotExist(err) {
		return info, err
	}
	for _, a := range adapters {
		if !a.IsDir() {
			continue
		}
		n := a.Name()
		switch {
		case n == "httpapi":
			info.http = true
			if info.httpNew, err = httpNewOf(p.moduleFile(m, "internal", "adapter", "httpapi"), m); err != nil {
				return info, seeDocs("config", err)
			}
		case n == "store":
			info.store = true
		case n == "cli":
			info.cli = true
			if info.cliInput, err = cliReadsInput(p.moduleFile(m, "internal", "adapter", "cli"), m); err != nil {
				return info, seeDocs("processes", err)
			}
		case n == "worker":
			info.worker = true
			if info.workerNew, err = workerNewOf(p.moduleFile(m, "internal", "adapter", "worker"), m); err != nil {
				return info, seeDocs("processes", err)
			}
		case n == "objects":
			info.objects = true
		case n == "publisher", n == "jobs":
		case n == "gateway":
			if info.gateways, err = p.gatewaysOf(m); err != nil {
				return info, seeDocs("gateways", err)
			}
		case strings.HasSuffix(n, "client") && slices.Contains(modules, strings.TrimSuffix(n, "client")):
			info.deps = append(info.deps, strings.TrimSuffix(n, "client"))
		case strings.HasSuffix(n, "events") && slices.Contains(modules, strings.TrimSuffix(n, "events")):
			info.subs = append(info.subs, strings.TrimSuffix(n, "events"))
		case strings.HasSuffix(n, "client"):
			return info, seeDocs("shape", fmt.Errorf("module %s: adapter %s calls module %s, which the project does not have: remove the adapter and its port, or bring the module back", m, n, strings.TrimSuffix(n, "client")))
		case strings.HasSuffix(n, "events"):
			return info, seeDocs("shape", fmt.Errorf("module %s: adapter %s handles events of module %s, which the project does not have: remove the adapter and its handlers, or bring the module back", m, n, strings.TrimSuffix(n, "events")))
		default:
			return info, seeDocs("shape", fmt.Errorf("module %s: adapter %s is not one scaffold knows (httpapi, store, objects, worker, cli, publisher, jobs, gateway, <module>client, <module>events)", m, n))
		}
	}
	if info.events, err = p.events(m); err != nil {
		return info, err
	}
	if info.jobs, err = p.jobsOf(p.moduleFile(m, "internal", "app")); err != nil {
		return info, err
	}
	if err := checkJobNames(m, info.jobs, p.tenant, p.registry); err != nil {
		return info, err
	}
	info.tickets = exists(p.moduleFile(m, "internal", "app", "tickets.go"))
	info.jobStats = exists(p.moduleFile(m, "internal", "app", "jobstats.go"))
	if p.tenant != "" && info.store {
		if info.crossTenant, err = declaresFunc(p.storeDir(m), "CrossTenantTables"); err != nil {
			return info, err
		}
	}
	for i, j := range info.jobs {
		if !j.Every || j.Generated {
			continue
		}
		if info.jobSettings == nil {
			info.jobSettings = &settingsInfo{}
		}
		s := settingInfo{Name: j.Name + "Every", Type: "time.Duration", Parser: "PositiveDuration",
			Var: strings.ToUpper(m) + "_" + upperSnake(j.Name) + "_EVERY", Default: j.EveryDefault, HasDefault: true,
			Doc: "How often the " + j.Name + " job runs; by default " + j.Name + "Every.", Module: m + "/jobs"}
		if reservedVar(s.Var) {
			return info, fmt.Errorf("module %s: job %s's interval would be read from %s, the platform's: rename the job", m, j.Name, s.Var)
		}
		info.jobs[i].EveryVar = s.Var
		info.jobSettings.Fields = append(info.jobSettings.Fields, s)
	}
	if p.tenant != "" && m == p.registry {
		for _, ev := range tenantEvents(p.tenant) {
			if !slices.Contains(info.events, ev) {
				return info, fmt.Errorf("module %s lists the %ss but does not declare the event %s in its events.go: scaffold tenants %s adds it",
					m, p.tenant, ev, m)
			}
		}
		// The registry's re-announce job, generated in its app.
		info.jobs = append(info.jobs, jobInfo{Name: announceJob(p.tenant), Every: true, Generated: true})
		slices.SortFunc(info.jobs, func(a, b jobInfo) int { return strings.Compare(a.Name, b.Name) })
	}
	if info.settings, err = settingsOf(p.moduleFile(m, "internal", "app"), m); err != nil {
		return info, err
	}
	for _, g := range info.gateways {
		if (g.Settings || (g.Standin != nil && g.Standin.Settings)) && info.settings == nil {
			return info, seeDocs("gateways", fmt.Errorf("module %s: gateway %s's New takes the module's settings (app.Settings): declare Settings in internal/app/settings.go (scaffold setting adds one), or give the gateway Settings of its own", m, g.Name))
		}
	}
	for _, j := range info.jobs {
		if j.FromSettings() && info.settings == nil {
			return info, fmt.Errorf("module %s: job %s takes an option from Settings, which the app does not declare: scaffold setting %s <Name> <type> adds one", m, j.Name, m)
		}
	}
	if info.httpNew.Settings && info.settings == nil {
		return info, seeDocs("config", fmt.Errorf("module %s: its httpapi's New takes the module's settings: declare Settings in internal/app/settings.go (scaffold setting adds one)", m))
	}
	if info.workerNew.Settings && info.settings == nil {
		return info, seeDocs("processes", fmt.Errorf("module %s: its worker's New takes the module's settings: declare Settings in internal/app/settings.go (scaffold setting adds one)", m))
	}
	return info, nil
}

// adapterNew is how an adapter's package builds and releases its value (a
// gateway's Gateway, a worker's Worker), as the assembly calls them.
type adapterNew struct {
	Name     string        // the gateway's name; empty for the worker
	Port     string        // the gateway's port in app
	Settings bool          // New takes the module's settings (app.Settings)
	Own      *settingsInfo // New takes its package's own Settings, these, read only when it is built
	ownParam bool          // New takes Settings, its package's own
	Standin  *adapterNew   // a gateway's stand-in, when it has one
	Err      bool          // New returns an error too: the service does not start
	Close    bool          // it has Close() error, called when the service stops
	Ready    bool          // it has Ready(ctx context.Context) error, which GET /readyz calls
}

// newOf reads the New function and Close method of the type typ that the
// adapter package in dir declares. New takes the module's *app.Service
// (a worker only), the Settings of its own package or the module's
// app.Settings (when it wants either) and a *slog.Logger, in that order,
// and returns *typ, or
// (*typ, error) when building it can fail (connecting, say). A Close method
// is Close() error.
// where names the adapter in its errors.
func newOf(dir, typ, where string) (adapterNew, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return adapterNew{}, err
	}
	var a adapterNew
	found := false
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return adapterNew{}, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch {
			case fn.Recv == nil && fn.Name.Name == "New":
				found = true
				var params, results []string
				for _, f := range fn.Type.Params.List {
					for range max(len(f.Names), 1) {
						params = append(params, types.ExprString(f.Type))
					}
				}
				if fn.Type.Results != nil {
					for _, f := range fn.Type.Results.List {
						for range max(len(f.Names), 1) {
							results = append(results, types.ExprString(f.Type))
						}
					}
				}
				var want [][]string
				if typ == "Gateway" || typ == "Standin" {
					want = [][]string{{"Settings", "*slog.Logger"}, {"app.Settings", "*slog.Logger"}, {"*slog.Logger"}}
				} else {
					want = [][]string{{"*app.Service", "*slog.Logger"}, {"*app.Service", "Settings", "*slog.Logger"}, {"*app.Service", "app.Settings", "*slog.Logger"}}
				}
				if !slices.ContainsFunc(want, func(w []string) bool { return slices.Equal(w, params) }) {
					var forms []string
					for _, w := range want {
						forms = append(forms, "New("+strings.Join(w, ", ")+")")
					}
					return adapterNew{}, fmt.Errorf("%s: New takes %s, which the assembly passes; it takes (%s)", where, strings.Join(forms, " or "), strings.Join(params, ", "))
				}
				a.Settings = slices.Contains(params, "app.Settings")
				a.ownParam = slices.Contains(params, "Settings")
				switch {
				case slices.Equal(results, []string{"*" + typ}):
				case slices.Equal(results, []string{"*" + typ, "error"}):
					a.Err = true
				default:
					return adapterNew{}, fmt.Errorf("%s: New returns *%s, or (*%s, error) when building it can fail; it returns (%s)", where, typ, typ, strings.Join(results, ", "))
				}
			case fn.Recv != nil && fn.Name.Name == "Close" && receiverIs(fn.Recv, typ):
				if len(fn.Type.Params.List) != 0 || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 ||
					len(fn.Type.Results.List[0].Names) > 1 || types.ExprString(fn.Type.Results.List[0].Type) != "error" {
					return adapterNew{}, fmt.Errorf("%s: %s's Close is Close() error, which the service calls when it stops", where, typ)
				}
				a.Close = true
			case fn.Recv != nil && fn.Name.Name == "Ready" && receiverIs(fn.Recv, typ):
				ps := fn.Type.Params.List
				if len(ps) != 1 || len(ps[0].Names) > 1 || types.ExprString(ps[0].Type) != "context.Context" ||
					fn.Type.Results == nil || len(fn.Type.Results.List) != 1 || len(fn.Type.Results.List[0].Names) > 1 ||
					types.ExprString(fn.Type.Results.List[0].Type) != "error" {
					return adapterNew{}, fmt.Errorf("%s: %s's Ready is Ready(ctx context.Context) error, which GET /readyz calls", where, typ)
				}
				a.Ready = true
			}
		}
	}
	if !found {
		return adapterNew{}, fmt.Errorf("%s declares no New, which the assembly calls to build its %s", where, typ)
	}
	return a, nil
}

// gatewaysOf lists module m's gateways: the packages in its
// adapter/gateway directory.
func (p *project) gatewaysOf(m string) ([]adapterNew, error) {
	dir := p.moduleFile(m, "internal", "adapter", "gateway")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []adapterNew
	for _, e := range entries {
		if !e.IsDir() {
			return nil, fmt.Errorf("module %s: adapter/gateway holds one directory per gateway, not %s", m, e.Name())
		}
		if err := checkGatewayName(e.Name()); err != nil {
			return nil, fmt.Errorf("module %s: %w", m, err)
		}
		g, err := gatewayNewOf(filepath.Join(dir, e.Name()), m, e.Name(), false)
		if err != nil {
			return nil, err
		}
		if g.Port, err = gatewayPort(p.moduleFile(m, "internal", "app"), m, e.Name()); err != nil {
			return nil, err
		}
		standinDir := filepath.Join(dir, e.Name(), "standin")
		if exists(standinDir) {
			st, err := gatewayNewOf(standinDir, m, e.Name(), true)
			if err != nil {
				return nil, err
			}
			g.Standin = &st
			for _, d := range []string{filepath.Join(dir, e.Name()), standinDir} {
				ok, err := callsPortTest(d, e.Name())
				if err != nil {
					return nil, err
				}
				if !ok {
					return nil, fmt.Errorf("module %s: gateway %s has a stand-in, so the tests of both run %stest.Port, the port's one test, and cannot drift apart; %s's do not",
						m, e.Name(), e.Name(), strings.TrimPrefix(d, p.root+string(filepath.Separator)))
				}
			}
		}
		out = append(out, g)
	}
	return out, nil
}

// gatewayPort is the name of gateway g's port: the interface module m's app
// declares whose name is g whatever its capitals (Mailer, OpenAI), or g's
// with a capital when it declares none. A developer may rename the port so.
func gatewayPort(appDir, m, g string) (string, error) {
	files, err := filesIn(appDir, "*.go")
	if err != nil {
		return "", err
	}
	var found []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range gd.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || !ts.Name.IsExported() || !strings.EqualFold(ts.Name.Name, g) {
					continue
				}
				if _, ok := ts.Type.(*ast.InterfaceType); ok {
					found = append(found, ts.Name.Name)
				}
			}
		}
	}
	switch {
	case len(found) == 0 || slices.Contains(found, exported(g)):
		return exported(g), nil
	case len(found) > 1:
		return "", fmt.Errorf("module %s: the app declares %s, each of which could be the port of gateway %s: keep one", m, strings.Join(found, " and "), g)
	}
	return found[0], nil
}

// cliReadsInput reports whether module m's commands (the Commands of its
// cli adapter, in dir) read standard input: each is a
// func(ctx, args []string, in io.Reader, out io.Writer) error, or one
// without in.
func cliReadsInput(dir, m string) (bool, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return false, err
	}
	declared, commands := map[string]ast.Expr{}, (*ast.FuncDecl)(nil)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Name.Name == "Commands" && d.Recv != nil && receiverIs(d.Recv, "CLI") {
					commands = d
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if ts, ok := spec.(*ast.TypeSpec); ok {
						declared[ts.Name.Name] = ts.Type
					}
				}
			}
		}
	}
	bad := fmt.Errorf("module %s: the cli adapter's Commands returns map[string]func(ctx context.Context, args []string, in io.Reader, out io.Writer) error, or the same without in", m)
	if commands == nil || commands.Type.Results == nil || len(commands.Type.Results.List) != 1 {
		return false, bad
	}
	named := func(e ast.Expr) ast.Expr { // a type of the package, as it is declared
		if id, ok := e.(*ast.Ident); ok && declared[id.Name] != nil {
			return declared[id.Name]
		}
		return e
	}
	mt, ok := named(commands.Type.Results.List[0].Type).(*ast.MapType)
	if !ok {
		return false, bad
	}
	ft, ok := named(mt.Value).(*ast.FuncType)
	if !ok {
		return false, bad
	}
	var params []string
	for _, f := range ft.Params.List {
		for range max(1, len(f.Names)) {
			params = append(params, types.ExprString(f.Type))
		}
	}
	switch strings.Join(params, ", ") {
	case "context.Context, []string, io.Reader, io.Writer":
		return true, nil
	case "context.Context, []string, io.Writer":
		return false, nil
	}
	return false, bad
}

// gatewayNewOf reads how gateway g of module m, or its stand-in, is built:
// its New, Close and Ready, and the Settings of its own New takes.
func gatewayNewOf(dir, m, g string, standin bool) (adapterNew, error) {
	typ, where := "Gateway", "module "+m+": gateway "+g
	if standin {
		typ, where = "Standin", where+"'s stand-in"
	}
	a, err := newOf(dir, typ, where)
	if err != nil {
		return a, err
	}
	a.Name = g
	own, err := gatewaySettingsOf(dir, m, g, standin)
	if err != nil {
		return a, err
	}
	if a.Own, err = ownSettings(a, own, where, "New(settings Settings, logger *slog.Logger)"); err != nil {
		return a, err
	}
	if standin {
		a.Ready = false // a service with stand-ins is never ready
	}
	return a, nil
}

// workerNewOf reads how module m's worker is built: its New, Close and Ready, and
// the Settings of its own New takes, which the service reads only in a
// process that runs the worker.
func workerNewOf(dir, m string) (adapterNew, error) {
	where := "module " + m + ": the worker"
	a, err := newOf(dir, "Worker", where)
	if err != nil {
		return a, err
	}
	// A Ready the worker has joins GET /readyz where it runs.
	own, err := parseSettings(dir, workerOwner(m))
	if err != nil {
		return a, err
	}
	a.Own, err = ownSettings(a, own, where, "New(svc *app.Service, settings Settings, logger *slog.Logger)")
	return a, err
}

// httpOwner is module m's HTTP adapter.
func httpOwner(m string) settingsOwner {
	return settingsOwner{module: m, name: m + "/httpapi", prefix: strings.ToUpper(m) + "_HTTPAPI"}
}

// httpNewOf reads how module m's httpapi package, in dir, builds its
// Handler: New(svc, logger), svc the contract's Service or the app's
// *Service, with the module's settings or the package's own between them,
// returning *Handler or (*Handler, error). Its own
// Settings are read only in a process that serves routes.
func httpNewOf(dir, m string) (adapterNew, error) {
	where := "module " + m + ": the httpapi adapter"
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return adapterNew{}, err
	}
	var a adapterNew
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return adapterNew{}, err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != "New" {
				continue
			}
			var params, results []string
			for _, f := range fn.Type.Params.List {
				for range max(len(f.Names), 1) {
					params = append(params, types.ExprString(f.Type))
				}
			}
			if fn.Type.Results != nil {
				for _, f := range fn.Type.Results.List {
					for range max(len(f.Names), 1) {
						results = append(results, types.ExprString(f.Type))
					}
				}
			}
			svc := len(params) > 0 && (params[0] == "*app.Service" || params[0] == m+".Service")
			mid := params
			if len(params) >= 2 {
				mid = params[1 : len(params)-1]
			}
			if !svc || len(params) < 2 || params[len(params)-1] != "*slog.Logger" || len(mid) > 1 || (len(mid) == 1 && mid[0] != "Settings" && mid[0] != "app.Settings") {
				return adapterNew{}, fmt.Errorf("%s: New takes (svc %s.Service, logger *slog.Logger), or svc *app.Service for what the contract cannot have (a function called with each part as it is made), with settings Settings (its package's own) or app.Settings between them; it takes (%s)",
					where, m, strings.Join(params, ", "))
			}
			a.ownParam = len(mid) == 1 && mid[0] == "Settings"
			a.Settings = len(mid) == 1 && mid[0] == "app.Settings"
			switch {
			case slices.Equal(results, []string{"*Handler"}):
			case slices.Equal(results, []string{"*Handler", "error"}):
				a.Err = true
			default:
				return adapterNew{}, fmt.Errorf("%s: New returns *Handler, or (*Handler, error) when building it can fail; it returns (%s)", where, strings.Join(results, ", "))
			}
		}
	}
	own, err := parseSettings(dir, httpOwner(m))
	if err != nil {
		return a, err
	}
	a.Own, err = ownSettings(a, own, where, "New(svc "+m+".Service, settings Settings, logger *slog.Logger)")
	return a, err
}

// ownSettings checks that an adapter's New takes the Settings its package
// declares exactly when it declares some, and returns them. form is New's
// signature that takes them.
func ownSettings(a adapterNew, own *settingsInfo, where, form string) (*settingsInfo, error) {
	switch {
	case a.ownParam && own == nil:
		return nil, fmt.Errorf("%s: New takes Settings, which its package does not declare", where)
	case !a.ownParam && own != nil:
		return nil, fmt.Errorf("%s declares Settings, which New does not take: %s", where, form)
	}
	return own, nil
}

// callsPortTest reports whether the tests in dir call <g>test.Port.
func callsPortTest(dir, g string) (bool, error) {
	files, err := filesIn(dir, "*_test.go")
	if err != nil {
		return false, err
	}
	for _, name := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		found := false
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Port" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == g+"test" {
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

// configured reports whether the module's assembly takes Settings: its
// app's, its gateways' (or which stand-ins replace them), and whether its
// worker runs in this process (built, and its settings read, only there).
func (info moduleInfo) configured() bool {
	return info.settings != nil || len(info.gateways) > 0 || info.worker || info.httpNew.Own != nil || info.jobSettings != nil
}

// perTenant reports whether the module declares a per-tenant job.
func (info moduleInfo) perTenant() bool {
	return slices.ContainsFunc(info.jobs, func(j jobInfo) bool { return j.PerTenant })
}

// jobInfo is a background job a module's app declares: a method
// Run<Name>(ctx, j <Name>) error of its Service, for a periodic job a
// <Name>Every constant, and for a per-tenant job <Name>PerTenant = true.
type jobInfo struct {
	Name      string
	Every     bool
	PerTenant bool
	// EveryDefault is <Name>Every's value, the default of the setting
	// overriding it (<MODULE>_<NAME>_EVERY); EveryVar is that variable.
	EveryDefault string
	EveryVar     string
	// Generated reports a job scaffold declares itself (the registry's
	// announcement), whose interval no setting overrides.
	Generated bool
	// Timeout, UniqueFor, UniqueWhileQueued and Delayed report
	// <Name>Timeout, <Name>UniqueFor, <Name>UniqueWhileQueued = true and
	// <Name>Delayed = true.
	Timeout           bool
	UniqueFor         bool
	UniqueWhileQueued bool
	Delayed           bool
	// Attempts and RetryAfter report <Name>Attempts and <Name>RetryAfter
	// constants; Retry states, from their values, how the job is retried.
	Attempts   bool
	RetryAfter bool
	Retry      string
	// TimeoutSetting reports a method (s Settings) <Name>Timeout()
	// time.Duration: the timeout follows the module's settings.
	TimeoutSetting bool
	// MaxRunning and MaxRunningSetting report a <Name>MaxRunning constant,
	// or a method (s Settings) <Name>MaxRunning() int: the job has a
	// queue of its own, Queue, running at most that many at once.
	MaxRunning        bool
	MaxRunningSetting bool
	Queue             string
	// SharedLimit is the value of a <Name>SharedLimit constant: the name of
	// the limit the job shares with others, of any module.
	SharedLimit string
}

// sharedLimitName is what a limit jobs share may be called.
var sharedLimitName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Limited reports whether the job runs at most a number at once.
func (j jobInfo) Limited() bool { return j.MaxRunning || j.MaxRunningSetting }

// Unique reports whether the job is not queued beside an equal one: with
// tenancy, one of its tenant.
func (j jobInfo) Unique() bool { return j.UniqueFor || j.UniqueWhileQueued }

// FromSettings reports whether an option of the job comes from the
// module's settings.
func (j jobInfo) FromSettings() bool { return j.TimeoutSetting || j.MaxRunningSetting }

var runMethod = regexp.MustCompile(`^Run[A-Z][A-Za-z0-9]*$`)

// jobsOf lists the jobs declared in an app directory's hand-written files.
func (p *project) jobsOf(dir string) ([]jobInfo, error) {
	files, err := filesIn(dir, "*.go")
	if err != nil {
		return nil, err
	}
	var names []string
	every, perTenant, delayed, whileQueued := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	fromSettings := map[string]bool{} // <Name>Timeout and <Name>MaxRunning methods of Settings
	var consts []*ast.GenDecl
	var parsed []*ast.File // each file's imports and constants, for constValues
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasSuffix(name, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, constFile(f))
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil && receiverIs(d.Recv, "Settings") && d.Type.Params.NumFields() == 0 && d.Type.Results.NumFields() == 1 {
					fromSettings[d.Name.Name] = true
				}
				if d.Recv != nil && receiverIs(d.Recv, "Service") && runMethod.MatchString(d.Name.Name) {
					name := strings.TrimPrefix(d.Name.Name, "Run")
					if takesJob(d.Type, name) {
						names = append(names, name)
					}
				}
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				consts = append(consts, d)
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, id := range vs.Names {
						if n, ok := strings.CutSuffix(id.Name, "Every"); ok {
							every[n] = true
						}
						if n, ok := strings.CutSuffix(id.Name, "PerTenant"); ok && i < len(vs.Values) {
							if v, isIdent := vs.Values[i].(*ast.Ident); isIdent && v.Name == "true" {
								perTenant[n] = true
							}
						}
						if n, ok := strings.CutSuffix(id.Name, "Delayed"); ok && i < len(vs.Values) {
							if v, isIdent := vs.Values[i].(*ast.Ident); isIdent && v.Name == "true" {
								delayed[n] = true
							}
						}
						if n, ok := strings.CutSuffix(id.Name, "UniqueWhileQueued"); ok && i < len(vs.Values) {
							if v, isIdent := vs.Values[i].(*ast.Ident); isIdent && v.Name == "true" {
								whileQueued[n] = true
							}
						}
					}
				}
			}
		}
	}
	sort.Strings(names)
	values := constValues(parsed, consts, p.constImporter())
	var out []jobInfo
	for _, n := range names {
		j := jobInfo{Name: n, Every: every[n], PerTenant: perTenant[n], Delayed: delayed[n], UniqueWhileQueued: whileQueued[n]}
		if j.Every {
			d, ok := values[n+"Every"].duration()
			if !ok || d <= 0 {
				return nil, fmt.Errorf("%s: %sEvery is %s: write a time.Duration over 0 (time.Hour), the default of the setting a deployment changes it with", dir, n, values[n+"Every"])
			}
			j.EveryDefault = envDuration(d)
		}
		for _, c := range []struct {
			suffix string
			set    *bool
		}{{"Timeout", &j.Timeout}, {"UniqueFor", &j.UniqueFor}} {
			v, ok := values[n+c.suffix]
			if !ok {
				continue
			}
			if d, isDur := v.duration(); !isDur || d <= 0 {
				return nil, fmt.Errorf("%s: %s%s is %s: write a time.Duration over 0 (5 * time.Minute)", dir, n, c.suffix, v)
			}
			*c.set = true
		}
		if j.UniqueFor && j.UniqueWhileQueued {
			return nil, fmt.Errorf("%s: %s has %sUniqueFor and %sUniqueWhileQueued: keep one (UniqueFor skips an equal job that ran in its period, UniqueWhileQueued only one yet to start)", dir, n, n, n)
		}
		j.TimeoutSetting = fromSettings[n+"Timeout"]
		if j.TimeoutSetting && j.Timeout {
			return nil, fmt.Errorf("%s: %sTimeout is a constant and a method of Settings: keep one", dir, n)
		}
		if v, ok := values[n+"MaxRunning"]; ok {
			j.MaxRunning = true
			if max, isInt := v.int(); !isInt || max < 1 {
				return nil, fmt.Errorf("%s: %sMaxRunning is %s: write a whole number, 1 or more (at most this many run at once, per instance)", dir, n, v)
			}
		}
		j.MaxRunningSetting = fromSettings[n+"MaxRunning"]
		if j.MaxRunningSetting && j.MaxRunning {
			return nil, fmt.Errorf("%s: %sMaxRunning is a constant and a method of Settings: keep one", dir, n)
		}
		if j.Limited() {
			j.Queue = strings.ToLower(n)
		}
		if v, ok := values[n+"SharedLimit"]; ok {
			name, isText := v.text()
			switch {
			case !isText || !sharedLimitName.MatchString(name):
				return nil, fmt.Errorf("%s: %sSharedLimit is %s: write the limit's name, in lower-case letters, digits, _ and - (\"model\")", dir, n, v)
			case !j.Limited():
				return nil, fmt.Errorf("%s: %sSharedLimit names a limit the job shares, and nothing says how many run at once: add %sMaxRunning (a constant, or a method of Settings reading a setting every job that shares it reads)", dir, n, n)
			}
			j.SharedLimit = name
		}
		attempts, after := 0, time.Duration(0)
		if v, ok := values[n+"Attempts"]; ok {
			j.Attempts = true
			if attempts, ok = v.int(); !ok || attempts < 1 {
				return nil, fmt.Errorf("%s: %sAttempts is %s: write a whole number, 1 or more (the first try included)", dir, n, v)
			}
		}
		if v, ok := values[n+"RetryAfter"]; ok {
			j.RetryAfter = true
			if after, ok = v.duration(); !ok || after <= 0 {
				return nil, fmt.Errorf("%s: %sRetryAfter is %s: write a time.Duration over 0 (30 * time.Second)", dir, n, v)
			}
		}
		j.Retry = retryText(attempts, after)
		out = append(out, j)
	}
	return out, nil
}

// retryText states how a job with attempts (0: River's 25) and a first
// wait of after (0: River's attempt⁴ seconds) is retried, and how long its
// retries may take (as jobqueue.RetryWindow works it out).
func retryText(attempts int, after time.Duration) string {
	if attempts == 0 {
		attempts = 25
	}
	wait := "River's attempt⁴ seconds"
	if after > 0 {
		wait = "after " + shortDuration(after) + ", doubling each time, at most a day (±10%)"
	}
	if attempts == 1 {
		return "tried once: a failure is not retried"
	}
	var window time.Duration
	for n := 1; n < attempts; n++ {
		if after > 0 {
			w := after
			for range n - 1 {
				if w >= 12*time.Hour {
					w = 24 * time.Hour
					break
				}
				w *= 2
			}
			window += min(w, 24*time.Hour)
		} else {
			window += time.Duration(n*n*n*n) * time.Second
		}
	}
	return fmt.Sprintf("tried %d times in all, a failure retried %s: its last try starts up to %s after the first fails,"+
		" plus the waits a retry.After asks for (at most %d, of at most a day each)", attempts, wait, shortDuration(window), attempts)
}

// shortDuration writes d in days, hours, minutes and seconds (1d10h7m).
// envDuration writes d as time.ParseDuration reads it, without the zero
// units Duration.String ends with: 24h, 1h30m, 15m, 1m30s. A setting's
// default is parsed so (env.Duration); shortDuration's days are not.
func envDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func shortDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d == 0 {
		return "0s"
	}
	var b strings.Builder
	for _, u := range []struct {
		d    time.Duration
		name string
	}{{24 * time.Hour, "d"}, {time.Hour, "h"}, {time.Minute, "m"}, {time.Second, "s"}} {
		if n := d / u.d; n > 0 {
			fmt.Fprintf(&b, "%d%s", n, u.name)
			d -= n * u.d
		}
	}
	return b.String()
}

// constValue is a constant's value as the type checker worked it out.
type constValue struct {
	val constant.Value
	typ types.Type
}

func (v constValue) String() string {
	if v.val == nil || v.val.Kind() == constant.Unknown {
		return "not a constant sync can work out (write it from literals and time's units)"
	}
	return v.val.ExactString() + " (" + v.typ.String() + ")"
}

func (v constValue) int() (int, bool) {
	if v.val == nil || v.val.Kind() != constant.Int || isDuration(v.typ) {
		return 0, false
	}
	n, exact := constant.Int64Val(v.val)
	return int(n), exact && n <= 1<<20
}

func (v constValue) text() (string, bool) {
	if v.val == nil || v.val.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(v.val), true
}

func (v constValue) duration() (time.Duration, bool) {
	if v.val == nil || v.val.Kind() != constant.Int || !isDuration(v.typ) {
		return 0, false
	}
	n, exact := constant.Int64Val(v.val)
	return time.Duration(n), exact
}

func isDuration(t types.Type) bool {
	n, ok := t.(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "time" && n.Obj().Name() == "Duration"
}

// constFile is f reduced to its imports and constants: what constValues
// type checks.
func constFile(f *ast.File) *ast.File {
	out := &ast.File{Name: ast.NewIdent(f.Name.Name)}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && (g.Tok == token.IMPORT || g.Tok == token.CONST) {
			out.Decls = append(out.Decls, g)
		}
	}
	return out
}

// constValues works out the values of decls, an app's constants, as files
// (each of its files' imports and constants) type check, with imp for what
// they import: package time's units, and the constants of the project's
// own packages (constImporter). A constant using anything else has no
// value.
func constValues(files []*ast.File, decls []*ast.GenDecl, imp types.Importer) map[string]constValue {
	fset := token.NewFileSet()
	conf := types.Config{Importer: imp, Error: func(error) {}}
	out := map[string]constValue{}
	// An error leaves the constants it touches without a value (each
	// reported by its caller); the others still have theirs.
	pkg, err := conf.Check("app", fset, files, nil)
	if err != nil && pkg == nil {
		return out
	}
	for _, d := range decls {
		for _, spec := range d.Specs {
			for _, id := range spec.(*ast.ValueSpec).Names {
				if c, ok := pkg.Scope().Lookup(id.Name).(*types.Const); ok {
					out[id.Name] = constValue{val: c.Val(), typ: c.Type()}
				} else {
					out[id.Name] = constValue{}
				}
			}
		}
	}
	return out
}

// timeOnly imports a stand-in for package time: Duration and its units.
type timeOnly struct{}

func (timeOnly) Import(path string) (*types.Package, error) {
	if path != "time" {
		return nil, fmt.Errorf("only time's units are known")
	}
	pkg := types.NewPackage("time", "time")
	dur := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Duration", nil), types.Typ[types.Int64], nil)
	pkg.Scope().Insert(dur.Obj())
	for name, d := range map[string]time.Duration{"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond,
		"Millisecond": time.Millisecond, "Second": time.Second, "Minute": time.Minute, "Hour": time.Hour} {
		pkg.Scope().Insert(types.NewConst(token.NoPos, pkg, name, dur, constant.MakeInt64(int64(d))))
	}
	pkg.MarkComplete()
	return pkg, nil
}

// takesJob reports whether a Run<Name> method has a job's signature:
// (ctx context.Context, j <Name>) error.
func takesJob(t *ast.FuncType, name string) bool {
	var params []ast.Expr
	for _, f := range t.Params.List {
		for range max(1, len(f.Names)) {
			params = append(params, f.Type)
		}
	}
	if len(params) != 2 || t.Results == nil || len(t.Results.List) != 1 {
		return false
	}
	id, ok := params[1].(*ast.Ident)
	return ok && id.Name == name
}

func receiverIs(recv *ast.FieldList, name string) bool {
	if len(recv.List) != 1 {
		return false
	}
	t := recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	id, ok := t.(*ast.Ident)
	return ok && id.Name == name
}

// events lists the event types a module's contract declares in events.go.
func (p *project) events(m string) ([]string, error) {
	name := p.moduleFile(m, "events.go")
	if !exists(name) {
		return nil, nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, s := range gd.Specs {
			if ts := s.(*ast.TypeSpec); ts.Name.IsExported() {
				out = append(out, ts.Name.Name)
			}
		}
	}
	return out, nil
}

var randomID = regexp.MustCompile(`\buuid\.(New|NewV4)\(\)`)

// checkIDs refuses new random (version 4) UUIDs outside tests: an ID is a
// version 7 UUID, uuid.NewV7(), which sorts by creation time and keeps
// indexes compact.
func (p *project) checkIDs() error {
	return filepath.WalkDir(p.file("internal"), func(name string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return err
		}
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if loc := randomID.FindIndex(src); loc != nil {
			rel, err := filepath.Rel(p.root, name)
			if err != nil {
				return err
			}
			return fmt.Errorf("%s: %s makes a random (version 4) UUID; IDs are version 7: use uuid.NewV7()",
				filepath.ToSlash(rel), src[loc[0]:loc[1]])
		}
		return nil
	})
}

// convertedEvents lists the events of module from that module m handles:
// those with a convert<Event> function in the hand-written files of its
// subscriber package. Another convert function is a helper; one that takes
// an event with no converter is likely that converter, misnamed: refused, as
// the event would go unhandled.
func (p *project) convertedEvents(m, from string) ([]string, error) {
	events, err := p.events(from)
	if err != nil {
		return nil, err
	}
	dir := p.moduleFile(m, "internal", "adapter", from+"events")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	helpers := map[string]string{} // the event each takes, by where the helper is
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") || strings.HasSuffix(n, "_gen.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, n), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil {
				continue
			}
			ev, ok := strings.CutPrefix(fd.Name.Name, "convert")
			if !ok || !ast.IsExported(ev) && !strings.EqualFold(ev, eventTaken(f, fd, from)) {
				continue // converted, or convert itself: a helper's name
			}
			if slices.Contains(events, ev) {
				out = append(out, ev)
			} else if taken := eventTaken(f, fd, from); slices.Contains(events, taken) {
				helpers[p.rel(filepath.Join(dir, n))+": "+fd.Name.Name] = taken
			}
		}
	}
	for _, helper := range slices.Sorted(maps.Keys(helpers)) {
		if ev := helpers[helper]; !slices.Contains(out, ev) {
			return nil, fmt.Errorf("%s takes the event %s.%s, which no convert%s converts: name the event's converter convert%s, or it is not handled",
				helper, from, ev, ev, ev)
		}
	}
	sort.Strings(out)
	return out, nil
}

// eventTaken is the name of the type of module from's contract that fd, a
// function of f, takes first; "" when it takes another.
func eventTaken(f *ast.File, fd *ast.FuncDecl, from string) string {
	if len(fd.Type.Params.List) == 0 {
		return ""
	}
	sel, ok := fd.Type.Params.List[0].Type.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg := from
	for _, imp := range f.Imports {
		if imp.Name != nil && strings.HasSuffix(imp.Path.Value, "/internal/modules/"+from+`"`) {
			pkg = imp.Name.Name
		}
	}
	if id, ok := sel.X.(*ast.Ident); !ok || id.Name != pkg {
		return ""
	}
	return sel.Sel.Name
}

// depGraph is which modules each module depends on.
type depGraph map[string][]string

func (p *project) graph() (depGraph, error) {
	mods, err := p.modules()
	if err != nil {
		return nil, err
	}
	g := depGraph{}
	for _, m := range mods {
		info, err := p.inspect(m, mods)
		if err != nil {
			return nil, err
		}
		g[m] = info.deps
	}
	return g, nil
}

// path returns a dependency path from a to b, or nil.
func (g depGraph) path(a, b string) []string {
	seen := map[string]bool{}
	var walk func(n string) []string
	walk = func(n string) []string {
		if n == b {
			return []string{n}
		}
		if seen[n] {
			return nil
		}
		seen[n] = true
		for _, d := range g[n] {
			if rest := walk(d); rest != nil {
				return append([]string{n}, rest...)
			}
		}
		return nil
	}
	return walk(a)
}

// needs works out which modules a process builds.
type needs struct {
	deps        depGraph
	subscribers map[string][]string // by the module whose events they handle
	relayed     map[string]bool     // the modules whose events a worker delivers, from their outbox
}

// of returns base, the modules they call, and those that handle the events
// the process delivers: a worker (relays) every module's it builds, another
// process those that are not relayed, which it delivers as they are
// published. A subscriber left out would lose events: the relay would
// count them delivered.
func (n needs) of(base []string, relays bool) []string {
	needed := map[string]bool{}
	var add func(m string)
	add = func(m string) {
		if needed[m] {
			return
		}
		needed[m] = true
		for _, d := range n.deps[m] {
			add(d)
		}
		if relays || !n.relayed[m] {
			for _, s := range n.subscribers[m] {
				add(s)
			}
		}
	}
	for _, m := range base {
		add(m)
	}
	return slices.Sorted(maps.Keys(needed))
}

// order lists the modules so that each comes after the modules it depends
// on; ties are broken by name.
func (g depGraph) order() ([]string, error) {
	var mods []string
	for m := range g {
		mods = append(mods, m)
	}
	sort.Strings(mods)
	done := map[string]bool{}
	var out []string
	for len(out) < len(mods) {
		progressed := false
		for _, m := range mods {
			if done[m] {
				continue
			}
			ready := true
			for _, d := range g[m] {
				if !done[d] {
					ready = false
				}
			}
			if ready {
				done[m] = true
				out = append(out, m)
				progressed = true
			}
		}
		if !progressed {
			var left []string
			for _, m := range mods {
				if !done[m] {
					left = append(left, m)
				}
			}
			return nil, fmt.Errorf("modules %s depend on each other in a cycle; replace one dependency with an event", strings.Join(left, ", "))
		}
	}
	return out, nil
}

// sync rewrites every file scaffold owns: the overlays, and what it
// generates from the directories. Then it removes the generated files it no
// longer produces.
func (p *project) sync() error {
	p.produced = map[string]bool{}
	defer func() { p.produced = nil }()
	before, err := p.syncedBy()
	if err != nil {
		return err
	}
	if err := p.generateAll(); err != nil {
		return err
	}
	if err := p.recordSync(before); err != nil {
		return err
	}
	return p.collectGarbage()
}

// syncedFile is where sync records the scaffold release that ran it last.
func (p *project) syncedFile() string { return p.file("internal", "root", "scaffold_gen.go") }

// syncedLine is the line of syncedFile naming the release.
var syncedLine = regexp.MustCompile(`(?m)^// Synced by scaffold (v\S+)\.\r?$`)

// changelogURL is where each release's changes are, and what to change by
// hand after it.
const changelogURL = "https://github.com/rdmnl/trellis/blob/main/CHANGELOG.md"

// syncedBy returns the scaffold release that last synced the project, or ""
// when none recorded it.
func (p *project) syncedBy() (string, error) {
	src, err := os.ReadFile(p.syncedFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if m := syncedLine.FindSubmatch(src); m != nil {
		return string(m[1]), nil
	}
	return "", nil
}

// recordSync records this scaffold's release as the one that synced the
// project, and, when another release did before, says where to read what
// changed since. A build that is no release records nothing, and keeps what
// a release recorded.
func (p *project) recordSync(before string) error {
	now := releaseVersion()
	if now == "" {
		if before != "" {
			p.produced[p.syncedFile()] = true
		}
		return nil
	}
	src := genHeader + "package root\n\n// Synced by scaffold " + now + ".\n"
	if err := p.writeGenerated(p.syncedFile(), []byte(src)); err != nil {
		return err
	}
	if before != "" && before != now {
		p.changes = append(p.changes, fmt.Sprintf("upgraded  from scaffold %s to %s: do what each release after %s says under Migrate by hand, %s", before, now, before, changelogURL))
	}
	return nil
}

func (p *project) generateAll() error {
	if err := p.readTenancy(); err != nil {
		return err
	}
	if err := p.writeOverlay("base"); err != nil {
		return err
	}
	mods, err := p.modules()
	if err != nil {
		return err
	}
	if err := p.checkIDs(); err != nil {
		return err
	}
	caps, err := p.syncCapabilities(mods)
	if err != nil {
		return err
	}
	w, err := p.syncModules(mods, caps)
	if err != nil {
		return err
	}
	d, withStore, err := p.wire(w, caps)
	if err != nil {
		return err
	}
	return p.syncRoot(d, mods, withStore, caps)
}

// readTenancy reads the project's tenancy: the word for a tenant, the
// registry module and whether the tenant gate is on.
func (p *project) readTenancy() error {
	tenant, err := p.tenancyName()
	if err != nil {
		return err
	}
	p.tenant = tenant
	if tenant == "" {
		p.registry = ""
	} else if p.registry == "" {
		if p.registry, err = p.tenantRegistry(); err != nil {
			return err
		}
	}
	p.gate, err = p.tenantGate()
	return err
}

// capabilities are what the project has enabled.
type capabilities struct {
	tenant                               string
	postgres, auth, storage, sentry, api bool
}

// syncCapabilities checks the enabled capabilities go together and writes
// each one's shared code.
func (p *project) syncCapabilities(mods []string) (capabilities, error) {
	c := capabilities{tenant: p.tenant, postgres: p.postgres(), auth: p.auth(), storage: p.storage(), sentry: p.sentry(), api: p.openapi()}
	if c.tenant != "" && (!c.postgres || !c.auth) {
		return c, fmt.Errorf("tenancy (internal/kernel/%s) needs postgres and auth enabled", c.tenant)
	}
	if p.registry != "" && !slices.Contains(mods, p.registry) {
		return c, registryGone(c.tenant, p.registry)
	}
	for _, o := range []struct {
		on   bool
		name string
	}{{c.auth, "auth"}, {c.storage, "storage"}, {c.sentry, "sentry"}, {c.api, "openapi"}} {
		if !o.on {
			continue
		}
		if err := p.writeOverlay(o.name); err != nil {
			return c, err
		}
	}
	if c.api {
		if err := p.syncOpenAPI(); err != nil {
			return c, err
		}
	}
	return c, nil
}

// wiring is what the modules' directories say the root wires: which
// modules have what, and who needs whom.
type wiring struct {
	objMods, ticketMods, sharedMods, watchMods, crossMods, cliMods map[string]bool
	listMods, queueMods, dbMods, storeMods, setMods                map[string]bool
	g                                                              depGraph
	relays                                                         bool
	gateways                                                       map[string][]adapterNew
	n                                                              needs
	serving, working                                               []string
	sharedFromPlatform                                             map[string]bool
}

// syncModules regenerates each module's files, and returns what the root
// wires of them.
func (p *project) syncModules(mods []string, c capabilities) (*wiring, error) {
	tenant, pg, auth, objStore, errReports := c.tenant, c.postgres, c.auth, c.storage, c.sentry
	objMods := map[string]bool{}
	ticketMods := map[string]bool{}
	sharedMods := map[string]bool{} // the modules whose jobs share a limit
	watchMods := map[string]bool{}  // the modules reading every module's job queue
	crossMods := map[string]bool{}
	cliMods := map[string]bool{}
	g := depGraph{}
	listMods := map[string]bool{}
	queueMods := map[string]bool{}
	dbMods := map[string]bool{}
	relays := false
	storeMods := map[string]bool{}
	setMods := map[string]bool{}
	gateways := map[string][]adapterNew{}
	varOf := map[string]settingInfo{} // every module's setting variable: the first setting reading it
	platformOf := map[string]settingInfo{}
	for _, v := range platformVars(pg, auth, objStore, errReports, tenant, false) {
		platformOf[v.Var] = v
	}
	n := needs{deps: g, subscribers: map[string][]string{}, relayed: dbMods}
	subscribed, err := p.subscribed(mods)
	if err != nil {
		return nil, err
	}
	var serving, working []string           // the modules with routes, and those with background work
	sharedFromPlatform := map[string]bool{} // the platform's variables a module's shared setting reads
	for _, m := range mods {
		info, err := p.inspect(m, mods)
		if err != nil {
			return nil, err
		}
		if len(info.jobs) > 0 && !pg {
			return nil, fmt.Errorf("module %s declares jobs (Run… methods of its Service), which need enable postgres", m)
		}
		for _, j := range info.jobs {
			switch {
			case !j.PerTenant:
				continue
			case tenant == "":
				return nil, fmt.Errorf("module %s: job %s runs per tenant (%sPerTenant), which needs scaffold enable tenancy", m, j.Name, j.Name)
			case p.registry == "":
				return nil, fmt.Errorf("module %s: job %s runs once for every %s, listed by a registry module's Tenants: make one the registry with scaffold tenants <module>",
					m, j.Name, tenant)
			}
		}
		if info.perTenant() && m != p.registry {
			listMods[m] = true
		}
		g[m] = info.deps
		// A module needs the database for its store, its inbox, its jobs or the
		// outbox of events another module handles: an inbox takes only events
		// with an outbox's ID. Events no module handles need none.
		dbMods[m] = pg && (info.ownsData() || len(info.events) > 0 && subscribed[m])
		if pg && (len(info.subs) > 0 || len(info.jobs) > 0) {
			queueMods[m] = true
		}
		for _, from := range info.subs {
			n.subscribers[from] = append(n.subscribers[from], m)
		}
		if info.http {
			serving = append(serving, m)
		}
		if info.worker || queueMods[m] || (dbMods[m] && len(info.events) > 0) {
			working = append(working, m)
		}
		if slices.ContainsFunc(info.jobs, func(j jobInfo) bool { return j.SharedLimit != "" }) {
			sharedMods[m] = true
		}
		if pg && info.store {
			storeMods[m] = true
		}
		if dbMods[m] && len(info.events) > 0 {
			relays = true // its relay listens for the events it records
		}
		if info.crossTenant {
			crossMods[m] = true
		}
		// The settings the service reads for m: its app's, its gateways' and
		// stand-ins' own, and its worker's.
		var testFields []settingInfo
		owned := []*settingsInfo{info.settings, info.workerNew.Own, info.httpNew.Own, info.jobSettings}
		if info.workerNew.Own != nil {
			testFields = append(testFields, info.workerNew.Own.Fields...)
		}
		if info.httpNew.Own != nil {
			testFields = append(testFields, info.httpNew.Own.Fields...)
		}
		for _, g := range info.gateways {
			owned = append(owned, g.Own)
			if g.Own != nil {
				testFields = append(testFields, g.Own.Fields...)
			}
			if g.Standin != nil {
				owned = append(owned, g.Standin.Own)
			}
		}
		for _, o := range owned {
			if o == nil {
				continue
			}
			for _, s := range o.Fields {
				if err := checkSharedRead(s, varOf, platformOf); err != nil {
					return nil, seeDocs("config", err)
				}
				if _, ok := sharedPlatform[s.Var]; ok {
					sharedFromPlatform[s.Var] = true
				}
				if _, ok := varOf[s.Var]; !ok {
					varOf[s.Var] = s
				}
			}
		}
		if info.configured() {
			setMods[m] = true
			gateways[m] = info.gateways
			if info.settings != nil {
				testFields = append(slices.Clone(info.settings.Fields), testFields...)
			}
			if err := p.ensureTestEnv(m, testFields); err != nil {
				return nil, err
			}
		}
		if info.objects && !objStore {
			return nil, fmt.Errorf("module %s has an objects adapter, which keeps its objects in the object store: scaffold enable storage", m)
		}
		objMods[m] = info.objects
		if info.tickets {
			if tenant == "" {
				return nil, fmt.Errorf("module %s seals tickets (internal/app/tickets.go), which bring work back to the tenant they were sealed in: enable tenancy", m)
			}
			ticketMods[m] = true
		}
		if info.jobStats {
			if !pg {
				return nil, fmt.Errorf("module %s reads the job queues (internal/app/jobstats.go), which are PostgreSQL's: scaffold enable postgres", m)
			}
			watchMods[m] = true
		}
		if info.cli {
			cliMods[m] = true
		}
		scopes, err := p.scopesOf(m)
		if err != nil {
			return nil, err
		}
		if len(scopes) > 0 && !auth {
			return nil, fmt.Errorf("module %s declares scopes (%s), which the auth middleware checks: enable auth", m, scopes[0].Value)
		}
		if err := p.syncModule(info, dbMods[m]); err != nil {
			return nil, err
		}
	}
	return &wiring{objMods: objMods, ticketMods: ticketMods, sharedMods: sharedMods, watchMods: watchMods, crossMods: crossMods, cliMods: cliMods,
		listMods: listMods, queueMods: queueMods, dbMods: dbMods, storeMods: storeMods, setMods: setMods, g: g, relays: relays, gateways: gateways,
		n: n, serving: serving, working: working, sharedFromPlatform: sharedFromPlatform}, nil
}

// wire orders the modules and returns what the root's templates see, and
// the modules with a store, in order.
func (p *project) wire(w *wiring, c capabilities) (data, []string, error) {
	tenant, pg, auth, objStore, errReports, specs := c.tenant, c.postgres, c.auth, c.storage, c.sentry, c.api
	g, dbMods, storeMods, objMods, listMods, cliMods, n := w.g, w.dbMods, w.storeMods, w.objMods, w.listMods, w.cliMods, w.n
	serving, working := w.serving, w.working
	relays, queueMods, setMods, gateways := w.relays, w.queueMods, w.setMods, w.gateways
	ticketMods, watchMods, sharedMods, crossMods, sharedFromPlatform := w.ticketMods, w.watchMods, w.sharedMods, w.crossMods, w.sharedFromPlatform
	order, err := g.order()
	if err != nil {
		return data{}, nil, err
	}
	var withStore, withObjects []string
	for _, m := range order {
		if !dbMods[m] {
			delete(dbMods, m)
		}
		if storeMods[m] {
			withStore = append(withStore, m)
		}
		if objMods[m] {
			withObjects = append(withObjects, m)
		}
	}
	if tenant != "" {
		if err := p.syncTenancy(withStore, withObjects); err != nil {
			return data{}, nil, err
		}
	}
	for m, ok := range objMods {
		if !ok {
			delete(objMods, m)
		}
	}
	if len(listMods) > 0 {
		working = append(working, p.registry) // it lists the tenants of the others' jobs
	}
	if p.gate {
		serving = append(serving, p.registry) // it says which tenants are read-only
	}
	commandNeeds := map[string][]string{}
	for m := range cliMods {
		commandNeeds[m] = n.of([]string{m}, false)
	}
	d := data{RouteNeeds: n.of(serving, false), WorkNeeds: n.of(working, true), CommandNeeds: commandNeeds, Imp: p.modPath, Order: order, DepsOf: g, Postgres: pg, Relays: relays, Gate: p.gate, Auth: auth, Tenant: tenant, DBMods: dbMods, QueueMods: queueMods, StoreMods: storeMods, SetMods: setMods, GatewaysOf: gateways,
		Registry: p.registry, ListMods: listMods, Announce: announceJob(tenant), Storage: objStore, ObjMods: objMods, TicketMods: ticketMods, WatchMods: watchMods, SharedMods: sharedMods, CrossMods: crossMods, CLIMods: cliMods, Sentry: errReports, OpenAPI: specs}
	for _, v := range slices.Sorted(maps.Keys(sharedFromPlatform)) {
		d.SharedPlatform = append(d.SharedPlatform, sharedVar{v, sharedPlatform[v].field})
	}
	return d, withStore, nil
}

// syncRoot writes the root's generated files, then those read from every
// other file.
func (p *project) syncRoot(d data, mods, withStore []string, c capabilities) error {
	pg, auth := c.postgres, c.auth
	root := func(name string) string { return p.file("internal", "root", name) }
	if err := p.generate(root("modules_gen.go"), "root", tmplRootGen, d); err != nil {
		return err
	}
	if declared, err := declaresFunc(p.file("internal", "root"), "safeKeys"); err != nil {
		return err
	} else if !declared {
		if err := p.create(root("telemetry.go"), "root_telemetry", tmplRootTelemetry, nil); err != nil {
			return err
		}
	}
	if err := p.generate(root("platform_gen.go"), "root_platform", tmplRootPlatformGen, d); err != nil {
		return err
	}
	if err := p.generate(root("settings_gen.go"), "root_settings", tmplRootSettingsGen, d); err != nil {
		return err
	}
	if err := p.generate(root("configfortest_gen_test.go"), "root_configfortest", tmplRootConfigForTestGen, d); err != nil {
		return err
	}
	if p.registry != "" {
		if err := p.generate(root("tenants_gen.go"), "root_tenants", tmplRootTenantsGen, d); err != nil {
			return err
		}
	}
	if pg {
		if err := p.generate(root("migrate_gen.go"), "root_migrate", tmplRootMigrateGen, d); err != nil {
			return err
		}
		if err := p.syncPostgres(mods, withStore); err != nil {
			return err
		}
	}
	if err := p.syncErrors(mods); err != nil {
		return err
	}
	if auth {
		if err := p.syncScopes(mods); err != nil {
			return err
		}
	}
	// Last: its tables are read from every other file.
	if err := p.syncArchtest(); err != nil {
		return err
	}
	// After the archtest it requires, whose golangci-lint version it names.
	return p.syncDevcontainer()
}

// ownsData reports whether the module keeps data of its own with postgres:
// a store, an inbox or jobs, and not only the outbox of its events.
func (i moduleInfo) ownsData() bool {
	return i.store || len(i.subs) > 0 || len(i.jobs) > 0
}

// subscribed are the modules whose events another module has an adapter for.
func (p *project) subscribed(mods []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, m := range mods {
		adapters, err := filesIn(p.moduleFile(m, "internal", "adapter"), "*events")
		if err != nil {
			return nil, err
		}
		for _, a := range adapters {
			out[strings.TrimSuffix(filepath.Base(a), "events")] = true
		}
	}
	return out, nil
}

// declaresAny reports whether a hand-written file of the package in dir
// declares a type, function, variable or constant of one of names.
func declaresAny(dir string, names ...string) (bool, error) {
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
			var declared []*ast.Ident
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil {
					declared = append(declared, d.Name)
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						declared = append(declared, s.Name)
					case *ast.ValueSpec:
						declared = append(declared, s.Names...)
					}
				}
			}
			if slices.ContainsFunc(declared, func(n *ast.Ident) bool { return slices.Contains(names, n.Name) }) {
				return true, nil
			}
		}
	}
	return false, nil
}

func (p *project) syncModule(info moduleInfo, db bool) error {
	m := info.name
	// A module with only an outbox may have declared these names from before
	// it had one: it goes without the ports, which it does not need.
	dbPorts := db
	if db && !info.ownsData() {
		taken, err := declaresAny(p.moduleFile(m, "internal", "app"), "Tx", "Once", "Limits")
		if err != nil {
			return err
		}
		dbPorts = !taken
	}
	var ports []string
	if info.store {
		ports = append(ports, "Store")
	}
	if info.objects {
		ports = append(ports, "Objects")
	}
	for _, d := range info.deps {
		ports = append(ports, exported(d))
	}
	if len(info.events) > 0 {
		ports = append(ports, "Events")
	}
	if len(info.jobs) > 0 {
		ports = append(ports, "Jobs")
	}
	if dbPorts {
		ports = append(ports, "Tx", "Once", "Limits")
	}
	for _, g := range info.gateways {
		ports = append(ports, g.Port)
	}
	if info.tickets {
		ports = append(ports, "Tickets")
	}
	if info.jobStats {
		ports = append(ports, "JobStats")
	}
	if info.settings != nil {
		ports = append(ports, "Settings")
	}
	seen := map[string]bool{"Logger": true} // Ports.Logger, the module's logger
	for _, port := range ports {
		if seen[port] {
			return seeDocs("gateways", fmt.Errorf("module %s: two ports are named %s (a gateway and a dependency, or a structure port): rename the gateway", m, port))
		}
		seen[port] = true
	}
	perTenant := info.perTenant()
	d := data{
		Imp: p.modPath, M: m, Tenant: p.tenant, PerTenant: perTenant, IsRegistry: m == p.registry, Registry: p.registry, Gate: p.gate,
		Announce: announceJob(p.tenant),
		HTTP:     info.http, Store: info.store, DB: db, DBPorts: dbPorts, Worker: info.worker, Objects: info.objects, CLI: info.cli, CLIInput: info.cliInput, Tickets: info.tickets, JobStats: info.jobStats,
		CrossTenant: info.crossTenant,
		Relay:       db && len(info.events) > 0,
		Queue:       db && (len(info.subs) > 0 || len(info.jobs) > 0),
		Jobs:        info.jobs,
		HasSettings: info.settings != nil,
		Configured:  info.configured(),
		Standins:    slices.ContainsFunc(info.gateways, func(g adapterNew) bool { return g.Standin != nil }),
		Gateways:    info.gateways,
		WorkerNew:   info.workerNew,
		HTTPNew:     info.httpNew,
		NewErr: info.workerNew.Err || info.httpNew.Err || slices.ContainsFunc(info.gateways, func(g adapterNew) bool {
			return g.Err || (g.Standin != nil && g.Standin.Err)
		}),
		Events: info.events, Deps: info.deps, Subs: info.subs, Ports: ports,
	}
	if err := p.generate(p.moduleFile(m, "internal", "app", "ports_gen.go"), "ports_gen", tmplPortsGen, d); err != nil {
		return err
	}
	if err := p.generate(p.moduleFile(m, "assembly", "assembly_gen.go"), "assembly_gen", tmplAssemblyGen, d); err != nil {
		return err
	}
	pub := p.moduleFile(m, "internal", "adapter", "publisher")
	if len(info.events) > 0 {
		tmpl := tmplPublisherGen
		if db {
			tmpl = tmplPublisherOutboxGen
		}
		if err := p.generate(filepath.Join(pub, "publisher_gen.go"), "publisher_gen", tmpl, d); err != nil {
			return err
		}
	}
	for _, from := range info.subs {
		dir := p.moduleFile(m, "internal", "adapter", from+"events")
		evs, err := p.convertedEvents(m, from)
		if err != nil {
			return err
		}
		sd := data{Imp: p.modPath, M: m, From: from, Evs: evs}
		tmpl := tmplSubscribeGen
		if db {
			tmpl = tmplSubscribeInboxGen
		}
		if err := p.generate(filepath.Join(dir, "subscribe_gen.go"), "subscribe_gen", tmpl, sd); err != nil {
			return err
		}
	}
	if len(info.jobs) > 0 {
		if err := p.generate(p.moduleFile(m, "internal", "adapter", "jobs", "jobs_gen.go"), "jobs_gen", tmplJobsGen, d); err != nil {
			return err
		}
	}
	if d.IsRegistry {
		if err := p.generate(p.moduleFile(m, "internal", "app", "announce_gen.go"), "announce_gen", tmplAnnounceGen, d); err != nil {
			return err
		}
	}
	if d.Configured {
		if s := info.settings; s != nil {
			d.Settings, d.Validate = s.Fields, s.Validate
		}
		d.SettingsCheck = d.Validate || (info.workerNew.Own != nil && info.workerNew.Own.Validate) || (info.httpNew.Own != nil && info.httpNew.Own.Validate)
		for _, g := range info.gateways {
			if (g.Own != nil && g.Own.Validate) || (g.Standin != nil && g.Standin.Own != nil && g.Standin.Own.Validate) {
				d.SettingsCheck = true
			}
		}
		for _, o := range info.owned() {
			for _, s := range o.Fields {
				if s.Secret && !slices.Contains(d.SecretVars, s.Var) {
					d.SecretVars = append(d.SecretVars, s.Var)
				}
			}
		}
		if err := p.generate(p.moduleFile(m, "assembly", "settings_gen.go"), "settings_gen", tmplAssemblySettingsGen, d); err != nil {
			return err
		}
	} else if err := p.remove(p.moduleFile(m, "assembly", "settings_gen.go")); err != nil {
		return err
	}
	return nil
}

// ownPool finds a hand-written mention of pgx's pool type: a module gets a
// handle on the process's one pool, *postgres.DB, never a pool.
var ownPool = regexp.MustCompile(`\*pgxpool\.Pool\b`)

// noOwnPools refuses module m's hand-written Go files that mention
// *pgxpool.Pool: projects made before the process had one pool wrote it in
// their store.
func (p *project) noOwnPools(m string) error {
	return filepath.WalkDir(p.moduleFile(m), func(name string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_gen.go") || strings.HasSuffix(name, "_gen_test.go") {
			return err
		}
		src, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if loc := ownPool.FindIndex(src); loc != nil {
			rel, err := filepath.Rel(p.root, name)
			if err != nil {
				return err
			}
			line := 1 + bytes.Count(src[:loc[0]], []byte("\n"))
			return fmt.Errorf("%s:%d: *pgxpool.Pool: a module gets a handle on the process's one pool, not a pool of its own: write *postgres.DB (import %q), and drop the pgxpool import", rel, line, p.modPath+"/internal/platform/postgres")
		}
		return nil
	})
}

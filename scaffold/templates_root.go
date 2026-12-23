package main

const tmplRootGen = `package root

import (
	"context"
	"log/slog"
{{- if .Order}}
	"maps"
{{- end}}
	"net/http"
{{- if .DBMods}}
	"fmt"
{{- end}}

	"{{.Imp}}/internal/platform/eventbus"
{{- if or .WatchMods .ListMods .SharedMods}}
	"{{.Imp}}/internal/platform/jobqueue"
{{- end}}
	"{{.Imp}}/internal/platform/lifecycle"
{{- if .DBMods}}
	"{{.Imp}}/internal/platform/postgres"
{{- end}}
{{- if .ObjMods}}
	"{{.Imp}}/internal/platform/storage"
{{- end}}
{{- range .Order}}
	{{.}}assembly "{{$.Imp}}/internal/modules/{{.}}/assembly"
{{- end}}
)

// neededModules are the modules a process builds, with their settings and
// gateways: every one in a process that runs everything; else those whose
// routes it serves (routes), whose background work it runs (worker), or
// whose command it runs (command, a module), with the modules they call,
// directly or not, and those that handle the events it delivers.
func neededModules(worker, routes bool, command string) map[string]bool {
	var names []string
	switch {
	case command != "":
		names = map[string][]string{
{{- range .Order}}{{if index $.CLIMods .}}
			"{{.}}": { {{- range index $.CommandNeeds .}}"{{.}}", {{end -}} },
{{- end}}{{end}}
		}[command]
	case worker == routes:
		names = []string{ {{- range .Order}}"{{.}}", {{end -}} }
	case routes:
		names = []string{ {{- range .RouteNeeds}}"{{.}}", {{end -}} }
	default:
		names = []string{ {{- range .WorkNeeds}}"{{.}}", {{end -}} }
	}
	needed := map[string]bool{}
	for _, m := range names {
		needed[m] = true
	}
	return needed
}

// buildModules builds the modules the process needs (neededModules), each
// after the modules it depends on, gives each its resources and its
// dependencies as their contract interfaces, and registers their routes on
// mux. It returns what root needs of the built modules; when it fails, it
// has released what it opened.
func buildModules(ctx context.Context, cfg Config, logger *slog.Logger, bus *eventbus.Bus, mux *http.ServeMux) (_ *modules, err error) {
	var closers []func()
	release := func() {
		for i := len(closers) - 1; i >= 0; i-- {
			closers[i]()
		}
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	ready := map[string]func(context.Context) error{}
	commands := map[string]map[string]command{}
	var runs []func(context.Context) error
{{- if .Order}}
	worker, routes := cfg.runs()
	needed := neededModules(worker, routes, cfg.command)
{{- end}}
{{- if .DBMods}}
	// One pool for the process: every module checks out from it, as its
	// own role (postgres.Pool.Module), split by what PROCESS runs, so
	// background work never takes the connections requests wait for.
	pool, err := postgres.OpenFor(ctx, cfg.Platform.DatabaseURL, postgres.Uses{Requests: cfg.Process.serves(), Background: cfg.Process.works(){{if .Relays}}, Listener: cfg.Process.works(){{end}}, Timeouts: cfg.Platform.DatabaseTimeouts})
	if err != nil {
		return nil, err
	}
	closers = append(closers, pool.Close)
	ready["database"] = pool.Ping
{{- end}}
{{- if .ObjMods}}
	// One client of the object store for the process; each module gets a
	// handle on it under its own prefix (storage.Client.Module).
	objectStore, err := storage.Open(ctx, cfg.Platform.StorageURL)
	if err != nil {
		return nil, err
	}
	// The bucket, reached now: a wrong URL, key or bucket stops the service.
	if err := objectStore.Check(ctx); err != nil {
		return nil, err
	}
	ready["storage"] = objectStore.Check
	// The bucket's own settings, which the deployment sets: a warning for
	// each that is not as the storage package expects (storage.Audit).
	if audit, err := objectStore.Audit(ctx); err != nil {
		logger.Warn("object store: the bucket's settings could not be read", "error", err)
	} else {
		if audit.Versioned {
			logger.Warn("object store: the bucket is versioned, so a delete keeps the object's data")
		}
		if !audit.DropsAbandonedUploads {
			logger.Warn("object store: no lifecycle rule drops abandoned uploads in parts (AbortIncompleteMultipartUpload), so their parts stay")
		}
	}
{{- end}}
{{- if .SharedMods}}
	// The limits jobs of several kinds, of any module, share in this process.
	sharedLimits := jobqueue.NewSharedLimits()
{{- end}}
{{- if .WatchMods}}
	// Every module's job queue, for the modules that read them (scaffold
	// job-stats): each counts its own, as its own role, in its own schema.
	jobStats := &jobqueue.Watched{}
{{- end}}
{{range .Order}}
{{- if index $.DBMods .}}
	{{.}}DB := pool.Module("{{.}}")
	// A first connection as the module, now: a login with rights of its
	// own, or one cmd/migrate has not granted the module's role, stops the
	// service.
	if err := {{.}}DB.Ping(ctx); err != nil {
		return nil, fmt.Errorf("module {{.}}: %w", err)
	}
{{- end}}
{{- if and $.WatchMods (index $.QueueMods .)}}
	jobStats.Add(jobqueue.New({{.}}DB, logger, cfg.Platform.JobPollInterval).Stats)
{{- end}}
	var {{.}}Mod *{{.}}assembly.Module
	if needed["{{.}}"] {
	{{.}}Mod, err = {{.}}assembly.New({{.}}assembly.Resources{Logger: logger, Bus: bus{{if index $.DBMods .}}, DB: {{.}}DB{{end}}{{if index $.QueueMods .}}, PollInterval: cfg.Platform.JobPollInterval, StopTimeout: cfg.Stopping.Timeout{{end}}{{if index $.SetMods .}}, Settings: cfg.Modules.{{.}}{{end}}{{if index $.ObjMods .}}, Storage: objectStore.Module("{{.}}", {{if $.Tenant}}{{.}}assembly.GlobalObjects(){{else}}nil{{end}}){{end}}{{if index $.TicketMods .}}, Tickets: cfg.Platform.Tickets.For("{{.}}"){{end}}{{if index $.WatchMods .}}, JobStats: jobStats{{end}}{{if index $.SharedMods .}}, SharedLimits: sharedLimits{{end}}}, {{.}}assembly.Deps{
	{{- range (index $.DepsOf .)}}
		{{exported .}}: {{.}}Mod.Service(),
	{{- end}}
	})
	if err != nil {
		return nil, err
	}
	closers = append(closers, func() {
		if err := {{.}}Mod.Close(); err != nil {
			logger.Error("close module {{.}}", "error", err)
		}
	})
	maps.Copy(ready, {{.}}Mod.ReadyChecks())
	commands["{{.}}"] = {{.}}Mod.Commands()
	runs = append(runs, {{.}}Mod.Run)
	}
{{- end}}
{{- if .SharedMods}}
	if err := sharedLimits.Err(); err != nil {
		return nil, err
	}
{{- end}}
{{range .Order}}
	if {{.}}Mod != nil {
		{{.}}Mod.RegisterRoutes(mux)
	}
{{- end}}
{{- range .Order}}{{if index $.ListMods .}}
	if {{.}}Mod != nil && {{$.Registry}}Mod != nil {
		// {{.}}'s own list of {{$.Tenant}}s, kept as the registry lists them.
		runs = append(runs, func(ctx context.Context) error {
			return jobqueue.KeepTenants(ctx, {{.}}DB, {{$.Registry}}Mod.Tenants, logger)
		})
	}
{{- end}}{{end}}
	built := &modules{run: func(ctx context.Context) error { return lifecycle.Group(ctx, runs...) }, close: release, ready: ready, commands: commands}
{{- if .Gate}}
	if {{.Registry}}Mod != nil {
		built.readOnly = {{.Registry}}Mod.ReadOnly
	}
{{- end}}
	return built, nil
}

// helpCommands are the modules' commands, built with no service and no
// configuration: enough to list them, and to run one given -h to print its
// flags.
func helpCommands(logger *slog.Logger) map[string]map[string]command {
	return map[string]map[string]command{
{{- range .Order}}{{if index $.CLIMods .}}
		"{{.}}": {{.}}assembly.HelpCommands(logger),
{{- end}}{{end}}
	}
}
`

// tmplRootTelemetry is internal/root/telemetry.go, written once.
const tmplRootTelemetry = `package root

// safeKeys are the attributes of this service's logs and spans that may be
// sent as they are to an error tracker or a collector outside the region its
// data stays in, besides the scaffold's own
// (go tool scaffold docs observability). Any other text, number, UUID or time is withheld there,
// and stays whole on stderr.
//
// Add the key of an attribute that never holds personal data or a customer's
// words: the ID of a thing ("order_id"), not of a person ("user_id").
func safeKeys() []string {
	return []string{}
}
`

const tmplRootPlatformGen = `package root

import (
	"context"
{{- if .Gate}}
	"fmt"
{{- end}}
	"log/slog"
	"net/http"
{{- if .Postgres}}
	"time"
{{- end}}
	"uuid"
{{if .Postgres}}
	"{{.Imp}}/internal/platform/postgres"
{{- end}}
{{if .Auth}}
	"{{.Imp}}/internal/platform/auth"
{{- end}}
	"{{.Imp}}/internal/platform/env"
	"{{.Imp}}/internal/platform/httpjson"
{{- if .OpenAPI}}
	"{{.Imp}}/internal/platform/openapi"
{{- end}}
{{- if .Sentry}}
	"{{.Imp}}/internal/platform/redact"
	"{{.Imp}}/internal/platform/sentry"
{{- end}}
{{- if .TicketMods}}
	"{{.Imp}}/internal/platform/ticket"
{{- end}}
{{- if .OpenAPI}}
	"{{.Imp}}/internal/wire/apispec"
{{- end}}
)

// PlatformConfig configures the capabilities the service has enabled
// (scaffold enable).
type PlatformConfig struct {
{{- if .Postgres}}
	// DatabaseURL is the database's postgres:// URL, as the service's
	// login (DATABASE_URL): a login with no rights of its own, which acts
	// as the module roles cmd/migrate grants it (postgres.Logins).
	DatabaseURL string
	// JobPollInterval is how often each module's jobs queued by another
	// process, or inside a transaction, are looked for (JOB_POLL_INTERVAL).
	JobPollInterval time.Duration
	// DatabaseTimeouts are what PostgreSQL ends (DATABASE_*_TIMEOUT).
	DatabaseTimeouts postgres.Timeouts
{{- end}}
{{- if .Auth}}
	// Auth says which tokens the service accepts (AUTH_*).
	Auth auth.Config
{{- end}}
{{- if .Storage}}
	// StorageURL is the object store's s3:// URL (STORAGE_URL): see
	// storage.Open.
	StorageURL string
{{- end}}
{{- if .TicketMods}}
	// Tickets are the keys sealing the modules' tickets (TICKET_KEYS):
	// each module seals with its own, derived from them (Keys.For).
	Tickets *ticket.Keys
{{- end}}
{{- if .Sentry}}
	// Sentry says where the service reports its errors (SENTRY_*).
	Sentry sentry.Config
{{- end}}
}

// loadPlatformConfig reads the capabilities' configuration, recording
// problems in r.
func loadPlatformConfig(r *env.Reader) PlatformConfig {
{{- if .TicketMods}}
	r.Secret("TICKET_KEYS")
{{- end}}
	return PlatformConfig{
{{- if .Postgres}}
		DatabaseURL:     env.Required(r, "DATABASE_URL", env.String),
		JobPollInterval: env.Default(r, "JOB_POLL_INTERVAL", "1s", env.PositiveDuration),
		DatabaseTimeouts: readDatabaseTimeouts(r),
{{- end}}
{{- if .Auth}}
		Auth: auth.ReadConfig(r),
{{- end}}
{{- if .Storage}}
		StorageURL: env.Required(r, "STORAGE_URL", env.String),
{{- end}}
{{- if .TicketMods}}
		Tickets: env.Required(r, "TICKET_KEYS", ticket.ParseKeys),
{{- end}}
{{- if .Sentry}}
		Sentry: sentry.Config{
			DSN:         env.Default(r, "SENTRY_DSN", "", sentry.ParseDSN),
			Environment: env.Default(r, "SENTRY_ENVIRONMENT", "", env.String),
			Release:     env.Default(r, "SENTRY_RELEASE", "", env.String),
			Policy:      redact.Policy{InRegion: env.Default(r, "SENTRY_IN_REGION", "false", env.Bool)},
		},
{{- end}}
	}
}
{{if .Postgres}}
// readDatabaseTimeouts reads what PostgreSQL ends: a statement that runs too
// long, a transaction left open.
func readDatabaseTimeouts(r *env.Reader) postgres.Timeouts {
	return postgres.Timeouts{
		Statement:       env.Default(r, "DATABASE_STATEMENT_TIMEOUT", "30s", env.Duration),
		Background:      env.Default(r, "DATABASE_BACKGROUND_STATEMENT_TIMEOUT", "5m", env.Duration),
		IdleTransaction: env.Default(r, "DATABASE_IDLE_TRANSACTION_TIMEOUT", "1m", env.Duration),
	}
}
{{end}}
{{- if .Sentry}}
// reportErrors returns logger, also reporting every record at ERROR or above
// to Sentry when SENTRY_DSN is set (enable sentry), and a function sending
// what is left to report when the service stops.
func reportErrors(cfg Config, logger *slog.Logger) (*slog.Logger, func(), error) {
	sc := cfg.Platform.Sentry
	if sc.Release == "" {
		sc.Release = cfg.Build.Release()
	}
	sc.Policy.Keys = cfg.SafeKeys
	r, err := sentry.New(sc, cfg.Telemetry.ServiceName, string(cfg.Process))
	if err != nil {
		return nil, nil, err
	}
	return slog.New(r.Handler(logger.Handler())), func() { r.Close(shutdownTimeout) }, nil
}
{{- else}}
// reportErrors returns logger, and a function sending what is left to
// report when the service stops. The service reports its errors only by
// logging them (scaffold enable sentry), so it is logger itself.
func reportErrors(_ Config, logger *slog.Logger) (*slog.Logger, func(), error) {
	return logger, func() {}, nil
}
{{- end}}
{{if .Auth}}
// protect returns the handler serving mux's routes to authenticated
// requests (enable auth), the background work that needs while the
// routes are served: fetching the issuer's keys, and the readiness check
// that says they are loaded.{{if .Gate}} A request that may
// write in a read-only {{.Tenant}} is refused, but on the operations the API
// specs keep open (scaffold tenant-gate).{{end}}
func protect(cfg PlatformConfig, logger *slog.Logger, mux *http.ServeMux, {{if .Gate}}readOnly{{else}}_{{end}} func(context.Context, uuid.UUID) error) (http.Handler, func(context.Context) error, func(context.Context) error, error) {
	a, err := auth.New(cfg.Auth, logger)
	if err != nil {
		return nil, nil, nil, err
	}
{{- if .Gate}}
	open, err := openapi.OpenWhenReadOnly(apispec.Specs())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("api specs: %w", err)
	}
	a.GateWrites(readOnly, open)
{{- end}}
	return a.Handler(mux), a.Run, a.Ready, nil
}

// handlePublic registers a route of the root's own, GET /healthz, on mux,
// open to every request.
func handlePublic(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	mux.Handle(pattern, auth.Public(h))
}
{{- else}}
// protect returns the handler serving mux's routes, the background work
// that needs, and its readiness check. The service authenticates no request
// (scaffold enable auth), so it is mux itself, answering a request no route
// matches with a problem, and there is no work and no check.
func protect(_ PlatformConfig, _ *slog.Logger, mux *http.ServeMux, _ func(context.Context, uuid.UUID) error) (http.Handler, func(context.Context) error, func(context.Context) error, error) {
	return httpjson.Routes(mux), func(context.Context) error { return nil }, nil, nil
}

// handlePublic registers a route of the root's own, GET /healthz, on mux,
// open to every request: without auth, every route is.
func handlePublic(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	mux.Handle(pattern, h)
}
{{- end}}
{{if .OpenAPI}}
// bodySchemas returns what checks the request bodies httpjson.Decode reads:
// the service's API specs (api/openapi, enable openapi), each body against
// the schema of its route's operation.
func bodySchemas() (httpjson.Schemas, error) {
	api, err := openapi.Load(apispec.Specs())
	if err != nil {
		return nil, err
	}
	return api, nil
}
{{- else}}
// bodySchemas returns what checks the request bodies httpjson.Decode reads.
// The service has no API specs (scaffold enable openapi), so there is
// nothing, and a handler checks its bodies itself.
func bodySchemas() (httpjson.Schemas, error) {
	return nil, nil
}
{{- end}}
`

// tmplRootConfigForTestGen gives the root's tests a Config that lets Run
// start: with postgres, a database of the test's own with every module
// migrated, since a module's inbox or jobs connect to it at start.
const tmplRootConfigForTestGen = `package root

import (
{{- if .Postgres}}
	"log/slog"
{{- end}}
	"testing"

	"{{.Imp}}/internal/platform/env"
{{- if .Auth}}
	"{{.Imp}}/internal/platform/auth/authtest"
{{- end}}
{{- if .Postgres}}
	"{{.Imp}}/internal/platform/postgres/postgrestest"
{{- end}}
{{- if .Storage}}
	"{{.Imp}}/internal/platform/storage/storagetest"
{{- end}}
{{- if .TicketMods}}
	"{{.Imp}}/internal/platform/ticket/tickettest"
{{- end}}
{{- range .Order}}{{if index $.SetMods .}}
	"{{$.Imp}}/internal/modules/{{.}}/{{.}}test"
{{- end}}{{end}}
)

// ConfigForTest returns the Config that tests of the whole service run with.
{{- if .Postgres}}
// Its DatabaseURL names a new database of the test's own, as its service
// login, with every module's schema migrated by its migrate login, dropped
// when t ends. Without a PostgreSQL server t fails (see
// postgrestest.Database).
{{- end}}
{{- if .Storage}}
// Its StorageURL is a prefix of the test's own in the test store's bucket
// (TEST_STORAGE_URL, else storagetest's container), emptied when t ends
// (see storagetest.URL).
{{- end}}
{{- if .Auth}}
// Its Auth accepts the tokens of a new authtest.Issuer; to send tokens, set
// it to the Config of an Issuer of the test's own.
{{- end}}
{{- if .TicketMods}}
// Its Tickets are a key of the test's own (tickettest.Keys).
{{- end}}
{{- if .SetMods}}
// Its Modules are read, with the same checks as when the service starts,
// from the variables each module's test-support package gives
// (<module>test.Env), those this process reads (PROCESS, STANDINS); a
// required one missing fails t, and so does a shared
// variable two of them give different values{{if .SharedPlatform}}. The platform's variables a
// module's shared setting reads are the platform's values here{{end}}.
{{- end}}
//
// The rest is what a process with no variable set has, listening on a free
// port. Set gives a variable another value: a module's setting, one of the
// service's own (PROCESS, SHUTDOWN_TIMEOUT){{if .Postgres}}, JOB_POLL_INTERVAL, DATABASE_STATEMENT_TIMEOUT{{end}}; one that nothing
// reads fails t.
func ConfigForTest(t testing.TB, set ...Variable) Config {
	t.Helper()
	given, read := map[string]string{"HTTP_ADDR": "127.0.0.1:0"}, map[string]bool{"HTTP_ADDR": true}
	for _, v := range set {
		given[v.Name] = v.Value
	}
	getenv := func(name string) string {
		read[name] = true
		return given[name]
	}
	r := env.NewReader(getenv)
	cfg := readOwnConfig(r)
{{- if .Postgres}}
	cfg.Platform.JobPollInterval = env.Default(r, "JOB_POLL_INTERVAL", "1s", env.PositiveDuration)
	cfg.Platform.DatabaseTimeouts = readDatabaseTimeouts(r)
	logins := postgrestest.Database(t)
	cfg.Platform.DatabaseURL = logins.Service
	if err := migrateModules(t.Context(), logins, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
{{- end}}
{{- if .Auth}}
	cfg.Platform.Auth = authtest.New(t).Config()
{{- end}}
{{- if .Storage}}
	cfg.Platform.StorageURL = storagetest.URL(t)
{{- end}}
{{- if .TicketMods}}
	cfg.Platform.Tickets = tickettest.Keys(t)
{{- end}}
	if err := r.Err(); err != nil {
		t.Fatalf("the variables the test sets: %v", err)
	}
{{- if .SetMods}}
	vars := map[string]string{}
{{- if .SharedPlatform}}
	mergeEnv(t, vars, "the platform's configuration", map[string]string{
{{- range .SharedPlatform}}
		"{{.Var}}": cfg.Platform.{{.Field}},
{{- end}}
	})
{{- end}}
{{- range .Order}}{{if index $.SetMods .}}
	mergeEnv(t, vars, "{{.}}test.Env", {{.}}test.Env(t))
{{- end}}{{end}}
	moduleEnv := func(name string) string {
		if v, ok := given[name]; ok {
			read[name] = true
			return v
		}
		return vars[name]
	}
	worker, routes := cfg.runs()
	modules, err := loadModuleSettings(moduleEnv, cfg.Standins, worker, routes)
	if err != nil {
		t.Fatalf("the modules' settings for tests, from each module's <module>test.Env: %v", err)
	}
	cfg.Modules = modules
	// A test may set what only another process reads: no mistake.
	if _, err := loadModuleSettings(moduleEnv, nil, true, true); err != nil {
		t.Logf("settings another process reads: %v", err)
	}
{{- end}}
	for name := range given {
		if !read[name] {
			t.Fatalf("root.Set(%q): no module's setting and nothing of the service's own reads it; change the platform's configuration on the Config itself (cfg.Platform)", name)
		}
	}
	return cfg
}

// Variable is an environment variable a test sets (Set).
type Variable struct{ Name, Value string }

// Set has ConfigForTest read the variable name as value:
//
//	cfg := root.ConfigForTest(t, root.Set("PROCESS", "worker"), root.Set("ORDERS_MAX_ITEMS", "3"))
func Set(name, value string) Variable { return Variable{Name: name, Value: value} }
{{- if .SetMods}}

// mergeEnv adds vars, which from gives, to all; a variable already there
// with another value fails t: a shared variable has one value.
func mergeEnv(t testing.TB, all map[string]string, from string, vars map[string]string) {
	t.Helper()
	for name, v := range vars {
		if old, ok := all[name]; ok && old != v {
			t.Fatalf("%s gives %s another value than an earlier one: a shared variable has one value", from, name)
		}
		all[name] = v
	}
}
{{- end}}
`

const tmplRootSettingsGen = `package root

import (
	"{{.Imp}}/internal/platform/env"
{{- range .Order}}{{if index $.SetMods .}}
	{{.}}assembly "{{$.Imp}}/internal/modules/{{.}}/assembly"
{{- end}}{{end}}
)

// ModuleSettings are the settings of every module that declares some, in its
// app's settings.go.
type ModuleSettings struct {
{{- range .Order}}{{if index $.SetMods .}}
	{{.}} {{.}}assembly.Settings
{{- end}}{{end}}

	// Read are the variables they were read from, as they may be logged.
	Read []env.Setting
}

// gateways are the modules' gateways, by the names STANDINS and GET /readyz
// use (<module>/<gateway>): true for one with a stand-in.
func gateways() map[string]bool {
	return map[string]bool{
{{- range $m := .Order}}{{range index $.GatewaysOf $m}}
		"{{$m}}/{{.Name}}": {{if .Standin}}true{{else}}false{{end}},
{{- end}}{{end}}
	}
}

// loadModuleSettings reads the settings of the modules a serving process
// needs (neededModules) through getenv, as readModuleSettings does.
func loadModuleSettings(getenv func(string) string, standins []string, runsWorker, servesRoutes bool) (ModuleSettings, error) {
	return readModuleSettings(getenv, standins, runsWorker, servesRoutes, neededModules(runsWorker, servesRoutes, ""))
}

// readModuleSettings reads the settings of the needed modules through
// getenv, but those of the gateways standins replace, those of the workers
// unless runsWorker (this process runs them), and those of the HTTP APIs
// unless servesRoutes, and reports every problem it finds.
func readModuleSettings(getenv func(string) string, standins []string, runsWorker, servesRoutes bool, needed map[string]bool) (ModuleSettings, error) {
	var s ModuleSettings
{{- if .SetMods}}
	r, byModule := env.NewReader(getenv), standinsByModule(standins)
	var errs []error
{{- range .Order}}{{if index $.SetMods .}}
	if needed["{{.}}"] {
		{{.}}Settings, err := {{.}}assembly.LoadSettings(r.Nested(), byModule["{{.}}"], runsWorker, servesRoutes)
		s.{{.}} = {{.}}Settings
		errs = append(errs, err)
	}
{{- end}}{{end}}
	s.Read = r.Settings()
	return s, env.Join(errs...)
{{- else}}
	return s, nil
{{- end}}
}
`

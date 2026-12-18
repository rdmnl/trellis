package main

// Files the developer owns: scaffold creates them once, or appends one
// declaration to them, and never touches them again.

const tmplMain = `// Command {{.Service}} runs the service. Everything it does is in
// internal/root and the modules.
package main

import (
	"os"

	"{{.Imp}}/internal/root"
)

func main() { os.Exit(root.Main()) }
`

const tmplContract = `// Package {{.M}} is the contract of the {{.M}} module: everything other
// modules, and the module's own transports, may know about it.
//
// A contract holds only what could cross a network: data types, constants,
// sentinel errors, events (events.go) and the Service interface. It declares
// no function; its types' methods are only Error, String, Format, GoString,
// LogValue, IsZero, Equal, Is, As, Unwrap and the Marshal/Unmarshal/Append
// ones. It imports only kernel.
package {{.M}}

// Service is what the {{.M}} module does for others. Every method takes a
// context.Context first and returns an error last; its other parameters and
// results are data types of this contract or of kernel.
type Service interface {
	// Add the module's operations here; implement them in internal/app.
}
`

const tmplDomain = `// Package domain holds the {{.M}} module's business types and rules:
// entities, value objects, validation and state changes. It does no I/O and
// imports only kernel and the module's own contract.
package domain
`

const tmplService = `// Package app holds the {{.M}} module's use cases (service.go), the ports
// they work through (ports.go, ports_gen.go) and its reactions to other
// modules' events (handlers.go).
package app

import "{{.Imp}}/internal/modules/{{.M}}"

// Service implements {{.M}}.Service. Each method validates its input with the
// domain, works through s.ports, and returns the contract's types and
// sentinel errors.
type Service struct {
	ports Ports
}

var _ {{.M}}.Service = (*Service)(nil)

// NewService returns a Service working through ports. The assembly builds it.
func NewService(ports Ports) *Service {
	return &Service{ports: ports}
}
`

const tmplPorts = `package app

// This file declares the module's ports: the interfaces the Service needs
// from outside the module. scaffold adds one when it adds an adapter;
// add to it the methods the Service needs, and implement them in that
// adapter. Ports (ports_gen.go) has one field per port.
`

const tmplStorePort = `// Store keeps the {{.M}} module's data. The store adapter implements it.
type Store interface {
	// Add the methods the Service needs (Save, Get, ...).
}
`

const tmplDepPort = `// {{exported .To}} is what the {{.M}} module needs from the {{.To}} module, in
// this module's own terms. The {{.To}}client adapter implements it by calling
// {{.To}}.Service.
type {{exported .To}} interface {
	// Add the methods the Service needs.
}
`

const tmplHTTPAPI = `// Package httpapi serves the {{.M}} module's contract over HTTP/JSON. A
// handler decodes the request with httpjson.Decode, calls {{.M}}.Service,
// and answers any error with httpjson.Fail: a refusal the contract declares
// gets its kind's status and its code, anything else a logged 500.
//
// Errors and logging: go tool scaffold docs errors.{{if .Auth}} Who may call
// a route: go tool scaffold docs auth.{{end}}
package httpapi

import (
	"log/slog"
	"net/http"

	"{{.Imp}}/internal/modules/{{.M}}"
)

// Handler serves the {{.M}} module's endpoints.
type Handler struct {
	svc    {{.M}}.Service
	logger *slog.Logger
}

// New returns a Handler serving svc, logging the errors a client cannot act
// on to logger.
func New(svc {{.M}}.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux, as "METHOD /path" patterns.
{{- if .Auth}} Each
// says who may call it: auth.Required, with the scopes it needs;
// auth.Public, for anyone, a caller or not; or auth.Anonymous, for a route
// that reads no credential of the service's (signing in, a webhook).
func (h *Handler) Register(mux *http.ServeMux) {
	// mux.Handle("GET /{{.M}}/{id}", auth.Required(http.HandlerFunc(h.get), {{.M}}.ScopeRead))
}
{{- else}}
func (h *Handler) Register(mux *http.ServeMux) {
	// mux.HandleFunc("GET /{{.M}}/{id}", h.get)
}
{{- end}}
`

const tmplStore = `// Package store implements the {{.M}} module's Store port.
package store

import "{{.Imp}}/internal/modules/{{.M}}/internal/app"

// Store is the {{.M}} module's app.Store.
type Store struct{}

var _ app.Store = (*Store)(nil)

// New returns an empty Store.
func New() *Store {
	return &Store{}
}
`

const tmplClient = `// Package {{.To}}client implements the {{.M}} module's {{exported .To}} port by
// calling the {{.To}} module through its contract. It only forwards and
// converts: no business rule belongs here.
package {{.To}}client

import (
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/modules/{{.To}}"
)

// Client is the {{.M}} module's app.{{exported .To}}, backed by {{.To}}.Service.
type Client struct {
	svc {{.To}}.Service
}

var _ app.{{exported .To}} = (*Client)(nil)

// New returns a Client calling svc.
func New(svc {{.To}}.Service) *Client {
	return &Client{svc: svc}
}
`

const tmplEventsFile = `package {{.M}}

// This file declares the {{.M}} module's events: one struct type per event,
// and nothing else. The app publishes them through its Events port
// (ports_gen.go); other modules receive them on the platform event bus.
`

const tmplEvent = `// {{.Ev}} is an event of the {{.M}} module. Say when it is published; keep
// its fields data.
type {{.Ev}} struct {
	// Add the event's fields.
}
`

const tmplSubscriber = `package {{.From}}events

import (
	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// convert{{.Ev}} turns {{.From}}.{{.Ev}} into what the {{.M}} module's app
// needs, so that the app never depends on the {{.From}} contract. It only
// converts; subscribe_gen.go has the app handle the result.
func convert{{.Ev}}(e {{.From}}.{{.Ev}}) app.{{exported .From}}{{.Ev}} {
	return app.{{exported .From}}{{.Ev}}{}
}
`

const tmplHandlersFile = `package app

import "context"

// This file holds the Service's reactions to other modules' events. Each
// handler takes this module's own input type; the subscriber adapter converts
// the event into it.
`

const tmplHandler = `// {{exported .From}}{{.Ev}} is what the {{.M}} module needs to know when the
// {{.From}} module publishes {{.Ev}}.
type {{exported .From}}{{.Ev}} struct {
	// Add the fields this module needs.
}

// Handle{{exported .From}}{{.Ev}} reacts to the {{.From}} module's {{.Ev}}. It
// runs after the publisher's transaction, maybe more than once: keep it
// idempotent. With postgres, an error has it retried later, with backoff.
func (s *Service) Handle{{exported .From}}{{.Ev}}(ctx context.Context, e {{exported .From}}{{.Ev}}) error {
	return nil
}
`

// Files scaffold owns: regenerated by every command and by sync from
// the module's directories. Their names end in _gen.go.

const tmplPortsGen = `package app

import (
{{- if or .Events .DB .Jobs .Tickets .JobStats}}
	"context"
{{- end}}
	"log/slog"
{{- if or .Tickets .AnyDelayed .DB}}
	"time"
{{- end}}
{{- if or .Events .JobStats}}
{{end}}
{{- if .JobStats}}
	"{{.Imp}}/internal/kernel/jobstats"
{{- end}}
{{- if .Events}}
	"{{.Imp}}/internal/modules/{{.M}}"
{{- end}}
)

// Ports are the ports the Service works through: one field per adapter of
// the module, kept in step with internal/adapter by scaffold{{if .HasSettings}}, the
// module's settings (settings.go), read when the service starts{{end}}, and its
// logger.
type Ports struct {
{{- range .Ports}}
	{{.}} {{.}}
{{- end}}
	// Logger is the module's logger. Log only a failure the Service handles
	// and carries on from (a status it could not record, a step it skips),
	// with the context, once; return every other error, which its caller
	// logs or answers with (go tool scaffold docs errors).
	Logger *slog.Logger
}
{{if .Events}}
// Events publishes the {{.M}} module's events, declared in its contract's
// events.go, through the publisher adapter.
type Events interface {
{{- range .Events}}
	Publish{{.}}(ctx context.Context, e {{$.M}}.{{.}}) error
{{- end}}
}
{{end}}{{if .Jobs}}
// Jobs queues the {{.M}} module's background jobs, declared in jobs.go, to
// run later, retried until they succeed. Inside Tx.Do, a job is queued only
// if the transaction commits.
type Jobs interface {
{{- range .Jobs}}
	Enqueue{{.Name}}(ctx context.Context, j {{.Name}}) error
{{- if .Delayed}}
	// Enqueue{{.Name}}At queues j to run at at.
	Enqueue{{.Name}}At(ctx context.Context, j {{.Name}}, at time.Time) error
{{- end}}
{{- if .PerTenant}}
	// Enqueue{{.Name}}ForEvery{{exported $.Tenant}} queues a run of j for every {{$.Tenant}}.
	Enqueue{{.Name}}ForEvery{{exported $.Tenant}}(ctx context.Context, j {{.Name}}) error
{{- end}}
{{- end}}
}
{{end}}{{if .DB}}
// Tx runs fn as one transaction of the {{.M}} module's database: the Store
// calls made and the events published with fn's ctx commit together, or
// none does.
type Tx interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// Once handles a message from outside the module (a broker's, a webhook's)
// once: Do runs fn in one transaction with recording the message's ID for
// consumer, unless it was recorded already, and then returns nil without
// running fn. fn's ctx carries the ID (delivery.ID). A message delivered
// again after its handling committed (its acknowledgement lost) is so
// skipped. Call it in the {{if .Tenant}}{{.Tenant}} the message is for, and the {{end}}transaction fn's work
// joins.
type Once interface {
	Do(ctx context.Context, consumer, id string, fn func(ctx context.Context) error) error
}

// Limits counts the uses of a key (a client's address, an API key) within
// a window, across every instance of the service: Take counts one use, and
// reports whether it is within limit, or how long until the window ends.
// It counts at once, outside the transaction, so a failed attempt counts.
// A use refused is answered with problem.RetryAfter(refusal, retryAfter):
// 429 and Retry-After over HTTP (go tool scaffold docs errors).
type Limits interface {
	Take(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, retryAfter time.Duration, err error)
}
{{end}}{{if .Tickets}}
// Tickets seals the {{.M}} module's tickets: short strings handed to the
// outside (a link's token, a job's ID at a broker, a provider's metadata)
// that bring work back to the {{.Tenant}} it was in. A ticket opens only in
// this module, for the purpose it was sealed for (tickets.go lists them);
// its {{.Tenant}}, expiry and data are encrypted (go tool scaffold docs tickets).
type Tickets interface {
	// Seal returns a ticket for ctx's {{.Tenant}}, for purpose, carrying
	// data, valid for ttl; an error without a {{.Tenant}} in ctx.
	Seal(ctx context.Context, purpose string, data []byte, ttl time.Duration) (string, error)
	// SealLasting is Seal for a ticket that never expires.
	SealLasting(ctx context.Context, purpose string, data []byte) (string, error)
	// Open returns ctx in the {{.Tenant}} ticket was sealed in, and its
	// data; ticketerr.ErrInvalid for a ticket that is not this module's for
	// purpose, ticketerr.ErrExpired for one that has expired
	// (internal/kernel/ticketerr; errors.Is tells them apart).
	Open(ctx context.Context, purpose, ticket string) (context.Context, []byte, error)
}
{{end}}{{if .JobStats}}
// JobStats reads what every module's job queue holds, for a page showing
// the service's health (scaffold job-stats): each kind of job's counts by
// state, and when its longest-waiting job could have started. Each module
// counts its own queue.
type JobStats interface {
	Stats(ctx context.Context) ([]jobstats.Kind, error)
}
{{end}}`

const tmplAssemblyGen = `// Package assembly builds the {{.M}} module for the composition root, from
// the module's adapter directories: each adapter's New and Close as they
// are declared (go tool scaffold docs gateways).
package assembly

import (
	"context"
	"errors"
{{- if .NewErr}}
	"fmt"
{{- end}}
	"io"
{{- if and .DB .Store}}
	"io/fs"
{{- end}}
	"log/slog"
	"net/http"
{{- if .Queue}}
	"time"
{{- end}}
{{- if .IsRegistry}}
	"uuid"
{{- end}}

	"{{.Imp}}/internal/modules/{{.M}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
	"{{.Imp}}/internal/platform/lifecycle"
{{- if .DB}}
	"{{.Imp}}/internal/platform/postgres"
{{- end}}
{{- if or .Queue .JobStats}}
	"{{.Imp}}/internal/platform/jobqueue"
{{- end}}
{{- if .Objects}}
	"{{.Imp}}/internal/platform/storage"
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/objects"
{{- end}}
{{- if .Tickets}}
	"{{.Imp}}/internal/platform/ticket"
{{- end}}
{{- if .Jobs}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/jobs"
{{- end}}
{{- if .Worker}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/worker"
{{- end}}
{{- if .CLI}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/cli"
{{- end}}
{{- if .HTTP}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/httpapi"
{{- end}}
{{- if .Store}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/store"
{{- end}}
{{- if .Events}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/publisher"
{{- end}}
{{- range .Deps}}
	"{{$.Imp}}/internal/modules/{{.}}"
	"{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/{{.}}client"
{{- end}}

{{- range .Subs}}
	"{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/{{.}}events"
{{- end}}
{{- range .Gateways}}
	{{.Name}}gateway "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}"
{{- if .Standin}}
	{{.Name}}standin "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}/standin"
{{- end}}
{{- end}}
)

// Resources are what the composition root gives the {{.M}} module: the
// process-wide logger and event bus{{if .DB}}, the module's handle on the database pool{{end}}{{if .Configured}}, its settings{{end}}.
type Resources struct {
	Logger *slog.Logger
	Bus    *eventbus.Bus
{{- if .DB}}
	// DB is the module's handle on the process's PostgreSQL pool: its
	// connections act as the module's role, in the module's schema.
	DB *postgres.DB
{{- end}}
{{- if .Objects}}
	// Storage is the module's handle on the object store: it builds every
	// key, under the module's prefix{{if .Tenant}} and the {{.Tenant}}'s{{end}}.
	Storage *storage.Bucket
{{- end}}
{{- if .Tickets}}
	// Tickets seals and opens the module's tickets, with a key derived for
	// it from TICKET_KEYS.
	Tickets *ticket.Tickets
{{- end}}
{{- if .SharedJobs}}
	// SharedLimits are the limits jobs of several kinds share in the
	// process (<Job>SharedLimit).
	SharedLimits *jobqueue.SharedLimits
{{- end}}
{{- if .JobStats}}
	// JobStats is every module's job queue (scaffold job-stats), which the
	// root adds, those of modules this process does not build too.
	JobStats *jobqueue.Watched
{{- end}}
{{- if .Queue}}
	// PollInterval is how often the module's jobs queued by another
	// process are looked for (JOB_POLL_INTERVAL).
	PollInterval time.Duration
	// StopTimeout is how long the module's running jobs get to finish as
	// the service stops (SHUTDOWN_TIMEOUT).
	StopTimeout time.Duration
{{- end}}
{{- if .Configured}}
	// Settings are the module's settings, which the root reads with
	// LoadSettings when the service starts{{if .Standins}}, and which gateways
	// stand-ins replace{{end}}.
	Settings Settings
{{- end}}
}

// Deps are the other modules the {{.M}} module uses, as their contract
// interfaces. The composition root fills them in.
type Deps struct {
{{- range .Deps}}
	{{exported .}} {{.}}.Service
{{- end}}
}

// Module is a built {{.M}} module.
type Module struct {
	svc *app.Service
	res Resources
{{- if .HTTP}}
	api *httpapi.Handler
{{- end}}
{{- if .Worker}}
	worker *worker.Worker
{{- end}}
{{- if .CLI}}
	cli *cli.CLI
{{- end}}
{{- if .Queue}}
	queue *jobqueue.Queue
{{- end}}
	// checks are the gateways' Ready, by name, for GET /readyz.
	checks map[string]func(context.Context) error
	// closers release what the module's adapters opened, in the order they
	// were opened.
	closers []func() error
}

// New builds the {{.M}} module: its service, its adapters, and its
// subscriptions on the bus. When an adapter cannot be built, it closes the
// ones it built and returns the error: the service does not start.
func New(res Resources, deps Deps) (_ *Module, err error) {
	m := &Module{res: res, checks: map[string]func(context.Context) error{}}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.Close())
		}
	}()
{{- if .Queue}}
	queue := jobqueue.New(res.DB, res.Logger, res.PollInterval)
	jobqueue.StopWithin(queue, res.StopTimeout)
{{- end}}
{{- range .Gateways}}
{{- if .Standin}}
	// The {{.Name}} gateway, or its stand-in when STANDINS names it.
	var {{.Name}}Gateway app.{{.Port}}
	if res.Settings.standins["{{.Name}}"] {
		standin{{if .Standin.Err}}, err :{{else}} :{{end}}= {{.Name}}standin.New({{if .Standin.Own}}res.Settings.{{.Name}}Standin, {{else if .Standin.Settings}}res.Settings.app, {{end}}res.Logger)
{{- if .Standin.Err}}
		if err != nil {
			return nil, fmt.Errorf("module {{$.M}}: gateway {{.Name}}'s stand-in: %w", err)
		}
{{- end}}
{{- if .Standin.Close}}
		m.closers = append(m.closers, standin.Close)
{{- end}}
		{{.Name}}Gateway = standin
	} else {
		gateway{{if .Err}}, err :{{else}} :{{end}}= {{.Name}}gateway.New({{if .Own}}res.Settings.{{.Name}}Gateway, {{else if .Settings}}res.Settings.app, {{end}}res.Logger)
{{- if .Err}}
		if err != nil {
			return nil, fmt.Errorf("module {{$.M}}: gateway {{.Name}}: %w", err)
		}
{{- end}}
{{- if .Close}}
		m.closers = append(m.closers, gateway.Close)
{{- end}}
{{- if .Ready}}
		m.checks["{{$.M}}/{{.Name}}"] = gateway.Ready
{{- end}}
		{{.Name}}Gateway = gateway
	}
{{- else}}
	{{.Name}}Gateway{{if .Err}}, err :{{else}} :{{end}}= {{.Name}}gateway.New({{if .Own}}res.Settings.{{.Name}}Gateway, {{else if .Settings}}res.Settings.app, {{end}}res.Logger)
{{- if .Err}}
	if err != nil {
		return nil, fmt.Errorf("module {{$.M}}: gateway {{.Name}}: %w", err)
	}
{{- end}}
{{- if .Close}}
	m.closers = append(m.closers, {{.Name}}Gateway.Close)
{{- end}}
{{- if .Ready}}
	m.checks["{{$.M}}/{{.Name}}"] = {{.Name}}Gateway.Ready
{{- end}}
{{- end}}
{{- end}}
	svc := app.NewService(app.Ports{
{{- if .Store}}
		Store: store.New({{if .DB}}res.DB{{end}}),
{{- end}}
{{- if .Objects}}
		Objects: objects.New(res.Storage),
{{- end}}
{{- if .Tickets}}
		Tickets: res.Tickets,
{{- end}}
{{- if .JobStats}}
		JobStats: res.JobStats,
{{- end}}
{{- if .Jobs}}
		Jobs: jobs.New(queue),
{{- end}}
{{- if .DB}}
		Tx: postgres.NewTx(res.DB),
		Once: postgres.NewOnce(res.DB),
		Limits: postgres.NewLimits(res.DB),
{{- end}}
{{- range .Deps}}
		{{exported .}}: {{.}}client.New(deps.{{exported .}}),
{{- end}}
{{- if .Events}}
		Events: publisher.New({{if .DB}}res.DB{{else}}res.Bus{{end}}),
{{- end}}
{{- range .Gateways}}
		{{.Port}}: {{.Name}}Gateway,
{{- end}}
{{- if .HasSettings}}
		Settings: res.Settings.app,
{{- end}}
		Logger: res.Logger,
	})
{{- range .Subs}}
	{{.}}events.Subscribe(res.Bus, svc{{if $.Queue}}, queue{{end}})
{{- end}}
{{- if .Jobs}}
	jobs.Register(queue, svc{{if .EveryJobs}}, res.Settings.jobsEvery{{end}}{{if .JobSettings}}, res.Settings.app{{end}}{{if .SharedJobs}}, res.SharedLimits{{end}}{{if and .PerTenant (not .IsRegistry)}}, res.Bus{{end}})
{{- end}}
	m.svc = svc
{{- if .HTTP}}
{{- if .HTTPNew.Own}}
	// The HTTP API, only in a process that serves routes: it is not built,
	// nor its settings read, for a worker process or a command.
	if res.Settings.api {
		m.api{{if .HTTPNew.Err}}, err{{end}} = httpapi.New(svc, res.Settings.apiSettings, res.Logger)
{{- if .HTTPNew.Err}}
		if err != nil {
			return nil, fmt.Errorf("module {{.M}}: httpapi: %w", err)
		}
{{- end}}
	}
{{- else}}
	m.api{{if .HTTPNew.Err}}, err{{end}} = httpapi.New(svc, {{if .HTTPNew.Settings}}res.Settings.app, {{end}}res.Logger)
{{- if .HTTPNew.Err}}
	if err != nil {
		return nil, fmt.Errorf("module {{.M}}: httpapi: %w", err)
	}
{{- end}}
{{- end}}
{{- end}}
{{- if .Worker}}
	// The worker, only in a process that runs it: it is not built, nor its
	// settings read, for an api process or a command.
	if res.Settings.worker {
		m.worker{{if .WorkerNew.Err}}, err{{end}} = worker.New(svc, {{if .WorkerNew.Own}}res.Settings.workerSettings, {{else if .WorkerNew.Settings}}res.Settings.app, {{end}}res.Logger)
{{- if .WorkerNew.Err}}
		if err != nil {
			return nil, fmt.Errorf("module {{.M}}: worker: %w", err)
		}
{{- end}}
{{- if .WorkerNew.Close}}
		m.closers = append(m.closers, m.worker.Close)
{{- end}}
{{- if .WorkerNew.Ready}}
		// GET /readyz asks the worker too, in a process that runs it.
		m.checks["{{.M}}/worker"] = m.worker.Ready
{{- end}}
	}
{{- end}}
{{- if .CLI}}
	m.cli = cli.New(svc, res.Logger)
{{- end}}
{{- if .Queue}}
	m.queue = queue
{{- end}}
	return m, nil
}

// Close releases what the module's adapters opened, last opened first, once
// the module's work has stopped: the composition root calls it when the
// service stops.
func (m *Module) Close() error {
	var errs []error
	for i := len(m.closers) - 1; i >= 0; i-- {
		errs = append(errs, m.closers[i]())
	}
	m.closers = nil
	return errors.Join(errs...)
}

// Service returns the module's contract implementation, for the modules that
// depend on it.
func (m *Module) Service() {{.M}}.Service {
	return m.svc
}


// ReadyChecks are the module's checks for GET /readyz, by name: the Ready
// method of each gateway that has one.
func (m *Module) ReadyChecks() map[string]func(context.Context) error {
	return m.checks
}

// Commands are the module's commands, by name, which the service's binary
// runs: <service> {{.M}} <command> [arguments]{{if .CLI}} (adapter/cli){{else}}; it has none
// (scaffold adapter {{.M}} cli adds them){{end}}.
func (m *Module) Commands() map[string]func(context.Context, []string, io.Reader, io.Writer) error {
{{- if .CLI}}
	return {{if .CLIInput}}m.cli.Commands(){{else}}withoutInput(m.cli.Commands()){{end}}
{{- else}}
	return nil
{{- end}}
}
{{- if .CLI}}

// HelpCommands are the module's commands built with no service, before any
// configuration is read: the binary lists them, and runs the one given -h
// (-help, --help) to print its flags. So a command parses its arguments
// before it calls the service.
func HelpCommands(logger *slog.Logger) map[string]func(context.Context, []string, io.Reader, io.Writer) error {
	return {{if .CLIInput}}cli.New(nil, logger).Commands(){{else}}withoutInput(cli.New(nil, logger).Commands()){{end}}
}
{{- if not .CLIInput}}

// withoutInput are cmds as the root runs them: they read no standard input.
func withoutInput(cmds map[string]func(context.Context, []string, io.Writer) error) map[string]func(context.Context, []string, io.Reader, io.Writer) error {
	all := make(map[string]func(context.Context, []string, io.Reader, io.Writer) error, len(cmds))
	for name, run := range cmds {
		all[name] = func(ctx context.Context, args []string, _ io.Reader, out io.Writer) error { return run(ctx, args, out) }
	}
	return all
}
{{- end}}
{{- end}}
{{- if .IsRegistry}}

// Tenants lists the {{.Tenant}}s work runs for, as the module's service does:
// the root keeps the lists of the modules with per-tenant jobs from it.
func (m *Module) Tenants(ctx context.Context, after uuid.UUID, limit int) ([]uuid.UUID, error) {
	return m.svc.Tenants(ctx, after, limit)
}
{{- end}}
{{- if and .IsRegistry .Gate}}

// ReadOnly returns the refusal of a change to the {{.Tenant}} id, nil when it
// is writable, as the module's service says: the root's tenant gate asks it
// before every request that may write in a {{.Tenant}} (scaffold tenant-gate).
func (m *Module) ReadOnly(ctx context.Context, id uuid.UUID) error {
	return m.svc.ReadOnly(ctx, id)
}
{{- end}}


// RegisterRoutes adds the module's HTTP routes to mux.
func (m *Module) RegisterRoutes(mux *http.ServeMux) {
{{- if and .HTTP .HTTPNew.Own}}
	if m.api != nil { // built only where routes are served
		m.api.Register(mux)
	}
{{- else if .HTTP}}
	m.api.Register(mux)
{{- end}}
}

// Run runs the module's background work until ctx is done{{if or .Worker .Relay .Queue}}:
{{- if .Worker}} its worker;{{end}}
{{- if .Relay}} the relay publishing its recorded events;{{end}}
{{- if .Queue}} its jobs{{if .Subs}} and its inbox{{end}}, with River;{{end}}{{else}}. It has none, so
// Run returns at once.{{end}}
func (m *Module) Run(ctx context.Context) error {
	return lifecycle.Group(ctx,
{{- if .Worker}}
		m.runWorker,
{{- end}}
{{- if .Relay}}
		func(ctx context.Context) error { return publisher.Relay(ctx, m.res.DB, m.res.Bus, m.res.Logger) },
{{- end}}
{{- if .Queue}}
		m.queue.Run,
{{- end}}
	)
}
{{- if .Worker}}

// runWorker runs the worker, when this process built it{{if .DB}}: as background
// work, on the pool's part for it{{end}}.
func (m *Module) runWorker(ctx context.Context) error {
	if m.worker == nil {
		return nil
	}
	return m.worker.Run({{if .DB}}postgres.Background(ctx){{else}}ctx{{end}})
}
{{- end}}
{{- if and .DB .Store}}

// Migrations returns the module's database migrations, which cmd/migrate
// applies.
func Migrations() fs.FS {
	return store.Migrations()
}
{{- if .Tenant}}

// GlobalTables returns the module's tables that belong to no {{.Tenant}},
// with why, which cmd/migrate leaves without the {{.Tenant}} policy.
func GlobalTables() map[string]string {
	return store.GlobalTables()
}
{{- if .CrossTenant}}

// CrossTenantTables returns the module's tables whose rows each name a
// {{.Tenant}} and that are read across {{.Tenant}}s, with why, which cmd/migrate
// leaves without the {{.Tenant}} policy.
func CrossTenantTables() map[string]string {
	return store.CrossTenantTables()
}
{{- end}}
{{- end}}
{{- end}}
{{- if and .Objects .Tenant}}

// GlobalObjects returns the names of the module's objects of no {{.Tenant}},
// with why, which the root gives the module's handle on the object store.
func GlobalObjects() map[string]string {
	return objects.Global()
}
{{- end}}
`

const tmplPublisherGen = `// Package publisher implements the {{.M}} module's Events port on the
// platform event bus.
package publisher

import (
	"context"

	"{{.Imp}}/internal/modules/{{.M}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
)

// Publisher is the {{.M}} module's app.Events, publishing on an event bus.
type Publisher struct {
	bus *eventbus.Bus
}

var _ app.Events = (*Publisher)(nil)

// New returns a Publisher on bus.
func New(bus *eventbus.Bus) *Publisher {
	return &Publisher{bus: bus}
}
{{range .Events}}
// Publish{{.}} publishes e to the subscribers of {{$.M}}.{{.}}.
func (p *Publisher) Publish{{.}}(ctx context.Context, e {{$.M}}.{{.}}) error {
	return eventbus.Publish(ctx, p.bus, e)
}
{{end}}`

const tmplPublisherOutboxGen = `// Package publisher implements the {{.M}} module's Events port with a
// transactional outbox. Publishing records the event in the module's outbox
// table, in the transaction of the app's Tx.Do when there is one; Relay
// publishes it on the event bus once that transaction has committed.
package publisher

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
	"{{.Imp}}/internal/platform/postgres"
)

// Publisher is the {{.M}} module's app.Events, recording events in the
// module's outbox.
type Publisher struct {
	db *postgres.DB
}

var _ app.Events = (*Publisher)(nil)

// New returns a Publisher recording in the outbox of db, the module's
// handle on the pool.
func New(db *postgres.DB) *Publisher {
	return &Publisher{db: db}
}
{{range .Events}}
// Publish{{.}} records e, for the subscribers of {{$.M}}.{{.}}.
func (p *Publisher) Publish{{.}}(ctx context.Context, e {{$.M}}.{{.}}) error {
	return postgres.Enqueue(ctx, p.db, "{{.}}", e)
}
{{end}}
// Relay delivers the events recorded in the module's outbox on
// eventBus, oldest first, until ctx is done. Each carries the ID "{{.M}}/<outbox id>", and stays
// in the outbox until every subscriber has accepted it.
func Relay(ctx context.Context, moduleDB *postgres.DB, eventBus *eventbus.Bus, logger *slog.Logger) error {
	return postgres.Relay(ctx, moduleDB, logger, func(ctx context.Context, outboxID int64, eventName string, eventJSON []byte) error {
		ctx = eventbus.WithID(ctx, fmt.Sprintf("{{.M}}/%d", outboxID))
		switch eventName {
{{- range .Events}}
		case "{{.}}":
			return deliver[{{$.M}}.{{.}}](ctx, eventBus, eventJSON)
{{- end}}
		default:
			return fmt.Errorf("outbox: the {{.M}} module declares no event %s", eventName)
		}
	})
}

func deliver[T any](ctx context.Context, bus *eventbus.Bus, payload []byte) error {
	var e T
	if err := json.Unmarshal(payload, &e); err != nil {
		return fmt.Errorf("outbox: decode %T: %w", e, err)
	}
	return eventbus.Deliver(ctx, bus, e)
}
`

const tmplWorker = `// Package worker runs the {{.M}} module's background work: what the module
// does on a schedule or in a loop, not in answer to a request or an event.
// Like every inbound adapter, it does its work by calling the app.
//
// Its New, settings and Close: go tool scaffold docs processes.
package worker

import (
	"context"
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// Settings are the worker's own settings, read only in a process that runs
// it (PROCESS=worker or all, serving), never for an api process or a
// command: each field from {{upper .M}}_WORKER_<FIELD> in upper snake case
// (Addr is {{upper .M}}_WORKER_ADDR), or the variable its env tag names
// (` + "`" + `env:"…"` + "`" + `); required unless it has a default (` + "`" + `default:"30s"` + "`" + `).
// The types and tags are a module setting's: go tool scaffold docs config.
type Settings struct {
}

// Validate checks the settings together, once each is read. An error stops
// the service from starting.
func (s Settings) Validate() error {
	return nil
}

// Worker is the {{.M}} module's background work.
type Worker struct {
	svc      *app.Service
	settings Settings
	logger   *slog.Logger
}

// New returns the Worker calling svc, configured by its settings. The
// assembly builds it only in a process that runs it. New may also return
// an error, when building the worker can fail, and the Worker may have a
// Close() error, called when the service stops: the assembly follows what
// New and Close say.
func New(svc *app.Service, settings Settings, logger *slog.Logger) *Worker {
	return &Worker{svc: svc, settings: settings, logger: logger}
}

// Run works until ctx is done, then returns nil. An error it returns stops
// the whole service: log the failures it can live with and carry on.
func (w *Worker) Run(ctx context.Context) error {
	<-ctx.Done()
	return nil
}
`

const tmplSubscribeGen = `// Package {{.From}}events subscribes the {{.M}} module to the {{.From}}
// module's events. Each event has its own file, which converts the event into
// the app's own input; this file has the app handle it.
package {{.From}}events

import (
	"context"

	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
)

// Subscribe has appService handle, on eventBus, the {{.From}} events the {{.M}} module
// converts.
func Subscribe(eventBus *eventbus.Bus, appService *app.Service) {
{{- range .Evs}}
	eventbus.Subscribe(eventBus, func(ctx context.Context, e {{$.From}}.{{.}}) error {
		return appService.Handle{{exported $.From}}{{.}}(ctx, convert{{.}}(e))
	})
{{- end}}
}
`

const tmplSubscribeInboxGen = `// Package {{.From}}events subscribes the {{.M}} module to the {{.From}}
// module's events, through the module's inbox. Each event has its own file,
// which converts the event into the app's own input. This file queues each
// event delivered on the bus as a job of the module, once per event ID, and
// has the app handle it when the job runs: retried with backoff until it
// succeeds.
package {{.From}}events

import (
	"context"

	"github.com/riverqueue/river"

	"{{.Imp}}/internal/modules/{{.From}}"
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
	"{{.Imp}}/internal/platform/eventbus"
	"{{.Imp}}/internal/platform/jobqueue"
)
{{range .Evs}}
// {{unexported .}}Job is a {{$.From}}.{{.}} in the {{$.M}} module's inbox.
type {{unexported .}}Job struct {
	EventID string        ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	Event   {{$.From}}.{{.}} ` + "`" + `json:"event"` + "`" + `
}

func ({{unexported .}}Job) Kind() string { return "{{$.M}}.{{$.From}}.{{.}}" }

type {{unexported .}}Worker struct {
	river.WorkerDefaults[{{unexported .}}Job]
	svc *app.Service
}

// Work has the app handle the event, with its ID in ctx (delivery.ID): the
// same each time the event is delivered again.
func (w *{{unexported .}}Worker) Work(ctx context.Context, job *river.Job[{{unexported .}}Job]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return w.svc.Handle{{exported $.From}}{{.}}(eventbus.WithID(ctx, job.Args.EventID), convert{{.}}(job.Args.Event))
	})
}
{{end}}
// Subscribe has appService handle, through jobQueue, the {{.From}} events the {{.M}}
// module converts. Its names have a capital letter, as no module's does, so
// none hides a module's package.
func Subscribe(eventBus *eventbus.Bus, appService *app.Service, jobQueue *jobqueue.Queue) {
{{- range .Evs}}
	jobqueue.Add(jobQueue, &{{unexported .}}Worker{svc: appService})
	eventbus.Subscribe(eventBus, func(ctx context.Context, e {{$.From}}.{{.}}) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return jobQueue.Insert(ctx, {{unexported .}}Job{EventID: id, Event: e}, true)
	})
{{- end}}
}
`

const tmplJobsFile = `package app

import "context"

// This file holds the module's background jobs. Each is a type, its input,
// stored as JSON until the job runs, and a Run method doing it. Queue one
// with s.ports.Jobs.Enqueue<Job>; a <Job>Every constant runs it on a
// schedule as well. A failed job is retried: 25 tries in all, waiting
// attempt⁴ seconds between them, unless a <Job>Attempts constant sets its
// tries (the first included) and a <Job>RetryAfter its first wait, which
// doubles after each failure. The generated jobs_gen.go states how long
// each job's retries may take. To wait as an outside service asks (429 or
// 503 with Retry-After), return retry.After(d, err). delivery.Attempt(ctx)
// says which try a run is, n == of on the last.
`

const tmplJob = `{{if .PerTenant}}// {{.Job}} is a background job of the {{.M}} module, run once for every
// {{.Tenant}}, in it{{if .Every}}, every {{.Job}}Every{{end}}. Queue a run for every {{.Tenant}} with
// s.ports.Jobs.Enqueue{{.Job}}ForEvery{{exported .Tenant}}, for the {{.Tenant}} of ctx with
// s.ports.Jobs.Enqueue{{.Job}}.
{{- else}}// {{.Job}} is a background job of the {{.M}} module. Queue it with
// s.ports.Jobs.Enqueue{{.Job}}{{if .Every}}; it also runs every {{.Job}}Every{{end}}.
{{- end}}
type {{.Job}} struct {
	// Add the fields the job needs.
}
{{if .PerTenant}}
// {{.Job}}PerTenant has {{.Job}} run once for every {{.Tenant}} the registry lists.
const {{.Job}}PerTenant = true
{{end}}{{if .Every}}
// {{.Job}}Every is how often {{.Job}} runs, on one instance of the service,
// unless {{upper .M}}_{{upperSnake .Job}}_EVERY says otherwise.
const {{.Job}}Every = {{.Every}}
{{end}}
// Run{{.Job}} does the {{.Job}} job{{if .PerTenant}} for the {{.Tenant}} of ctx{{end}}. It may run more than once: keep it
// idempotent. An error has it retried later, with backoff.
func (s *Service) Run{{.Job}}(ctx context.Context, j {{.Job}}) error {
	return nil
}
`

const tmplJobsGen = `// Package jobs runs the {{.M}} module's background jobs with River: it
// implements the app's Jobs port, and has each job's Run method do it.
package jobs

import (
	"context"
{{- if .JobsUseTime}}
	"time"
{{- end}}
{{- if .PerTenant}}
	"uuid"
{{- end}}

	"github.com/riverqueue/river"
{{if .TenantInJobs}}
	"{{.Imp}}/internal/kernel/{{.Tenant}}"
{{- end}}
{{- if and .PerTenant (not .IsRegistry)}}
	"{{.Imp}}/internal/modules/{{.Registry}}"
{{- end}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
{{- if and .PerTenant (not .IsRegistry)}}
	"{{.Imp}}/internal/platform/eventbus"
{{- end}}
	"{{.Imp}}/internal/platform/jobqueue"
)

// Jobs is the {{.M}} module's app.Jobs.
type Jobs struct {
	queue *jobqueue.Queue
}

var _ app.Jobs = (*Jobs)(nil)

// New returns the Jobs queuing on queue.
func New(queue *jobqueue.Queue) *Jobs {
	return &Jobs{queue: queue}
}
{{- if .TenantInJobs}}

// tenantOf names ctx's {{.Tenant}}, in which a unique job is unique; ""
// for none.
func tenantOf(ctx context.Context) string {
	if id, ok := {{.Tenant}}.From(ctx); ok {
		return id.String()
	}
	return ""
}
{{- end}}
{{- if .EveryJobs}}

// Every is how often the module's periodic jobs run, as the deployment sets
// it: each from its variable, by default the job's <Job>Every.
type Every struct {
{{- range .EveryJobs}}
	{{.Name}} time.Duration // {{.EveryVar}}
{{- end}}
}
{{- end}}
{{range .Jobs}}
// {{.Name}} is {{.Retry}}.
type {{unexported .Name}}Args struct {
	Job app.{{.Name}} ` + "`" + `json:"job"{{if .UniqueFor}} river:"unique"{{end}}` + "`" + `
{{- if .PerTenant}}
	// Tenant and Period make a fan-out's run unique: a second fan-out of
	// the period queues nothing for the {{$.Tenant}}.
	Tenant string ` + "`" + `json:"tenant,omitempty" river:"unique"` + "`" + `
	Period string ` + "`" + `json:"period,omitempty" river:"unique"` + "`" + `
{{- else if and .Unique $.Tenant}}
	// Tenant makes the job unique in its {{$.Tenant}}: another {{$.Tenant}}'s equal
	// job is queued.
	Tenant string ` + "`" + `json:"tenant,omitempty" river:"unique"` + "`" + `
{{- end}}
}

func ({{unexported .Name}}Args) Kind() string { return "{{$.M}}.{{.Name}}" }
{{- if or .Attempts .UniqueFor .Limited}}

// InsertOpts gives River, on every insert of {{.Name}}:{{if .Attempts}} its attempts;{{end}}{{if .UniqueFor}} its uniqueness
// (an equal job{{if $.Tenant}} of the {{$.Tenant}}{{end}} queued in the same period of {{.Name}}UniqueFor is not
// queued);{{end}}{{if .Limited}} its queue, which runs at most {{.Name}}MaxRunning at once;{{end}}
func ({{unexported .Name}}Args) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
{{- if .Attempts}}
		MaxAttempts: app.{{.Name}}Attempts,
{{- end}}
{{- if .UniqueFor}}
		UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: app.{{.Name}}UniqueFor},
{{- end}}
{{- if .Limited}}
		Queue: "{{$.M}}_{{.Queue}}",
{{- end}}
	}
}
{{- end}}

// Enqueue{{.Name}} queues j{{if .UniqueFor}}, unless an equal job was queued in this period of
// {{.Name}}UniqueFor{{else if .UniqueWhileQueued}}, unless an equal job is waiting to start
// ({{.Name}}UniqueWhileQueued){{end}}.
func (j *Jobs) Enqueue{{.Name}}(ctx context.Context, job app.{{.Name}}) error {
	return {{if .UniqueWhileQueued}}j.queue.InsertUnlessWaiting(ctx, {{template "jobArgs" (jobArgs $ .)}}){{else}}j.queue.Insert(ctx, {{template "jobArgs" (jobArgs $ .)}}, false){{end}}
}
{{- if .Delayed}}

// Enqueue{{.Name}}At queues j to run at at{{if .UniqueFor}}, unless an equal job runs in that
// period of {{.Name}}UniqueFor{{else if .UniqueWhileQueued}}, unless an equal job is waiting to
// start by then ({{.Name}}UniqueWhileQueued){{end}}.
func (j *Jobs) Enqueue{{.Name}}At(ctx context.Context, job app.{{.Name}}, at time.Time) error {
	return j.queue.InsertAt{{if .UniqueWhileQueued}}UnlessWaiting{{end}}(ctx, {{template "jobArgs" (jobArgs $ .)}}, at)
}
{{- end}}

type {{unexported .Name}}Worker struct {
	river.WorkerDefaults[{{unexported .Name}}Args]
	svc *app.Service
{{- if .TimeoutSetting}}
	timeout time.Duration // the settings' {{.Name}}Timeout
{{- end}}
{{- if .SharedLimit}}
	queue  *jobqueue.Queue
	shared *jobqueue.SharedLimit // {{.Name}}SharedLimit: {{quote .SharedLimit}}
{{- end}}
}

func (w *{{unexported .Name}}Worker) Work(ctx context.Context, job *river.Job[{{unexported .Name}}Args]) error {
{{- if .SharedLimit}}
	return w.shared.Run(ctx, w.queue, {{if .Timeout}}app.{{.Name}}Timeout{{else if .TimeoutSetting}}w.timeout{{else}}0{{end}}, func(ctx context.Context) error {
		return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
			return w.svc.Run{{.Name}}(ctx, job.Args.Job)
		})
	})
{{- else}}
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return w.svc.Run{{.Name}}(ctx, job.Args.Job)
	})
{{- end}}
}
{{- if .SharedLimit}}

// Timeout is {{.Name}}'s own, and the time a run may wait for its turn among
// the jobs that share its limit.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return w.shared.Timeout({{if .Timeout}}app.{{.Name}}Timeout{{else if .TimeoutSetting}}w.timeout{{else}}0{{end}})
}
{{- else if .Timeout}}

// Timeout cancels a run of {{.Name}} after {{.Name}}Timeout.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return app.{{.Name}}Timeout
}
{{- else if .TimeoutSetting}}

// Timeout cancels a run of {{.Name}} after the settings' {{.Name}}Timeout.
func (w *{{unexported .Name}}Worker) Timeout(*river.Job[{{unexported .Name}}Args]) time.Duration {
	return w.timeout
}
{{- end}}
{{- if .RetryAfter}}

// NextRetry waits {{.Name}}RetryAfter after a first failure, doubling.
func (w *{{unexported .Name}}Worker) NextRetry(job *river.Job[{{unexported .Name}}Args]) time.Time {
	return jobqueue.NextRetry(job.JobRow, app.{{.Name}}RetryAfter)
}
{{- end}}
{{- if .PerTenant}}

// {{unexported .Name}}EachArgs is a fan-out of {{.Name}}: it queues a run for
// every {{$.Tenant}}.
type {{unexported .Name}}EachArgs struct {
	Job       app.{{.Name}} ` + "`" + `json:"job"` + "`" + `
	Scheduled bool ` + "`" + `json:"scheduled,omitempty"` + "`" + `
}

func ({{unexported .Name}}EachArgs) Kind() string { return "{{$.M}}.{{.Name}}.each" }

// Enqueue{{.Name}}ForEvery{{exported $.Tenant}} queues a run of job for every {{$.Tenant}}.
func (j *Jobs) Enqueue{{.Name}}ForEvery{{exported $.Tenant}}(ctx context.Context, job app.{{.Name}}) error {
	return j.queue.Insert(ctx, {{unexported .Name}}EachArgs{Job: job}, false)
}

type {{unexported .Name}}EachWorker struct {
	river.WorkerDefaults[{{unexported .Name}}EachArgs]
	queue   *jobqueue.Queue
	tenants jobqueue.Tenants
{{- if .Every}}
	every   time.Duration // how often the fan-out is scheduled
{{- end}}
}

func (w *{{unexported .Name}}EachWorker) Work(ctx context.Context, job *river.Job[{{unexported .Name}}EachArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		period := jobqueue.Period(job.JobRow, 0)
{{- if .Every}}
		if job.Args.Scheduled {
			period = jobqueue.Period(job.JobRow, w.every)
		}
{{- end}}
		return jobqueue.FanOut(ctx, w.queue, w.tenants, func(id uuid.UUID) river.JobArgs {
			return {{unexported .Name}}Args{Job: job.Args.Job, Tenant: id.String(), Period: period}
		})
	})
}
{{- end}}
{{end}}
{{- if and .PerTenant (not .IsRegistry)}}
// tenantAddedJob is a {{.Registry}}.{{exported .Tenant}}Added in the module's inbox:
// the {{.Tenant}} joins the module's list, unless it was removed.
type tenantAddedJob struct {
	EventID string    ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	ID      uuid.UUID ` + "`" + `json:"id"` + "`" + `
}

func (tenantAddedJob) Kind() string { return "{{.M}}.tenants.added" }

type tenantAddedWorker struct {
	river.WorkerDefaults[tenantAddedJob]
	queue *jobqueue.Queue
}

func (w *tenantAddedWorker) Work(ctx context.Context, job *river.Job[tenantAddedJob]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return jobqueue.AddTenant(ctx, w.queue, job.Args.ID)
	})
}

// tenantRemovedJob is a {{.Registry}}.{{exported .Tenant}}Removed in the module's
// inbox: the {{.Tenant}} leaves the module's list, for good.
type tenantRemovedJob struct {
	EventID string    ` + "`" + `json:"event_id" river:"unique"` + "`" + `
	ID      uuid.UUID ` + "`" + `json:"id"` + "`" + `
}

func (tenantRemovedJob) Kind() string { return "{{.M}}.tenants.removed" }

type tenantRemovedWorker struct {
	river.WorkerDefaults[tenantRemovedJob]
	queue *jobqueue.Queue
}

func (w *tenantRemovedWorker) Work(ctx context.Context, job *river.Job[tenantRemovedJob]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		return jobqueue.RemoveTenant(ctx, w.queue, job.Args.ID)
	})
}

{{end}}
// Register has queue run the module's jobs with svc{{range .Jobs}}{{if .Every}}, and schedules {{.Name}}{{end}}{{end}}{{if .PerTenant}};
// {{if .IsRegistry}}its per-tenant jobs run for the {{.Tenant}}s svc, the registry, lists{{else}}its per-tenant jobs run for the {{.Tenant}}s of its list, which the registry's events on bus keep{{end}}{{end}}.
func Register(queue *jobqueue.Queue, svc *app.Service{{if .EveryJobs}}, every Every{{end}}{{if .JobSettings}}, settings app.Settings{{end}}{{if .SharedJobs}}, shared *jobqueue.SharedLimits{{end}}{{if and .PerTenant (not .IsRegistry)}}, bus *eventbus.Bus{{end}}) {
{{- if .PerTenant}}
	perTenant := {{if .IsRegistry}}svc.Tenants{{else}}jobqueue.Listed(queue){{end}}
{{- end}}
{{- if and .PerTenant (not .IsRegistry)}}
	jobqueue.Add(queue, &tenantAddedWorker{queue: queue})
	jobqueue.Add(queue, &tenantRemovedWorker{queue: queue})
	eventbus.Subscribe(bus, func(ctx context.Context, e {{.Registry}}.{{exported .Tenant}}Added) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return queue.Insert(ctx, tenantAddedJob{EventID: id, ID: e.ID}, true)
	})
	eventbus.Subscribe(bus, func(ctx context.Context, e {{.Registry}}.{{exported .Tenant}}Removed) error {
		id, ok := eventbus.ID(ctx)
		if !ok {
			return jobqueue.ErrNoEventID
		}
		return queue.Insert(ctx, tenantRemovedJob{EventID: id, ID: e.ID}, true)
	})
{{- end}}
{{- range .Jobs}}
	jobqueue.Add(queue, &{{unexported .Name}}Worker{svc: svc{{if .TimeoutSetting}}, timeout: settings.{{.Name}}Timeout(){{end}}{{if .SharedLimit}}, queue: queue,
		shared: shared.Of({{quote .SharedLimit}}, {{if .MaxRunning}}app.{{.Name}}MaxRunning{{else}}settings.{{.Name}}MaxRunning(){{end}}, "{{$.M}}.{{.Name}}"){{end}}})
{{- if .Limited}}
	jobqueue.Limit(queue, "{{$.M}}_{{.Queue}}", {{if .MaxRunning}}app.{{.Name}}MaxRunning{{else}}settings.{{.Name}}MaxRunning(){{end}})
{{- end}}
{{- if .UniqueFor}}
	jobqueue.Remember(queue, app.{{.Name}}UniqueFor)
{{- end}}
{{- if .PerTenant}}
	jobqueue.Add(queue, &{{unexported .Name}}EachWorker{queue: queue, tenants: perTenant{{if .Every}}, every: {{template "jobEvery" .}}{{end}}})
{{- if .Every}}
	queue.Every({{template "jobEvery" .}}, {{unexported .Name}}EachArgs{Scheduled: true})
{{- end}}
{{- else if .Every}}
	queue.Every({{template "jobEvery" .}}, {{unexported .Name}}Args{})
{{- end}}
{{- end}}
}
`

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
// requests (enable auth), and the background work that needs while the
// routes are served: fetching the issuer's keys.{{if .Gate}} A request that may
// write in a read-only {{.Tenant}} is refused, but on the operations the API
// specs keep open (scaffold tenant-gate).{{end}}
func protect(cfg PlatformConfig, logger *slog.Logger, mux *http.ServeMux, {{if .Gate}}readOnly{{else}}_{{end}} func(context.Context, uuid.UUID) error) (http.Handler, func(context.Context) error, error) {
	a, err := auth.New(cfg.Auth, logger)
	if err != nil {
		return nil, nil, err
	}
{{- if .Gate}}
	open, err := openapi.OpenWhenReadOnly(apispec.Specs())
	if err != nil {
		return nil, nil, fmt.Errorf("api specs: %w", err)
	}
	a.GateWrites(readOnly, open)
{{- end}}
	return a.Handler(mux), a.Run, nil
}

// handlePublic registers a route of the root's own, GET /healthz, on mux,
// open to every request.
func handlePublic(mux *http.ServeMux, pattern string, h http.HandlerFunc) {
	mux.Handle(pattern, auth.Public(h))
}
{{- else}}
// protect returns the handler serving mux's routes, and the background work
// that needs. The service authenticates no request (scaffold enable auth), so
// it is mux itself, answering a request no route matches with a problem, and
// there is none.
func protect(_ PlatformConfig, _ *slog.Logger, mux *http.ServeMux, _ func(context.Context, uuid.UUID) error) (http.Handler, func(context.Context) error, error) {
	return httpjson.Routes(mux), func(context.Context) error { return nil }, nil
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

const tmplSettingsFile = `package app

// Settings are the {{.M}} module's settings.
//
// The service reads each field from an environment variable named after the
// module and the field, in upper snake case (SMTPHost is {{upper .M}}_SMTP_HOST),
// or the one its env tag names, for a variable other systems set
// (` + "`" + `env:"POD_IP"` + "`" + `), when it starts, and does not start when
// one is missing or invalid. A field is required unless it has a default:
// ` + "`" + `default:"30s"` + "`" + `, or ` + "`" + `default:""` + "`" + ` for an optional string. A value
// the deployment has once, read by other settings too, says
// ` + "`" + `shared:"true"` + "`" + ` in each. A string that takes a few values lists them,
// ` + "`" + `oneof:"fast,slow"` + "`" + `. One that is a secret says ` + "`" + `secret:"true"` + "`" + `,
// unless its variable's name says so (…_KEY, …_SECRET, …_PASSWORD, …_TOKEN):
// the service logs the others as it starts. The tests of the whole service read them from
// {{.M}}test.Env. A setting is a
// string, bool, int, int64, float64, time.Duration or []string
// (comma-separated). scaffold setting adds one; scaffold env lists every
// variable; go tool scaffold docs config explains them, and the names
// reserved for the platform.
//
// The app reads them as s.ports.Settings.
type Settings struct {
}

// Validate checks the settings together, once each is read, such as a minimum
// below its maximum. An error stops the service from starting.
func (s Settings) Validate() error {
	return nil
}
`

const tmplAssemblySettingsGen = `package assembly

import (
{{- if .SettingsCheck}}
	"errors"
	"fmt"
{{- end}}
{{- if .HasSettings}}

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
	{{.Name}}gateway "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}"
{{- end}}
{{- if and .Standin .Standin.Own}}
	{{.Name}}standin "{{$.Imp}}/internal/modules/{{$.M}}/internal/adapter/gateway/{{.Name}}/standin"
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/worker"
{{- end}}
{{- if .HTTPNew.Own}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/httpapi"
{{- end}}
{{- if .EveryJobs}}
	"{{.Imp}}/internal/modules/{{.M}}/internal/adapter/jobs"
{{- end}}
	"{{.Imp}}/internal/platform/env"
)

// Settings are the {{.M}} module's settings, read by LoadSettings: its app's
// Settings, and those of the adapters it builds: its gateways{{if .Standins}} (each one's own, or its
// stand-in's){{end}}{{if .Worker}}, and its worker, in a process that runs it{{end}}{{if .HTTPNew.Own}}, and its HTTP API, in a process that serves routes{{end}}.
type Settings struct {
{{- if .HasSettings}}
	app app.Settings
{{- end}}
{{- if .Worker}}
	// worker reports whether this process runs the module's worker: then
	// the assembly builds it{{if .WorkerNew.Own}}, and its settings are read{{end}}.
	worker bool
{{- end}}
{{- if .WorkerNew.Own}}
	workerSettings worker.Settings
{{- end}}
{{- if .HTTPNew.Own}}
	// api reports whether this process serves routes: then the assembly
	// builds the module's HTTP API, and its settings are read.
	api         bool
	apiSettings httpapi.Settings
{{- end}}
{{- if .EveryJobs}}
	// jobsEvery is how often the module's periodic jobs run.
	jobsEvery jobs.Every
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
	{{.Name}}Gateway {{.Name}}gateway.Settings
{{- end}}
{{- if and .Standin .Standin.Own}}
	{{.Name}}Standin {{.Name}}standin.Settings
{{- end}}
{{- end}}
	// standins are the gateways replaced by their stand-ins (STANDINS).
	standins map[string]bool
}

// LoadSettings reads the {{.M}} module's settings from r, which the
// composition root makes over the environment, and reports every variable
// that is missing or invalid. standins are the module's gateways to replace
// by their stand-ins: their own settings are not read, their stand-ins' are.
// runsWorker reports whether this process runs the modules' workers (a
// worker or all process, serving, with no stand-ins){{if .Worker}}: only then is the module's
// worker built{{if .WorkerNew.Own}} and its settings read{{end}}{{end}}.
// servesRoutes reports whether this process serves the modules' routes (an
// api or all process){{if .HTTPNew.Own}}: only then is the module's HTTP API built and its
// settings read{{end}}.
// r is a platform type rather than a func, so the assembly receives no
// behaviour (rules.md, rule 2).
{{- if .Settings}}
//
{{- range .Settings}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- range .Gateways}}
{{- if .Own}}
//
// Gateway {{.Name}}{{if .Standin}}, unless replaced{{end}}:
{{- range .Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if and .Standin .Standin.Own}}
//
// Gateway {{.Name}}'s stand-in, when it replaces the gateway:
{{- range .Standin.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
//
// The worker, in a process that runs it:
{{- range .WorkerNew.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if .HTTPNew.Own}}
//
// The HTTP API, in a process that serves routes:
{{- range .HTTPNew.Own.Fields}}
//	{{.Var}}: {{.Kind}}
{{- end}}
{{- end}}
{{- if .EveryJobs}}
//
// How often its periodic jobs run, each a duration over 0:
{{- range .EveryJobs}}
//	{{.EveryVar}}: default {{quote .EveryDefault}}
{{- end}}
{{- end}}
func LoadSettings(r *env.Reader, standins []string, runsWorker, servesRoutes bool) (Settings, error) {
	s := Settings{standins: map[string]bool{}{{if .Worker}}, worker: runsWorker{{end}}{{if .HTTPNew.Own}}, api: servesRoutes{{end}}}
	for _, g := range standins {
		s.standins[g] = true
	}
{{- with .SecretVars}}
	r.Secret({{range $i, $v := .}}{{if $i}}, {{end}}"{{$v}}"{{end}})
{{- end}}
{{- if .HasSettings}}
	s.app = app.Settings{
{{- range .Settings}}
{{- if .HasDefault}}
		{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
		{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
	}
{{- end}}
{{- range .Gateways}}
{{- if and .Standin .Standin.Own}}
	if s.standins["{{.Name}}"] {
		s.{{.Name}}Standin = {{.Name}}standin.Settings{
{{- range .Standin.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- if .Own}}
	if !s.standins["{{.Name}}"] {
		s.{{.Name}}Gateway = {{.Name}}gateway.Settings{
{{- range .Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- end}}
{{- if .WorkerNew.Own}}
	if runsWorker {
		s.workerSettings = worker.Settings{
{{- range .WorkerNew.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
{{- if .EveryJobs}}
	s.jobsEvery = jobs.Every{
{{- range .EveryJobs}}
		{{.Name}}: env.Default(r, "{{.EveryVar}}", {{quote .EveryDefault}}, env.PositiveDuration),
{{- end}}
	}
{{- end}}
{{- if .HTTPNew.Own}}
	if servesRoutes {
		s.apiSettings = httpapi.Settings{
{{- range .HTTPNew.Own.Fields}}
{{- if .HasDefault}}
			{{.Name}}: env.Default(r, "{{.Var}}", {{quote .Default}}, env.{{.Parser}}),
{{- else}}
			{{.Name}}: env.Required(r, "{{.Var}}", env.{{.Parser}}),
{{- end}}
{{- end}}
		}
	}
{{- end}}
	if err := r.Err(); err != nil {
		return Settings{}, err
	}
{{- if .SettingsCheck}}
	var errs []error
{{- if .Validate}}
	if err := s.app.Validate(); err != nil {
		errs = append(errs, fmt.Errorf("{{.M}} settings: %w", err))
	}
{{- end}}
{{- range .Gateways}}
{{- if and .Own .Own.Validate}}
	if !s.standins["{{.Name}}"] {
		if err := s.{{.Name}}Gateway.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{$.M}} gateway {{.Name}} settings: %w", err))
		}
	}
{{- end}}
{{- if and .Standin .Standin.Own .Standin.Own.Validate}}
	if s.standins["{{.Name}}"] {
		if err := s.{{.Name}}Standin.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{$.M}} gateway {{.Name}}'s stand-in settings: %w", err))
		}
	}
{{- end}}
{{- end}}
{{- if and .WorkerNew.Own .WorkerNew.Own.Validate}}
	if runsWorker {
		if err := s.workerSettings.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{.M}} worker settings: %w", err))
		}
	}
{{- end}}
{{- if and .HTTPNew.Own .HTTPNew.Own.Validate}}
	if servesRoutes {
		if err := s.apiSettings.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("{{.M}} httpapi settings: %w", err))
		}
	}
{{- end}}
	if err := errors.Join(errs...); err != nil {
		return Settings{}, err
	}
{{- end}}
	return s, nil
}
`

const tmplGatewayPort = `// {{.Port}} is how the {{.M}} module reaches a service outside this one,
// in this module's own terms: what it needs done, never how (no URLs, SDK
// types or wire formats). The gateway/{{.G}} adapter implements it.
type {{.Port}} interface {
	// Add the methods the Service needs, ctx first and error last.
}
`

const tmplGateway = `// Package {{.G}} implements the {{.M}} module's {{.Port}} port: how it
// reaches a service outside this one. It turns the app's requests into the
// service's calls, and the service's answers and errors into the app's types;
// no business rule belongs here. What the outside service needs to look like
// (an email's template, a request's body) is the module's, and lives here.
//
// Read hosts and keys from the gateway's own Settings. Call an HTTP API with
// telemetry.HTTPClient, which traces each call. Technical code this module's
// gateways share (a browser driver) goes in the module's own
// internal/platform/<name>, which knows none of the module's types; code
// other modules' gateways share too (a protocol's client), in
// internal/platform. Services reached through the same client and protocol
// (two mail providers read over one IMAP client) are one gateway.
//
// What a gateway is, its New, Close and Ready: go tool scaffold docs gateways.
package {{.G}}

import (
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// Settings are the gateway's own settings, read when the service builds it
// (not when a stand-in replaces it): each field from
// {{upper .M}}_{{upperSnake .G}}_<FIELD> in upper snake case (Host is
// {{upper .M}}_{{upperSnake .G}}_HOST), or the variable its env tag names
// (` + "`" + `env:"…"` + "`" + `); required unless it has a default (` + "`" + `default:"30s"` + "`" + `). The
// types and tags are a module setting's: go tool scaffold docs config.
type Settings struct {
}

// Validate checks the settings together, once each is read. An error stops
// the service from starting.
func (s Settings) Validate() error {
	return nil
}

// Gateway is the {{.M}} module's app.{{.Port}}.
type Gateway struct {
	settings Settings
	logger   *slog.Logger
}

var _ app.{{.Port}} = (*Gateway)(nil)

// New returns the Gateway, configured by its settings. When
// building it can fail (connecting, say), New returns (*Gateway, error): an
// error stops the service at start. When it holds a connection, give the
// Gateway a Close() error, called when the service stops. When whether it
// can reach its service now is worth knowing, give it Ready(ctx
// context.Context) error, which GET /readyz calls. The assembly follows what
// New, Close and Ready say.
func New(settings Settings, logger *slog.Logger) *Gateway {
	return &Gateway{settings: settings, logger: logger}
}
`

const tmplCLI = `// Package cli runs the {{.M}} module's use cases from the command line:
// <service> {{.M}} <command> [arguments], with the service's configuration
// and every module built, but nothing served and no background work (to
// try one use case locally, or for an operator's one-off task). A command
// parses its arguments, calls the app, and writes what it got to out; no
// business rule belongs here.
//
// When to write one: go tool scaffold docs processes.
package cli

import (
	"context"
	"io"
	"log/slog"

	"{{.Imp}}/internal/modules/{{.M}}/internal/app"
)

// CLI holds the {{.M}} module's commands.
type CLI struct {
	svc    *app.Service
	logger *slog.Logger
}

// New returns the module's commands, calling svc.
func New(svc *app.Service, logger *slog.Logger) *CLI {
	return &CLI{svc: svc, logger: logger}
}

// Commands are the module's commands, by name. Each parses args first (a
// flag.FlagSet named after it, with flag.ContinueOnError), reads what is
// piped to it from in, when it wants it (a secret, which is never an
// argument: others on the machine see those), and fails with the error to
// report: the binary then exits with 1, or with the code exitcode.With
// (internal/platform/exitcode) gives it. <service> {{.M}}
// <command> -h runs the command with no service (c.svc is nil) and no
// configuration, to print its flags: parse before calling c.svc.
func (c *CLI) Commands() map[string]func(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	return map[string]func(ctx context.Context, args []string, in io.Reader, out io.Writer) error{
		// "import": c.importFile, // <service> {{.M}} import -file orders.csv
	}
}
`

// jobTemplates are the named templates the jobs adapter's template calls:
// a job's arguments as Enqueue builds them, and its interval.
const jobTemplates = `{{define "jobArgs"}}{{unexported .Job.Name}}Args{Job: job{{if and .Job.Unique .D.Tenant}}, Tenant: tenantOf(ctx){{end}}}{{end}}
{{- define "jobEvery"}}{{if .Generated}}app.{{.Name}}Every{{else}}every.{{.Name}}{{end}}{{end}}`

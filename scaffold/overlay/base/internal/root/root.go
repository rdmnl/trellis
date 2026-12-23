// Package root is the composition root: it reads the configuration (the
// enabled capabilities' in platform_gen.go, the modules' in settings_gen.go),
// installs process-wide state, builds every module (modules_gen.go), wires
// them together, and runs the HTTP server and the modules' background work,
// or one of them (Process), until the process is told to stop.
//
// Nothing here is business: a module's code never goes in root.
package root

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/buildinfo"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/drain"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/eventbus"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/exitcode"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/readiness"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/sse"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

// DefaultAddr is the listen address used when HTTP_ADDR is unset.
const DefaultAddr = ":8080"

// shutdownTimeout bounds how long in-flight requests get after a stop
// signal, when the Config does not say.
const shutdownTimeout = 10 * time.Second

// cutShortTimeout bounds how long the requests cut short after that get to
// answer, their contexts cancelled.
const cutShortTimeout = 2 * time.Second

// errCutShort is why the context of a request still running when the time
// to finish is over is cancelled (context.Cause).
var errCutShort = errors.New("root: the service stopped before the request finished")

// Config is the service's configuration, read once at start.
type Config struct {
	// Addr is the HTTP listen address.
	Addr string
	// Process is what this process runs: the modules' routes, their
	// background work, or both (process.go).
	Process Process
	// LogFormat is how log records are written: JSON lines, by default, for
	// a log collector, or text for a person reading a terminal.
	LogFormat LogFormat
	// LogLevel is the least severe level written: info by default; debug
	// adds what is only for debugging, warn and error keep fewer records.
	LogLevel slog.Level
	// Telemetry configures OpenTelemetry. It exports when
	// OTEL_EXPORTER_OTLP_ENDPOINT is set and OTEL_SDK_DISABLED is not true;
	// OTEL_SERVICE_NAME names the service, by default after its binary.
	Telemetry telemetry.Config
	// SafeKeys are the attributes that may be sent to an error tracker or a
	// collector outside the region (redact.Policy): the scaffold's, and the
	// service's own (safeKeys, in telemetry.go).
	SafeKeys redact.Keys
	// ProblemTypes is the address the service's problem types are
	// documented under (PROBLEM_TYPES_URL): a problem's type is it followed
	// by the problem's code. Empty, every problem's type is about:blank.
	ProblemTypes string
	// TrustedProxies are the proxies in front of the service, whose
	// X-Forwarded-For httpjson.ClientAddr believes (HTTP_TRUSTED_PROXIES).
	TrustedProxies []netip.Prefix
	// Timeouts bound what a client may keep a connection for.
	Timeouts Timeouts
	// Stopping says how the service stops.
	Stopping Stopping
	// TrustedTraces are the networks whose requests' trace is continued
	// (HTTP_TRUSTED_TRACES): the deployment's own services. Every other
	// request begins a trace of its own.
	TrustedTraces []netip.Prefix
	// Platform configures the capabilities the service has enabled
	// (platform_gen.go).
	Platform PlatformConfig
	// Build is the binary's build: its version and commit.
	Build buildinfo.Info
	// Standins are the gateways replaced by their stand-ins (STANDINS), as
	// <module>/<gateway>: the service then runs no background work, and is
	// never ready (standins.go).
	Standins []string
	// Modules are the modules' own settings (settings_gen.go).
	Modules ModuleSettings
	// Input is what a command reads as its standard input; nil is empty. A
	// process that serves reads none.
	Input io.Reader
	// command is the module whose command the process runs; "" when it
	// serves.
	command string
	// read are the variables all of this, the modules' settings included, was
	// read from, as they may be logged.
	read []env.Setting
}

// Timeouts are how long a connection may take for each part of a request; 0
// is no limit.
type Timeouts struct {
	// Read is how long a client has to send its whole request
	// (HTTP_READ_TIMEOUT).
	Read time.Duration
	// Write is how long a request may take until its answer is sent, from
	// when it came (HTTP_WRITE_TIMEOUT), or from the end of a body read with
	// httpjson.BodyReader. A route that takes longer moves its own deadline
	// (http.ResponseController), as sse.Serve does.
	Write time.Duration
	// Idle is how long a connection stays open between two requests
	// (HTTP_IDLE_TIMEOUT).
	Idle time.Duration
}

// Stopping is how the service stops once it is told to.
type Stopping struct {
	// Delay is how long it goes on serving, with GET /readyz failing, before
	// it takes no more requests (SHUTDOWN_DELAY): the time a load balancer
	// needs to see it and send requests elsewhere.
	Delay time.Duration
	// Timeout is how long running requests and jobs then get to finish
	// (SHUTDOWN_TIMEOUT); shutdownTimeout when 0.
	Timeout time.Duration
}

// LoadConfig reads the configuration of a process serving, through getenv
// (os.Getenv in production). It is the only place configuration is read.
// It reports every variable that is missing or invalid, not only the first.
func LoadConfig(getenv func(string) string) (Config, error) { return loadConfig(getenv, "") }

// loadConfig is LoadConfig, or, for a command of module command, reads what
// that needs. Only the settings of modules the process builds are read
// (neededModules). The
// modules' workers' settings are read only for a process that runs them:
// serving, as a worker or all process, with no stand-ins; their HTTP APIs'
// only for one that serves routes, an api or all process.
func loadConfig(getenv func(string) string, command string) (Config, error) {
	r := env.NewReader(getenv)
	cfg := readConfig(r)
	cfg.command = command
	var modules ModuleSettings
	var err error
	if command != "" {
		modules, err = readModuleSettings(getenv, cfg.Standins, false, false, neededModules(false, false, command))
	} else {
		worker, routes := cfg.runs()
		modules, err = loadModuleSettings(getenv, cfg.Standins, worker, routes)
	}
	r.Add(err)
	if err := r.Err(); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	cfg.Modules, cfg.read = modules, env.Merge(r.Settings(), modules.Read)
	if command != "" {
		// A command is no process of the service's: its telemetry names none.
		cfg.Telemetry.Process = ""
	}
	return cfg, nil
}

// runs reports whether a process serving with c runs the modules' workers,
// which none does with stand-ins, and whether it serves their routes.
func (c Config) runs() (worker, routes bool) {
	return c.Process.works() && len(c.Standins) == 0, c.Process.serves()
}

// readConfig reads the service's own configuration and its capabilities',
// recording problems in r.
func readConfig(r *env.Reader) Config {
	cfg := readOwnConfig(r)
	cfg.Platform = loadPlatformConfig(r)
	return cfg
}

// readOwnConfig reads the service's own configuration.
func readOwnConfig(r *env.Reader) Config {
	process := env.Default(r, "PROCESS", string(ProcessAll), parseProcess)
	build := buildinfo.Read()
	standins := env.Default(r, "STANDINS", "", parseStandins(gateways()))
	if len(standins) > 0 && process == ProcessWorker {
		r.Add(errors.New("STANDINS: a worker process never runs with stand-ins: it would take real work and lose its results"))
	}
	endpoint := env.Default(r, "OTEL_EXPORTER_OTLP_ENDPOINT", "", env.String)
	disabled := env.Default(r, "OTEL_SDK_DISABLED", "false", env.String)
	inRegion := env.Default(r, "TELEMETRY_IN_REGION", "false", env.Bool)
	keys, err := redact.NewKeys(safeKeys()...)
	r.Add(err)
	return Config{
		Build:     build,
		Standins:  standins,
		Addr:      env.Default(r, "HTTP_ADDR", DefaultAddr, env.String),
		Process:   process,
		LogFormat: env.Default(r, "LOG_FORMAT", string(LogJSON), parseLogFormat),
		LogLevel:  env.Default(r, "LOG_LEVEL", "info", parseLogLevel),
		Telemetry: telemetry.Config{
			Export:         endpoint != "" && disabled != "true",
			ServiceName:    env.Default(r, "OTEL_SERVICE_NAME", filepath.Base(os.Args[0]), env.String),
			ServiceVersion: build.Release(),
			Process:        string(process),
			Policy:         redact.Policy{Keys: keys, InRegion: inRegion},
		},
		SafeKeys:       keys,
		ProblemTypes:   env.Default(r, "PROBLEM_TYPES_URL", "", httpjson.ParseTypesURL),
		TrustedProxies: env.Default(r, "HTTP_TRUSTED_PROXIES", "", httpjson.ParseTrustedProxies),
		TrustedTraces:  env.Default(r, "HTTP_TRUSTED_TRACES", "", httpjson.ParseTrustedProxies),
		Timeouts: Timeouts{
			Read:  env.Default(r, "HTTP_READ_TIMEOUT", "30s", env.Duration),
			Write: env.Default(r, "HTTP_WRITE_TIMEOUT", "2m", env.Duration),
			Idle:  env.Default(r, "HTTP_IDLE_TIMEOUT", "2m", env.Duration),
		},
		Stopping: Stopping{
			Delay:   env.Default(r, "SHUTDOWN_DELAY", "0s", env.Duration),
			Timeout: env.Default(r, "SHUTDOWN_TIMEOUT", "10s", env.PositiveDuration),
		},
	}
}

// NewHandler builds every module from cfg, wires them and returns the HTTP
// handler serving all of their routes, plus GET /healthz, and a function
// that releases what the modules opened. The modules' background work does
// not run: Run runs it. With auth, so does fetching the issuer's keys: give
// NewHandler a static key (authtest.Issuer's Config).
func NewHandler(ctx context.Context, cfg Config, logger *slog.Logger) (http.Handler, func(), error) {
	svc, err := build(ctx, cfg, logger)
	if err != nil {
		return nil, nil, err
	}
	return svc.handler, svc.close, nil
}

// modules are the built modules, as root uses them (modules_gen.go).
type modules struct {
	run      func(context.Context) error            // every module's background work
	close    func()                                 // releases what buildModules opened
	ready    map[string]func(context.Context) error // GET /readyz's checks, by name
	commands map[string]map[string]command          // the modules' commands, by module and name
	// readOnly, with the tenant gate (scaffold tenant-gate), returns the
	// refusal of a change to a read-only tenant, nil for a writable one: the
	// registry module's ReadOnly.
	readOnly func(ctx context.Context, id uuid.UUID) error
}

// command is a module's command (its cli adapter): it parses args, does
// its work, on what it reads from in when it wants more, and writes what it
// got to out.
type command = func(ctx context.Context, args []string, in io.Reader, out io.Writer) error

// service is the built service.
type service struct {
	handler  http.Handler                  // every module's routes, plus GET /healthz and GET /readyz
	health   http.Handler                  // GET /healthz and GET /readyz alone, for a worker process
	run      func(context.Context) error   // every module's background work
	serving  func(context.Context) error   // what serving the routes needs in the background
	close    func()                        // releases what the modules opened
	commands map[string]map[string]command // the modules' commands
	timeouts Timeouts                      // of the server's connections
	stopping Stopping
	unready  func() // has GET /readyz fail from now on
}

func build(ctx context.Context, cfg Config, logger *slog.Logger) (*service, error) {
	bus := eventbus.New(func(ctx context.Context, event string, err error) {
		logger.ErrorContext(ctx, "event handler failed", "event", event, "error", err)
	})
	healthz := func(w http.ResponseWriter, r *http.Request) {
		httpjson.Write(w, r, http.StatusOK, map[string]string{"status": "ok"})
	}
	mux := http.NewServeMux()
	handlePublic(mux, "GET /healthz", healthz)
	health := http.NewServeMux()
	handlePublic(health, "GET /healthz", healthz)
	mods, err := buildModules(ctx, cfg, logger, bus, mux)
	if err != nil {
		return nil, fmt.Errorf("build modules: %w", err)
	}
	if len(cfg.Standins) > 0 {
		mods.ready["standins"] = standinsCheck
	}
	routes, serving, authReady, err := protect(cfg.Platform, logger, mux, mods.readOnly)
	if err != nil {
		mods.close()
		return nil, err
	}
	// Only a process serving the routes fetches the issuer's keys (serving)
	// and verifies tokens with them: a worker's readiness waits on neither.
	if authReady != nil && cfg.Process.serves() {
		mods.ready["auth"] = authReady
	}
	readyz := readiness.New(mods.ready, logger)
	handlePublic(mux, "GET /readyz", readyz.ServeHTTP)
	handlePublic(health, "GET /readyz", readyz.ServeHTTP)
	schemas, err := bodySchemas()
	if err != nil {
		mods.close()
		return nil, fmt.Errorf("api specs: %w", err)
	}
	joins := func(r *http.Request) bool {
		return httpjson.InNetworks(httpjson.ClientAddrBehind(r, cfg.TrustedProxies), cfg.TrustedTraces)
	}
	return &service{handler: telemetry.HTTPHandlerJoining(httpjson.Handler(routes, httpjson.Options{TypesURL: cfg.ProblemTypes, Schemas: schemas, TrustedProxies: cfg.TrustedProxies, Logger: logger}), joins),
		health: telemetry.HTTPHandler(httpjson.Handler(httpjson.Routes(health), httpjson.Options{TypesURL: cfg.ProblemTypes, Logger: logger})), run: mods.run,
		serving: serving, close: mods.close, commands: mods.commands, timeouts: cfg.Timeouts,
		stopping: cfg.Stopping, unready: readyz.Stop}, nil
}

// Run listens on cfg.Addr and runs what cfg.Process asks for, the modules'
// routes, their background work or both, until ctx is done or one of them
// fails; then it shuts the server down gracefully.
func Run(ctx context.Context, cfg Config, logger *slog.Logger) error {
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Addr, err)
	}
	return runOn(ctx, cfg, logger, ln)
}

// runOn is Run on a listener of the caller's.
func runOn(ctx context.Context, cfg Config, logger *slog.Logger, ln net.Listener) error {
	// Which build starts, before what can fail.
	starting := []any{"version", cfg.Build.Version, "commit", cfg.Build.Revision}
	if worker, routes := cfg.runs(); worker != routes {
		// It builds part of the service: those modules, and no others.
		starting = append(starting, "modules", slices.Sorted(maps.Keys(neededModules(worker, routes, ""))))
	}
	logger.Info("starting", starting...)
	if len(cfg.Standins) > 0 {
		logger.Warn("stand-ins replace gateways: no background work runs, and GET /readyz fails", "standins", cfg.Standins)
		if cfg.Process == ProcessAll {
			cfg.Process = ProcessAPI
		}
	}
	svc, err := build(ctx, cfg, logger)
	if err != nil {
		if ctx.Err() != nil {
			// Stopped while starting (a cancelled connection, say): a stop,
			// not a failure.
			return ln.Close()
		}
		return errors.Join(err, ln.Close())
	}
	defer svc.close()
	return svc.start(ctx, cfg.Process, ln, logger)
}

// serve serves srv on ln until ctx is done, then shuts it down gracefully,
// as stopping says: it calls unready and goes on serving for a while; then
// streams (sse.Serve) end at once, told to reconnect; other requests, and
// the connections handlers took over (WebSockets: drain.OnStop tells them),
// get a time to finish, and then their contexts are cancelled, so what they
// hold (a connection of the pool) is given back and the modules close.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, logger *slog.Logger, stopping Stopping, unready func()) error {
	finish := stopping.Timeout
	if finish <= 0 {
		finish = shutdownTimeout
	}
	stop := make(chan struct{})
	requests, cutShort := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cutShort(nil)
	taken := drain.New()
	srv.BaseContext = func(net.Listener) context.Context { return taken.With(sse.WithStop(requests, stop)) }
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	logger.Info("shutting down", "delay", stopping.Delay, "timeout", finish)
	unready()
	if stopping.Delay > 0 {
		select {
		case err := <-errc:
			return fmt.Errorf("serve: %w", err)
		case <-time.After(stopping.Delay):
		}
	}
	close(stop)
	taken.Stop()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finish)
	defer cancel()
	err := srv.Shutdown(shutdownCtx)
	if err == nil {
		err = taken.Wait(shutdownCtx)
	}
	if err != nil {
		logger.Warn("requests still running at shutdown are cut short", "after", finish)
		cutShort(errCutShort)
		last, cancel := context.WithTimeout(context.WithoutCancel(ctx), cutShortTimeout)
		defer cancel()
		if lerr := srv.Shutdown(last); lerr != nil {
			_, cerr := taken.Close()
			return errors.Join(fmt.Errorf("shutdown: %w", err), srv.Close(), cerr)
		}
		if taken.Wait(last) != nil {
			// Their handlers do not heed their contexts: a read of a closed
			// connection ends them.
			n, cerr := taken.Close()
			logger.Warn("connections still open at shutdown are closed", "connections", n)
			closed, cancel := context.WithTimeout(context.WithoutCancel(ctx), cutShortTimeout)
			defer cancel()
			if taken.Wait(closed) != nil {
				return errors.Join(fmt.Errorf("shutdown: handlers of %d connections still run: %w", n, err), cerr)
			}
		}
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

// Main runs the service until SIGINT or SIGTERM and returns the process exit
// code. It installs the process-wide state: the logger and signal handling.
// With arguments, it runs one module's command instead (runCommand), or
// lists the commands, or prints a command's flags (help); with -version, it
// prints the build and exits.
func Main() int { return mainWith(os.Getenv, os.Args[1:], os.Stdout, os.Stderr) }

// mainWith is Main reading the environment through getenv and logging to
// stderr. Help needs no configuration (help). Otherwise the configuration
// is read first, so that every log record names the process, or the
// command; when it is wrong, every problem is reported in one record and
// nothing starts. With sentry, every record at ERROR is also reported
// (reportErrors), and what is left is sent before it returns.
func mainWith(getenv func(string) string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-version" || args[0] == "--version") {
		fmt.Fprintln(stdout, buildinfo.Read())
		return 0
	}
	// The format and level are read on their own, so that help, and a
	// configuration that cannot be loaded, are still written in that format.
	format, level := logOptionsOf(getenv)
	command := len(args) > 0
	if command {
		if code, done := help(args, newLogger(stderr, format, level, "", redact.Policy{}), stdout, stderr); done {
			return code
		}
	}
	module := ""
	if command {
		module = args[0]
	}
	cfg, err := loadConfig(getenv, module)
	logger := newLogger(stderr, format, level, cfg.Process, cfg.Telemetry.Policy)
	stopped := "stopped"
	if command {
		// A command is not one of the service's processes: its records name
		// the command instead.
		logger = newLogger(stderr, format, level, "", cfg.Telemetry.Policy).With("command", args[0]+" "+args[1])
		stopped = "command failed"
	}
	if err != nil {
		logger.Error(stopped, "error", err)
		return 1
	}
	reporting, flush, err := reportErrors(cfg, logger)
	if err != nil {
		logger.Error(stopped, "error", err)
		return 1
	}
	defer flush()
	logger = reporting
	useAsDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	run := func(ctx context.Context) error { return Run(ctx, cfg, logger) }
	if command {
		cfg.Input = os.Stdin
		run = func(ctx context.Context) error { return runCommand(ctx, cfg, logger, args, stdout) }
	}
	if !command {
		logSettings(logger, cfg.read)
	}
	err = runWithTelemetry(ctx, cfg, logger, run)
	code, report := 0, err
	if err != nil {
		code = 1
	}
	if command {
		code, report = exitcode.Of(err)
	}
	if report != nil {
		logger.Error(stopped, "error", report)
	}
	return code
}

// logSettings logs, in one record, what the process runs with: every
// variable it read, those set and those left at their default, with no
// secret's value.
func logSettings(logger *slog.Logger, read []env.Setting) {
	var set, unset []slog.Attr
	for _, s := range read {
		if s.Default {
			unset = append(unset, slog.String(s.Name, s.Value))
		} else {
			set = append(set, slog.String(s.Name, s.Value))
		}
	}
	logger.LogAttrs(context.Background(), slog.LevelInfo, "settings",
		slog.Attr{Key: "set", Value: slog.GroupValue(set...)}, slog.Attr{Key: "default", Value: slog.GroupValue(unset...)})
}

// help answers, before any configuration is read, a command line that runs
// no command: one naming no command, or an unknown one, gets the list of
// commands (exit 2; 0 for -h alone, on stdout), and a command given -h
// (-help, --help) is run with no service, to print its flags (exit 0). It
// reports false for a command to run.
func help(args []string, logger *slog.Logger, stdout, stderr io.Writer) (int, bool) {
	cmds := helpCommands(logger)
	if len(args) >= 2 {
		if run, ok := cmds[args[0]][args[1]]; ok {
			if !helpAsked(args[2:]) {
				return 0, false
			}
			return runHelp(run, args, stdout, stderr), true
		}
	}
	if len(args) == 1 && helpAsked(args) {
		fmt.Fprint(stdout, usage(cmds))
		return 0, true
	}
	if len(args) >= 2 {
		fmt.Fprintf(stderr, "no command %q of module %q\n", args[1], args[0])
	}
	fmt.Fprint(stderr, usage(cmds))
	return 2, true
}

// helpAsked reports whether args, before a --, hold -h, -help or --help.
func helpAsked(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// runHelp runs the command args name, with no service, for the flags it
// prints when given -h: its flag.FlagSet returns flag.ErrHelp.
func runHelp(run command, args []string, stdout, stderr io.Writer) (code int) {
	defer func() {
		// A command that calls its service before parsing its arguments
		// finds none.
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "%s %s -h: the command failed with no service (%v): it parses its arguments before calling the service\n", args[0], args[1], r)
			code = 2
		}
	}()
	if err := run(context.Background(), args[2:], strings.NewReader(""), stdout); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(stderr, "%s %s: %v\n", args[0], args[1], err)
		return 2
	}
	return 0
}

// usage is the binary's usage, with every module's command.
func usage(cmds map[string]map[string]command) string {
	name := filepath.Base(os.Args[0])
	var b strings.Builder
	fmt.Fprintf(&b, "usage: %[1]s <module> <command> [arguments]\n       %[1]s <module> <command> -h\n       %[1]s -version\n\ncommands:\n", name)
	n := 0
	for _, m := range slices.Sorted(maps.Keys(cmds)) {
		for _, c := range slices.Sorted(maps.Keys(cmds[m])) {
			fmt.Fprintf(&b, "  %s %s\n", m, c)
			n++
		}
	}
	if n == 0 {
		b.WriteString("  none: a module's cli adapter declares them\n")
	}
	return b.String()
}

// runCommand runs the module's command args name (<module> <command>
// [arguments]) with that module and those it needs built (neededModules), as
// for serving, but nothing served and no background work; then it closes
// what it built.
func runCommand(ctx context.Context, cfg Config, logger *slog.Logger, args []string, out io.Writer) error {
	// It has the database's connections a request would, all of them: no
	// background work takes a share.
	cfg.Process, cfg.command = ProcessAPI, args[0]
	svc, err := build(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer svc.close()
	run, ok := svc.commands[args[0]][args[1]]
	if !ok {
		return fmt.Errorf("no command %q of module %q", args[1], args[0])
	}
	in := cfg.Input
	if in == nil {
		in = strings.NewReader("")
	}
	return run(ctx, args[2:], commandInput(ctx, in), out)
}

// runWithTelemetry runs run with telemetry set up, and flushes the
// telemetry when it returns.
func runWithTelemetry(ctx context.Context, cfg Config, logger *slog.Logger, run func(context.Context) error) error {
	shutdown, err := telemetry.Setup(ctx, cfg.Telemetry, logger)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		if err := shutdown(ctx); err != nil {
			logger.Error("telemetry shutdown", "error", err)
		}
	}()
	return run(ctx)
}

// durationString writes a time.Duration as people read it ("11s"), as the
// text format does: the JSON format would write its nanoseconds.
func durationString(_ []string, a slog.Attr) slog.Attr {
	if a.Value.Kind() == slog.KindDuration {
		a.Value = slog.StringValue(a.Value.Duration().String())
	}
	return a
}

// useAsDefault makes logger the process's default, so that what a library
// writes through the log package, or slog's package-level functions, is a
// record of the service's format too, not a line of plain text.
func useAsDefault(logger *slog.Logger) {
	// Those messages are not the service's own (redact.Library).
	slog.SetDefault(slog.New(redact.Library(logger.Handler(), "library")))
}

// LogFormat is how the service writes its log records (LOG_FORMAT).
type LogFormat string

const (
	LogJSON LogFormat = "json" // one JSON object per line, the default
	LogText LogFormat = "text" // key=value pairs
)

func parseLogFormat(s string) (LogFormat, error) {
	switch f := LogFormat(s); f {
	case LogJSON, LogText:
		return f, nil
	}
	return "", errors.New("want json or text")
}

// parseLogLevel reads LOG_LEVEL: debug, info, warn or error.
func parseLogLevel(s string) (slog.Level, error) {
	switch s {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, errors.New("want debug, info, warn or error")
}

// logOptionsOf is the format and level LOG_FORMAT and LOG_LEVEL name: JSON
// and info when they name none (unset, or invalid: then LoadConfig reports
// it).
func logOptionsOf(getenv func(string) string) (LogFormat, slog.Level) {
	format, err := parseLogFormat(getenv("LOG_FORMAT"))
	if err != nil {
		format = LogJSON
	}
	level, err := parseLogLevel(getenv("LOG_LEVEL"))
	if err != nil {
		level = slog.LevelInfo
	}
	return format, level
}

// newLogger returns the process-wide logger, writing to w in format f the
// records at level or above: every record names the process (when its
// configuration could be read), and every record logged with the context of
// a traced request carries its trace and span IDs, and the request's. What is
// exported of them, policy says.
func newLogger(w io.Writer, f LogFormat, level slog.Level, p Process, policy redact.Policy) *slog.Logger {
	var h slog.Handler = slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level, ReplaceAttr: durationString})
	if f == LogText {
		h = slog.NewTextHandler(w, &slog.HandlerOptions{Level: level})
	}
	logger := slog.New(telemetry.LogHandler(h, policy))
	if p != "" {
		logger = logger.With("process", string(p))
	}
	return logger
}

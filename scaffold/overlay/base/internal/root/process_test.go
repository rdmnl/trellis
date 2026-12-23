package root

import (
	"bytes"
	"context"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/buildinfo"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/eventbus"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

// fakeService has one module route, GET /things, background work that
// reports when it starts, and background work for serving the routes (with
// auth, fetching the issuer's keys) that reports when it starts.
func fakeService(started, serving chan<- struct{}) *service {
	ok := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /things", ok)
	health := http.NewServeMux()
	health.HandleFunc("GET /healthz", ok)
	return &service{handler: mux, health: health, close: func() {}, unready: func() {},
		run: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return nil
		},
		serving: func(context.Context) error {
			close(serving)
			return nil // done: the others go on
		}}
}

func TestProcesses(t *testing.T) {
	for _, tc := range []struct {
		p              Process
		routes, worked bool
	}{
		{ProcessAll, true, true},
		{"", true, true},
		{ProcessAPI, true, false},
		{ProcessWorker, false, true},
	} {
		t.Run(string(tc.p), func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			started, serving := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- fakeService(started, serving).start(ctx, tc.p, ln, slog.New(slog.DiscardHandler)) }()

			get := func(path string) int {
				t.Helper()
				resp, err := http.Get("http://" + ln.Addr().String() + path)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode
			}
			if got := get("/healthz"); got != http.StatusOK {
				t.Errorf("GET /healthz: %d, want 200 in every process", got)
			}
			want := http.StatusNotFound
			if tc.routes {
				want = http.StatusOK
			}
			if got := get("/things"); got != want {
				t.Errorf("GET /things (a module route): %d, want %d", got, want)
			}
			if tc.worked {
				select {
				case <-started:
				case <-time.After(5 * time.Second):
					t.Error("the background work did not start")
				}
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			select {
			case <-started:
				if !tc.worked {
					t.Error("the background work ran")
				}
			default:
			}
			select {
			case <-serving:
				if !tc.routes {
					t.Error("what serving the routes needs ran in a process that serves none")
				}
			default:
				if tc.routes {
					t.Error("what serving the routes needs did not run")
				}
			}
		})
	}
}

func TestReadProcess(t *testing.T) {
	// What a service with postgres, auth, storage and tickets requires.
	vars := map[string]string{"DATABASE_URL": "postgres://localhost/app", "AUTH_JWKS_URL": "https://issuer.test/jwks",
		"AUTH_ISSUER": "https://issuer.test", "AUTH_AUDIENCE": "app", "AUTH_ALGORITHMS": "RS256",
		"STORAGE_URL": "s3://store.test/bucket?region=r", "TICKET_KEYS": "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="}
	getenv := func(k string) string { return vars[k] }
	read := func() (Config, error) {
		r := env.NewReader(getenv)
		cfg := readConfig(r)
		return cfg, r.Err()
	}
	if cfg, err := read(); err != nil || cfg.Process != ProcessAll || cfg.Telemetry.Process != "all" {
		t.Errorf("without PROCESS: %q, telemetry %q, %v; want all", cfg.Process, cfg.Telemetry.Process, err)
	}
	for _, p := range []Process{ProcessAll, ProcessAPI, ProcessWorker} {
		vars["PROCESS"] = string(p)
		if cfg, err := read(); err != nil || cfg.Process != p {
			t.Errorf("PROCESS=%s: %q, %v", p, cfg.Process, err)
		}
	}
	vars["PROCESS"] = "web"
	if _, err := read(); err == nil || !strings.Contains(err.Error(), "PROCESS") {
		t.Errorf("PROCESS=web: %v, want an error naming PROCESS", err)
	}
}

// TestMainReportsAWrongProcessOnce: an unknown PROCESS stops the service at
// start, in one record on stderr with every other configuration problem,
// without repeating the value.
func TestMainReportsAWrongProcessOnce(t *testing.T) {
	var stderr bytes.Buffer
	vars := map[string]string{"PROCESS": "web-and-jobs"}
	if code := mainWith(func(k string) string { return vars[k] }, nil, io.Discard, &stderr); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
	out := stderr.String()
	if n := strings.Count(out, "\n"); n != 1 {
		t.Errorf("%d lines on stderr, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "PROCESS: want all, api or worker") || strings.Contains(out, "web-and-jobs") {
		t.Errorf("stderr = %q, want PROCESS's problem without its value", out)
	}
}

func TestLogsNameTheProcess(t *testing.T) {
	for _, c := range []struct {
		format LogFormat
		want   string
	}{
		{LogJSON, `"process":"worker"`},
		{LogText, "process=worker"},
	} {
		var b bytes.Buffer
		newLogger(&b, c.format, slog.LevelInfo, ProcessWorker, redact.Policy{}).Info("hello")
		if !strings.Contains(b.String(), c.want) {
			t.Errorf("%s log record %q does not name the process (%s)", c.format, b.String(), c.want)
		}
	}
}

// TestLogFormat: records are JSON unless LOG_FORMAT is text, at info and
// above unless LOG_LEVEL says otherwise; a bad value is a configuration
// problem, reported in JSON.
func TestLogFormat(t *testing.T) {
	for _, c := range []struct {
		format, level string
		want          string // the prefix of what Debug, Info and Warn write
	}{
		{"", "", `{"time":`},
		{"json", "", `{"time":`},
		{"text", "", "time="},
	} {
		env := map[string]string{"LOG_FORMAT": c.format, "LOG_LEVEL": c.level}
		format, level := logOptionsOf(func(k string) string { return env[k] })
		var b bytes.Buffer
		newLogger(&b, format, level, "", redact.Policy{}).Info("hello")
		if !strings.HasPrefix(b.String(), c.want) {
			t.Errorf("LOG_FORMAT=%q: records are not %s…: %q", c.format, c.want, b.String())
		}
	}
	for _, c := range []struct {
		level string
		lines int // of Debug, Info, Warn and Error, one each
	}{
		{"", 3}, {"info", 3}, {"debug", 4}, {"warn", 2}, {"error", 1}, {"loud", 3},
	} {
		env := map[string]string{"LOG_LEVEL": c.level}
		format, level := logOptionsOf(func(k string) string { return env[k] })
		var b bytes.Buffer
		logger := newLogger(&b, format, level, "", redact.Policy{})
		logger.Debug("d")
		logger.Info("i")
		logger.Warn("w")
		logger.Error("e")
		if n := strings.Count(b.String(), "\n"); n != c.lines {
			t.Errorf("LOG_LEVEL=%q: %d records written, want %d:\n%s", c.level, n, c.lines, b.String())
		}
	}
	var stderr bytes.Buffer
	env := map[string]string{"LOG_FORMAT": "yaml"}
	if code := mainWith(func(k string) string { return env[k] }, nil, io.Discard, &stderr); code != 1 {
		t.Errorf("LOG_FORMAT=yaml: exit code %d, want 1", code)
	}
	if out := stderr.String(); !strings.HasPrefix(out, `{"time":`) || !strings.Contains(out, "LOG_FORMAT: want json or text") {
		t.Errorf("LOG_FORMAT=yaml: stderr = %q, want the problem as a JSON record", out)
	}
	stderr.Reset()
	env = map[string]string{"LOG_LEVEL": "loud"}
	if code := mainWith(func(k string) string { return env[k] }, nil, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "LOG_LEVEL: want debug, info, warn or error") {
		t.Errorf("LOG_LEVEL=loud: exit code %d, stderr %q, want the problem", code, stderr.String())
	}
}

// TestVersion: -version prints the build and exits, without configuration;
// a service names its build when it starts.
func TestVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := mainWith(func(string) string { return "" }, []string{"-version"}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("-version: exit %d, stderr %q", code, stderr.String())
	}
	if got, want := stdout.String(), buildinfo.Read().String()+"\n"; got != want {
		t.Errorf("-version printed %q, want %q", got, want)
	}

	var logs bytes.Buffer
	cfg := Config{Process: ProcessWorker, Build: buildinfo.Info{Version: "v1.4.2", Revision: "abc123"}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = runOn(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), ln) //nolint:errcheck // only its first record matters
	if first, _, _ := strings.Cut(logs.String(), "\n"); !strings.Contains(first, `"msg":"starting","version":"v1.4.2","commit":"abc123"`) {
		t.Errorf("first record %s, want the build", first)
	}
}

// TestLogDurations: a duration reads as people write it in both formats,
// not as the nanoseconds JSON would write.
func TestLogDurations(t *testing.T) {
	for format, want := range map[LogFormat]string{LogJSON: `"retry_in":"11s"`, LogText: "retry_in=11s"} {
		var b bytes.Buffer
		newLogger(&b, format, slog.LevelInfo, "", redact.Policy{}).Info("retrying", "retry_in", 11*time.Second)
		if !strings.Contains(b.String(), want) {
			t.Errorf("LOG_FORMAT=%s: %q, want %s", format, b.String(), want)
		}
	}
}

// TestDefaultLogger: once the service's logger is the default, what a
// library writes through the log package is one of its records.
func TestDefaultLogger(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var b bytes.Buffer
	useAsDefault(newLogger(&b, LogJSON, slog.LevelInfo, ProcessAll, redact.Policy{}))
	log.Print("traces export: no such host")
	if got := b.String(); !strings.HasPrefix(got, `{"time":`) || !strings.Contains(got, `"msg":"traces export: no such host","process":"all"`) {
		t.Errorf("a log.Print was written as %q", got)
	}
}

// TestKeptSignatures: a project's own tests of the whole service call these,
// so a change to one breaks them at its next sync. It does not compile once
// one differs; changing it here needs an entry under "Migrate by hand".
func TestKeptSignatures(*testing.T) {
	func(
		_ func(func(string) string) (Config, error),
		_ func(context.Context, Config, *slog.Logger) (http.Handler, func(), error),
		_ func(context.Context, Config, *slog.Logger) error,
		_ func(context.Context, Config, *slog.Logger, net.Listener) error,
		_ func(context.Context, Config, *slog.Logger, []string, io.Writer) error,
		_ func(func(string) string, []string, bool, bool) (ModuleSettings, error),
		_ func(context.Context, Config, *slog.Logger, *eventbus.Bus, *http.ServeMux) (*modules, error),
		_ func(testing.TB, ...Variable) Config,
	) {
	}(LoadConfig, NewHandler, Run, runOn, runCommand, loadModuleSettings, buildModules, ConfigForTest)
}

// policed hands each record's message on as it leaves the region.
type policed struct {
	slog.Handler
	sent *bytes.Buffer
}

func (h policed) Handle(ctx context.Context, r slog.Record) error {
	message, _ := redact.Policy{}.Message(ctx, r.Message)
	h.sent.WriteString(message + "\n")
	return h.Handler.Handle(ctx, r)
}

// TestServerErrorsStay: what net/http's server logs, a client's address and
// what a handler panicked with, stays in the service's own log.
func TestServerErrorsStay(t *testing.T) {
	var own, sent bytes.Buffer
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom for Sara Al Harbi") }))
	logErrors(srv.Config, slog.New(policed{slog.NewTextHandler(&own, nil), &sent}))
	srv.Start()
	resp, err := srv.Client().Get(srv.URL)
	if err == nil {
		resp.Body.Close()
		t.Error("the panic was answered")
	}
	srv.Close()
	if !strings.Contains(own.String(), "Sara Al Harbi") || sent.String() != "net/http log\n" {
		t.Errorf("logged:\n%s\nsent:\n%s", own.String(), sent.String())
	}
}

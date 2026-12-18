package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestAdapterLifecycle: a gateway (or the worker) whose New can fail stops
// the service at start, after closing what was built before it; one with a
// Close is closed when the service stops. The worker reads settings of its
// own, from a variable another system sets (env tag), only in a process that
// runs it; the app logs through Ports.Logger; a module's own platform
// package is in the platform layer; and the root's tests run with each
// module's test Env.
func TestAdapterLifecycle(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, src string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(src), 0o644))
	}
	edit := func(name, old, repl string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s lacks %q:\n%s", name, old, b)
		}
		write(name, strings.Replace(string(b), old, repl, 1))
	}
	must(p.newModule("mail"))
	must(p.addSetting("mail", "ServerURL", "string", "", false))
	must(p.addGateway("mail", "receiver"))
	must(p.addGateway("mail", "sender"))
	must(p.addAdapter("mail", "worker"))
	// The HTTP API's own setting: read, and the API built, only where
	// routes are served.
	must(p.addAdapter("mail", "httpapi"))
	api := p.moduleFile("mail", "internal", "adapter", "httpapi", "httpapi.go")
	edit(api, "func New(svc mail.Service, logger *slog.Logger) *Handler {\n\treturn &Handler{svc: svc, logger: logger}\n}",
		`// Settings are the HTTP API's own settings.
type Settings struct {
	// Origins are the web origins allowed to call the API from a browser.
	Origins []string
}

// New returns a Handler serving svc to settings.Origins.
func New(svc mail.Service, settings Settings, logger *slog.Logger) *Handler {
	logger.Info("api built", "origins", settings.Origins)
	return &Handler{svc: svc, logger: logger}
}`)
	worker := p.moduleFile("mail", "internal", "adapter", "worker", "worker.go")
	edit(worker, "type Settings struct {\n}", "type Settings struct {\n\t// PodIP is the address the platform gives this process.\n\tPodIP string `env:\"POD_IP\"`\n}")

	// The module's own technical code, which both gateways use.
	write(p.moduleFile("mail", "internal", "platform", "mime", "mime.go"), `// Package mime reads and writes the messages the mail module's gateways move.
package mime

// Name is the format's name.
func Name() string { return "MIME 1.0" }
`)
	gw := func(name string) string {
		return p.moduleFile("mail", "internal", "adapter", "gateway", name, name+".go")
	}
	// Both gateways take the module's settings (app.Settings), the shape
	// gateways had before they had their own.
	for _, g := range []string{"receiver", "sender"} {
		src := readFile(t, gw(g))
		from, to := strings.Index(src, "// Settings are the gateway's own"), strings.Index(src, "// Gateway is the")
		write(gw(g), strings.NewReplacer("\tsettings Settings\n", "\tsettings app.Settings\n",
			"func New(settings Settings,", "func New(settings app.Settings,").Replace(src[:from]+src[to:]))
	}
	edit(gw("receiver"), "func New(settings app.Settings, logger *slog.Logger) *Gateway {\n\treturn &Gateway{settings: settings, logger: logger}\n}",
		`func New(settings app.Settings, logger *slog.Logger) *Gateway {
	logger.Info("receiver opened", "format", mime.Name())
	return &Gateway{settings: settings, logger: logger}
}

// Close closes the Gateway.
func (g *Gateway) Close() error {
	g.logger.Info("receiver closed")
	return nil
}`)
	edit(gw("receiver"), "\t\"github.com/acme/shop/internal/modules/mail/internal/app\"\n",
		"\t\"github.com/acme/shop/internal/modules/mail/internal/app\"\n\t\"github.com/acme/shop/internal/modules/mail/internal/platform/mime\"\n")
	edit(gw("sender"), "func New(settings app.Settings, logger *slog.Logger) *Gateway {\n\treturn &Gateway{settings: settings, logger: logger}\n}",
		`func New(settings app.Settings, logger *slog.Logger) (*Gateway, error) {
	if settings.ServerURL == "fail" {
		return nil, errors.New("cannot reach sender")
	}
	return &Gateway{settings: settings, logger: logger}, nil
}`)
	edit(gw("sender"), "import (\n", "import (\n\t\"errors\"\n")

	// The worker reads its settings; the app logs through its port. Its
	// Ready is one of GET /readyz's checks where it runs.
	edit(worker, "\t<-ctx.Done()\n", "\tw.svc.Ready(ctx, w.settings.PodIP)\n\t<-ctx.Done()\n")
	write(p.moduleFile("mail", "internal", "adapter", "worker", "ready.go"), `package worker

import "context"

// Ready reports whether the worker can do its work.
func (w *Worker) Ready(context.Context) error { return nil }
`)
	write(p.moduleFile("mail", "internal", "app", "ready.go"), `package app

import "context"

// Ready notes that the worker is reachable at addr.
func (s *Service) Ready(ctx context.Context, addr string) {
	s.ports.Logger.InfoContext(ctx, "worker ready", "addr", addr)
}
`)
	must(p.sync())
	asm, err := os.ReadFile(p.moduleFile("mail", "assembly", "assembly_gen.go"))
	must(err)
	flat := strings.Join(strings.Fields(string(asm)), " ")
	for _, want := range []string{
		"receiverGateway := receivergateway.New(res.Settings.app, res.Logger)",
		"m.closers = append(m.closers, receiverGateway.Close)",
		"senderGateway, err := sendergateway.New(res.Settings.app, res.Logger)",
		"if res.Settings.worker { m.worker = worker.New(svc, res.Settings.workerSettings, res.Logger)",
		`m.checks["mail/worker"] = m.worker.Ready`,
		"if res.Settings.api { m.api = httpapi.New(svc, res.Settings.apiSettings, res.Logger) }",
		"if m.api != nil { // built only where routes are served m.api.Register(mux) }",
		"Logger: res.Logger,",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("the assembly lacks %q:\n%s", want, asm)
		}
	}
	env, err := p.envFile()
	must(err)
	if !strings.Contains(env, "POD_IP=") || strings.Contains(env, "MAIL_POD_IP") {
		t.Errorf("scaffold env does not list POD_IP as the setting's variable:\n%s", env)
	}
	testEnv := p.moduleFile("mail", "mailtest", "env.go")
	src, err := os.ReadFile(testEnv)
	must(err)
	// Written with the module's first setting, then the developer's: the
	// worker's, added by hand after it, is not listed.
	if !strings.Contains(string(src), `"MAIL_SERVER_URL": ""`) || strings.Contains(string(src), "POD_IP") {
		t.Errorf("mailtest.Env:\n%s", src)
	}
	// The root's tests need the module's settings: they fail, naming the
	// variable, until Env gives them, and pass once it does.
	if out, err := goTest(p.root, "./internal/root").CombinedOutput(); err == nil || !strings.Contains(string(out), "MAIL_SERVER_URL") ||
		!strings.Contains(string(out), "POD_IP") {
		t.Errorf("the root's tests without the module's settings: %v\n%s", err, out)
	}
	edit(testEnv, `"MAIL_SERVER_URL": "", // required: string`, `"MAIL_SERVER_URL": "https://mail.example.com",
		"POD_IP": "127.0.0.1:9000",
		"MAIL_HTTPAPI_ORIGINS": "https://app.example.com",`)
	goCmd(t, p.root, "fmt", "./...")
	must(p.sync())
	if b, err := os.ReadFile(testEnv); err != nil || !strings.Contains(string(b), "mail.example.com") {
		t.Errorf("sync changed mailtest.Env: %v\n%s", err, b)
	}
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// A test of one process builds what that process does: the worker, and
	// its check of GET /readyz, only where it runs.
	ready := p.moduleFile("mail", "internal", "adapter", "worker", "ready.go")
	edit(ready, "error { return nil }", "error { return context.DeadlineExceeded }")
	processes := p.file("internal", "root", "processes_test.go")
	write(processes, `package root

import (
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestProcessesForTest(t *testing.T) {
	for _, c := range []struct {
		set         []Variable
		worker, api bool
	}{
		{nil, true, true},
		{[]Variable{Set("PROCESS", "api"), Set("POD_IP", "10.0.0.9:1")}, false, true},
		{[]Variable{Set("PROCESS", "worker"), Set("MAIL_HTTPAPI_ORIGINS", "https://x.example.com")}, true, false},
	} {
		cfg := ConfigForTest(t, c.set...)
		names := map[string]bool{}
		for _, s := range cfg.Modules.Read {
			names[s.Name] = true
		}
		if names["POD_IP"] != c.worker || names["MAIL_HTTPAPI_ORIGINS"] != c.api {
			t.Errorf("with %v the modules read %v", c.set, slices.Sorted(maps.Keys(names)))
		}
		h, closeAll, err := NewHandler(t.Context(), cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		defer closeAll()
		// The worker is never ready: only a process that runs it waits for it.
		want := http.StatusOK
		if c.worker {
			want = http.StatusServiceUnavailable
		}
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/readyz", nil)); w.Code != want {
			t.Errorf("with %v GET /readyz = %d %s, want %d", c.set, w.Code, w.Body, want)
		}
	}
}
`)
	goCmd(t, p.root, "test", "-count=1", "-run", "TestProcessesForTest", "./internal/root")
	must(os.Remove(processes))
	edit(ready, "error { return context.DeadlineExceeded }", "error { return nil }")

	bin := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-o", bin, "./cmd/shop")
	start := func(env ...string) (*exec.Cmd, *lockedBuffer) {
		t.Helper()
		out := &lockedBuffer{}
		cmd := exec.Command(bin)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HTTP_ADDR=127.0.0.1:0"}, env...)
		cmd.Stdout, cmd.Stderr = out, out
		must(cmd.Start())
		return cmd, out
	}

	// sender cannot be built: the service does not start, and receiver, built
	// before it, is closed.
	cmd, out := start("MAIL_SERVER_URL=fail", "POD_IP=10.0.0.1:9000", "MAIL_HTTPAPI_ORIGINS=https://app.example.com")
	if err := cmd.Wait(); err == nil {
		t.Errorf("the service started with a gateway that cannot be built:\n%s", out)
	}
	for _, want := range []string{"receiver opened", "receiver closed", "module mail: gateway sender: cannot reach sender"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("a failed start did not log %q:\n%s", want, out)
		}
	}

	// The worker's settings are read only where it runs: an api process
	// starts without POD_IP, a worker process does not. The HTTP API's
	// only where routes are served: the reverse.
	cmd, out = start("PROCESS=api", "MAIL_SERVER_URL=https://mail.example.com")
	if err := cmd.Wait(); err == nil || !strings.Contains(out.String(), "MAIL_HTTPAPI_ORIGINS is not set") {
		t.Errorf("an api process without the HTTP API's settings: %v\n%s", err, out)
	}
	cmd, out = start("PROCESS=api", "MAIL_SERVER_URL=https://mail.example.com", "MAIL_HTTPAPI_ORIGINS=https://app.example.com")
	for deadline := time.Now().Add(20 * time.Second); !strings.Contains(out.String(), `"msg":"listening"`); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			kill(t, cmd)
			t.Fatalf("an api process did not start without the worker's settings:\n%s", out)
		}
	}
	must(cmd.Process.Signal(syscall.SIGTERM))
	if err := cmd.Wait(); err != nil || strings.Contains(out.String(), "worker ready") || !strings.Contains(out.String(), "api built") {
		t.Errorf("an api process: %v\n%s", err, out)
	}
	cmd, out = start("PROCESS=worker", "MAIL_SERVER_URL=https://mail.example.com")
	if err := cmd.Wait(); err == nil || !strings.Contains(out.String(), "POD_IP is not set") || strings.Contains(out.String(), "MAIL_HTTPAPI_ORIGINS") {
		t.Errorf("a worker process without the worker's settings: %v\n%s", err, out)
	}

	// A clean start and stop: the worker reads POD_IP, and receiver
	// is closed when the service stops.
	cmd, out = start("MAIL_SERVER_URL=https://mail.example.com", "POD_IP=10.0.0.1:9000", "MAIL_HTTPAPI_ORIGINS=https://app.example.com")
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(out.String(), "worker ready") {
		if time.Now().After(deadline) {
			kill(t, cmd)
			t.Fatalf("the worker did not start:\n%s", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	must(cmd.Process.Signal(syscall.SIGTERM))
	if err := cmd.Wait(); err != nil {
		t.Errorf("the service stopped with %v:\n%s", err, out)
	}
	logged := out.String()
	if !strings.Contains(logged, `"addr":"10.0.0.1:9000"`) || !strings.Contains(logged, "receiver closed") {
		t.Errorf("the worker's address or receiver's Close is not logged:\n%s", logged)
	}

	// Mistakes sync refuses.
	edit(worker, "PodIP string `env:\"POD_IP\"`", "PodIP string `env:\"pod_ip\"`")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "upper snake case") {
		t.Errorf("sync with a lower-case env tag: %v", err)
	}
	edit(worker, "PodIP string `env:\"pod_ip\"`", "PodIP string `env:\"POD_IP\"`")
	must(p.newModule("billing"))
	must(p.addSetting("billing", "PodIP", "string", "", false))
	edit(p.moduleFile("billing", "internal", "app", "settings.go"), "\tPodIP string\n", "\tPodIP string `env:\"POD_IP\"`\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "both read from POD_IP") {
		t.Errorf("sync with two settings read from one variable: %v", err)
	}
	// Shared by both: one value the deployment gives every reader, listed
	// once, read alike.
	billingSettings := p.moduleFile("billing", "internal", "app", "settings.go")
	edit(billingSettings, "\tPodIP string `env:\"POD_IP\"`\n", "\tPodIP string `env:\"POD_IP\" shared:\"true\"`\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), `say shared:"true" on both`) {
		t.Errorf("sync with one of two readers shared: %v", err)
	}
	edit(worker, "PodIP string `env:\"POD_IP\"`", "PodIP string `env:\"POD_IP\" shared:\"true\"`")
	must(p.sync())
	listed, err := p.envFile()
	must(err)
	if strings.Count(listed, "\nPOD_IP=") != 1 || !strings.Contains(listed, "billing: Settings.PodIP, string, required, shared.") ||
		!strings.Contains(listed, "/worker: Settings.PodIP, string, required, shared.") {
		t.Errorf("scaffold env with a shared variable:\n%s", listed)
	}
	edit(billingSettings, "`env:\"POD_IP\" shared:\"true\"`", "`env:\"POD_IP\" shared:\"true\" default:\"10.0.0.9\"`")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "share POD_IP") {
		t.Errorf("sync with two readers of one variable read differently: %v", err)
	}
	edit(billingSettings, "`env:\"POD_IP\" shared:\"true\" default:\"10.0.0.9\"`", "`env:\"POD_IP\" shared:\"yes\"`")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), `says shared:"true"`) {
		t.Errorf("sync with shared:\"yes\": %v", err)
	}
	edit(billingSettings, "`env:\"POD_IP\" shared:\"yes\"`", "`env:\"POD_IP\" shared:\"true\" env:\"POD_IP\"`")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "each at most once") {
		t.Errorf("sync with a tag key twice: %v", err)
	}
	edit(billingSettings, "\tPodIP string `env:\"POD_IP\" shared:\"true\" env:\"POD_IP\"`\n", "\tPodIP string\n")
	edit(worker, "PodIP string `env:\"POD_IP\" shared:\"true\"`", "PodIP string `env:\"POD_IP\"`")
	edit(gw("receiver"), "func (g *Gateway) Close() error {", "func (g *Gateway) Close() {")
	edit(gw("receiver"), "\tg.logger.Info(\"receiver closed\")\n\treturn nil\n", "\tg.logger.Info(\"receiver closed\")\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "Close is Close() error") {
		t.Errorf("sync with a Close that returns nothing: %v", err)
	}
}

// lockedBuffer is a bytes.Buffer a process writes to while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

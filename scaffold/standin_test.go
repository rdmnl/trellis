package main

import (
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStandins: a gateway's stand-in replaces it when STANDINS names it, in a
// command and in a process serving routes, which is then never ready; the
// replaced gateway's own settings are not read; a worker process refuses
// stand-ins; the gateway and its stand-in run the port's one test.
func TestStandins(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) {
		t.Helper()
		must(os.MkdirAll(filepath.Dir(name), 0o755))
		must(os.WriteFile(name, []byte(text), 0o644))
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
	must(p.newModule("orders"))
	must(p.addGateway("orders", "mailer"))
	must(p.addGateway("orders", "pricer"))
	ports := p.moduleFile("orders", "internal", "app", "ports.go")
	edit(ports, "type Mailer interface {\n", "type Mailer interface {\n\tSend(ctx context.Context, to, body string) (id string, err error)\n")
	// The pricer's port embeds an interface of the app's, in another file,
	// whose method takes a domain type.
	edit(ports, "type Pricer interface {\n", "type Pricer interface {\n\tQuoter\n\tPrice(context.Context, string) (int64, error)\n")
	must(p.addImports(ports, "context"))
	write(p.moduleFile("orders", "internal", "domain", "item.go"), "package domain\n\n// Item is what is priced.\ntype Item struct{ SKU string }\n")
	write(p.moduleFile("orders", "internal", "app", "quoter.go"), `package app

import (
	"context"

	"`+p.modPath+`/internal/modules/orders/internal/domain"
)

// Quoter quotes an item.
type Quoter interface {
	Quote(ctx context.Context, item domain.Item) (int64, error)
}
`)
	gw := p.moduleFile("orders", "internal", "adapter", "gateway")
	// The mailer has settings of its own; the pricer takes the module's.
	write(filepath.Join(gw, "mailer", "mailer.go"), `// Package mailer sends mail.
package mailer

import (
	"context"
	"errors"
	"log/slog"

	"`+p.modPath+`/internal/modules/orders/internal/app"
)

// Settings are the mailer's own.
type Settings struct {
	// Host is the mail host.
	Host string
}

// Validate checks the settings.
func (s Settings) Validate() error {
	if s.Host == "localhost" {
		return errors.New("the host is localhost")
	}
	return nil
}

// Gateway sends mail through the mail host.
type Gateway struct {
	settings Settings
	logger   *slog.Logger
}

var _ app.Mailer = (*Gateway)(nil)

// New returns the Gateway.
func New(settings Settings, logger *slog.Logger) *Gateway {
	return &Gateway{settings: settings, logger: logger}
}

// Send sends body to to.
func (g *Gateway) Send(context.Context, string, string) (string, error) {
	return "", errors.New("dial " + g.settings.Host + ": connection refused")
}
`)
	write(filepath.Join(gw, "pricer", "pricer.go"), strings.Replace(readFile(t, filepath.Join(gw, "pricer", "pricer.go")),
		"func New(", `// Price prices sku.
func (g *Gateway) Price(context.Context, string) (int64, error) { return 0, errors.New("unreachable") }

// Quote quotes item.
func (g *Gateway) Quote(context.Context, domain.Item) (int64, error) { return 0, errors.New("unreachable") }

func New(`, 1))
	must(p.addImports(filepath.Join(gw, "pricer", "pricer.go"), "context", "errors", p.modPath+"/internal/modules/orders/internal/domain"))
	// A test of the pricer's, of its external test package, before its stand-in.
	write(filepath.Join(gw, "pricer", "pricer_test.go"), `package pricer_test

import "testing"

func TestNothing(t *testing.T) {}
`)
	must(p.sync())

	must(p.addStandin("orders", "mailer"))
	must(p.addStandin("orders", "pricer"))
	if err := p.addStandin("orders", "mailer"); err == nil {
		t.Error("a second stand-in for the mailer")
	}
	standin := readFile(t, filepath.Join(gw, "mailer", "standin", "standin.go"))
	if !strings.Contains(standin, "func (s *Standin) Send(ctx context.Context, to, body string) (id string, err error) {") ||
		!strings.Contains(standin, `s.logger.InfoContext(ctx, "stand-in: Send")`) {
		t.Errorf("the mailer's stand-in:\n%s", standin)
	}
	// Its imports in the linter's groups: the project's after the others.
	if s := readFile(t, filepath.Join(gw, "pricer", "standin", "standin.go")); !strings.Contains(s, "Price(_ context.Context, _ string) (_ int64, _ error)") ||
		!strings.Contains(s, "Quote(ctx context.Context, item domain.Item) (_ int64, _ error)") ||
		!strings.Contains(s, "import (\n\t\"context\"\n\t\"log/slog\"\n\n\t\""+p.modPath+"/internal/modules/orders/internal/app\"\n\t\""+p.modPath+"/internal/modules/orders/internal/domain\"\n)") {
		t.Errorf("the pricer's stand-in:\n%s", s)
	}
	if s := readFile(t, filepath.Join(gw, "pricer", "pricer_test.go")); !strings.Contains(s, "pricertest.Port(t, func(t *testing.T) app.Pricer {\n\t\treturn pricer.New(pricer.Settings{}, slog.New(slog.DiscardHandler))") {
		t.Errorf("the pricer's test:\n%s", s)
	}

	// A command calling the mailer.
	must(os.WriteFile(p.moduleFile("orders", "internal", "app", "notify.go"), []byte(`package app

import "context"

// Notify mails to.
func (s *Service) Notify(ctx context.Context, to string) (string, error) {
	return s.ports.Mailer.Send(ctx, to, "hello")
}
`), 0o644))
	must(p.addAdapter("orders", "cli"))
	cli := p.moduleFile("orders", "internal", "adapter", "cli", "cli.go")
	edit(cli, `		// "import": c.importFile, // <service> orders import -file orders.csv
`, `		"notify": c.notify,
`)
	write(filepath.Join(filepath.Dir(cli), "notify.go"), `package cli

import (
	"context"
	"fmt"
	"io"
)

// notify mails its argument.
func (c *CLI) notify(ctx context.Context, args []string, _ io.Reader, out io.Writer) error {
	id, err := c.svc.Notify(ctx, args[0])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "sent %q\n", id)
	return err
}
`)
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "./internal/modules/...")
	checkRules(t, p.root)

	bin := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-o", bin, "./cmd/shop")
	run := func(env []string, args ...string) (string, string, int) {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return stdout.String(), stderr.String(), code
	}
	if _, errOut, code := run(nil, "orders", "notify", "a@example.com"); code != 1 || !strings.Contains(errOut, "ORDERS_MAILER_HOST is not set") {
		t.Errorf("the real mailer without its settings: %d %s", code, errOut)
	}
	// Help needs no settings: the commands' list, and a command's -h, which
	// runs it with no service (notify parses no flags, so it fails, saying so).
	for _, args := range [][]string{{"orders"}, {"orders", "nope"}} {
		if _, errOut, code := run(nil, args...); code != 2 || !strings.Contains(errOut, "  orders notify\n") || strings.Contains(errOut, "config") {
			t.Errorf("%v without settings: %d %s", args, code, errOut)
		}
	}
	if _, errOut, code := run(nil, "orders", "notify", "-h"); code != 2 || !strings.Contains(errOut, "parses its arguments before calling the service") {
		t.Errorf("-h of a command that parses no flags: %d %s", code, errOut)
	}
	if _, errOut, code := run([]string{"ORDERS_MAILER_HOST=localhost"}, "orders", "notify", "a@example.com"); code != 1 || !strings.Contains(errOut, "orders gateway mailer settings: the host is localhost") {
		t.Errorf("the mailer's Validate: %d %s", code, errOut)
	}
	if _, errOut, code := run([]string{"ORDERS_MAILER_HOST=mail.example.com"}, "orders", "notify", "a@example.com"); code != 1 || !strings.Contains(errOut, "connection refused") {
		t.Errorf("the real mailer: %d %s", code, errOut)
	}
	if out, errOut, code := run([]string{"STANDINS=orders/mailer"}, "orders", "notify", "a@example.com"); code != 0 || out != "sent \"\"\n" || !strings.Contains(errOut, "stand-in: Send") {
		t.Errorf("the mailer's stand-in: %d %q %s", code, out, errOut)
	}
	if _, errOut, code := run([]string{"STANDINS=orders/nope,orders/mailer"}, "orders", "notify", "x"); code != 1 || !strings.Contains(errOut, "no gateway orders/nope") {
		t.Errorf("an unknown gateway: %d %s", code, errOut)
	}
	if _, errOut, code := run([]string{"STANDINS=orders/mailer", "PROCESS=worker"}); code != 1 || !strings.Contains(errOut, "a worker process never runs with stand-ins") {
		t.Errorf("a worker with stand-ins: %d %s", code, errOut)
	}

	// Serving with a stand-in: never ready, and it says so.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(err)
	addr := l.Addr().String()
	must(l.Close())
	var logs strings.Builder
	cmd := exec.Command(bin)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HTTP_ADDR=" + addr, "STANDINS=orders/mailer,orders/pricer"}
	cmd.Stderr = &logs
	must(cmd.Start())
	defer kill(t, cmd)
	var resp *http.Response
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if resp, err = http.Get("http://" + addr + "/readyz"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the service did not start: %v", err)
		}
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("GET /readyz with stand-ins: %d", resp.StatusCode)
	}
	kill(t, cmd)
	if !strings.Contains(logs.String(), `"level":"WARN","msg":"stand-ins replace gateways`) || !strings.Contains(logs.String(), `"background_work":false`) {
		t.Errorf("the logs of a service with stand-ins:\n%s", logs.String())
	}

	// The port's one test: a stand-in whose tests do not run it is refused.
	write(filepath.Join(gw, "mailer", "standin", "standin_test.go"), "package standin\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "run mailertest.Port") {
		t.Errorf("sync with a stand-in not running the port's test: %v", err)
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestPortStubsEmbedded: a port's stubs include the methods of the app's
// interfaces it embeds, once each; an interface of another package's, or
// one embedding itself, is refused.
func TestPortStubsEmbedded(t *testing.T) {
	dir := t.TempDir()
	src := `package app

import (
	"context"
	"io"
	tm "time"
)

type Port interface {
	Base
	Other
	Send(ctx context.Context, at tm.Time) error
}

type Base interface{ Ping(ctx context.Context) error }

type Other interface {
	Base
	Close() error
}

type WithCloser interface {
	io.Closer
}

type Loop interface{ Loop2 }

type Loop2 interface{ Loop }
`
	if err := os.WriteFile(filepath.Join(dir, "ports.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	imports, stubs, err := portStubs(dir, "Port")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"Ping", "Close", "Send"} {
		if n := strings.Count(stubs, "func (s *Standin) "+m+"("); n != 1 {
			t.Errorf("%d stubs of %s:\n%s", n, m, stubs)
		}
	}
	if want := []string{`"context"`, `tm "time"`}; !slices.Equal(imports, want) {
		t.Errorf("imports %q, want %q, under the names the port's file gives them", imports, want)
	}
	if _, _, err := portStubs(dir, "WithCloser"); err == nil || !strings.Contains(err.Error(), "embeds io.Closer, which is not an interface the app declares") {
		t.Errorf("a port embedding io.Closer: %v", err)
	}
	if _, _, err := portStubs(dir, "Loop"); err == nil || !strings.Contains(err.Error(), "Loop embeds Loop2 embeds Loop") {
		t.Errorf("a port embedding itself: %v", err)
	}
}

package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestReadyzAndCommands: GET /readyz runs the gateways' Ready, in every
// process; a module's cli adapter gives the service's binary commands,
// which run with the modules built and nothing served.
func TestReadyzAndCommands(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	edit := func(name, old, repl string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s lacks %q:\n%s", name, old, b)
		}
		must(os.WriteFile(name, []byte(strings.Replace(string(b), old, repl, 1)), 0o644))
	}
	must(p.newModule("orders"))
	must(p.addSetting("orders", "MailHost", "string", "mail.example.com", true))
	must(p.addGateway("orders", "mailer"))
	gw := p.moduleFile("orders", "internal", "adapter", "gateway", "mailer", "mailer.go")
	// A gateway taking the module's settings, as scaffold wrote it before
	// gateways had their own.
	must(os.WriteFile(gw, []byte(`// Package mailer sends mail.
package mailer

import (
	"context"
	"errors"
	"log/slog"

	"`+p.modPath+`/internal/modules/orders/internal/app"
)

// Gateway sends mail.
type Gateway struct {
	settings app.Settings
	logger   *slog.Logger
}

var _ app.Mailer = (*Gateway)(nil)

// Ready reports whether the mail host can be reached.
func (g *Gateway) Ready(ctx context.Context) error {
	if g.settings.MailHost == "down" {
		return errors.New("dial mail host: connection refused")
	}
	return nil
}

// New returns the Gateway.
func New(settings app.Settings, logger *slog.Logger) *Gateway {
	return &Gateway{settings: settings, logger: logger}
}
`), 0o644))
	must(p.addAdapter("orders", "cli"))
	must(os.WriteFile(p.moduleFile("orders", "internal", "app", "greet.go"), []byte(`package app

// Greet greets name.
func (s *Service) Greet(name string) string { return "hello " + name }
`), 0o644))
	cli := p.moduleFile("orders", "internal", "adapter", "cli", "cli.go")
	edit(cli, "import (\n", "import (\n\t\"flag\"\n\t\"fmt\"\n")
	edit(cli, `		// "import": c.importFile, // <service> orders import -file orders.csv
`, `		"greet": c.greet,
`)
	must(os.WriteFile(filepath.Join(filepath.Dir(cli), "greet.go"), []byte(`package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
)

// greet prints the app's greeting: greet -name Ada.
func (c *CLI) greet(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	fs := flag.NewFlagSet("greet", flag.ContinueOnError)
	name := fs.String("name", "", "who to greet")
	if err := fs.Parse(args); err != nil {
		return err
	}
	_, err := fmt.Fprintln(out, c.svc.Greet(*name))
	return err
}
`), 0o644))
	edit(cli, "import (\n\t\"flag\"\n\t\"fmt\"\n", "import (\n")
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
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

	// The build: none recorded here (no git), one set at link time.
	if out, _, code := run(nil, "-version"); code != 0 || out != "(devel)\n" {
		t.Errorf("-version: %d %q", code, out)
	}
	linked := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-ldflags", "-X "+p.modPath+"/internal/platform/buildinfo.version=v1.4.2", "-o", linked, "./cmd/shop")
	if out, err := exec.Command(linked, "-version").Output(); err != nil || string(out) != "v1.4.2\n" {
		t.Errorf("-version of a build set at link time: %q %v", out, err)
	}

	// Commands.
	if out, errOut, code := run(nil, "orders", "greet", "-name", "Ada"); code != 0 || out != "hello Ada\n" {
		t.Errorf("orders greet: %d %q %q", code, out, errOut)
	}
	if _, errOut, code := run(nil, "orders", "nope"); code != 2 || !strings.Contains(errOut, `no command "nope"`) || !strings.Contains(errOut, "  orders greet\n") ||
		!strings.Contains(errOut, "usage: shop <module> <command>") {
		t.Errorf("an unknown command: %d %q", code, errOut)
	}
	if out, errOut, code := run(nil, "-h"); code != 0 || !strings.Contains(out, "usage: shop <module> <command>") || errOut != "" {
		t.Errorf("-h: %d %q %q", code, out, errOut)
	}
	if _, errOut, code := run(nil, "orders", "greet", "-h"); code != 0 || !strings.Contains(errOut, "who to greet") {
		t.Errorf("a command's -h: %d %q", code, errOut)
	}
	// A failed command is logged as itself, not as a process.
	if _, errOut, code := run(nil, "orders", "greet", "-bogus"); code != 1 || !strings.Contains(errOut, `"msg":"command failed","command":"orders greet"`) ||
		strings.Contains(errOut, `"process"`) {
		t.Errorf("a command that fails: %d %q", code, errOut)
	}

	// Readiness, in an all process, and in a worker process, which builds no
	// gateway of a module with no background work.
	for _, process := range []string{"all", "worker"} {
		for _, host := range []string{"mail.example.com", "down"} {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			must(err)
			addr := l.Addr().String()
			must(l.Close())
			cmd := exec.Command(bin)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HTTP_ADDR=" + addr, "PROCESS=" + process, "ORDERS_MAIL_HOST=" + host}
			must(cmd.Start())
			get := func(path string) (int, string) {
				resp, err := http.Get("http://" + addr + path)
				if err != nil {
					return 0, ""
				}
				defer resp.Body.Close()
				b, err := io.ReadAll(resp.Body)
				if err != nil {
					return 0, ""
				}
				return resp.StatusCode, string(b)
			}
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				if c, _ := get("/healthz"); c == http.StatusOK {
					break
				}
				if time.Now().After(deadline) {
					kill(t, cmd)
					t.Fatalf("PROCESS=%s: the service did not start", process)
				}
			}
			code, body := get("/readyz")
			wantCode := http.StatusOK
			if host == "down" && process == "all" {
				wantCode = http.StatusServiceUnavailable
			}
			if code != wantCode || (wantCode != http.StatusOK && (!strings.Contains(body, "orders/mailer") || strings.Contains(body, "refused"))) {
				t.Errorf("PROCESS=%s ORDERS_MAIL_HOST=%s: GET /readyz = %d %s, want %d", process, host, code, body, wantCode)
			}
			kill(t, cmd)
		}
	}

	// A Ready of another signature.
	edit(gw, "func (g *Gateway) Ready(ctx context.Context) error {", "func (g *Gateway) Ready() error {\n\tctx := context.Background()\n\t_ = ctx")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "Ready is Ready(ctx context.Context) error") {
		t.Errorf("sync with a Ready() error: %v", err)
	}
}

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCommandInputAndExitCode: a command reads what is piped to it and
// chooses the code the binary exits with; an interrupt ends one waiting for
// input; and a cli adapter whose commands take no input works as before.
func TestCommandInputAndExitCode(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("vault"))
	must(p.addAdapter("vault", "cli"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "cli"))
	edit := func(name string, pairs ...string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		s := string(b)
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(s, pairs[i]) {
				t.Fatalf("%s lacks %q:\n%s", name, pairs[i], s)
			}
			s = strings.ReplaceAll(s, pairs[i], pairs[i+1])
		}
		must(os.WriteFile(name, []byte(s), 0o644))
	}
	vault := p.moduleFile("vault", "internal", "adapter", "cli", "cli.go")
	edit(vault, "		// \"import\": c.importFile, // <service> vault import -file orders.csv\n", "		\"seal\":  c.seal,\n		\"check\": c.check,\n")
	must(os.WriteFile(filepath.Join(filepath.Dir(vault), "seal.go"), []byte(`package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"`+p.modPath+`/internal/platform/exitcode"
)

// seal prints how long the secret piped to it is.
func (c *CLI) seal(_ context.Context, args []string, in io.Reader, out io.Writer) error {
	if err := flag.NewFlagSet("seal", flag.ContinueOnError).Parse(args); err != nil {
		return err
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "%d bytes\n", len(b))
	return err
}

// check exits with 3 when what it is given is bad, 2 when it cannot tell.
func (c *CLI) check(_ context.Context, args []string, _ io.Reader, out io.Writer) error {
	switch args[0] {
	case "bad":
		if _, err := fmt.Fprintln(out, "it is bad"); err != nil {
			return err
		}
		return exitcode.With(3, nil)
	case "unreachable":
		return fmt.Errorf("check: %w", exitcode.With(2, errors.New("cannot reach it")))
	}
	return errors.New("no such thing")
}
`), 0o644))
	// orders' commands take no input, as a cli adapter written before did.
	orders := p.moduleFile("orders", "internal", "adapter", "cli", "cli.go")
	edit(orders, "args []string, in io.Reader, out io.Writer", "args []string, out io.Writer",
		"		// \"import\": c.importFile, // <service> orders import -file orders.csv\n",
		"		\"hello\": func(_ context.Context, args []string, out io.Writer) error { _, err := io.WriteString(out, \"hello \"+args[0]); return err },\n")
	must(p.sync())
	goCmd(t, p.root, "fmt", "./...")
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	checkRules(t, p.root)

	bin := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-o", bin, "./cmd/shop")
	for _, c := range []struct {
		args        string
		in          string
		code        int
		out, logged string
	}{
		{"vault seal", "hunter2", 0, "7 bytes\n", ""},
		{"vault seal", "", 0, "0 bytes\n", ""},
		{"vault check bad", "", 3, "it is bad\n", ""},
		{"vault check unreachable", "", 2, "", `"msg":"command failed","command":"vault check","error":"check: cannot reach it"`},
		{"vault check other", "", 1, "", `"error":"no such thing"`},
		{"orders hello you", "", 0, "hello you", ""},
		{"vault seal -h", "", 0, "", "Usage of seal"},
	} {
		cmd := exec.Command(bin, strings.Fields(c.args)...)
		var out, logged bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr, cmd.Env = strings.NewReader(c.in), &out, &logged, []string{"PATH=" + os.Getenv("PATH")}
		err := cmd.Run()
		if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		if cmd.ProcessState.ExitCode() != c.code || out.String() != c.out || !strings.Contains(logged.String(), c.logged) || (c.logged == "") != (logged.Len() == 0) {
			t.Errorf("shop %s exits with %d, printing %q and logging %q; want %d, %q, %q", c.args, cmd.ProcessState.ExitCode(), out.String(), logged.String(), c.code, c.out, c.logged)
		}
	}

	// Nobody types: an interrupt still ends it.
	cmd := exec.Command(bin, "vault", "seal")
	stdin, err := cmd.StdinPipe()
	must(err)
	defer stdin.Close()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	must(cmd.Start())
	time.Sleep(time.Second)
	must(cmd.Process.Signal(syscall.SIGINT))
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case <-ended:
		if cmd.ProcessState.ExitCode() != 1 {
			t.Errorf("an interrupted command exits with %v, want 1", cmd.ProcessState)
		}
	case <-time.After(10 * time.Second):
		kill(t, cmd)
		t.Error("a command waiting for input outlives an interrupt")
	}

	edit(orders, "args []string, out io.Writer", "args []string, out io.Writer, force bool")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "module orders: the cli adapter's Commands returns map[string]func(") {
		t.Errorf("sync with commands of another signature: %v", err)
	}
}

// TestGatewayPortName: a gateway's port is named as the developer writes it,
// when added and when renamed later; its client can have connections of its
// own, and its tests read the environment.
func TestGatewayPortName(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("notes"))
	for _, bad := range []string{"openAI", "Open_AI", "Store", "Open-AI"} {
		if err := p.addGateway("notes", bad); err == nil {
			t.Errorf("scaffold added a gateway named %s", bad)
		}
	}
	must(p.addGateway("notes", "OpenAI"))
	must(p.addGateway("notes", "mcp"))
	if err := p.addGateway("notes", "OpenAi"); err == nil {
		t.Error("scaffold added a gateway of another's name in other capitals")
	}
	must(p.addStandin("notes", "openai"))
	ports := p.moduleFile("notes", "internal", "app", "ports.go")
	sub := func(name, old, repl string) {
		t.Helper()
		b, err := os.ReadFile(name)
		must(err)
		if !strings.Contains(string(b), old) {
			t.Fatalf("%s lacks %q:\n%s", name, old, b)
		}
		must(os.WriteFile(name, []byte(strings.ReplaceAll(string(b), old, repl)), 0o644))
	}
	// Renamed by hand, as in a project that has Mcp.
	sub(ports, "Mcp", "MCP")
	sub(p.moduleFile("notes", "internal", "adapter", "gateway", "mcp", "mcp.go"), "app.Mcp", "app.MCP")
	openai := p.moduleFile("notes", "internal", "adapter", "gateway", "openai", "openai.go")
	b, err := os.ReadFile(openai)
	must(err)
	if !strings.Contains(string(b), "app.OpenAI = (*Gateway)(nil)") {
		t.Errorf("openai.go:\n%s", b)
	}
	must(os.WriteFile(filepath.Join(filepath.Dir(openai), "client.go"), []byte(`package openai

import (
	"net/http"
	"time"

	"`+p.modPath+`/internal/platform/telemetry"
)

// newClient keeps enough connections to the model's host for every call.
func newClient() *http.Client {
	return telemetry.HTTPClientWith(time.Minute, func(t *http.Transport) { t.MaxIdleConnsPerHost = 64 })
}
`), 0o644))
	must(os.WriteFile(filepath.Join(filepath.Dir(openai), "client_test.go"), []byte(`package openai

import (
	"os"
	"testing"
)

func TestClient(t *testing.T) {
	newClient().CloseIdleConnections()
	if os.Getenv("MODEL_API_KEY") == "" {
		t.Skip("MODEL_API_KEY is not set")
	}
}
`), 0o644))
	must(os.WriteFile(p.moduleFile("notes", "internal", "app", "eval_test.go"), []byte(`//go:build eval

package app

import (
	"os"
	"testing"
)

func TestEval(t *testing.T) {
	cases, ok := os.LookupEnv("EVAL_CASES")
	if _, err := os.Stat(cases); !ok || err != nil {
		t.Skip("EVAL_CASES names no file")
	}
}
`), 0o644))
	archtest := p.file("internal", "archtest", "archtest_test.go")
	b, err = os.ReadFile(archtest)
	must(err)
	i := strings.Index(string(b), "archtest.Tables{")
	if i < 0 {
		t.Fatalf("archtest_test.go has no tables:\n%s", b)
	}
	i += len("archtest.Tables{")
	must(os.WriteFile(archtest, []byte(string(b[:i])+`
	Builds: []archtest.Build{
		{GOOS: "linux", GOARCH: "amd64", Why: "the image"},
		{GOOS: "linux", GOARCH: "amd64", Tags: []string{"eval"}, Why: "the eval, run by hand"},
		{GOOS: "plan9", GOARCH: "386", CGO: true, Why: "a build no machine here makes"},
	},
	TestFiles: []archtest.TestFile{{Path: "internal/modules/notes/internal/app/eval_test.go", Why: "the eval, of the whole app"}},
`+string(b[i:])), 0o644))
	goCmd(t, p.root, "fmt", "./...")
	must(p.sync())
	asm, err := os.ReadFile(p.moduleFile("notes", "assembly", "assembly_gen.go"))
	must(err)
	flat := strings.Join(strings.Fields(string(asm)), " ")
	for _, want := range []string{"var openaiGateway app.OpenAI", "OpenAI: openaiGateway,", "MCP: mcpGateway,"} {
		if !strings.Contains(flat, want) {
			t.Errorf("the assembly lacks %q:\n%s", want, asm)
		}
	}
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "-tags", "eval", "./internal/modules/...")
	// Its tests read what only their machine has, with no entry for it.
	goCmd(t, p.root, "test", "-count=1", "./internal/archtest")

	// scaffold lint sees what a build tag hides.
	if _, err := exec.LookPath("golangci-lint"); err != nil {
		t.Skip("golangci-lint is not on PATH: scaffold lint not checked")
	}
	var out bytes.Buffer
	if err := p.lint(&out, &out); err != nil || !strings.Contains(out.String(), "linux/amd64 tags eval:\n") || !strings.Contains(out.String(), "plan9/386 with cgo: not linted on ") {
		t.Errorf("scaffold lint: %v\n%s", err, out.String())
	}
	sub(p.moduleFile("notes", "internal", "app", "eval_test.go"), "func TestEval(", "func forgotten() {}\n\nfunc TestEval(")
	out.Reset()
	if err := p.lint(&out, &out); err == nil || err.Error() != "lint failed for linux/amd64 tags eval" || !strings.Contains(out.String(), "eval_test.go") {
		t.Errorf("scaffold lint with a fault behind a tag: %v\n%s", err, out.String())
	}
}

// TestBuildsOf: scaffold lint reads the Builds written in the tables, each
// once, and says what it cannot read.
func TestBuildsOf(t *testing.T) {
	dir := t.TempDir()
	read := func(src string) (string, error) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "a_test.go"), []byte("package archtest\n\n"+src), 0o644); err != nil {
			t.Fatal(err)
		}
		builds, err := buildsOf(dir)
		var all []string
		for _, b := range builds {
			all = append(all, b.String())
		}
		return strings.Join(all, "; "), err
	}
	for src, want := range map[string]string{
		"var own = archtest.Tables{}": "linux/amd64",
		`var a = archtest.Tables{Builds: []archtest.Build{{GOOS: "linux", GOARCH: "amd64"}, {GOOS: "linux", GOARCH: "arm64", CGO: true, Tags: []string{"a", "b"}}}}
var b = archtest.Tables{Builds: []archtest.Build{{GOOS: "linux", GOARCH: "amd64", Why: "again"}}}`: "linux/amd64; linux/arm64 with cgo tags a,b",
	} {
		if got, err := read(src); err != nil || got != want {
			t.Errorf("buildsOf %s = %q, %v; want %q", src, got, err, want)
		}
	}
	for _, src := range []string{
		`var a = []archtest.Build{{GOOS: goos, GOARCH: "amd64"}}`,
		`var a = []archtest.Build{one}`,
		`var a = []archtest.Build{{GOOS: "linux", GOARCH: "amd64", Tags: tags}}`,
		`var a = []archtest.Build{{"linux", "amd64", false, nil, "why"}}`,
	} {
		if got, err := read(src); err == nil || !strings.Contains(err.Error(), "for scaffold lint to read") {
			t.Errorf("buildsOf %s = %q, %v; want an error", src, got, err)
		}
	}
}

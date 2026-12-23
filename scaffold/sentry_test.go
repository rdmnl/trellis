package main

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestSentryVersions: enable sentry requires the SDK at the version this
// module requires, which its overlay is built and tested with.
func TestSentryVersions(t *testing.T) {
	f, err := os.Open("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	required := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(s.Text()), "require "))
		if len(fields) >= 2 {
			required[fields[0]] = fields[1]
		}
	}
	for _, m := range sentryModules {
		path, version, _ := strings.Cut(m, "@")
		if required[path] != version {
			t.Errorf("enable sentry gets %s, this module requires %s", m, required[path])
		}
	}
}

// TestSentry: enable sentry reports every record the service logs at ERROR
// to SENTRY_DSN, sent before the process exits; a bad DSN is a
// configuration problem; no other code of the project may import the SDK.
func TestSentry(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.newModule("orders"))
	must(p.enable("sentry"))
	if err := p.enable("sentry"); err == nil {
		t.Error("sentry enabled twice")
	}
	platform, err := os.ReadFile(p.file("internal", "root", "platform_gen.go"))
	must(err)
	if !strings.Contains(string(platform), `env.Default(r, "SENTRY_DSN", "", sentry.ParseDSN)`) {
		t.Errorf("platform_gen.go does not read SENTRY_DSN:\n%s", platform)
	}
	env, err := p.envFile()
	must(err)
	for _, v := range []string{"# SENTRY_DSN=", "# SENTRY_ENVIRONMENT=", "# SENTRY_RELEASE=", "# SENTRY_IN_REGION=", "# TELEMETRY_IN_REGION="} {
		if !strings.Contains(env, v) {
			t.Errorf("scaffold env lacks %s:\n%s", v, env)
		}
	}
	// ORDERS_SENTRY_KEY is the module's own, not the capability's.
	must(p.addSetting("orders", "SentryKey", "string", "", false))
	testEnv := p.moduleFile("orders", "orderstest", "env.go")
	src, err := os.ReadFile(testEnv)
	must(err)
	must(os.WriteFile(testEnv, []byte(strings.Replace(string(src), `"ORDERS_SENTRY_KEY": "",`, `"ORDERS_SENTRY_KEY": "k",`, 1)), 0o644))
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// The binary: a bad DSN stops it with the other problems; a failure is
	// reported to Sentry before it exits.
	bin := filepath.Join(t.TempDir(), "shop")
	goCmd(t, p.root, "build", "-o", bin, "./cmd/shop")
	run := func(env ...string) string {
		t.Helper()
		cmd := exec.Command(bin)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "ORDERS_SENTRY_KEY=k"}, env...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("the service started with %v:\n%s", env, out)
		}
		return string(out)
	}
	if out := run("SENTRY_DSN=not-a-dsn", "PROCESS=nope"); !strings.Contains(out, "SENTRY_DSN") || !strings.Contains(out, "PROCESS") {
		t.Errorf("a bad DSN and PROCESS are not reported together:\n%s", out)
	}
	var mu sync.Mutex
	var sent []string
	sentrySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		sent = append(sent, r.URL.Path+"\n"+string(b))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer sentrySrv.Close()
	dsn := strings.Replace(sentrySrv.URL, "http://", "http://key@", 1) + "/42"
	out := run("SENTRY_DSN="+dsn, "SENTRY_ENVIRONMENT=test", "HTTP_ADDR=256.0.0.1:1")
	mu.Lock()
	all := strings.Join(sent, "\n---\n")
	mu.Unlock()
	for _, want := range []string{"/api/42/envelope/", `"message":"stopped"`, "*net.OpError", `"environment":"test"`, `"process":"all"`} {
		if !strings.Contains(all, want) {
			t.Errorf("Sentry got no %s; it got:\n%s\nthe service logged:\n%s", want, all, out)
		}
	}
	if strings.Contains(all, "256.0.0.1") || !strings.Contains(out, "listen on 256.0.0.1:1") {
		t.Errorf("the error's text is to stay in the service's own log:\n%s\nSentry got:\n%s", out, all)
	}

	// The SDK anywhere but the platform's sentry package is refused.
	stray := p.moduleFile("orders", "internal", "app", "report.go")
	must(os.WriteFile(stray, []byte("package app\n\nimport sentrygo \"github.com/getsentry/sentry-go\"\n\nvar _ = sentrygo.CaptureException\n"), 0o644))
	cmd := goTest(p.root, "./internal/archtest")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "imports the Sentry SDK github.com/getsentry/sentry-go") {
		t.Errorf("archtest with the SDK in a module: %v\n%s", err, out)
	}
}

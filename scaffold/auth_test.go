package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestJWXVersion: enable auth pins jwx at the version the overlay's auth
// package is tested with, which this module requires.
func TestJWXVersion(t *testing.T) {
	gomod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(jwxModule) + ` ` + regexp.QuoteMeta(jwxVersion) + `\b`).Match(gomod) {
		t.Errorf("go.mod does not require %s %s, the version enable auth pins", jwxModule, jwxVersion)
	}
}

// TestAuth enables auth on a project with postgres: a module declares
// scopes, its routes require them, its app reads the caller, and its tests
// mint tokens with authtest. The project builds, its tests pass, and it
// passes every rule; a route that says nothing of who may call it, and an
// app that sets its own caller, fail archtest.
func TestAuth(t *testing.T) {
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
	must(p.enable("postgres"))
	must(p.newModule("orders"))
	must(p.addAdapter("orders", "store"))
	if err := p.addScope("orders", "read"); err == nil {
		t.Error("scope accepted before enable auth")
	}
	if exists(p.file("internal", "platform", "auth")) || exists(p.file("internal", "kernel", "caller")) {
		t.Fatal("a project without auth has its packages")
	}

	// A project made by an older scaffold: its archtest_test.go does not
	// run the generated checks.
	archtestFile := p.file("internal", "archtest", "archtest_test.go")
	current, err := os.ReadFile(archtestFile)
	must(err)
	write(archtestFile, strings.Replace(string(current), "append(generatedChecks, checks...)...", "checks...", 1))
	if err := p.enable("auth"); err == nil || !strings.Contains(err.Error(), "generatedChecks") {
		t.Fatalf("enable auth with an archtest_test.go that does not run the generated checks: %v", err)
	}
	write(archtestFile, string(current))

	must(p.enable("auth"))
	if err := p.enable("auth"); err == nil {
		t.Error("enable auth ran twice")
	}
	must(p.addAdapter("orders", "httpapi"))
	must(p.addScope("orders", "read"))
	must(p.addScope("orders", "manage-members"))
	for what, err := range map[string]error{
		"a duplicate scope":         p.addScope("orders", "read"),
		"an upper-case scope name":  p.addScope("orders", "Read"),
		"a scope name with a colon": p.addScope("orders", "a:b"),
		"a scope of no module":      p.addScope("nothing", "read"),
		"a module named auth":       p.newModule("auth"),
		"a module named caller":     p.newModule("caller"),
		"tickets without tenancy":   p.addTickets("orders"),
	} {
		if err == nil {
			t.Errorf("scaffold accepted %s", what)
		}
	}
	scopes, err := p.scopesOf("orders")
	must(err)
	kernelScopes, err := os.ReadFile(p.file("internal", "kernel", "scopes", "scopes_gen.go"))
	must(err)
	for _, want := range []string{`OrdersManageMembers caller.Scope = "orders:manage-members"`, `OrdersRead caller.Scope = "orders:read"`, "func All() []caller.Scope {"} {
		if !strings.Contains(string(kernelScopes), want) {
			t.Errorf("internal/kernel/scopes lacks %q:\n%s", want, kernelScopes)
		}
	}
	if len(scopes) != 2 || scopes[0].Const != "ScopeManageMembers" || scopes[1].Value != "orders:read" || scopes[0].File != "internal/modules/orders/scopes.go" {
		t.Errorf("scopes %+v", scopes)
	}
	env, err := p.envFile()
	must(err)
	for _, v := range []string{"\nAUTH_ISSUER=", "\nAUTH_AUDIENCE=", "\nAUTH_ALGORITHMS=", "# AUTH_JWKS_URL=", "# AUTH_SCOPE_CLAIM=scope"} {
		if !strings.Contains(env, v) {
			t.Errorf("scaffold env does not list %q:\n%s", v, env)
		}
	}
	for _, f := range []string{"internal/platform/auth/auth_gen.go", "internal/platform/auth/authtest/authtest_gen.go",
		"internal/kernel/caller/caller_gen.go", "internal/archtest/routes_gen_test.go"} {
		if !exists(p.file(filepath.FromSlash(f))) {
			t.Errorf("enable auth did not write %s", f)
		}
	}
	// The platform's own tests are Trellis's: a project does not run them.
	if exists(p.file("internal", "platform", "auth", "verify_gen_test.go")) {
		t.Error("enable auth wrote the platform's own tests")
	}
	api := p.moduleFile("orders", "internal", "adapter", "httpapi")
	httpapiSrc, err := os.ReadFile(filepath.Join(api, "httpapi.go"))
	must(err)
	if !strings.Contains(string(httpapiSrc), "auth.Required(http.HandlerFunc(h.get), orders.ScopeRead)") {
		t.Errorf("the httpapi template does not show a route requiring a scope:\n%s", httpapiSrc)
	}

	// The module: its contract and app say who is asking; its routes say
	// who may ask.
	write(p.moduleFile("orders", "orders.go"), `// Package orders is the contract of the orders module.
package orders

import (
	"context"
	"errors"
)

// ErrNoCaller is returned when a request has no caller.
var ErrNoCaller = errors.New("orders: no caller")

// Service is what the orders module does for others.
type Service interface {
	// Mine says whose orders a request may see.
	Mine(ctx context.Context) (string, error)
}
`)
	app := p.moduleFile("orders", "internal", "app")
	// A module granting scopes names them from the kernel, as a token
	// issuer below the modules declaring them does.
	write(filepath.Join(app, "grants.go"), `package app

import (
	"github.com/acme/shop/internal/kernel/caller"
	"github.com/acme/shop/internal/kernel/scopes"
)

// AdminGrants are the scopes an administrator's token carries.
func AdminGrants() []caller.Scope {
	return append([]caller.Scope{scopes.OrdersManageMembers}, scopes.All()...)
}
`)
	write(filepath.Join(app, "mine.go"), `package app

import (
	"context"

	"github.com/acme/shop/internal/kernel/caller"
	"github.com/acme/shop/internal/modules/orders"
)

// Mine returns the caller's subject.
func (s *Service) Mine(ctx context.Context) (string, error) {
	c, ok := caller.From(ctx)
	if !ok {
		return "", orders.ErrNoCaller
	}
	return c.Subject, nil
}
`)
	write(filepath.Join(app, "mine_test.go"), `package app

import (
	"errors"
	"testing"

	"github.com/acme/shop/internal/kernel/caller"
	"github.com/acme/shop/internal/modules/orders"
	"github.com/acme/shop/internal/platform/auth/authtest"
)

func TestMine(t *testing.T) {
	s := NewService(Ports{})
	if _, err := s.Mine(t.Context()); !errors.Is(err, orders.ErrNoCaller) {
		t.Errorf("without a caller: %v", err)
	}
	got, err := s.Mine(authtest.WithCaller(t.Context(), caller.Caller{Subject: "ada"}))
	if err != nil || got != "ada" {
		t.Errorf("Mine = %q, %v; want ada", got, err)
	}
}
`)
	write(filepath.Join(api, "httpapi.go"), `// Package httpapi serves the orders module's contract over HTTP/JSON.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/acme/shop/internal/modules/orders"
	"github.com/acme/shop/internal/platform/auth"
	"github.com/acme/shop/internal/platform/httpjson"
)

// Handler serves the orders module's endpoints.
type Handler struct {
	svc    orders.Service
	logger *slog.Logger
}

// New returns a Handler serving svc.
func New(svc orders.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.Handle("GET /orders/mine", auth.Required(http.HandlerFunc(h.mine), orders.ScopeRead))
	mux.Handle("GET /orders/status", auth.Public(http.HandlerFunc(h.status)))
	mux.Handle("POST /orders/webhook", auth.Anonymous(http.HandlerFunc(h.status)))
	mux.Handle("GET /orders/mcp/{conn}", auth.Resource(metadata, auth.Required(http.HandlerFunc(h.mine))))
}

// metadata names a connection's own resource metadata.
func metadata(r *http.Request) string {
	return "https://shop.example.com/.well-known/oauth-protected-resource/orders/mcp/" + r.PathValue("conn")
}

func (h *Handler) mine(w http.ResponseWriter, r *http.Request) {
	who, err := h.svc.Mine(r.Context())
	if err != nil {
		httpjson.ServerError(w, r, h.logger, err)
		return
	}
	httpjson.Write(w, r, http.StatusOK, map[string]string{"subject": who})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.RequireScopes(w, r, orders.ScopeManageMembers); !ok {
		return
	}
	httpjson.Write(w, r, http.StatusOK, map[string]string{"status": "open"})
}
`)
	write(filepath.Join(api, "httpapi_test.go"), `package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/shop/internal/modules/orders"
	"github.com/acme/shop/internal/modules/orders/internal/app"
	"github.com/acme/shop/internal/platform/auth/authtest"
)

func TestRoutes(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	New(app.NewService(app.Ports{}), slog.New(slog.DiscardHandler)).Register(mux)
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)
	for _, c := range []struct {
		path, token string
		status      int
		body        string
	}{
		{"/orders/mine", "", 401, ""},
		{"/orders/mine", iss.Token(t, "ada"), 403, ""},
		{"/orders/mine", iss.Token(t, "ada", orders.ScopeRead), 200, "{\"subject\":\"ada\"}\n"},
		{"/orders/status", "", 401, ""},
		{"/orders/status", iss.Token(t, "ada", orders.ScopeManageMembers), 200, "{\"status\":\"open\"}\n"},
		{"/orders/mcp/c1", iss.Token(t, "ada"), 200, "{\"subject\":\"ada\"}\n"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+c.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.status || (c.body != "" && string(body) != c.body) {
			t.Errorf("GET %s: %d %q, want %d %q", c.path, resp.StatusCode, body, c.status, c.body)
		}
	}
}
`)
	// A module issuing tokens reads the platform's issuer, shared: one
	// value, which tests of the whole service take from the platform's.
	settings := filepath.Join(app, "settings.go")
	write(settings, "package app\n\n// Settings are the orders module's settings.\ntype Settings struct {\n\t// Issuer is the iss of the tokens the module writes.\n\tIssuer string `env:\"AUTH_ISSUER\"`\n}\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), `to read the platform's value, say shared:"true"`) {
		t.Errorf("sync with a setting reading AUTH_ISSUER, not shared: %v", err)
	}
	write(settings, "package app\n\n// Settings are the orders module's settings.\ntype Settings struct {\n\t// Issuer is the iss of the tokens the module writes.\n\tIssuer string `env:\"DATABASE_URL\" shared:\"true\"`\n}\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "rename the setting or the variable") {
		t.Errorf("sync with a shared setting reading DATABASE_URL: %v", err)
	}
	write(settings, "package app\n\n// Settings are the orders module's settings.\ntype Settings struct {\n\t// Issuer is the iss of the tokens the module writes.\n\tIssuer string `env:\"AUTH_ISSUER\" shared:\"true\" default:\"x\"`\n}\n")
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "the platform reads it as string, required") {
		t.Errorf("sync with a shared AUTH_ISSUER read with a default: %v", err)
	}
	write(settings, "package app\n\n// Settings are the orders module's settings.\ntype Settings struct {\n\t// Issuer is the iss of the tokens the module writes.\n\tIssuer string `env:\"AUTH_ISSUER\" shared:\"true\"`\n}\n")
	must(p.sync())
	forTest, err := os.ReadFile(p.file("internal", "root", "configfortest_gen_test.go"))
	must(err)
	if !strings.Contains(string(forTest), `"AUTH_ISSUER": cfg.Platform.Auth.Issuer,`) {
		t.Errorf("ConfigForTest does not give the module the platform's issuer:\n%s", forTest)
	}
	testEnv, err := os.ReadFile(p.moduleFile("orders", "orderstest", "env.go"))
	must(err)
	if strings.Contains(string(testEnv), "AUTH_ISSUER") {
		t.Errorf("orderstest.Env gives the platform's AUTH_ISSUER:\n%s", testEnv)
	}
	before := snapshot(t, p.root)
	must(p.sync())
	if after := snapshot(t, p.root); !maps.Equal(before, after) {
		t.Error("a second sync changed files")
	}

	// Keys from the issuer's JWKS URL: a worker, which serves no routes and
	// so fetches no keys, is ready all the same; an api process once it
	// has them.
	write(p.file("internal", "root", "platform_gen_test.go"), `package root

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acme/shop/internal/platform/auth/authtest"
)

func TestReadyWithJWKS(t *testing.T) {
	for _, process := range []string{"worker", "api"} {
		t.Run(process, func(t *testing.T) {
			cfg := ConfigForTest(t, Set("PROCESS", process))
			// The issuer's key set: its public key, as a JWK.
			block, _ := pem.Decode([]byte(cfg.Platform.Auth.PublicKey))
			if block == nil {
				t.Fatal("authtest's public key is not PEM")
			}
			pub, err := x509.ParsePKIXPublicKey(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			ec, ok := pub.(*ecdsa.PublicKey)
			if !ok {
				t.Fatalf("authtest's public key is a %T", pub)
			}
			point, err := ec.Bytes() // 0x04 || X || Y
			if err != nil {
				t.Fatal(err)
			}
			n := (len(point) - 1) / 2
			b64 := base64.RawURLEncoding.EncodeToString
			body, err := json.Marshal(map[string]any{"keys": []map[string]string{{
				"kty": "EC", "crv": "P-256", "kid": authtest.KeyID, "alg": "ES256", "use": "sig",
				"x": b64(point[1 : 1+n]), "y": b64(point[1+n:]),
			}}})
			if err != nil {
				t.Fatal(err)
			}
			issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if _, err := w.Write(body); err != nil {
					t.Error(err)
				}
			}))
			defer issuer.Close()
			cfg.Platform.Auth.PublicKey = ""
			cfg.Platform.Auth.JWKSURL = issuer.URL

			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- runOn(ctx, cfg, slog.New(slog.DiscardHandler), ln) }()
			defer func() {
				stop()
				if err := <-done; err != nil {
					t.Errorf("runOn: %v", err)
				}
			}()
			code := 0
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
				resp, err := http.Get("http://" + ln.Addr().String() + "/readyz")
				if err != nil {
					continue
				}
				resp.Body.Close()
				if code = resp.StatusCode; code == http.StatusOK {
					return
				}
			}
			t.Errorf("PROCESS=%s: GET /readyz = %d, want 200", process, code)
		})
	}
}
`)

	goCmd(t, p.root, "build", "./...")
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./...")
	checkRules(t, p.root)

	// What archtest refuses: a route that says nothing of who may call it,
	// and an app that sets its own caller.
	archtestFails := func(what, want string) {
		t.Helper()
		cmd := exec.Command("go", "test", "-count=1", "./internal/archtest")
		cmd.Dir = p.root
		cmd.Env = append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), want) {
			t.Errorf("archtest with %s: %v, want a finding %q\n%s", what, err, want, out)
		}
	}
	routes, err := os.ReadFile(filepath.Join(api, "httpapi.go"))
	must(err)
	write(filepath.Join(api, "httpapi.go"), strings.Replace(string(routes),
		`mux.Handle("GET /orders/status", auth.Public(http.HandlerFunc(h.status)))`,
		`mux.Handle("GET /orders/status", auth.Public(http.HandlerFunc(h.status)))
	mux.HandleFunc("GET /orders/open", h.status)
	mux.Handle("GET /orders/all", http.HandlerFunc(h.mine))`, 1))
	archtestFails("unguarded routes", "scaffold-auth routes")
	write(filepath.Join(api, "httpapi.go"), strings.Replace(string(routes),
		`auth.Resource(metadata, auth.Required(http.HandlerFunc(h.mine)))`,
		`auth.Resource(metadata, auth.Anonymous(http.HandlerFunc(h.mine)))`, 1))
	archtestFails("a resource's anonymous route", "scaffold-auth routes")
	write(filepath.Join(api, "httpapi.go"), string(routes))

	write(filepath.Join(app, "forge.go"), `package app

import (
	"context"

	"github.com/acme/shop/internal/kernel/caller"
)

// Admin runs as an administrator.
func (s *Service) Admin(ctx context.Context) context.Context {
	return caller.With(ctx, caller.Caller{Subject: "root", Scopes: []caller.Scope{"orders:manage-members"}})
}
`)
	archtestFails("an app setting its own caller", "internal/kernel/caller.With")
	must(os.Remove(filepath.Join(app, "forge.go")))
	goCmd(t, p.root, "test", "-count=1", "./internal/archtest")

	// Scopes without auth: a module declaring scopes needs it.
	must(os.RemoveAll(p.file("internal", "platform", "auth")))
	if err := p.sync(); err == nil || !strings.Contains(err.Error(), "enable auth") {
		t.Errorf("sync without auth, with scopes declared: %v", err)
	}
}

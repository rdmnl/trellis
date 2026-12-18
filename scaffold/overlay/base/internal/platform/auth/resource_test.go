package auth_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
)

// TestResourceMetadata: with AUTH_RESOURCE set, the service publishes its
// metadata (RFC 9728) at the well-known path its resource's path gives,
// and every 401 and 403 says where it is; without it, neither.
func TestResourceMetadata(t *testing.T) {
	iss := authtest.New(t)
	serve := func(resource string) *httptest.Server {
		cfg := iss.Config()
		cfg.Resource = resource
		a, err := auth.New(cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(a.Handler(routes()))
		t.Cleanup(srv.Close)
		return srv
	}
	do := func(srv *httptest.Server, method, path, token string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	for resource, path := range map[string]string{
		"https://api.example.com/mcp": "/.well-known/oauth-protected-resource/mcp",
		"https://api.example.com/":    "/.well-known/oauth-protected-resource",
		"https://api.example.com":     "/.well-known/oauth-protected-resource",
	} {
		srv := serve(resource)
		resp := do(srv, http.MethodGet, path, "")
		var meta map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: GET %s = %d, %v", resource, path, resp.StatusCode, err)
		}
		servers, _ := meta["authorization_servers"].([]any)
		if meta["resource"] != resource || len(servers) != 1 || servers[0] != authtest.TokenIssuer {
			t.Errorf("%s: metadata %v", resource, meta)
		}
		// Public: a bad token does not keep a client from it.
		if resp := do(srv, http.MethodGet, path, "not-a-token"); resp.StatusCode != http.StatusOK {
			t.Errorf("%s: metadata with a bad token: %d", resource, resp.StatusCode)
		}
		if resp := do(srv, http.MethodPost, path, ""); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s: POST to the metadata: %d", resource, resp.StatusCode)
		}
	}

	srv := serve("https://api.example.com/mcp")
	at := `resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"`
	for _, c := range []struct {
		name, path, token string
		status            int
		want              string
	}{
		{"no token", "/me", "", 401, "Bearer " + at},
		{"a bad token", "/me", "not-a-token", 401, `Bearer error="invalid_token", ` + at},
		{"a missing scope", "/orders", iss.Token(t, "bob"), 403, `Bearer error="insufficient_scope", scope="orders:read", ` + at},
	} {
		resp := do(srv, http.MethodGet, c.path, c.token)
		if got := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != c.status || got != c.want {
			t.Errorf("%s: %d %q, want %d %q", c.name, resp.StatusCode, got, c.status, c.want)
		}
	}

	plain := serve("")
	if resp := do(plain, http.MethodGet, "/.well-known/oauth-protected-resource", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("metadata served without AUTH_RESOURCE: %d", resp.StatusCode)
	}
	if got := do(plain, http.MethodGet, "/me", "").Header.Get("WWW-Authenticate"); strings.Contains(got, "resource_metadata") {
		t.Errorf("a challenge without AUTH_RESOURCE: %q", got)
	}
}

// TestRouteResource: a route registered inside auth.Resource names its own
// metadata in its 401 and 403 answers, the token refused before the route
// runs included; "" falls back to the service's, as do other routes.
func TestRouteResource(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.Resource = "https://api.example.com/"
	a, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	mux := routes()
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	perConn := func(r *http.Request) string {
		if r.PathValue("conn") == "default" {
			return ""
		}
		return "https://api.example.com/.well-known/oauth-protected-resource/mcp/" + r.PathValue("conn")
	}
	mux.Handle("POST /mcp/{conn}", auth.Resource(perConn, auth.Required(ok, "mcp:call")))
	mux.Handle("POST /mcp-public/{conn}", auth.Resource(perConn, auth.Public(ok)))
	mux.Handle("POST /unguarded/{conn}", auth.Resource(perConn, ok))
	srv := httptest.NewServer(a.Handler(mux))
	t.Cleanup(srv.Close)

	own := `resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp/c1"`
	service := `resource_metadata="https://api.example.com/.well-known/oauth-protected-resource"`
	for _, c := range []struct {
		name, method, path, token string
		status                    int
		want                      string
	}{
		{"no token", "POST", "/mcp/c1", "", 401, "Bearer " + own},
		{"a bad token", "POST", "/mcp/c1", "not-a-token", 401, `Bearer error="invalid_token", ` + own},
		{"a bad token, a public route", "POST", "/mcp-public/c1", "not-a-token", 401, `Bearer error="invalid_token", ` + own},
		{"a missing scope", "POST", "/mcp/c1", iss.Token(t, "bob"), 403, `Bearer error="insufficient_scope", scope="mcp:call", ` + own},
		{"the scope", "POST", "/mcp/c1", iss.Token(t, "bob", "mcp:call"), 204, ""},
		{"the service's metadata when the route names none", "POST", "/mcp/default", "", 401, "Bearer " + service},
		{"another route", "GET", "/me", "", 401, "Bearer " + service},
		{"Resource around a handler that is no route's wrapper", "POST", "/unguarded/c1", iss.Token(t, "bob"), 500, ""},
	} {
		req, err := http.NewRequestWithContext(t.Context(), c.method, srv.URL+c.path, nil)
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
		_ = resp.Body.Close()
		if got := resp.Header.Get("WWW-Authenticate"); resp.StatusCode != c.status || got != c.want {
			t.Errorf("%s: %d %q, want %d %q", c.name, resp.StatusCode, got, c.status, c.want)
		}
	}
}

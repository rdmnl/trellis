//go:build tenancy

package auth_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

// TestTenant: a token's tenant claim puts its tenant in the request's
// context; a token without one is for no tenant; a claim that is not a
// tenant ID makes the token invalid.
func TestTenant(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	mux.Handle("GET /where", auth.Public(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := tenant.From(r.Context()); ok {
			fmt.Fprint(w, id)
			return
		}
		fmt.Fprint(w, "none")
	})))
	mux.Handle("GET /docs", auth.Required(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, id, ok := auth.RequireTenant(w, r, "docs:read"); ok {
			fmt.Fprintf(w, "%s in %s", c.Subject, id)
		}
	})))
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)

	a := uuid.NewV7()
	claims := func(id any) map[string]any {
		now := time.Now()
		return map[string]any{"iss": authtest.TokenIssuer, "aud": authtest.TokenAudience, "sub": "ada",
			"exp": now.Add(time.Hour), authtest.TenantClaim: id}
	}
	for _, c := range []struct {
		name, path, token string
		status            int
		body              string
	}{
		{"a token for a tenant", "/where", iss.TokenIn(t, a, "ada"), 200, a.String()},
		{"a token for no tenant", "/where", iss.Token(t, "ada"), 200, "none"},
		{"no token", "/where", "", 200, "none"},
		{"a tenant claim that is no UUID", "/where", iss.Sign(t, claims("acme")), 401, ""},
		{"a tenant claim that is a number", "/where", iss.Sign(t, claims(7)), 401, ""},
		{"the zero UUID", "/where", iss.Sign(t, claims(uuid.UUID{}.String())), 401, ""},
		{"a route requiring a tenant, with one", "/docs", iss.TokenIn(t, a, "ada", "docs:read"), 200, "ada in " + a.String()},
		{"a route requiring a tenant, without one", "/docs", iss.Token(t, "ada", "docs:read"), 403, ""},
		{"a route requiring a tenant, without the scope", "/docs", iss.TokenIn(t, a, "ada"), 403, ""},
		{"a route requiring a tenant, no token", "/docs", "", 401, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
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
				t.Errorf("%d %q, want %d %q", resp.StatusCode, body, c.status, c.body)
			}
		})
	}
}

// TestInTenant: a route registered with auth.InTenant serves only a
// caller whose token is for the tenant its path names, with its scopes.
func TestInTenant(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	mux.Handle("GET /t/{tenant_id}/docs", auth.InTenant(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := tenant.From(r.Context())
		fmt.Fprint(w, id)
	}), "tenant_id", "docs:read"))
	mux.Handle("GET /t/{other}/misnamed", auth.InTenant(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), "tenant_id"))
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)

	a, b := uuid.NewV7(), uuid.NewV7()
	for _, c := range []struct {
		name, path, token string
		status            int
		want              string // the body, or the code of a problem
	}{
		{"the token's tenant", "/t/" + a.String() + "/docs", iss.TokenIn(t, a, "ada", "docs:read"), 200, a.String()},
		{"another tenant", "/t/" + b.String() + "/docs", iss.TokenIn(t, a, "ada", "docs:read"), 403, "wrong_tenant"},
		{"not a tenant ID", "/t/acme/docs", iss.TokenIn(t, a, "ada", "docs:read"), 403, "wrong_tenant"},
		{"a token for no tenant", "/t/" + a.String() + "/docs", iss.Token(t, "ada", "docs:read"), 403, "wrong_tenant"},
		{"without the scope", "/t/" + a.String() + "/docs", iss.TokenIn(t, a, "ada"), 403, "missing_scope"},
		{"without the scope, another tenant", "/t/" + b.String() + "/docs", iss.TokenIn(t, a, "ada"), 403, "wrong_tenant"},
		{"no token", "/t/" + a.String() + "/docs", "", 401, "token_required"},
		{"a pattern without the wildcard", "/t/" + a.String() + "/misnamed", iss.TokenIn(t, a, "ada"), 500, "internal"},
	} {
		t.Run(c.name, func(t *testing.T) {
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
			want := c.want
			if c.status >= 400 {
				want = `"code":"` + c.want + `"`
			}
			if resp.StatusCode != c.status || !strings.Contains(string(body), want) {
				t.Errorf("%d %s, want %d with %s", resp.StatusCode, body, c.status, want)
			}
		})
	}
}

func TestTenantClaimConfig(t *testing.T) {
	vars := map[string]string{"AUTH_PUBLIC_KEY": authtest.New(t).Config().PublicKey, "AUTH_ISSUER": "i",
		"AUTH_AUDIENCE": "a", "AUTH_ALGORITHMS": "ES256"}
	r := env.NewReader(func(k string) string { return vars[k] })
	if cfg := auth.ReadConfig(r); r.Err() != nil || cfg.TenantClaim != tenant.Name+"_id" {
		t.Errorf("TenantClaim = %q, %v; want %s_id by default", cfg.TenantClaim, r.Err(), tenant.Name)
	}
	vars["AUTH_TENANT_CLAIM"] = "org"
	r = env.NewReader(func(k string) string { return vars[k] })
	if cfg := auth.ReadConfig(r); cfg.TenantClaim != "org" {
		t.Errorf("TenantClaim = %q, want org", cfg.TenantClaim)
	}

	// A configuration made by hand, without a tenant claim, reads the
	// default one.
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.TenantClaim = ""
	a, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewV7()
	mux := http.NewServeMux()
	var got uuid.UUID
	mux.Handle("GET /", auth.Public(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, _ = tenant.From(r.Context())
	})))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+iss.TokenIn(t, id, "ada"))
	a.Handler(mux).ServeHTTP(httptest.NewRecorder(), req)
	if got != id {
		t.Errorf("with no tenant claim configured, the tenant is %v, want %v", got, id)
	}
}

// TestGateWrites: with the tenant gate, a request that may write in a
// read-only tenant is refused before its handler runs, but on a route that
// stays open; reading, a request in no tenant, and a writable tenant pass;
// a failure to tell answers 500.
func TestGateWrites(t *testing.T) {
	iss := authtest.New(t)
	frozen, unpaid, writable, broken := uuid.NewV7(), uuid.NewV7(), uuid.NewV7(), uuid.NewV7()
	a, err := auth.New(iss.Config(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	a.GateWrites(func(_ context.Context, id uuid.UUID) error {
		switch id {
		case frozen:
			return problem.ErrTenantReadOnly
		case unpaid:
			return problem.PaymentRequired("plan_unpaid", "the plan is unpaid: the data is read-only")
		case broken:
			return errors.New("registry unavailable")
		}
		return nil
	}, func(pattern string) bool { return pattern == "POST /orders/{id}/cancel" })
	ran := 0
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran++ })
	mux := http.NewServeMux()
	mux.Handle("GET /docs", auth.Required(ok))
	mux.Handle("POST /docs", auth.Required(ok))
	mux.Handle("DELETE /docs/{id}", auth.Required(ok))
	mux.Handle("POST /orders/{id}/cancel", auth.Required(ok))
	srv := httptest.NewServer(a.Handler(mux))
	t.Cleanup(srv.Close)

	for _, c := range []struct {
		name, method, path, token string
		status                    int
		code                      string
	}{
		{"a write in a read-only tenant", "POST", "/docs", iss.TokenIn(t, frozen, "ada"), 403, "tenant_read_only"},
		{"a delete in a read-only tenant", "DELETE", "/docs/7", iss.TokenIn(t, frozen, "ada"), 403, "tenant_read_only"},
		{"the registry's own refusal", "POST", "/docs", iss.TokenIn(t, unpaid, "ada"), 402, "plan_unpaid"},
		{"a read in a read-only tenant", "GET", "/docs", iss.TokenIn(t, frozen, "ada"), 200, ""},
		{"a route that stays open", "POST", "/orders/7/cancel", iss.TokenIn(t, frozen, "ada"), 200, ""},
		{"a write in a writable tenant", "POST", "/docs", iss.TokenIn(t, writable, "ada"), 200, ""},
		{"a write in no tenant", "POST", "/docs", iss.Token(t, "ada"), 200, ""},
		{"the registry failing", "POST", "/docs", iss.TokenIn(t, broken, "ada"), 500, "internal"},
		{"no token", "POST", "/docs", "", 401, "token_required"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := ran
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
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.status || (c.code != "" && !strings.Contains(string(body), `"code":"`+c.code+`"`)) {
				t.Errorf("%d %s, want %d %s", resp.StatusCode, body, c.status, c.code)
			}
			if handled := ran > before; handled != (c.status == 200) {
				t.Errorf("the handler ran: %v, with %d", handled, resp.StatusCode)
			}
		})
	}
}

package auth_test

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
)

// whoami answers with the request's caller, or "nobody".
func whoami(w http.ResponseWriter, r *http.Request) {
	c, ok := caller.From(r.Context())
	if !ok {
		fmt.Fprint(w, "nobody")
		return
	}
	fmt.Fprintf(w, "%s %v", c.Subject, c.Scopes)
}

func routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.Handle("GET /me", auth.Required(http.HandlerFunc(whoami)))
	mux.Handle("GET /orders", auth.Required(http.HandlerFunc(whoami), "orders:read"))
	mux.Handle("GET /public", auth.Public(http.HandlerFunc(whoami)))
	mux.Handle("GET /dir/", auth.Public(http.HandlerFunc(whoami)))
	mux.Handle("GET /inner", auth.Public(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := auth.RequireScopes(w, r, "orders:write"); ok {
			fmt.Fprint(w, "wrote as "+c.Subject)
		}
	})))
	mux.Handle("GET /signin", auth.Anonymous(http.HandlerFunc(whoami)))
	// A route checking a credential of its module's own: it reads the
	// Authorization header itself.
	mux.Handle("GET /own", auth.Anonymous(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Get("Authorization"))
	})))
	mux.HandleFunc("GET /forgotten", whoami)
	return mux
}

func TestHandler(t *testing.T) {
	iss := authtest.New(t)
	srv := httptest.NewServer(iss.Handler(t, routes()))
	t.Cleanup(srv.Close)
	reader := iss.Token(t, "ada", "orders:read")
	nobody := iss.Token(t, "bob")

	for _, c := range []struct {
		name, path, header, cookie string
		method                     string
		status                     int
		body, authenticate, code   string
		scopes                     string // the scopes member's JSON
	}{
		{name: "no token, a required route", path: "/me", status: 401, authenticate: "Bearer"},
		{name: "no token, a public route", path: "/public", status: 200, body: "nobody"},
		{name: "a token, a public route", path: "/public", header: "Bearer " + reader, status: 200, body: "ada [orders:read]"},
		{name: "a token, a required route", path: "/me", header: "Bearer " + nobody, status: 200, body: "bob []"},
		{name: "the scope a route requires", path: "/orders", header: "Bearer " + reader, status: 200, body: "ada [orders:read]"},
		{name: "without the scope a route requires", path: "/orders", header: "Bearer " + nobody, status: 403,
			authenticate: `Bearer error="insufficient_scope", scope="orders:read"`, code: "missing_scope", scopes: `["orders:read"]`},
		{name: "without a scope the handler requires", path: "/inner", header: "Bearer " + reader, status: 403},
		{name: "no token, the handler requires a scope", path: "/inner", status: 401},
		{name: "an invalid token, a public route", path: "/public", header: "Bearer x.y.z", status: 401,
			authenticate: `Bearer error="invalid_token"`},
		{name: "another scheme", path: "/public", header: "Basic YWRhOnNlY3JldA==", status: 401},
		{name: "a scheme in other case", path: "/me", header: "bearer " + nobody, status: 200, body: "bob []"},
		{name: "a route registered without Required or Public", path: "/forgotten", header: "Bearer " + reader, status: 500},
		{name: "no route", path: "/nothing", status: 404, code: "route_not_found"},
		{name: "no route, with a token", path: "/nothing", header: "Bearer " + reader, status: 404, code: "route_not_found"},
		{name: "a route for another method", path: "/me", method: http.MethodPost, status: 405, code: "method_not_allowed"},
		{name: "a redirect to a public route", path: "/dir", status: 307},
		{name: "a cookie, when no cookie is configured", path: "/me", cookie: reader, status: 401},
		{name: "an invalid token, an anonymous route", path: "/signin", header: "Bearer x.y.z", status: 200, body: "nobody"},
		{name: "a good token, an anonymous route", path: "/signin", header: "Bearer " + reader, status: 200, body: "nobody"},
		{name: "another scheme, an anonymous route", path: "/signin", header: "Basic YWRhOnNlY3JldA==", status: 200, body: "nobody"},
		{name: "a credential the route reads itself", path: "/own", header: "Bearer module-token", status: 200, body: "Bearer module-token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			method := c.method
			if method == "" {
				method = http.MethodGet
			}
			req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+c.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if c.header != "" {
				req.Header.Set("Authorization", c.header)
			}
			if c.cookie != "" {
				req.AddCookie(&http.Cookie{Name: "session", Value: c.cookie})
			}
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.status {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, c.status, body)
			}
			if c.body != "" && string(body) != c.body {
				t.Errorf("body %q, want %q", body, c.body)
			}
			if c.authenticate != "" && resp.Header.Get("WWW-Authenticate") != c.authenticate {
				t.Errorf("WWW-Authenticate %q, want %q", resp.Header.Get("WWW-Authenticate"), c.authenticate)
			}
			if resp.StatusCode >= 400 && resp.Header.Get("Content-Type") != "application/problem+json" {
				t.Errorf("Content-Type %q, want a problem", resp.Header.Get("Content-Type"))
			}
			if c.code != "" && !strings.Contains(string(body), `"code":"`+c.code+`"`) {
				t.Errorf("body %s, want the code %s", body, c.code)
			}
			if c.scopes != "" && !strings.Contains(string(body), `"scopes":`+c.scopes) {
				t.Errorf("body %s, want the scopes %s", body, c.scopes)
			}
			if c.status == 405 && resp.Header.Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow %q, want GET, HEAD", resp.Header.Get("Allow"))
			}
		})
	}
}

func TestHandlerReadsACookie(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.Cookie = "session"
	h := newAuthenticator(t, cfg).Handler(routes())
	expired := iss.Sign(t, map[string]any{"iss": authtest.TokenIssuer, "aud": authtest.TokenAudience, "sub": "ada",
		"exp": time.Now().Add(-time.Hour).Unix()})
	for _, c := range []struct {
		name, header string
		path, cookie string
		status       int
	}{
		{"the cookie alone", "", "/me", iss.Token(t, "ada"), 200},
		{"a header wins over the cookie", "Bearer x.y.z", "/me", iss.Token(t, "ada"), 401},
		{"an expired cookie, a public route", "", "/public", expired, 401},
		{"an expired cookie, an anonymous route", "", "/signin", expired, 200},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, c.path, nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: c.cookie})
		if c.header != "" {
			req.Header.Set("Authorization", c.header)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.status)
		}
	}
}

// TestHandlerIgnoresACrossSiteCookieOnWrites: a request that may write,
// which the browser says another site sent, is not signed in by the token
// cookie; the same request from the service's own pages, a read from
// anywhere, and a header's token are.
func TestHandlerIgnoresACrossSiteCookieOnWrites(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.Cookie = "session"
	mux := routes()
	mux.Handle("POST /me", auth.Required(http.HandlerFunc(whoami)))
	h := newAuthenticator(t, cfg).Handler(mux)
	for _, c := range []struct {
		name, method, site string
		header             bool
		status             int
	}{
		{"a cross-site write", http.MethodPost, "cross-site", false, 401},
		{"a same-origin write", http.MethodPost, "same-origin", false, 200},
		{"a write from a client that is no browser", http.MethodPost, "", false, 200},
		{"a cross-site write with the header", http.MethodPost, "cross-site", true, 200},
		{"a cross-site read", http.MethodGet, "cross-site", false, 200},
	} {
		req := httptest.NewRequestWithContext(t.Context(), c.method, "/me", nil)
		req.AddCookie(&http.Cookie{Name: "session", Value: iss.Token(t, "ada")})
		if c.site != "" {
			req.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.header {
			req.Header.Set("Authorization", "Bearer "+iss.Token(t, "ada"))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.status)
		}
	}
}

// TestHandlerNamesTheRoute: the route the mux matched is on the request
// the caller of the handler holds, as telemetry needs to name its span,
// whether the request is served or refused.
func TestHandlerNamesTheRoute(t *testing.T) {
	iss := authtest.New(t)
	good := "Bearer " + iss.Token(t, "ada")
	cfg := iss.Config()
	cfg.Resource = "https://api.example.com"
	withResource, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]http.Handler{"plain": iss.Handler(t, routes()), "with AUTH_RESOURCE": withResource.Handler(routes())} {
		for _, c := range []struct{ path, authorization, pattern string }{
			{"/me", good, "GET /me"},
			{"/me", "", "GET /me"},
			{"/me", "Bearer not.a.token", "GET /me"},
			{"/orders", good, "GET /orders"},
			{"/signin", "", "GET /signin"},
			{"/forgotten", "", "GET /forgotten"},
			{"/nowhere", good, ""},
		} {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, c.path, nil)
			if c.authorization != "" {
				req.Header.Set("Authorization", c.authorization)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if req.Pattern != c.pattern {
				t.Errorf("%s: GET %s: Pattern %q, want %q", name, c.path, req.Pattern, c.pattern)
			}
		}
	}
}

// TestOptional: a route that must always answer serves a caller whose token
// is valid, and a request whose token is not as one with no caller, saying
// why; also before the issuer's keys are loaded.
func TestOptional(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	mux.Handle("GET /callback", auth.Optional(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := caller.From(r.Context())
		why := auth.Refused(r.Context())
		fmt.Fprintf(w, "%t %s %t %t", ok, c.Subject, errors.Is(why, auth.ErrInvalidToken), errors.Is(why, auth.ErrNoKeys))
	})))
	cfg := iss.Config()
	cfg.PublicKey, cfg.JWKSURL = "", "https://issuer.example.com/keys" // never fetched
	noKeys, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	expired := iss.TokenFor(t, authtest.Claims{Subject: "ada", Expires: time.Now().Add(-time.Hour)})
	for _, c := range []struct {
		name, token, want string
		h                 http.Handler
	}{
		{"a valid token", iss.Token(t, "ada"), "true ada false false", iss.Handler(t, mux)},
		{"an expired token", expired, "false  true false", iss.Handler(t, mux)},
		{"not a token", "x", "false  true false", iss.Handler(t, mux)},
		{"no token", "", "false  false false", iss.Handler(t, mux)},
		{"keys not loaded", iss.Token(t, "ada"), "false  false true", noKeys.Handler(mux)},
	} {
		r := httptest.NewRequest(http.MethodGet, "/callback", nil)
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		c.h.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Body.String() != c.want || r.Pattern != "GET /callback" {
			t.Errorf("%s: %d %q (%s), want 200 %q", c.name, w.Code, w.Body, r.Pattern, c.want)
		}
	}
}

// TestWithHeaders: a route's headers are on every answer, those the
// middleware gives itself included, whatever the order of the wrappers.
func TestWithHeaders(t *testing.T) {
	iss := authtest.New(t)
	cors := func(h http.Header, _ *http.Request) { h.Set("Access-Control-Allow-Origin", "*") }
	mux := http.NewServeMux()
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	meta := func(*http.Request) string { return "https://api.example.com/meta" }
	mux.Handle("GET /orders", auth.WithHeaders(cors, auth.Required(ok, "orders:read")))
	mux.Handle("GET /resource", auth.WithHeaders(cors, auth.Resource(meta, auth.Required(ok))))
	mux.Handle("GET /inside", auth.Resource(meta, auth.WithHeaders(cors, auth.Required(ok))))
	mux.Handle("OPTIONS /orders", auth.WithHeaders(cors, auth.Anonymous(ok)))
	mux.Handle("GET /plain", auth.Required(ok))
	mux.Handle("GET /unguarded", auth.WithHeaders(cors, ok))
	h := iss.Handler(t, mux)
	for _, c := range []struct {
		method, path, token string
		status, origins     int
		metadata            bool
	}{
		{"GET", "/orders", "", 401, 1, false},
		{"GET", "/orders", "bad", 401, 1, false},
		{"GET", "/orders", iss.Token(t, "ada"), 403, 1, false},
		{"GET", "/orders", iss.Token(t, "ada", "orders:read"), 200, 1, false},
		{"GET", "/resource", "bad", 401, 1, true},
		{"GET", "/inside", "bad", 401, 1, true},
		{"OPTIONS", "/orders", "bad", 200, 1, false},
		{"GET", "/plain", "bad", 401, 0, false},
		{"GET", "/unguarded", "", 500, 0, false},
	} {
		r := httptest.NewRequest(c.method, c.path, nil)
		if c.token != "" {
			r.Header.Set("Authorization", "Bearer "+c.token)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if n := len(w.Header().Values("Access-Control-Allow-Origin")); w.Code != c.status || n != c.origins {
			t.Errorf("%s %s with token %.5q: %d, %d Access-Control-Allow-Origin; want %d, %d", c.method, c.path, c.token, w.Code, n, c.status, c.origins)
		}
		if got := strings.Contains(w.Header().Get("WWW-Authenticate"), "https://api.example.com/meta"); got != c.metadata {
			t.Errorf("%s %s with token %.5q: WWW-Authenticate %q", c.method, c.path, c.token, w.Header().Get("WWW-Authenticate"))
		}
	}
}

// TestHandlerWithoutKeys: until the issuer's keys are loaded a token cannot
// be checked, and the request gets 503; a request without a token is served.
func TestHandlerWithoutKeys(t *testing.T) {
	jwks := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(jwks.Close)
	cfg := authtest.New(t).Config()
	cfg.PublicKey, cfg.JWKSURL = "", jwks.URL
	h := newAuthenticator(t, cfg).Handler(routes())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+authtest.New(t).Token(t, "ada"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("status %d, Retry-After %q; want 503 and a Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/public", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "nobody") {
		t.Errorf("no token: status %d, %q; want 200", rec.Code, rec.Body)
	}
}

// TestTokenFor: authtest.TokenFor mints the standard claims, which the
// middleware reads into the caller; an expiry in the past is refused.
func TestTokenFor(t *testing.T) {
	iss := authtest.New(t)
	var got caller.Caller
	mux := http.NewServeMux()
	mux.Handle("GET /who", auth.Required(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got, _ = caller.From(r.Context())
	})))
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)
	get := func(token string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/who", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	signedIn := time.Now().Add(-time.Minute).Truncate(time.Second)
	want := authtest.Claims{Subject: "ada", Scopes: []caller.Scope{"orders:read"}, ClientID: "web", Actor: "apikey:k1",
		SessionID: "s1", AuthTime: signedIn, AuthMethods: []string{"pwd", "otp"}, ACR: "aal2"}
	if status := get(iss.TokenFor(t, want)); status != http.StatusOK {
		t.Fatalf("a token with every standard claim: %d", status)
	}
	if got.Subject != "ada" || !got.Has("orders:read") || got.ClientID != "web" || got.Actor != "apikey:k1" || !got.Delegated() ||
		got.SessionID != "s1" || !got.AuthTime.Equal(signedIn) || strings.Join(got.AuthMethods, " ") != "pwd otp" || got.ACR != "aal2" {
		t.Errorf("caller %+v, want what %+v says", got, want)
	}
	if status := get(iss.TokenFor(t, authtest.Claims{Subject: "ada", Expires: time.Now().Add(-time.Hour)})); status != http.StatusUnauthorized {
		t.Errorf("an expired token: %d, want 401", status)
	}
}

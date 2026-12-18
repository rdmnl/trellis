package main

import (
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSecondCaller builds the sign-in the guide shows for a second kind of
// caller (docs auth), from the guide's own lines: the module compiles, passes
// the rules and the linters' vet, and serves neither a request with no
// session nor one with a token of the service's issuer.
func TestSecondCaller(t *testing.T) {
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
	_, shown, ok := strings.Cut(guide, "- **A second kind of caller**")
	if !ok {
		t.Fatal("the guide does not show a second kind of caller")
	}
	_, shown, _ = strings.Cut(shown, "```go\n")
	shown, _, _ = strings.Cut(shown, "```")
	shown = strings.ReplaceAll("\n"+shown, "\n  ", "\n")
	routes, signedIn, ok := strings.Cut(shown, "\n\n")
	if !ok {
		t.Fatalf("the guide's example is not its routes and a function:\n%s", shown)
	}

	must(p.enable("auth"))
	must(p.newModule("staff"))
	must(p.addAdapter("staff", "httpapi"))
	write(p.moduleFile("staff", "staff.go"), `// Package staff is the contract of the staff module.
package staff

import (
	"context"

	"github.com/acme/shop/internal/kernel/problem"
)

// ErrNotSignedIn is a request whose session is missing, unknown or over.
var ErrNotSignedIn = problem.Unauthenticated("not_signed_in", "sign in first")

// Member is a member of staff, signed in.
type Member struct{ Name string }

// Service is what the staff module does for others.
type Service interface {
	// Authenticate returns whose session token is.
	Authenticate(ctx context.Context, token string) (Member, error)
}
`)
	write(p.moduleFile("staff", "internal", "app", "sessions.go"), `package app

import (
	"context"

	"github.com/acme/shop/internal/modules/staff"
)

// Authenticate returns whose session token is.
func (s *Service) Authenticate(_ context.Context, token string) (staff.Member, error) {
	if token != "ada's" {
		return staff.Member{}, staff.ErrNotSignedIn
	}
	return staff.Member{Name: "ada"}, nil
}
`)
	api := p.moduleFile("staff", "internal", "adapter", "httpapi")
	src, err := format.Source([]byte(`// Package httpapi serves the staff module's contract over HTTP/JSON.
package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/acme/shop/internal/modules/staff"
	"github.com/acme/shop/internal/platform/auth"
	"github.com/acme/shop/internal/platform/httpjson"
)

const sessionCookie = "staff_session"

// Handler serves the staff module's endpoints.
type Handler struct {
	svc    staff.Service
	logger *slog.Logger
}

// New returns a Handler serving svc.
func New(svc staff.Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Register adds the module's routes to mux.
func (h *Handler) Register(mux *http.ServeMux) {
` + routes + `
}

` + signedIn + `
func (h *Handler) signIn(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) accounts(w http.ResponseWriter, r *http.Request, who staff.Member) {
	httpjson.Write(w, r, http.StatusOK, who.Name)
}
`))
	must(err)
	write(filepath.Join(api, "httpapi.go"), string(src))
	write(filepath.Join(api, "httpapi_test.go"), `package httpapi

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/acme/shop/internal/modules/staff/internal/app"
	"github.com/acme/shop/internal/platform/auth/authtest"
)

func TestWhoIsServed(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	New(app.NewService(app.Ports{}), slog.New(slog.DiscardHandler)).Register(mux)
	h := iss.Handler(t, mux)
	for _, c := range []struct {
		method, path, session, bearer string
		status                        int
	}{
		{"GET", "/staff/v1/accounts", "", "", 401},
		{"GET", "/staff/v1/accounts", "someone's", "", 401},
		{"GET", "/staff/v1/accounts", "", iss.Token(t, "ada"), 401},
		{"GET", "/staff/v1/accounts", "ada's", "", 200},
		{"POST", "/staff/v1/sign-in", "someone's", "", 204},
	} {
		r := httptest.NewRequestWithContext(t.Context(), c.method, c.path, nil)
		if c.session != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.session})
		}
		if c.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+c.bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%+v: %d %s", c, w.Code, w.Body)
		}
	}
}
`)
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/modules/staff/...", "./internal/archtest", "./internal/root")
	checkRules(t, p.root)
}

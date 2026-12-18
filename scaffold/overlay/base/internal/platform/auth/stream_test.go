package auth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/sse"
)

// TestStreamForACookieNeedsItsExpiry: a token from the cookie is one as a
// header's is, so a stream for it needs its expiry.
func TestStreamForACookieNeedsItsExpiry(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.Cookie = "session"
	a, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var got error
	mux := http.NewServeMux()
	mux.Handle("GET /stream", auth.Public(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = sse.Serve(w, r, time.Time{}, func(context.Context, *sse.Stream) error { return nil })
	})))
	for _, c := range []struct {
		token string
		want  error
	}{{iss.Token(t, "ada"), sse.ErrNoExpiry}, {"", nil}} {
		r := httptest.NewRequest(http.MethodGet, "/stream", nil)
		if c.token != "" {
			r.AddCookie(&http.Cookie{Name: "session", Value: c.token})
		}
		a.Handler(mux).ServeHTTP(httptest.NewRecorder(), r)
		if !errors.Is(got, c.want) {
			t.Errorf("with a token %t: Serve = %v, want %v", c.token != "", got, c.want)
		}
	}
}

// TestStreamEndsWithItsToken: a stream for a caller, given the caller's
// expiry as a handler does, ends when the token expires, telling the client
// to come back (with a fresh token).
func TestStreamEndsWithItsToken(t *testing.T) {
	iss := authtest.New(t)
	mux := http.NewServeMux()
	mux.Handle("GET /stream", auth.Required(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := auth.RequireCaller(w, r)
		if !ok {
			return
		}
		err := sse.Serve(w, r, c.Expires, func(ctx context.Context, s *sse.Stream) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if err != nil {
			t.Error(err)
		}
	})))
	srv := httptest.NewServer(iss.Handler(t, mux))
	t.Cleanup(srv.Close)
	// exp is in whole seconds: the token expires within 2s.
	tok := iss.Sign(t, map[string]any{"iss": authtest.TokenIssuer, "aud": authtest.TokenAudience, "sub": "ada",
		"exp": time.Now().Add(2 * time.Second)})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("the stream did not end with its token: %v", err)
	}
	if !strings.HasSuffix(string(body), "retry: 1000\n\n") {
		t.Errorf("body %q, want a retry hint", body)
	}
}

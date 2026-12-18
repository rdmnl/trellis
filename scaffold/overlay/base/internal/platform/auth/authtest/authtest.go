// Package authtest lets tests make callers without an issuer: an Issuer
// mints tokens with a key of its own, which the Authenticator it configures
// accepts, and WithCaller puts a caller in a context directly, for an app's
// tests.
//
// A module's HTTP tests serve its routes the way the service does:
//
//	iss := authtest.New(t)
//	mux := http.NewServeMux()
//	httpapi.New(svc, logger).Register(mux)
//	srv := httptest.NewServer(iss.Handler(t, mux))
//	req.Header.Set("Authorization", "Bearer "+iss.Token(t, "user-1", orders.ScopeRead))
package authtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jws"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
)

// The issuer and audience of every test token.
const (
	TokenIssuer   = "https://authtest.invalid"
	TokenAudience = "authtest"
	// KeyID is the kid of the tokens an Issuer signs.
	KeyID = "authtest"
)

// An Issuer signs test tokens with an ES256 key of its own.
type Issuer struct {
	// TokenType, when set, is the typ of the tokens i signs, and the one
	// Config requires (at+jwt).
	TokenType string

	key jwk.Key
	pem string // the public key, PEM-encoded
}

// New returns an Issuer with a new key.
func New(t testing.TB) *Issuer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.Import[jwk.Key](priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, KeyID); err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &Issuer{key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))}
}

// Config is the configuration of an Authenticator that accepts i's tokens:
// its public key, TokenIssuer, TokenAudience and ES256.
func (i *Issuer) Config() auth.Config {
	cfg := auth.Config{PublicKey: i.pem, Issuer: TokenIssuer, Audience: TokenAudience,
		Algorithms: []string{"ES256"}, ScopeClaim: "scope", TokenType: i.TokenType}
	configureTenancy(&cfg)
	return cfg
}

// Handler serves mux's routes as the service does, with an Authenticator
// that accepts i's tokens.
func (i *Issuer) Handler(t testing.TB, mux *http.ServeMux) http.Handler {
	t.Helper()
	a, err := auth.New(i.Config(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return a.Handler(mux)
}

// Token returns a token for subject granting scopes, valid for an hour.
func (i *Issuer) Token(t testing.TB, subject string, scopes ...caller.Scope) string {
	t.Helper()
	return i.Sign(t, claims(subject, scopes))
}

// Claims are what a token TokenFor mints says, as the caller has it: the
// standard claims beside the subject and scopes. A zero field is left out.
type Claims struct {
	Subject string
	Scopes  []caller.Scope
	// Expires is when the token expires: an hour from now when zero; one
	// in the past makes an expired token.
	Expires time.Time
	// ClientID is client_id: the application acting.
	ClientID string
	// Actor is act.sub: who acts for Subject in a delegated token.
	Actor string
	// SessionID is sid: the session the token belongs to.
	SessionID string
	// AuthTime is auth_time: when the person signed in.
	AuthTime time.Time
	// AuthMethods is amr: how the person signed in (pwd, otp).
	AuthMethods []string
	// ACR is acr: the strength of the sign-in.
	ACR string
}

// TokenFor returns a token saying c, which i signs: a delegated token
// (Actor), a session's (SessionID, AuthMethods, AuthTime), an expired one.
//
//	tok := iss.TokenFor(t, authtest.Claims{Subject: "ada", Actor: "apikey:k1", Scopes: []caller.Scope{orders.ScopeRead}})
func (i *Issuer) TokenFor(t testing.TB, c Claims) string {
	t.Helper()
	return i.Sign(t, c.claims())
}

func (c Claims) claims() map[string]any {
	m := claims(c.Subject, c.Scopes)
	if !c.Expires.IsZero() {
		m["exp"] = c.Expires
		if iat := m["iat"].(time.Time); !c.Expires.After(iat) {
			m["iat"] = c.Expires.Add(-time.Hour) // issued before it expired
		}
	}
	set := func(name string, v any, present bool) {
		if present {
			m[name] = v
		}
	}
	set("client_id", c.ClientID, c.ClientID != "")
	set("act", map[string]any{"sub": c.Actor}, c.Actor != "")
	set("sid", c.SessionID, c.SessionID != "")
	set("auth_time", c.AuthTime.Unix(), !c.AuthTime.IsZero())
	set("amr", c.AuthMethods, len(c.AuthMethods) > 0)
	set("acr", c.ACR, c.ACR != "")
	return m
}

// claims are the claims of a token for subject granting scopes, valid for
// an hour.
func claims(subject string, scopes []caller.Scope) map[string]any {
	names := make([]string, len(scopes))
	for n, s := range scopes {
		names[n] = string(s)
	}
	now := time.Now()
	return map[string]any{
		"iss": TokenIssuer, "aud": []string{TokenAudience}, "sub": subject,
		"iat": now, "exp": now.Add(time.Hour), "scope": strings.Join(names, " "),
	}
}

// Sign returns a token holding exactly claims, signed with i's key: for
// tests of tokens Token does not make (expired, another audience). Time
// claims (exp, nbf, iat) are time.Time values.
func (i *Issuer) Sign(t testing.TB, claims map[string]any) string {
	t.Helper()
	tok := jwt.New()
	for k, v := range claims {
		if err := tok.Set(k, v); err != nil {
			t.Fatalf("claim %s: %v", k, err)
		}
	}
	hdr := jws.NewHeaders()
	if i.TokenType != "" {
		if err := hdr.Set(jws.TypeKey, i.TokenType); err != nil {
			t.Fatal(err)
		}
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.ES256(), i.key, jws.WithProtectedHeaders(hdr)))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

// WithCaller returns ctx carrying c, as the auth middleware leaves it: for
// tests of an app that reads its caller.
func WithCaller(ctx context.Context, c caller.Caller) context.Context {
	return caller.With(ctx, c)
}

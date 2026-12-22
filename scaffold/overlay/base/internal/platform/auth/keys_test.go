package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jwt"
)

// signer is an issuer's key, named kid.
type signer struct{ key jwk.Key }

func newSigner(t *testing.T, kid string) signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := jwk.Import[jwk.Key](priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := key.Set(jwk.KeyIDKey, kid); err != nil {
		t.Fatal(err)
	}
	return signer{key}
}

func (s signer) public(t *testing.T) jwk.Key {
	t.Helper()
	pub, err := jwk.PublicKeyOf(s.key)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func (s signer) token(t *testing.T) string {
	t.Helper()
	tok, err := jwt.NewBuilder().Issuer("https://issuer.test").Audience([]string{"svc"}).Subject("ada").
		Expiration(time.Now().Add(time.Hour)).Build()
	if err != nil {
		t.Fatal(err)
	}
	signed, err := jwt.Sign(tok, jwt.WithKey(jwa.ES256(), s.key))
	if err != nil {
		t.Fatal(err)
	}
	return string(signed)
}

// issuer serves a JWK set, which a test changes, and counts the fetches.
type issuer struct {
	mu      sync.Mutex
	keys    []jwk.Key
	failing bool
	fetches atomic.Int32
}

func (is *issuer) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	is.fetches.Add(1)
	is.mu.Lock()
	defer is.mu.Unlock()
	if is.failing {
		http.Error(w, "down", http.StatusInternalServerError)
		return
	}
	set := jwk.NewSet()
	for _, k := range is.keys {
		if err := set.AddKey(k); err != nil {
			panic(err)
		}
	}
	if err := json.NewEncoder(w).Encode(set); err != nil {
		panic(err)
	}
}

func (is *issuer) set(failing bool, keys ...jwk.Key) {
	is.mu.Lock()
	defer is.mu.Unlock()
	is.failing, is.keys = failing, keys
}

// eventually waits up to 5s for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestFetchKeepsOnlyKeysForVerifying: a key the issuer marks for
// encryption, by use or by key_ops, never verifies a token.
func TestFetchKeepsOnlyKeysForVerifying(t *testing.T) {
	sig, enc, ops := newSigner(t, "sig"), newSigner(t, "enc"), newSigner(t, "ops")
	encPub, opsPub := enc.public(t), ops.public(t)
	if err := encPub.Set(jwk.KeyUsageKey, "enc"); err != nil {
		t.Fatal(err)
	}
	if err := opsPub.Set(jwk.KeyOpsKey, jwk.KeyOperationList{jwk.KeyOpEncrypt, jwk.KeyOpWrapKey}); err != nil {
		t.Fatal(err)
	}
	is := &issuer{}
	is.set(false, sig.public(t), encPub, opsPub)
	srv := httptest.NewServer(is)
	t.Cleanup(srv.Close)
	a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc",
		Algorithms: []string{"ES256"}, ScopeClaim: "scope"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.keys.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Verify(t.Context(), sig.token(t)); err != nil {
		t.Errorf("a token of the signing key: %v", err)
	}
	for _, s := range []signer{enc, ops} {
		kid, _ := s.key.KeyID()
		if _, err := a.Verify(t.Context(), s.token(t)); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("a token of the key %s, marked for encryption: %v, want ErrInvalidToken", kid, err)
		}
	}
}

// TestFetchLeavesOutKeysItCannotUse: a key of a kind the service does not
// know, or a broken one, does not keep it from the issuer's others; with no
// other, the error says what was wrong with it.
func TestFetchLeavesOutKeysItCannotUse(t *testing.T) {
	good := newSigner(t, "good")
	pub, err := json.Marshal(good.public(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string]string{
		"Ed448":             `{"kty":"OKP","crv":"Ed448","kid":"n","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU"}`,
		"secp256k1":         `{"kty":"EC","crv":"secp256k1","kid":"n","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU","y":"x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0"}`,
		"no y":              `{"kty":"EC","crv":"P-256","kid":"n","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU"}`,
		"not on the curve":  `{"kty":"EC","crv":"P-256","kid":"n","x":"AAAA","y":"AAAA"}`,
		"an unknown family": `{"kty":"AKP","alg":"ML-DSA-44","kid":"n","pub":"AAAA"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var body atomic.Value
			body.Store(`{"keys":[` + other + `,` + string(pub) + `]}`)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, body.Load())
			}))
			t.Cleanup(srv.Close)
			a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc",
				Algorithms: []string{"ES256"}, ScopeClaim: "scope"}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if err := a.keys.fetch(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := a.Verify(t.Context(), good.token(t)); err != nil {
				t.Errorf("a token of the key the service can use: %v", err)
			}
			body.Store(`{"keys":[` + other + `]}`)
			if err := a.keys.fetch(t.Context()); err == nil || !strings.Contains(err.Error(), "no RSA, EC or OKP public key") {
				t.Errorf("a set with no key the service can use: %v", err)
			}
		})
	}
}

// TestFetchRefusesARedirectToHTTP: an https key set that redirects to plain
// http on a network host is not followed.
func TestFetchRefusesARedirectToHTTP(t *testing.T) {
	srv := httptest.NewTLSServer(http.RedirectHandler("http://issuer.example/jwks", http.StatusFound))
	t.Cleanup(srv.Close)
	k := newJWKSKeys(srv.URL, slog.New(slog.DiscardHandler))
	k.client.Transport = srv.Client().Transport // trusts the test server's certificate
	err := k.fetch(t.Context())
	if err == nil || !strings.Contains(err.Error(), "not https") {
		t.Errorf("fetch = %v, want a refused redirect", err)
	}
}

func TestJWKS(t *testing.T) {
	k1, k2 := newSigner(t, "k1"), newSigner(t, "k2")
	is := &issuer{}
	is.set(true) // down at first: the keys load once it is up
	srv := httptest.NewServer(is)
	t.Cleanup(srv.Close)

	a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc",
		Algorithms: []string{"ES256"}, ScopeClaim: "scope"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	a.keys.every, a.keys.after, a.keys.retry = time.Hour, 300*time.Millisecond, 5*time.Millisecond
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { done <- a.Run(ctx) }()

	if _, err := a.Verify(t.Context(), k1.token(t)); !errors.Is(err, ErrNoKeys) {
		t.Fatalf("before the keys load: %v, want ErrNoKeys", err)
	}
	eventually(t, "a retry after a failed fetch", func() bool { return is.fetches.Load() >= 2 })
	is.set(false, k1.public(t))
	eventually(t, "the keys", func() bool { return a.keys.current() != nil })
	if _, err := a.Verify(t.Context(), k1.token(t)); err != nil {
		t.Fatalf("a token of the issuer's key: %v", err)
	}

	// The issuer rotates to k2. A token naming k2 has the keys fetched again,
	// at most once per a.keys.after however many such tokens come.
	is.set(false, k2.public(t))
	before := is.fetches.Load()
	for range 20 {
		if _, err := a.Verify(t.Context(), k2.token(t)); err == nil {
			break
		}
	}
	eventually(t, "the rotated key", func() bool { _, err := a.Verify(t.Context(), k2.token(t)); return err == nil })
	if n := is.fetches.Load() - before; n != 1 {
		t.Errorf("%d fetches for an unknown key, want 1", n)
	}

	// A token naming a key the issuer does not have either fetches no more
	// often than a.keys.after.
	before = is.fetches.Load()
	stranger := newSigner(t, "stranger")
	start := time.Now()
	for time.Since(start) < 2*a.keys.after {
		if _, err := a.Verify(t.Context(), stranger.token(t)); err == nil {
			t.Fatal("a token of a key the issuer does not have passed")
		}
		time.Sleep(time.Millisecond)
	}
	if n := is.fetches.Load() - before; n > 3 {
		t.Errorf("%d fetches in %s for a made-up key ID, want at most 3", n, 2*a.keys.after)
	}

	// A failing issuer leaves the keys the service has.
	is.set(true)
	before = is.fetches.Load()
	eventually(t, "a failed fetch", func() bool {
		if _, err := a.Verify(t.Context(), stranger.token(t)); err == nil {
			t.Fatal("a token of a key the issuer does not have passed")
		}
		return is.fetches.Load() > before
	})
	if _, err := a.Verify(t.Context(), k2.token(t)); err != nil {
		t.Errorf("after a failed fetch: %v", err)
	}

	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// TestReadyOnceKeysAreLoaded: an Authenticator with a JWKS URL is not ready
// until its first fetch succeeds.
func TestReadyOnceKeysAreLoaded(t *testing.T) {
	sig := newSigner(t, "sig")
	is := &issuer{}
	is.set(false, sig.public(t))
	srv := httptest.NewServer(is)
	t.Cleanup(srv.Close)
	a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc",
		Algorithms: []string{"ES256"}, ScopeClaim: "scope"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Ready(t.Context()); !errors.Is(err, ErrNoKeys) {
		t.Errorf("ready before the first fetch: %v, want ErrNoKeys", err)
	}
	if err := a.keys.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := a.Ready(t.Context()); err != nil {
		t.Errorf("ready once the keys are loaded: %v", err)
	}
}

// TestKeysTooOldAreNotTrusted: keys fetched longer than a day ago, with
// every fetch since failing, verify no token, and the service says it is
// not ready, until a fetch succeeds again: a key the issuer revoked while
// it could not be reached is not trusted for ever.
func TestKeysTooOldAreNotTrusted(t *testing.T) {
	sig := newSigner(t, "sig")
	is := &issuer{}
	is.set(false, sig.public(t))
	srv := httptest.NewServer(is)
	t.Cleanup(srv.Close)
	a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc",
		Algorithms: []string{"ES256"}, ScopeClaim: "scope"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.keys.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	a.keys.mu.Lock()
	a.keys.loaded = time.Now().Add(-keysLast - time.Minute)
	a.keys.mu.Unlock()
	if err := a.Ready(t.Context()); !errors.Is(err, ErrNoKeys) {
		t.Errorf("ready with keys older than %s: %v, want ErrNoKeys", keysLast, err)
	}
	if _, err := a.Verify(t.Context(), sig.token(t)); !errors.Is(err, ErrNoKeys) {
		t.Errorf("a token verified with keys older than %s: %v, want ErrNoKeys", keysLast, err)
	}
	if err := a.keys.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Verify(t.Context(), sig.token(t)); err != nil {
		t.Errorf("a token once the keys are fetched again: %v", err)
	}
}

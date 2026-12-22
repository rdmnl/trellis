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

// TestABrokenKey: a key in use that the issuer serves broken keeps
// verifying, for as long as fetched keys last, and is logged once; one the
// issuer took back does not. A static set with a broken key is refused.
func TestABrokenKey(t *testing.T) {
	active, next := newSigner(t, "active"), newSigner(t, "next")
	text := func(s signer) string {
		b, err := json.Marshal(s.public(t))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const broken = `{"kty":"EC","crv":"P-256","kid":"active","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU"}`
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body.Load()) }))
	t.Cleanup(srv.Close)
	var log strings.Builder
	cfg := Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc", Algorithms: []string{"ES256"}, ScopeClaim: "scope"}
	a, err := New(cfg, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(keys ...string) {
		t.Helper()
		body.Store(`{"keys":[` + strings.Join(keys, ",") + `]}`)
		if err := a.keys.fetch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	verifies := func(when string, s signer, want bool) {
		t.Helper()
		if _, err := a.Verify(t.Context(), s.token(t)); (err == nil) != want {
			t.Errorf("%s: %v, want a token that verifies: %t", when, err, want)
		}
	}
	fetch(text(active))
	const other = `{"kty":"EC","crv":"P-256","kid":"other","x":"f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU"}`
	fetch(broken, other, text(next))
	fetch(other, broken, text(next))
	verifies("the key in use came broken", active, true)
	verifies("the key beside it", next, true)
	if n := strings.Count(log.String(), "keys the service cannot use"); n != 1 || !strings.Contains(log.String(), "active") {
		t.Errorf("the broken keys are logged %d times, want once, by their IDs:\n%s", n, log.String())
	}
	// The issuer is out of reach since: the others last, the broken one ends.
	a.keys.mu.Lock()
	a.keys.kept[0].until = time.Now()
	a.keys.mu.Unlock()
	verifies("it came whole longer ago than keys last, with no fetch since", active, false)
	verifies("the key beside it, then", next, true)
	fetch(text(active), text(next))
	before := time.Now()
	fetch(broken, text(next))
	if until := a.keys.kept[0].until; until.After(before.Add(a.keys.last)) {
		t.Errorf("a broken key lasts until %v, over %v from when it came whole", until, a.keys.last)
	}
	verifies("it came broken again", active, true)
	a.keys.usable["active"] = time.Now().Add(-a.keys.last - time.Second)
	fetch(broken, text(next))
	verifies("it has been broken for longer than keys last", active, false)
	fetch(text(active), text(next))
	fetch(text(next))
	verifies("the issuer took the key back", active, false)

	cfg.JWKSURL, cfg.PublicKey = "", `{"keys":[`+broken+`,`+text(next)+`]}`
	if _, err := New(cfg, slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "active") {
		t.Errorf("a static set with a broken key: %v, want an error naming it", err)
	}
}

// TestBrokenKeysEndApart: of two keys broken at different times, each lasts
// from when it last came whole itself, fetches or not.
func TestBrokenKeysEndApart(t *testing.T) {
	first, second, whole := newSigner(t, "first"), newSigner(t, "second"), newSigner(t, "whole")
	text := func(s signer) string {
		b, err := json.Marshal(s.public(t))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	broken := func(kid string) string { return `{"kty":"EC","crv":"P-256","kid":"` + kid + `","x":"AAAA"}` }
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body.Load()) }))
	t.Cleanup(srv.Close)
	a, err := New(Config{JWKSURL: srv.URL, Issuer: "https://issuer.test", Audience: "svc", Algorithms: []string{"ES256"}, ScopeClaim: "scope"},
		slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(keys ...string) {
		t.Helper()
		body.Store(`{"keys":[` + strings.Join(keys, ",") + `]}`)
		if err := a.keys.fetch(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(when string, want ...bool) {
		t.Helper()
		for i, s := range []signer{first, second, whole} {
			if _, err := a.Verify(t.Context(), s.token(t)); (err == nil) != want[i] {
				t.Errorf("%s: key %d: %v, want a token that verifies: %t", when, i, err, want[i])
			}
		}
	}
	fetch(text(first), text(second), text(whole))
	a.keys.usable["first"] = time.Now().Add(-a.keys.last + time.Hour) // it broke long before
	fetch(broken("second"), broken("first"), text(whole))
	verify("both came broken", true, true, true)
	a.keys.kept[0].until = time.Now()
	verify("the first ended, with no fetch", false, true, true)
	a.keys.usable["first"] = time.Now().Add(-a.keys.last)
	fetch(broken("second"), broken("first"), text(whole))
	verify("the first ended, with a fetch", false, true, true)
	a.keys.kept[0].until = time.Now()
	verify("both ended", false, false, true)
}

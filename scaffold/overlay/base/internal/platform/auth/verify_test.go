package auth_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jws"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth/authtest"
)

func newAuthenticator(t *testing.T, cfg auth.Config) *auth.Authenticator {
	t.Helper()
	a, err := auth.New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func b64(v any) string {
	var b []byte
	switch v := v.(type) {
	case []byte:
		b = v
	default:
		var err error
		if b, err = json.Marshal(v); err != nil {
			panic(err)
		}
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// forge builds a compact JWS from header and claims, signed by sign over
// the signing input.
func forge(header, claims map[string]any, sign func(input []byte) []byte) string {
	input := b64(header) + "." + b64(claims)
	return input + "." + b64(sign([]byte(input)))
}

func validClaims() map[string]any {
	now := time.Now()
	return map[string]any{"iss": authtest.TokenIssuer, "aud": []string{authtest.TokenAudience}, "sub": "user-1",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "scope": "orders:read orders:write"}
}

func TestVerifyAcceptsAGoodToken(t *testing.T) {
	iss := authtest.New(t)
	a := newAuthenticator(t, iss.Config())
	c, err := a.Verify(t.Context(), iss.Token(t, "user-1", "orders:read", "orders:write"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "user-1" || !slices.Equal(c.Scopes, []caller.Scope{"orders:read", "orders:write"}) {
		t.Errorf("caller %+v", c)
	}
	if d := time.Until(c.Expires); d < 59*time.Minute || d > time.Hour {
		t.Errorf("caller expires in %s, want the token's hour", d)
	}

	// scp-style: the scopes as an array, in a claim the configuration names.
	cfg := iss.Config()
	cfg.ScopeClaim = "scp"
	claims := map[string]any{"iss": authtest.TokenIssuer, "aud": authtest.TokenAudience, "sub": "user-2",
		"exp": time.Now().Add(time.Hour), "scp": []string{"orders:read"}}
	c, err = newAuthenticator(t, cfg).Verify(t.Context(), iss.Sign(t, claims))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Scopes, []caller.Scope{"orders:read"}) {
		t.Errorf("scopes from an array: %v", c.Scopes)
	}
}

// TestVerifyStandardClaims: the optional claims of RFC 9068, RFC 8693 and
// OpenID Connect reach the caller; client_id wins over azp; one of another
// type than its standard says makes the token invalid.
func TestVerifyStandardClaims(t *testing.T) {
	iss := authtest.New(t)
	a := newAuthenticator(t, iss.Config())
	signedIn := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	with := func(change func(map[string]any)) string {
		c := validClaims()
		change(c)
		return iss.Sign(t, c)
	}
	c, err := a.Verify(t.Context(), with(func(c map[string]any) {
		c["client_id"], c["azp"] = "mobile-app", "other"
		c["act"] = map[string]any{"sub": "support-agent-7", "act": map[string]any{"sub": "earlier"}}
		c["sid"], c["acr"] = "session-42", "urn:mace:incommon:iap:silver"
		c["amr"] = []string{"pwd", "otp"}
		c["auth_time"] = signedIn.Unix()
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.ClientID != "mobile-app" || c.Actor != "support-agent-7" || !c.Delegated() || c.SessionID != "session-42" ||
		c.ACR != "urn:mace:incommon:iap:silver" || !slices.Equal(c.AuthMethods, []string{"pwd", "otp"}) || !c.AuthTime.Equal(signedIn) {
		t.Errorf("caller %+v", c)
	}
	c, err = a.Verify(t.Context(), with(func(c map[string]any) { c["azp"] = "web" }))
	if err != nil || c.ClientID != "web" || c.Delegated() || !c.AuthTime.IsZero() || c.AuthMethods != nil {
		t.Errorf("azp alone: %+v, %v", c, err)
	}
	for name, change := range map[string]func(map[string]any){
		"client_id a number":   func(c map[string]any) { c["client_id"] = 7 },
		"act a string":         func(c map[string]any) { c["act"] = "agent" },
		"act without a sub":    func(c map[string]any) { c["act"] = map[string]any{"client_id": "x"} },
		"amr a string":         func(c map[string]any) { c["amr"] = "pwd" },
		"amr holding a number": func(c map[string]any) { c["amr"] = []any{"pwd", 1} },
		"auth_time a string":   func(c map[string]any) { c["auth_time"] = "yesterday" },
		"sid an object":        func(c map[string]any) { c["sid"] = map[string]any{} },
	} {
		if _, err := a.Verify(t.Context(), with(change)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: %v, want ErrInvalidToken", name, err)
		}
	}
}

// TestVerifyTokenType: with a token type configured, a token's header must
// have it, so an ID token is not accepted as an access token.
func TestVerifyTokenType(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	cfg.TokenType = "at+jwt"
	a := newAuthenticator(t, cfg)
	if _, err := a.Verify(t.Context(), iss.Token(t, "ada")); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("a token typed JWT: %v, want ErrInvalidToken", err)
	}
	for _, typ := range []string{"at+jwt", "application/AT+JWT"} {
		iss.TokenType = typ
		if _, err := a.Verify(t.Context(), iss.Token(t, "ada")); err != nil {
			t.Errorf("a token typed %s: %v", typ, err)
		}
	}
	iss.TokenType = ""
	cfg.TokenType = ""
	if _, err := newAuthenticator(t, cfg).Verify(t.Context(), iss.Token(t, "ada")); err != nil {
		t.Errorf("without a token type, any typ passes: %v", err)
	}
}

// TestVerifyRefusesAmbiguousClaims: a payload a reader could take two ways,
// a claim written twice or text that is not UTF-8, is refused, though its
// signature is good: one parser must not see "sub":"eve" where another saw
// "sub":"ada".
func TestVerifyRefusesAmbiguousClaims(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cfg := authtest.New(t).Config()
	cfg.PublicKey = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	a := newAuthenticator(t, cfg)
	now := time.Now().Unix()
	claims := fmt.Sprintf(`"iss":%q,"aud":%q,"iat":%d,"exp":%d`, authtest.TokenIssuer, authtest.TokenAudience, now, now+3600)
	sign := func(payload string) string {
		signed, err := jws.Sign([]byte(payload), jws.WithKey(jwa.ES256(), key))
		if err != nil {
			t.Fatal(err)
		}
		return string(signed)
	}
	if _, err := a.Verify(t.Context(), sign("{"+claims+`,"sub":"ada"}`)); err != nil {
		t.Fatalf("each claim once: %v", err)
	}
	for name, payload := range map[string]string{
		"a claim twice":          "{" + claims + `,"sub":"ada","sub":"eve"}`,
		"text that is not UTF-8": "{" + claims + `,"sub":"ad` + "\xff" + `a"}`,
	} {
		if c, err := a.Verify(t.Context(), sign(payload)); !errors.Is(err, auth.ErrInvalidToken) {
			t.Errorf("%s: Verify = %+v, %v; want ErrInvalidToken", name, c, err)
		}
	}
}

// TestVerifyRefusesAttacks: each token is one a forger, or a careless
// issuer, could send; each is refused as invalid.
func TestVerifyRefusesAttacks(t *testing.T) {
	iss := authtest.New(t)
	cfg := iss.Config()
	a := newAuthenticator(t, cfg)
	now := time.Now()
	with := func(change func(map[string]any)) map[string]any {
		c := validClaims()
		change(c)
		return c
	}
	good := iss.Token(t, "user-1", "orders:read")
	parts := strings.Split(good, ".")

	attacker, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	attackerKey, err := jwk.Import[jwk.Key](attacker)
	if err != nil {
		t.Fatal(err)
	}
	attackerPub, err := jwk.PublicKeyOf(attackerKey)
	if err != nil {
		t.Fatal(err)
	}
	// A token signed by the attacker, carrying the attacker's public key in
	// its header for the verifier to use.
	embedded := func() string {
		hdr := jws.NewHeaders()
		if err := hdr.Set(jws.JWKKey, attackerPub); err != nil {
			t.Fatal(err)
		}
		if err := hdr.Set(jws.KeyIDKey, authtest.KeyID); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(validClaims())
		if err != nil {
			t.Fatal(err)
		}
		signed, err := jws.Sign(payload, jws.WithKey(jwa.ES256(), attackerKey, jws.WithProtectedHeaders(hdr)))
		if err != nil {
			t.Fatal(err)
		}
		return string(signed)
	}()

	hmacWith := func(secret []byte) func([]byte) []byte {
		return func(input []byte) []byte {
			m := hmac.New(sha256.New, secret)
			m.Write(input)
			return m.Sum(nil)
		}
	}
	cases := map[string]string{
		"alg none, no signature": b64(map[string]any{"alg": "none"}) + "." + b64(validClaims()) + ".",
		"alg none, a signature":  forge(map[string]any{"alg": "none", "kid": authtest.KeyID}, validClaims(), func([]byte) []byte { return []byte("x") }),
		"HMAC signed with the public key": forge(map[string]any{"alg": "HS256", "kid": authtest.KeyID}, validClaims(),
			hmacWith([]byte(cfg.PublicKey))),
		"a wrong issuer":          iss.Sign(t, with(func(c map[string]any) { c["iss"] = "https://evil.example" })),
		"a wrong audience":        iss.Sign(t, with(func(c map[string]any) { c["aud"] = []string{"another-service"} })),
		"no audience":             iss.Sign(t, with(func(c map[string]any) { delete(c, "aud") })),
		"no issuer":               iss.Sign(t, with(func(c map[string]any) { delete(c, "iss") })),
		"expired":                 iss.Sign(t, with(func(c map[string]any) { c["exp"] = now.Add(-time.Minute) })),
		"no expiry":               iss.Sign(t, with(func(c map[string]any) { delete(c, "exp") })),
		"not yet valid":           iss.Sign(t, with(func(c map[string]any) { c["nbf"] = now.Add(time.Minute) })),
		"issued in the future":    iss.Sign(t, with(func(c map[string]any) { c["iat"] = now.Add(time.Minute) })),
		"no subject":              iss.Sign(t, with(func(c map[string]any) { delete(c, "sub") })),
		"scopes of another type":  iss.Sign(t, with(func(c map[string]any) { c["scope"] = 42 })),
		"a tampered payload":      parts[0] + "." + b64(with(func(c map[string]any) { c["scope"] = "orders:admin" })) + "." + parts[2],
		"a tampered header":       b64(map[string]any{"alg": "ES384", "kid": authtest.KeyID}) + "." + parts[1] + "." + parts[2],
		"a key the header embeds": embedded,
		"signed by another key": forge(map[string]any{"alg": "ES256", "kid": authtest.KeyID}, validClaims(), func(input []byte) []byte {
			h := sha256.Sum256(input)
			sig, err := ecdsa.SignASN1(rand.Reader, attacker, h[:])
			if err != nil {
				t.Fatal(err)
			}
			return sig
		}),
		"JSON serialization": `{"payload":"` + parts[1] + `","signatures":[{"protected":"` + parts[0] + `","signature":"` + parts[2] + `"}]}`,
		"two dots, no parts": "..",
		"a truncated token":  parts[0] + "." + parts[1],
		"empty":              "",
		"too long":           good + strings.Repeat("A", 9000),
	}
	for name, tok := range cases {
		t.Run(name, func(t *testing.T) {
			if c, err := a.Verify(t.Context(), tok); !errors.Is(err, auth.ErrInvalidToken) {
				t.Errorf("Verify = %+v, %v; want ErrInvalidToken", c, err)
			}
		})
	}

	// An algorithm the configuration does not allow is refused, though the
	// key and signature are good.
	cfg.Algorithms = []string{"RS256"}
	if _, err := newAuthenticator(t, cfg).Verify(t.Context(), good); !errors.Is(err, auth.ErrInvalidToken) {
		t.Errorf("an ES256 token passed with only RS256 allowed: %v", err)
	}
}

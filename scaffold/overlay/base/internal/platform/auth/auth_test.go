package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/lestrrat-go/jwx/v4/jwk"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

func TestReadConfig(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	privKey, err := jwk.Import[jwk.Key](priv)
	if err != nil {
		t.Fatal(err)
	}
	jwkJSON, err := json.Marshal(privKey) // a private key: only its public half is kept
	if err != nil {
		t.Fatal(err)
	}
	secret, err := jwk.Import[jwk.Key]([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	secretJSON, err := json.Marshal(secret)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := jwk.PublicKeyOf(privKey)
	if err != nil {
		t.Fatal(err)
	}
	// The same public key, marked for encryption only: by use, by key_ops.
	marked := func(name string, v any) string {
		k, err := pub.Clone()
		if err != nil {
			t.Fatal(err)
		}
		if err := k.Set(name, v); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(k)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	encUse, encOps := marked(jwk.KeyUsageKey, "enc"), marked(jwk.KeyOpsKey, jwk.KeyOperationList{jwk.KeyOpEncrypt})
	sigOps := marked(jwk.KeyOpsKey, jwk.KeyOperationList{jwk.KeyOpVerify})
	base := map[string]string{"AUTH_ISSUER": "https://issuer.test", "AUTH_AUDIENCE": "svc", "AUTH_ALGORITHMS": "ES256, RS256"}
	read := func(vars map[string]string) (Config, error) {
		all := map[string]string{}
		for k, v := range base {
			all[k] = v
		}
		for k, v := range vars {
			all[k] = v
		}
		r := env.NewReader(func(k string) string { return all[k] })
		cfg := ReadConfig(r)
		return cfg, r.Err()
	}

	for name, vars := range map[string]map[string]string{
		"a JWKS URL":              {"AUTH_JWKS_URL": "https://issuer.test/.well-known/jwks.json"},
		"a PEM key":               {"AUTH_PUBLIC_KEY": pemKey},
		"a JWK":                   {"AUTH_PUBLIC_KEY": string(jwkJSON)},
		"a JWK set":               {"AUTH_PUBLIC_KEY": `{"keys":[` + string(jwkJSON) + `]}`},
		"a cookie":                {"AUTH_JWKS_URL": "https://identity:8443/jwks", "AUTH_COOKIE": "session"},
		"http on localhost":       {"AUTH_JWKS_URL": "http://localhost:8080/jwks"},
		"http on 127.0.0.1":       {"AUTH_JWKS_URL": "http://127.0.0.1:8080/jwks"},
		"http on ::1":             {"AUTH_JWKS_URL": "http://[::1]:8080/jwks"},
		"a token type":            {"AUTH_JWKS_URL": "https://issuer.test/jwks", "AUTH_TOKEN_TYPE": "at+jwt"},
		"a key for verifying":     {"AUTH_PUBLIC_KEY": sigOps},
		"a set with an enc key":   {"AUTH_PUBLIC_KEY": `{"keys":[` + encUse + `,` + string(jwkJSON) + `]}`},
		"an scp claim":            {"AUTH_JWKS_URL": "https://issuer.test/jwks", "AUTH_SCOPE_CLAIM": "scp"},
		"EdDSA and PS*":           {"AUTH_JWKS_URL": "https://issuer.test/jwks", "AUTH_ALGORITHMS": "EdDSA,Ed25519,PS256,PS512"},
		"a resource":              {"AUTH_JWKS_URL": "https://issuer.test/jwks", "AUTH_RESOURCE": "https://api.example.com/mcp"},
		"a resource on localhost": {"AUTH_JWKS_URL": "https://issuer.test/jwks", "AUTH_RESOURCE": "http://localhost:8080"},
	} {
		cfg, err := read(vars)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, err := New(cfg, nil); err != nil {
			t.Errorf("%s: New: %v", name, err)
		}
	}
	if cfg, err := read(map[string]string{"AUTH_PUBLIC_KEY": pemKey}); err != nil || cfg.ScopeClaim != "scope" {
		t.Errorf("default scope claim %q, %v; want scope", cfg.ScopeClaim, err)
	}

	for name, c := range map[string]struct {
		vars map[string]string
		want []string
	}{
		"no key":                  {map[string]string{}, []string{"AUTH_JWKS_URL or AUTH_PUBLIC_KEY: set one"}},
		"two keys":                {map[string]string{"AUTH_JWKS_URL": "https://x.test/jwks", "AUTH_PUBLIC_KEY": pemKey}, []string{"set only one"}},
		"a URL of another scheme": {map[string]string{"AUTH_JWKS_URL": "file:///etc/jwks.json"}, []string{"AUTH_JWKS_URL: not an https URL"}},
		"http on a network host":  {map[string]string{"AUTH_JWKS_URL": "http://identity:8080/jwks"}, []string{"AUTH_JWKS_URL: not an https URL"}},
		"http on a network IP":    {map[string]string{"AUTH_JWKS_URL": "http://10.0.0.5/jwks"}, []string{"AUTH_JWKS_URL: not an https URL"}},
		"http on localhost.evil":  {map[string]string{"AUTH_JWKS_URL": "http://localhost.evil.example/jwks"}, []string{"AUTH_JWKS_URL: not an https URL"}},
		"a key for encryption":    {map[string]string{"AUTH_PUBLIC_KEY": encUse}, []string{"for verifying signatures"}},
		"key_ops without verify":  {map[string]string{"AUTH_PUBLIC_KEY": encOps}, []string{"for verifying signatures"}},
		"a key that is no key":    {map[string]string{"AUTH_PUBLIC_KEY": "secret-value-xyz"}, []string{"AUTH_PUBLIC_KEY: not a PEM public key"}},
		"a symmetric key":         {map[string]string{"AUTH_PUBLIC_KEY": string(secretJSON)}, []string{"AUTH_PUBLIC_KEY: no RSA, EC or OKP public key"}},
		"HMAC and none": {map[string]string{"AUTH_JWKS_URL": "https://x.test/jwks", "AUTH_ALGORITHMS": "HS256,none,ES256"},
			[]string{"AUTH_ALGORITHMS: HS256, none not allowed"}},
		"a resource over http":    {map[string]string{"AUTH_PUBLIC_KEY": pemKey, "AUTH_RESOURCE": "http://api.example.com"}, []string{"AUTH_RESOURCE: not an https URL"}},
		"a resource with a query": {map[string]string{"AUTH_PUBLIC_KEY": pemKey, "AUTH_RESOURCE": "https://api.example.com/?a=1"}, []string{"AUTH_RESOURCE: not an https URL"}},
		"a resource with a fragment": {map[string]string{"AUTH_PUBLIC_KEY": pemKey, "AUTH_RESOURCE": "https://api.example.com/#x"},
			[]string{"AUTH_RESOURCE: not an https URL"}},
		"a resource with no scheme": {map[string]string{"AUTH_PUBLIC_KEY": pemKey, "AUTH_RESOURCE": "api.example.com"}, []string{"AUTH_RESOURCE: not an https URL"}},
		"nothing set": {map[string]string{"AUTH_ISSUER": "", "AUTH_AUDIENCE": "", "AUTH_ALGORITHMS": ""},
			[]string{"AUTH_ISSUER is not set", "AUTH_AUDIENCE is not set", "AUTH_ALGORITHMS is not set"}},
	} {
		_, err := read(c.vars)
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q does not say %q", name, err, w)
			}
		}
		if strings.Contains(err.Error(), "secret-value-xyz") || strings.Contains(err.Error(), "BEGIN") {
			t.Errorf("%s: the error repeats a value: %q", name, err)
		}
		if strings.Count(err.Error(), "AUTH_ALGORITHMS") > 1 {
			t.Errorf("%s: a problem reported twice: %q", name, err)
		}
	}
}

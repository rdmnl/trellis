// Package auth authenticates requests: it verifies the signed token (a JWT)
// a request carries and puts its caller in the request's context
// (kernel/caller), before any module's handler runs. It never issues
// tokens: issuing is the business of an identity module, an identity
// service or an outside OIDC provider, and verifying works the same for
// each.
//
// Verification is strict. The algorithms are the configuration's, never the
// token's own choice; none and HMAC are refused. exp is required; iss and
// aud must match exactly; nbf and iat are checked, with a small, fixed clock
// skew; the header's typ, when the configuration names one. Keys come from
// the issuer's JWKS URL, over https, fetched in the background, or from a
// static public key; only keys for verifying signatures are used.
//
// Every route a module registers says who may call it: Required (a caller,
// and the scopes given) or Public. The middleware refuses to serve a route
// registered without either.
package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
)

// clockSkew is how far the service's clock and the issuer's may disagree
// when exp, nbf and iat are checked.
const clockSkew = 30 * time.Second

// Config says which tokens the service accepts. The root reads it with
// ReadConfig.
type Config struct {
	// JWKSURL is where the issuer publishes its public keys, as a JWK set
	// (AUTH_JWKS_URL): an https URL, or http on a loopback host (localhost,
	// 127.0.0.1, ::1) for local runs. Exactly one of JWKSURL and PublicKey
	// is set.
	JWKSURL string
	// PublicKey is a static public key, PEM or JWK (or a JWK set), for
	// local runs and tests (AUTH_PUBLIC_KEY).
	PublicKey string
	// Issuer is the iss every token must have (AUTH_ISSUER).
	Issuer string
	// Audience must be one of a token's aud: this service (AUTH_AUDIENCE).
	Audience string
	// Algorithms are the signature algorithms accepted, whatever a token's
	// header says (AUTH_ALGORITHMS): RS256, RS384, RS512, PS256, PS384,
	// PS512, ES256, ES384, ES512, EdDSA or Ed25519.
	Algorithms []string
	// ScopeClaim is the claim holding the token's scopes, a space-separated
	// string or an array of strings (AUTH_SCOPE_CLAIM, default scope).
	ScopeClaim string
	// Cookie, when set, is the cookie a token is read from when a request has
	// no Authorization header (AUTH_COOKIE).
	Cookie string
	// TokenType, when set, is the typ every token's header must have
	// (AUTH_TOKEN_TYPE): at+jwt (RFC 9068) refuses an ID token as an access
	// token. Compared without case, and with or without "application/".
	TokenType string
	// Resource, when set, is the service's resource identifier (RFC 9728),
	// the https URL clients call it at (AUTH_RESOURCE): the service then
	// publishes its metadata, naming Issuer as where to get a token, at
	// /.well-known/oauth-protected-resource followed by Resource's path,
	// and every 401 and 403 points to it (resource_metadata), as MCP
	// clients expect. Behind a proxy that changes paths, it is the URL
	// clients see. Tokens for it should have it as their audience.
	Resource string
	// tenancyConfig, with tenancy, names the claim holding a token's tenant
	// (tenancy.go).
	tenancyConfig
}

// ReadConfig reads the configuration from r's variables, recording every
// problem in r. Error messages never repeat a value: a key is no secret, but
// a misplaced one may be.
func ReadConfig(r *env.Reader) Config {
	cfg := Config{
		JWKSURL:    env.Default(r, "AUTH_JWKS_URL", "", env.String),
		PublicKey:  env.Default(r, "AUTH_PUBLIC_KEY", "", env.String),
		Issuer:     env.Required(r, "AUTH_ISSUER", env.String),
		Audience:   env.Required(r, "AUTH_AUDIENCE", env.String),
		Algorithms: env.Required(r, "AUTH_ALGORITHMS", env.Strings),
		ScopeClaim: env.Default(r, "AUTH_SCOPE_CLAIM", "scope", env.String),
		Cookie:     env.Default(r, "AUTH_COOKIE", "", env.String),
		TokenType:  env.Default(r, "AUTH_TOKEN_TYPE", "", env.String),
		Resource:   env.Default(r, "AUTH_RESOURCE", "", env.String),
	}
	cfg.tenancyConfig = readTenancyConfig(r)
	_, _, err := cfg.parse()
	r.Add(err)
	return cfg
}

// parse checks cfg and returns the algorithms it allows and, for a static
// key, the key set. It reports a missing Issuer, Audience or Algorithms only
// when ReadConfig has not already: when they are empty, it says nothing.
func (cfg Config) parse() ([]jwa.SignatureAlgorithm, jwk.Set, error) {
	var errs []error
	algs, err := parseAlgorithms(cfg.Algorithms)
	errs = append(errs, err)
	var static jwk.Set
	switch {
	case cfg.JWKSURL == "" && cfg.PublicKey == "":
		errs = append(errs, errors.New("AUTH_JWKS_URL or AUTH_PUBLIC_KEY: set one"))
	case cfg.JWKSURL != "" && cfg.PublicKey != "":
		errs = append(errs, errors.New("AUTH_JWKS_URL and AUTH_PUBLIC_KEY: set only one"))
	case cfg.JWKSURL != "":
		if u, err := url.Parse(cfg.JWKSURL); err != nil || u.Host == "" || !secureURL(u) {
			errs = append(errs, errors.New("AUTH_JWKS_URL: not an https URL (http only on localhost, 127.0.0.1 or ::1)"))
		}
	default:
		if static, err = parseStatic(cfg.PublicKey); err != nil {
			errs = append(errs, fmt.Errorf("AUTH_PUBLIC_KEY: %w", err))
		}
	}
	if cfg.ScopeClaim == "" {
		errs = append(errs, errors.New("AUTH_SCOPE_CLAIM: empty"))
	}
	_, _, err = metadataOf(cfg.Resource)
	errs = append(errs, err)
	return algs, static, env.Join(errs...)
}

// secureURL reports whether keys may be fetched from u: over https, or over
// http from a loopback host, for local runs. Over plain http on a network,
// whoever is on the path could serve keys of their own, and forge any token.
func secureURL(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		if h == "localhost" {
			return true
		}
		ip, err := netip.ParseAddr(h)
		return err == nil && ip.IsLoopback()
	}
	return false
}

// parseAlgorithms returns the signature algorithms names allows. Only
// asymmetric algorithms are known: a key the service can only verify with
// cannot sign, so a token forged with the public key as an HMAC secret is
// refused, and so is none.
func parseAlgorithms(names []string) ([]jwa.SignatureAlgorithm, error) {
	var algs []jwa.SignatureAlgorithm
	var bad []string
	for _, n := range names {
		switch n {
		case "RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA", "Ed25519":
			alg, ok := jwa.LookupSignatureAlgorithm(n)
			if !ok {
				return nil, fmt.Errorf("AUTH_ALGORITHMS: %s is not supported by this build", n)
			}
			algs = append(algs, alg)
		default:
			bad = append(bad, n)
		}
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("AUTH_ALGORITHMS: %s not allowed; use RS256, RS384, RS512, PS256, PS384, PS512, ES256, ES384, ES512, EdDSA or Ed25519",
			strings.Join(bad, ", "))
	}
	return algs, nil
}

// parseStatic reads a static key: a PEM public key, or a JWK or JWK set.
func parseStatic(text string) (jwk.Set, error) {
	text = strings.TrimSpace(text)
	var set jwk.Set
	if strings.HasPrefix(text, "{") {
		s, err := jwk.Parse([]byte(text))
		if err != nil {
			return nil, errors.New("not a JWK or JWK set")
		}
		set = s
	} else {
		key, err := jwk.ParseKey([]byte(text), jwk.WithX509(true))
		if err != nil {
			return nil, errors.New("not a PEM public key, JWK or JWK set")
		}
		set = jwk.NewSet()
		if err := set.AddKey(key); err != nil {
			return nil, errors.New("not a PEM public key, JWK or JWK set")
		}
	}
	keys, unusable, err := verifyingKeys(set)
	if err == nil && len(unusable) > 0 {
		return nil, errors.Join(unusable...) // the service's own configuration: say so at start
	}
	return keys, err
}

// verifyingKeys returns the public halves of the asymmetric keys in set
// that are for verifying signatures: a key marked for encryption (use: enc,
// or key_ops without verify) is left out. So is one the service cannot use
// (a curve it does not know, a missing member), as RFC 7517, 5 asks: an
// issuer that adds a key of a new kind has not taken back its others. Those
// are returned as unusable. A set with no other is an error.
func verifyingKeys(set jwk.Set) (keys jwk.Set, unusable []error, err error) {
	out := jwk.NewSet()
	for i := range set.Len() {
		key, _ := set.Key(i)
		switch key.KeyType() {
		case jwa.RSA(), jwa.EC(), jwa.OKP():
		default:
			continue
		}
		if use, ok := key.KeyUsage(); ok && use != "" && use != jwk.ForSignature.String() {
			continue
		}
		if ops, ok := key.KeyOps(); ok && !slices.Contains(ops, jwk.KeyOpVerify) {
			continue
		}
		pub, err := jwk.PublicKeyOf(key)
		if err != nil {
			kid, _ := key.KeyID()
			unusable = append(unusable, &unusableKeyError{kid: kid, err: err})
			continue
		}
		if err := out.AddKey(pub); err != nil {
			return nil, nil, fmt.Errorf("a key: %w", err)
		}
	}
	if out.Len() == 0 {
		return nil, nil, errors.Join(slices.Insert(unusable, 0, errors.New("no RSA, EC or OKP public key for verifying signatures"))...)
	}
	return out, unusable, nil
}

// unusableKeyError is a key of a set that the service cannot use.
type unusableKeyError struct {
	kid string
	err error
}

func (e *unusableKeyError) Error() string { return fmt.Sprintf("key %q: %v", e.kid, e.err) }
func (e *unusableKeyError) Unwrap() error { return e.err }

// Authenticator verifies requests' tokens.
type Authenticator struct {
	cfg      Config
	algs     []jwa.SignatureAlgorithm
	keys     *keySource
	logger   *slog.Logger
	redirect reflect.Type // the type of the handlers ServeMux redirects with
	// metadataURL and metadataPath are where the resource's metadata is,
	// with Resource set.
	metadataURL, metadataPath string
	// gate, with the tenant gate (GateWrites), says whether the request
	// may reach the route of pattern, and answers it when not.
	gate func(w http.ResponseWriter, r *http.Request, pattern string) bool
}

// New returns an Authenticator accepting the tokens cfg describes. With a
// JWKS URL it has no keys until Run has fetched them.
func New(cfg Config, logger *slog.Logger) (*Authenticator, error) {
	algs, static, err := cfg.parse()
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	keys := newStaticKeys(static)
	if static == nil {
		keys = newJWKSKeys(cfg.JWKSURL, logger)
	}
	cfg.tenancyConfig = cfg.withDefaults()
	metadataURL, metadataPath, err := metadataOf(cfg.Resource)
	if err != nil {
		return nil, fmt.Errorf("auth: %w", err)
	}
	return &Authenticator{cfg: cfg, algs: algs, keys: keys, logger: logger,
		redirect:    reflect.TypeOf(http.RedirectHandler("/", http.StatusTemporaryRedirect)),
		metadataURL: metadataURL, metadataPath: metadataPath}, nil
}

// Run fetches the issuer's keys and refreshes them until ctx is done. With
// a static key it has nothing to do, and returns at once. It never fails:
// while no keys are loaded, a request with a token gets 503.
func (a *Authenticator) Run(ctx context.Context) error {
	return a.keys.run(ctx)
}

// Ready is a readiness check (package readiness): ErrNoKeys until the
// issuer's keys are loaded, and when they could not be fetched for a day. Until it passes, every request with a token
// gets 503, so the instance should take no traffic.
func (a *Authenticator) Ready(ctx context.Context) error {
	return a.keys.ready(ctx)
}

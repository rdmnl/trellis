package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jws"
	"github.com/lestrrat-go/jwx/v4/jwt"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
)

var (
	// ErrNoKeys means the issuer's keys are not loaded yet, or were last
	// fetched too long ago to trust: the token may be good, so the request
	// gets 503, not 401.
	ErrNoKeys = errors.New("auth: the issuer's keys are not loaded yet")
	// ErrInvalidToken means the token is not one the service accepts.
	ErrInvalidToken = errors.New("auth: invalid token")
)

// maxToken bounds the size of a token.
const maxToken = 8 << 10

// Verify checks raw, a JWT in compact form, and returns its caller.
func (a *Authenticator) Verify(ctx context.Context, raw string) (caller.Caller, error) {
	c, _, err := a.verify(ctx, raw)
	return c, err
}

// verify is Verify, returning the verified token too.
func (a *Authenticator) verify(ctx context.Context, raw string) (caller.Caller, jwt.Token, error) {
	if !compact(raw) {
		return caller.Caller{}, nil, fmt.Errorf("%w: not a signed JWT in compact form", ErrInvalidToken)
	}
	set := a.keys.current()
	if set == nil {
		return caller.Caller{}, nil, ErrNoKeys
	}
	kp := &keyProvider{set: set, algs: a.algs, static: a.keys.static(), typ: a.cfg.TokenType}
	tok, err := jwt.Parse([]byte(raw),
		jwt.WithKeyProvider(kp),
		jwt.WithIssuer(a.cfg.Issuer),
		jwt.WithAudience(a.cfg.Audience),
		jwt.WithRequiredClaim(jwt.ExpirationKey),
		jwt.WithAcceptableSkew(clockSkew),
		jwt.WithContext(ctx),
	)
	if kp.unknown {
		a.keys.unknownKey()
	}
	if err != nil {
		return caller.Caller{}, nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	sub, _ := tok.Subject()
	if sub == "" {
		return caller.Caller{}, nil, fmt.Errorf("%w: no sub", ErrInvalidToken)
	}
	scopes, err := scopesOf(tok, a.cfg.ScopeClaim)
	if err != nil {
		return caller.Caller{}, nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	exp, _ := tok.Expiration() // required above
	c := caller.Caller{Subject: sub, Scopes: scopes, Expires: exp}
	if err := standardClaims(tok, &c); err != nil {
		return caller.Caller{}, nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	return c, tok, nil
}

// standardClaims reads into c the optional claims of the standards it
// names: a token carrying one of another type than its standard says is
// invalid, so no handler acts on a claim it misreads.
func standardClaims(tok jwt.Token, c *caller.Caller) error {
	var err error
	if c.ClientID, err = stringClaim(tok, "client_id"); err != nil {
		return err
	}
	if c.ClientID == "" {
		if c.ClientID, err = stringClaim(tok, "azp"); err != nil {
			return err
		}
	}
	if c.SessionID, err = stringClaim(tok, "sid"); err != nil {
		return err
	}
	if c.ACR, err = stringClaim(tok, "acr"); err != nil {
		return err
	}
	if v, ok := tok.Field("act"); ok {
		act, ok := v.(map[string]any)
		sub, _ := act["sub"].(string)
		if !ok || sub == "" {
			return errors.New("claim act: not an object with a sub")
		}
		c.Actor = sub
	}
	if v, ok := tok.Field("amr"); ok {
		methods, ok := stringArray(v)
		if !ok {
			return errors.New("claim amr: not an array of strings")
		}
		c.AuthMethods = methods
	}
	if v, ok := tok.Field("auth_time"); ok {
		var secs float64
		switch n := v.(type) {
		case float64:
			secs = n
		case int64:
			secs = float64(n)
		case json.Number:
			if secs, err = n.Float64(); err != nil {
				return fmt.Errorf("claim auth_time: %w", err)
			}
		default:
			return fmt.Errorf("claim auth_time: a %T, not a number", v)
		}
		c.AuthTime = time.Unix(int64(secs), 0)
	}
	return nil
}

// stringClaim returns the string claim name, "" when the token has none.
func stringClaim(tok jwt.Token, name string) (string, error) {
	v, ok := tok.Field(name)
	if !ok {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("claim %s: a %T, not a string", name, v)
	}
	return s, nil
}

// stringArray returns v as strings, when it is an array of them.
func stringArray(v any) ([]string, bool) {
	switch v := v.(type) {
	case []string:
		return v, true
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			s, ok := e.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// compact reports whether raw is a JWS in compact form: three base64url
// parts. So a JSON serialization, which may carry several signatures, or an
// unsigned JWT is refused before it is parsed.
func compact(raw string) bool {
	if raw == "" || len(raw) > maxToken || strings.Count(raw, ".") != 2 {
		return false
	}
	for _, c := range raw {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return !strings.HasPrefix(raw, ".") && !strings.HasSuffix(raw, ".") && !strings.Contains(raw, "..")
}

// keyProvider gives jws the keys to verify one token's signature with. The
// algorithm is the token header's alg only when the configuration allows
// it, and the key is the service's own, chosen by the header's kid: a key
// the header embeds (jwk) or points to (jku, x5u) is never used.
type keyProvider struct {
	set     jwk.Set
	algs    []jwa.SignatureAlgorithm
	static  bool
	typ     string // the typ the header must have; "" for any
	unknown bool   // the header named a kid the set does not have
}

func (kp *keyProvider) FetchKeys(_ context.Context, sink jws.KeySink, sig *jws.Signature, _ *jws.Message) error {
	h := sig.ProtectedHeaders()
	if h == nil {
		return errors.New("no protected header")
	}
	if kp.typ != "" {
		if typ, _ := h.Type(); mediaType(typ) != mediaType(kp.typ) {
			return fmt.Errorf("typ %q, want %q", typ, kp.typ)
		}
	}
	alg, ok := h.Algorithm()
	if !ok || !slices.ContainsFunc(kp.algs, func(a jwa.SignatureAlgorithm) bool { return a.String() == alg.String() }) {
		return fmt.Errorf("algorithm %q not allowed", alg)
	}
	kid, _ := h.KeyID()
	var keys []jwk.Key
	for i := range kp.set.Len() {
		key, _ := kp.set.Key(i)
		if id, _ := key.KeyID(); id == kid {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 && kp.static && kp.set.Len() == 1 {
		// A static key, often without a kid, verifies every token.
		key, _ := kp.set.Key(0)
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		kp.unknown = !kp.static && kid != ""
		return fmt.Errorf("no key %q", kid)
	}
	found := false
	for _, key := range keys {
		if ka, ok := key.Algorithm(); ok && ka.String() != alg.String() {
			continue // the key is for another algorithm
		}
		sink.Key(alg, key)
		found = true
	}
	if !found {
		return fmt.Errorf("no key %q for %s", kid, alg)
	}
	return nil
}

// mediaType normalizes a typ for comparing (RFC 7515, 4.1.9): without case,
// and without "application/".
func mediaType(typ string) string {
	typ = strings.ToLower(typ)
	return strings.TrimPrefix(typ, "application/")
}

// scopesOf reads the scopes from claim: a space-separated string (scope)
// or an array of strings (scp). A token without the claim has none.
func scopesOf(tok jwt.Token, claim string) ([]caller.Scope, error) {
	if !tok.Has(claim) {
		return nil, nil
	}
	v, _ := tok.Field(claim)
	var names []string
	switch v := v.(type) {
	case string:
		names = strings.Fields(v)
	case []any:
		for _, s := range v {
			name, ok := s.(string)
			if !ok {
				return nil, fmt.Errorf("claim %s: an array holding a %T", claim, s)
			}
			names = append(names, name)
		}
	case []string:
		names = v
	default:
		return nil, fmt.Errorf("claim %s: a %T, not a string or an array of strings", claim, v)
	}
	scopes := make([]caller.Scope, 0, len(names))
	for _, n := range names {
		if n != "" {
			scopes = append(scopes, caller.Scope(n))
		}
	}
	return scopes, nil
}

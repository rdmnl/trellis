package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/sse"
)

// Handler returns the handler serving mux's routes to authenticated
// requests. A request's token is its Authorization header's Bearer token
// or, when the configuration names a cookie and there is no such header,
// that cookie. With no token, the request has no caller. A token that is
// present is verified, on Required and Public routes: an invalid one gets
// 401, and one that cannot be checked yet, because the issuer's keys are
// not loaded, gets 503; on an Optional route, the request is served with no
// caller instead. A verified token's caller is put in the request's
// context for the route's handler and, with tenancy, its tenant. On an
// Anonymous route, the request's credentials are not read at all.
//
// Every route of mux must be registered through Required, Public, Optional
// or Anonymous (or, with tenancy, InTenant), maybe inside Resource or
// WithHeaders, whose headers these answers have too: a request
// to one that is none of them gets 500, and is logged, so a forgotten check
// never serves a route to everyone.
func (a *Authenticator) Handler(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, outer *http.Request) {
		if a.serveMetadata(w, outer) {
			return
		}
		r := outer
		if a.metadataURL != "" {
			r = r.WithContext(context.WithValue(r.Context(), metadataKey{}, a.metadataURL))
			defer httpjson.CarryBack(outer, r)
		}
		// The route is named on the request whoever wraps this handler
		// holds (telemetry names spans after it), refused or served.
		route, matched := mux.Handler(r)
		outer.Pattern = matched
		kind := kindOf(route)
		for _, set := range kind.headers {
			set(w.Header(), r)
		}
		if kind.anonymous {
			mux.ServeHTTP(w, r)
			return
		}
		served, err := a.authenticate(r)
		switch {
		case err == nil:
		case kind.optional:
			// Served with no caller; the route may ask why (Refused).
			trace.SpanFromContext(r.Context()).RecordError(err)
			served = r.WithContext(context.WithValue(r.Context(), ignoredKey{}, err))
		case kind.resource:
			// The route names its metadata from its path, which only
			// serving it fills in: it refuses the request itself.
			served = r.WithContext(context.WithValue(r.Context(), refusedKey{}, err))
		default:
			refuse(w, r, err)
			return
		}
		h, pattern := mux.Handler(served)
		if pattern == "" {
			httpjson.NoRoute(w, served, mux)
			return
		}
		if !guarded(h) && reflect.TypeOf(h) != a.redirect {
			a.logger.ErrorContext(r.Context(), "auth: a route registered without auth.Required, auth.Public or auth.Anonymous", "pattern", pattern)
			httpjson.Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
			return
		}
		if a.gate != nil && !a.gate(w, served, pattern) {
			return
		}
		defer httpjson.CarryBack(outer, served)
		mux.ServeHTTP(w, served)
	})
}

// authenticate returns r for its token's caller and, with tenancy, its
// tenant, and for a token, so that a stream it opens ends with it
// (sse.ForToken); r itself when it has no token. The error says why its token was
// refused.
func (a *Authenticator) authenticate(r *http.Request) (*http.Request, error) {
	raw, found, err := a.token(r)
	if err != nil || !found {
		return r, err
	}
	c, tok, err := a.verify(r.Context(), raw)
	if err != nil {
		return r, err
	}
	ctx, err := withTenant(caller.With(r.Context(), c), tok, a.cfg)
	if err != nil {
		return r, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	return r.WithContext(sse.ForToken(ctx)), nil
}

// refusedKey is the key of the context value saying why the token of a
// request to a Resource route was refused.
type refusedKey struct{}

// ignoredKey is the key of the context value saying why the token of a
// request to an Optional route was not accepted.
type ignoredKey struct{}

// token returns the request's token, and whether it has one. An
// Authorization header that is not one Bearer token is an error. The
// cookie's token is not read on a request that may change something (not
// GET, HEAD or OPTIONS) that the browser says another site sent
// (Sec-Fetch-Site: cross-site): a page elsewhere cannot act as the person
// signed in, whatever the cookie's SameSite.
func (a *Authenticator) token(r *http.Request) (string, bool, error) {
	switch hs := r.Header.Values("Authorization"); len(hs) {
	case 0:
	case 1:
		scheme, tok, ok := strings.Cut(strings.TrimSpace(hs[0]), " ")
		tok = strings.TrimSpace(tok)
		if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" {
			return "", false, fmt.Errorf("%w: the Authorization header is not a Bearer token", ErrInvalidToken)
		}
		return tok, true, nil
	default:
		return "", false, fmt.Errorf("%w: several Authorization headers", ErrInvalidToken)
	}
	if a.cfg.Cookie == "" {
		return "", false, nil
	}
	cookie, err := r.Cookie(a.cfg.Cookie)
	if err != nil || cookie.Value == "" {
		return "", false, nil
	}
	if crossSiteWrite(r) {
		trace.SpanFromContext(r.Context()).AddEvent("auth: the token cookie of a cross-site request that may write is not read")
		return "", false, nil
	}
	return cookie.Value, true, nil
}

// crossSiteWrite reports whether r may change something and the browser
// says another site sent it.
func crossSiteWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site")
}

// refuse answers a request whose token could not be accepted: 503 when the
// keys to check it are not loaded yet, else 401. Why a token was refused is
// recorded on the request's span, never told to the client.
func refuse(w http.ResponseWriter, r *http.Request, err error) {
	trace.SpanFromContext(r.Context()).RecordError(err)
	if errors.Is(err, ErrNoKeys) {
		w.Header().Set("Retry-After", "5")
		httpjson.Error(w, r, http.StatusServiceUnavailable, problem.CodeAuthUnavailable, "the token cannot be checked yet; retry")
		return
	}
	w.Header().Set("WWW-Authenticate", challenge(r.Context(), `error="invalid_token"`))
	httpjson.Error(w, r, http.StatusUnauthorized, problem.CodeInvalidToken, "invalid token")
}

// guard is a handler that says who may call its route: Required, Public,
// Optional, Anonymous, InTenant, or one of them inside Resource or
// WithHeaders.
type guard interface {
	http.Handler
	guard()
}

// guarded reports whether h says who may call its route.
func guarded(h http.Handler) bool {
	_, ok := h.(guard)
	return ok
}

// routeKind is what the wrappers of a route say of it.
type routeKind struct {
	anonymous, optional, resource bool
	headers                       []func(http.Header, *http.Request)
}

// kindOf reads the wrappers of a route's handler, from the outside in.
func kindOf(h http.Handler) routeKind {
	var k routeKind
	for {
		switch g := h.(type) {
		case resource:
			k.resource, h = true, g.h
		case withHeaders:
			k.headers, h = append(k.headers, g.set), g.h
		case anonymous:
			k.anonymous = true
			return k
		case optional:
			k.optional = true
			return k
		default:
			return k
		}
	}
}

func (required) guard()    {}
func (public) guard()      {}
func (optional) guard()    {}
func (anonymous) guard()   {}
func (resource) guard()    {}
func (withHeaders) guard() {}

type required struct {
	h      http.Handler
	scopes []caller.Scope
}

// Required lets only a caller with every one of scopes (none: any caller)
// reach h: a request without a token gets 401, a caller without one of the
// scopes 403.
//
//	mux.Handle("GET /orders/{id}", auth.Required(http.HandlerFunc(h.get), orders.ScopeRead))
func Required(h http.Handler, scopes ...caller.Scope) http.Handler {
	return required{h: h, scopes: scopes}
}

func (q required) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, ok := RequireScopes(w, r, q.scopes...); ok {
		q.h.ServeHTTP(w, r)
	}
}

type public struct{ h http.Handler }

// Public lets every request reach h, with a caller or without one: a route
// that serves anyone, and may serve a caller more. A token it carries is
// still verified: an invalid or expired one gets 401, so the client knows
// to renew it.
func Public(h http.Handler) http.Handler {
	return public{h: h}
}

func (p public) ServeHTTP(w http.ResponseWriter, r *http.Request) { p.h.ServeHTTP(w, r) }

type optional struct{ h http.Handler }

// Optional lets every request reach h, with its caller when its token is
// valid, and without one otherwise: an expired or invalid token is no
// reason to refuse it, nor is one that cannot be checked yet. It is for a
// page a browser is sent back to, which must always answer with a page or a
// redirect of its own (an OAuth callback, where a person may come back after
// their session expired). Refused says why a token was not accepted, so h
// can tell a person whose session expired from one who never signed in. h
// serves anyone: it never takes the lack of a caller for a right.
func Optional(h http.Handler) http.Handler {
	return optional{h: h}
}

func (o optional) ServeHTTP(w http.ResponseWriter, r *http.Request) { o.h.ServeHTTP(w, r) }

// Refused returns why the token of a request to an Optional route was not
// accepted: ErrInvalidToken, an expired one included, or ErrNoKeys, by
// errors.Is. It is nil when the request had no token, or has a caller.
func Refused(ctx context.Context) error {
	err, _ := ctx.Value(ignoredKey{}).(error)
	return err
}

type withHeaders struct {
	h   guard
	set func(h http.Header, r *http.Request)
}

// WithHeaders has set give headers to every answer of the route h serves,
// those the middleware gives before h runs included (401, 403, 503): the
// CORS headers of a route that pages of other sites call, without which they
// cannot read the 401 that says how to sign in. set replaces headers (Set,
// not Add), and gets the request before its path is matched (r.PathValue is
// empty). h is the route's Required, Public, Optional, Anonymous, InTenant or
// Resource; the preflight (OPTIONS) is a route of its own, Anonymous, with
// the same headers.
//
//	mux.Handle("POST /mcp/{conn}", auth.WithHeaders(setCORS, auth.Required(http.HandlerFunc(h.call))))
//	mux.Handle("OPTIONS /mcp/{conn}", auth.WithHeaders(setCORS, auth.Anonymous(http.HandlerFunc(h.preflight))))
func WithHeaders(set func(h http.Header, r *http.Request), h http.Handler) http.Handler {
	g, ok := h.(guard)
	if !ok {
		// Not a route's wrapper: the middleware answers 500, as for a
		// route registered without one.
		return h
	}
	return withHeaders{h: g, set: set}
}

func (wh withHeaders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	wh.set(w.Header(), r)
	wh.h.ServeHTTP(w, r)
}

type anonymous struct{ h http.Handler }

// Anonymous lets every request reach h without reading its credentials:
// no token is verified, an invalid or expired one is not refused, and the
// request has no caller (nor, with tenancy, a tenant from a token). It is
// for routes that take no credential of the service's: signing in and
// renewing a session (which an expired cookie must not block), an open
// protocol's endpoints (OAuth metadata, token, registration), a webhook
// signed with a secret of its own, or a route checking a credential its
// module issues, which h reads from the request itself.
func Anonymous(h http.Handler) http.Handler {
	return anonymous{h: h}
}

func (a anonymous) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.h.ServeHTTP(w, r) }

type resource struct {
	h        guard
	metadata func(*http.Request) string
}

// Resource names, for the route h serves, the URL of the protected
// resource metadata (RFC 9728) its 401 and 403 answers point to, in place
// of the service's one (AUTH_RESOURCE): for a resource with many addresses,
// each with its own metadata and audience, such as an MCP server per
// tenant or per connection. metadata gets the request once its path is matched
// (r.PathValue works), its token accepted or not, and returns the URL ("" for the service's own); the module serves the
// metadata itself. h is the route's Required, Public or InTenant.
//
//	mux.Handle("POST /mcp/{conn}", auth.Resource(h.metadataURL, auth.Required(http.HandlerFunc(h.call))))
func Resource(metadata func(*http.Request) string, h http.Handler) http.Handler {
	g, ok := h.(guard)
	if !ok {
		// Not a route's wrapper: the middleware answers 500, as for a
		// route registered without one.
		return h
	}
	return resource{h: g, metadata: metadata}
}

// ServeHTTP names the route's metadata, then answers as the middleware
// would have, had the request's token been refused, or serves h.
func (res resource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if res.metadata != nil {
		if u := res.metadata(r); u != "" {
			named := r.WithContext(context.WithValue(r.Context(), metadataKey{}, u))
			defer httpjson.CarryBack(r, named)
			r = named
		}
	}
	if err, ok := r.Context().Value(refusedKey{}).(error); ok {
		refuse(w, r, err)
		return
	}
	res.h.ServeHTTP(w, r)
}

// RequireCaller returns the request's caller. Without one it answers 401
// and returns false: the handler stops there.
func RequireCaller(w http.ResponseWriter, r *http.Request) (caller.Caller, bool) {
	return RequireScopes(w, r)
}

// RequireScopes returns the request's caller when it has every one of
// scopes. Without a caller it answers 401, without one of the scopes 403
// (its scopes member lists the missing ones), and returns false: the handler stops there. A check that depends on the
// resource ("may this caller edit this document") is the app's: it gets the
// caller from the context.
func RequireScopes(w http.ResponseWriter, r *http.Request, scopes ...caller.Scope) (caller.Caller, bool) {
	c, ok := caller.From(r.Context())
	if !ok {
		w.Header().Set("WWW-Authenticate", challenge(r.Context()))
		httpjson.Error(w, r, http.StatusUnauthorized, problem.CodeTokenRequired, "a token is required")
		return caller.Caller{}, false
	}
	var missing []string
	for _, s := range scopes {
		if !c.Has(s) {
			missing = append(missing, string(s))
		}
	}
	if len(missing) > 0 {
		w.Header().Set("WWW-Authenticate", challenge(r.Context(), `error="insufficient_scope"`, fmt.Sprintf("scope=%q", strings.Join(missing, " "))))
		httpjson.ErrorWith(w, r, http.StatusForbidden, problem.CodeMissingScope, "missing scope "+strings.Join(missing, ", "), map[string]any{"scopes": missing})
		return caller.Caller{}, false
	}
	return c, true
}

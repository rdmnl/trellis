//go:build tenancy

package auth

import (
	"context"
	"fmt"
	"net/http"
	"uuid"

	"github.com/lestrrat-go/jwx/v4/jwt"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/env"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// The service keeps tenants apart (scaffold enable tenancy): a token is for
// one tenant, named by its tenant claim, and the scopes it grants are the
// caller's permissions in that tenant. A token without the claim is valid,
// for no tenant: its caller sees no tenant's rows, and only routes that
// need no tenant serve it (list my tenants, create one). Switching tenant is
// getting another token from the issuer.

type tenancyConfig struct {
	// TenantClaim is the claim naming the tenant a token is for, a UUID
	// (AUTH_TENANT_CLAIM). Empty, it is defaultTenantClaim.
	TenantClaim string
}

// defaultTenantClaim is the tenant's word, then _id.
const defaultTenantClaim = tenant.Name + "_id"

func readTenancyConfig(r *env.Reader) tenancyConfig {
	return tenancyConfig{TenantClaim: env.Default(r, "AUTH_TENANT_CLAIM", defaultTenantClaim, env.String)}
}

func (c tenancyConfig) withDefaults() tenancyConfig {
	if c.TenantClaim == "" {
		c.TenantClaim = defaultTenantClaim
	}
	return c
}

// withTenant returns ctx for the tenant tok names, if it names one. A
// claim that is not a UUID makes the token invalid.
func withTenant(ctx context.Context, tok jwt.Token, cfg Config) (context.Context, error) {
	claim := cfg.TenantClaim
	if !tok.Has(claim) {
		return ctx, nil
	}
	v, _ := tok.Field(claim)
	s, ok := v.(string)
	if !ok {
		return ctx, fmt.Errorf("claim %s: a %T, not a string", claim, v)
	}
	id, err := uuid.Parse(s)
	if err != nil || id == (uuid.UUID{}) {
		return ctx, fmt.Errorf("claim %s: not a %s ID", claim, tenant.Name)
	}
	return tenant.With(ctx, id), nil
}

type inTenant struct {
	h      http.Handler
	param  string
	scopes []caller.Scope
}

func (inTenant) guard() {}

// InTenant lets only a caller whose token is for the tenant the route's
// path names, in its wildcard param, and with every one of scopes there,
// reach h: a request without a token gets 401; a token for no tenant, or
// for another than the path's (or a path value that is not a tenant ID),
// 403 wrong_tenant; a caller without one of the scopes 403 missing_scope.
// It never says whether the path's tenant exists.
//
//	mux.Handle("GET /workspaces/{workspace_id}/members", auth.InTenant(http.HandlerFunc(h.members), "workspace_id", workspaces.ScopeRead))
func InTenant(h http.Handler, param string, scopes ...caller.Scope) http.Handler {
	return inTenant{h: h, param: param, scopes: scopes}
}

func (t inTenant) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if _, ok := RequireCaller(w, r); !ok {
		return
	}
	v := r.PathValue(t.param)
	if v == "" { // a wildcard never matches an empty segment: the pattern has no such wildcard
		trace.SpanFromContext(r.Context()).RecordError(fmt.Errorf("auth.InTenant: the route %q has no wildcard {%s}", r.Pattern, t.param))
		httpjson.Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
		return
	}
	id, ok := tenant.From(r.Context())
	if !ok {
		httpjson.Error(w, r, http.StatusForbidden, problem.CodeWrongTenant, "a token for a "+tenant.Name+" is required")
		return
	}
	if named, err := uuid.Parse(v); err != nil || named != id {
		httpjson.Error(w, r, http.StatusForbidden, problem.CodeWrongTenant, "the token is not for the "+tenant.Name+" the address names")
		return
	}
	if _, ok := RequireScopes(w, r, t.scopes...); ok {
		t.h.ServeHTTP(w, r)
	}
}

// GateWrites keeps read-only tenants from being changed (scaffold
// tenant-gate): before the route's handler runs, a request that may write
// (every method but GET, HEAD and OPTIONS) in a tenant gets the refusal
// readOnly returns for that tenant (nil: the tenant is writable), unless
// open says its route stays open (its operation's x-tenant-read-only:
// allowed). A refusal is answered as it is (problem.ErrTenantReadOnly, 403
// tenant_read_only, or the registry's own: 402 for an unpaid plan); any
// other error answers 500, so nothing is written. A request in no tenant
// passes. The root calls it with the registry module's ReadOnly.
func (a *Authenticator) GateWrites(readOnly func(ctx context.Context, id uuid.UUID) error, open func(pattern string) bool) {
	a.gate = func(w http.ResponseWriter, r *http.Request, pattern string) bool {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return true
		}
		id, ok := tenant.From(r.Context())
		if !ok || open(pattern) {
			return true
		}
		if err := readOnly(r.Context(), id); err != nil {
			httpjson.Fail(w, r, a.logger, fmt.Errorf("auth: whether the %s may be changed: %w", tenant.Name, err))
			return false
		}
		return true
	}
}

// RequireTenant returns the request's caller, and the tenant its token is
// for, when the caller has every one of scopes there. Without a caller it
// answers 401, without a tenant or one of the scopes 403, and returns
// false: the handler stops there. A job or an event's handler has no
// caller: RequireTenant is for requests.
func RequireTenant(w http.ResponseWriter, r *http.Request, scopes ...caller.Scope) (caller.Caller, uuid.UUID, bool) {
	if _, ok := RequireCaller(w, r); !ok {
		return caller.Caller{}, uuid.UUID{}, false
	}
	id, ok := tenant.From(r.Context())
	if !ok {
		httpjson.Error(w, r, http.StatusForbidden, problem.CodeWrongTenant, "a token for a "+tenant.Name+" is required")
		return caller.Caller{}, uuid.UUID{}, false
	}
	c, ok := RequireScopes(w, r, scopes...)
	if !ok {
		return caller.Caller{}, uuid.UUID{}, false
	}
	return c, id, true
}

//go:build tenancy

package authtest

import (
	"testing"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/caller"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/auth"
)

// TenantClaim is the claim naming the tenant of an Issuer's tokens.
const TenantClaim = tenant.Name + "_id"

func configureTenancy(cfg *auth.Config) {
	cfg.TenantClaim = TenantClaim
}

// TokenForIn is TokenFor for a token for tenant id.
func (i *Issuer) TokenForIn(t testing.TB, id uuid.UUID, c Claims) string {
	t.Helper()
	m := c.claims()
	m[TenantClaim] = id.String()
	return i.Sign(t, m)
}

// TokenIn returns a token for subject in tenant id, granting scopes there,
// valid for an hour.
func (i *Issuer) TokenIn(t testing.TB, id uuid.UUID, subject string, scopes ...caller.Scope) string {
	t.Helper()
	c := claims(subject, scopes)
	c[TenantClaim] = id.String()
	return i.Sign(t, c)
}

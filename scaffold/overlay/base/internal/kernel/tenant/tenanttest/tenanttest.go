// Package tenanttest sets a context's tenant in tests, as the platform does
// for a request or a job: a store's tests run in a tenant, or their queries
// see no rows. A test of several tenants sets up and checks each one in
// its own context: nothing in the service sees every tenant's rows.
//
//	ctx := tenanttest.With(t.Context(), uuid.NewV7())
package tenanttest

import (
	"context"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
)

// With returns ctx for the work of tenant id.
func With(ctx context.Context, id uuid.UUID) context.Context {
	return tenant.With(ctx, id)
}

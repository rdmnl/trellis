package root

import (
	"context"

	"example.com/fx/internal/kernel/tenant"
	billingasm "example.com/fx/internal/modules/billing/assembly"
	ordersasm "example.com/fx/internal/modules/orders/assembly"
)

// Main sets a tenant: an entry allows the whole package.
func Main(version string) {
	_ = tenant.With(context.Background(), version)
	b := billingasm.New()
	_ = ordersasm.New(b.Service())
}

package root

import (
	billingasm "example.com/fx/internal/modules/billing/assembly"
	ordersasm "example.com/fx/internal/modules/orders/assembly"
)

func Main(version string) {
	b := billingasm.New()
	_ = ordersasm.New(b.Service())
}

package root

import (
	"context"

	"example.com/fx/internal/kernel/money"
	billingasm "example.com/fx/internal/modules/billing/assembly"
	ordersasm "example.com/fx/internal/modules/orders/assembly"
)

func Main(version string) {
	b := billingasm.New()
	_, _ = b.Service().Charge(context.Background(), money.Money{})
	_ = ordersasm.New(b.Service())
}

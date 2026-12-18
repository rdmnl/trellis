package root

import (
	billingasm "example.com/fx/internal/modules/billing/assembly"
	ordersasm "example.com/fx/internal/modules/orders/assembly"
	"example.com/fx/internal/platform/bus"
)

func Main(version string) {
	b := billingasm.New()
	o := ordersasm.New(b.Service())
	ordersasm.WithBus(&bus.Bus{})
	bus.GroupPlain(o.Run)
}

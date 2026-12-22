package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

func give(b billing.Service) {
	var keep func(billing.Service)
	for _, keep = range []func(billing.Service){app.Keep} {
		keep(b)
	}
}

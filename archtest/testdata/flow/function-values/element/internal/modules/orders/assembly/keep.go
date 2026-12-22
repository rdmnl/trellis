package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

func give(b billing.Service) {
	var keeps [1]func(billing.Service)
	keeps[0] = app.Keep
	keeps[0](b)
}

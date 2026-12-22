package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

func give(b billing.Service) {
	keep := func(billing.Service) {}
	*(&keep) = app.Keep
	keep(b)
}

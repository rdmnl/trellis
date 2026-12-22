package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

type keeper struct{ keep func(billing.Service) }

func give(k keeper, b billing.Service) {
	k.keep = app.Keep
	k.keep(b)
}

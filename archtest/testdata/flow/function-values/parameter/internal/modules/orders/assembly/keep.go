package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

func use() func(func(billing.Service), billing.Service) {
	_ = app.Keep
	return func(keep func(billing.Service), b billing.Service) { keep(b) }
}

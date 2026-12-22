package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

type keeper func(billing.Service)

func (k *keeper) set() { *k = app.Keep }

func give(b billing.Service) {
	var keep keeper
	keep.set()
	keep(b)
}

package app

import (
	"context"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
)

type Charger interface {
	Charge(ctx context.Context, m money.Money) (string, error)
}

func AsCharger(b billing.Service) Charger { return b }

func Forward(b billing.Service) billing.Service {
	var none billing.Service = nil
	if b == nil {
		return none
	}
	return b
}

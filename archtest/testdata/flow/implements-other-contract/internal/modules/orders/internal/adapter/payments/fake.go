package payments

import (
	"context"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
)

type Fake struct{}

func (Fake) Charge(ctx context.Context, m money.Money) (string, error) { return "", nil }

var _ billing.Service = Fake{}

func Make() billing.Service { return &Fake{} }

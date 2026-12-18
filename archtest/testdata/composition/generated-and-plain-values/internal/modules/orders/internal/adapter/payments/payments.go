package payments

import (
	"context"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
)

type Adapter struct{ b billing.Service }

func New(b billing.Service) *Adapter { return &Adapter{b: b} }

func (a *Adapter) Pay(ctx context.Context, amount int64) error {
	_, err := a.b.Charge(ctx, money.Money{Amount: amount})
	return err
}

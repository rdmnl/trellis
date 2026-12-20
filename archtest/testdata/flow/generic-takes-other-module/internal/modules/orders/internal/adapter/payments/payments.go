package payments

import (
	"context"
	"slices"
	"sync/atomic"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/app"
)

type Adapter struct{ b billing.Service }

func New(b billing.Service) *Adapter { return &Adapter{b: b} }

func (a *Adapter) Pay(ctx context.Context, amount int64) error {
	_, err := a.b.Charge(ctx, money.Money{Amount: amount})
	return err
}

// Direct hands billing's interface to the app as a type argument.
func (a *Adapter) Direct(ctx context.Context) error {
	return app.Direct(ctx, a.b)
}

// Boxed hands it over in a generic type.
func (a *Adapter) Boxed() app.Box[billing.Service] {
	return app.Box[billing.Service]{V: a.b}
}

// Last keeps the latest billing.Service in an outside generic type: allowed.
type Last struct {
	p atomic.Pointer[billing.Service]
}

// Known looks one up among others with an outside generic function: allowed.
func Known(all []billing.Service, b billing.Service) bool {
	return slices.Contains(all, b)
}

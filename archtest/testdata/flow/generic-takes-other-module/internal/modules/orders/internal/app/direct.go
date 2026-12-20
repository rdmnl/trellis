package app

import (
	"context"

	"example.com/fx/internal/kernel/money"
)

// charger has the method set of billing.Service, so a generic can take it.
type charger interface {
	Charge(ctx context.Context, m money.Money) (string, error)
}

// Direct charges whatever it is given, with no port in between.
func Direct[T charger](ctx context.Context, b T) error {
	_, err := b.Charge(ctx, money.Money{Amount: 1})
	return err
}

// Box holds a value of any type.
type Box[T any] struct{ V T }

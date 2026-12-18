package app

import (
	"context"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
)

func Charge(ctx context.Context, b billing.Service) error {
	_, err := b.Charge(ctx, money.Money{})
	return err
}

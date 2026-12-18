package app

import (
	"context"

	"example.com/fx/internal/kernel/money"
)

type Service struct{}

func (s *Service) Charge(ctx context.Context, m money.Money) (string, error) { return "inv_1", nil }

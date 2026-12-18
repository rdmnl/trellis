package app

import "context"

type Payments interface {
	Pay(ctx context.Context, amount int64) error
}

type Service struct{ p Payments }

func New(p Payments) *Service { return &Service{p: p} }

func (s *Service) Place(ctx context.Context) error { return s.p.Pay(ctx, 1) }

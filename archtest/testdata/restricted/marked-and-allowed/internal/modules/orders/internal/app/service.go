package app

import (
	"context"

	"example.com/fx/internal/kernel/tenant"
)

type Payments interface {
	Pay(ctx context.Context, amount int64) error
}

type Service struct{ p Payments }

func New(p Payments) *Service { return &Service{p: p} }

func (s *Service) Place(ctx context.Context) error { return s.p.Pay(ctx, 1) }

// Sweep bypasses the tenant, which only a marker names: refused.
func (s *Service) Sweep(ctx context.Context) error { return s.p.Pay(tenant.All(ctx), 0) }

// Owner reads the tenant: From is not restricted.
func (s *Service) Owner(ctx context.Context) string { return tenant.From(ctx) }

// Unlock uses a restricted method: refused.
func (s *Service) Unlock() { new(tenant.Guard).Open() }

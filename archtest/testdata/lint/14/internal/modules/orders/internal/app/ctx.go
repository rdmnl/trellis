package app

import "context"

type Holder struct {
	Ctx context.Context
}

func Late(id string, ctx context.Context) error { return ctx.Err() }

func (s *Service) Restart(ctx context.Context) error {
	return s.p.Pay(context.Background(), 1)
}

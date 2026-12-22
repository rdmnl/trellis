package payments

import "example.com/fx/internal/modules/billing"

func Typed[A any](b billing.Service) *Adapter { return New(b) }

func TypedTwice[A, B any](b billing.Service) *Adapter { return New(b) }

type Config struct{ B billing.Service }

func Configured(c Config) *Adapter { return New(c.B) }

func (a *Adapter) With(b billing.Service) *Adapter { return New(b) }

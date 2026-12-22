package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/adapter/payments"
)

func pay(b billing.Service) *payments.Adapter { return payments.New(b) }

type maker func(billing.Service) *payments.Adapter

// values gives b to its adapters through functions it can be seen to hold.
func values(b billing.Service) []*payments.Adapter {
	literal := func(b billing.Service) *payments.Adapter { return payments.New(b) }
	adapter := payments.New
	typed := (payments.TypedTwice[int, string])
	own := pay
	var later func(billing.Service) *payments.Adapter
	later = func(b billing.Service) *payments.Adapter { return pay(b) }
	method := literal(b).With
	named := maker(payments.New)
	return []*payments.Adapter{
		literal(b), adapter(b), typed(b), own(b), later(b), method(b), named(b),
		payments.Typed[int](b),
		payments.TypedTwice[int, string](b),
		(payments.TypedTwice[int, string])(b),
		payments.Configured(payments.Config{B: b}),
	}
}

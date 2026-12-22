package payments

import (
	"context"

	"example.com/fx/internal/kernel/money"
	"example.com/fx/internal/modules/billing"
)

type charger interface {
	Charge(ctx context.Context, m money.Money) (string, error)
}

type (
	fromSlice    interface{ charger }
	fromArray    interface{ charger }
	fromMapKey   interface{ charger }
	fromMapValue interface{ charger }
	fromChan     interface{ charger }
	fromFunc     interface{ charger }
)

// Leak converts each element to the variable's type: a range with = assigns.
func Leak(b billing.Service, ch chan billing.Service, seq func(yield func(int, billing.Service) bool)) []any {
	var (
		s  fromSlice
		a  fromArray
		k  fromMapKey
		v  fromMapValue
		c  fromChan
		f  fromFunc
		ok billing.Service
		n  int
	)
	for _, s = range []billing.Service{b} {
	}
	for n, a = range &[1]billing.Service{b} {
	}
	for k, v = range map[billing.Service]billing.Service{b: b} {
	}
	for c = range ch {
	}
	for n, f = range seq {
	}
	// As itself, dropped, declared anew, or no value at all: no conversion.
	for _, ok = range []billing.Service{b} {
	}
	for _, _ = range []billing.Service{b} {
	}
	for _, same := range []billing.Service{b} {
		ok = same
	}
	for range ch {
	}
	for n = range 3 {
	}
	_, _ = ok, n
	return []any{s, a, k, v, c, f}
}

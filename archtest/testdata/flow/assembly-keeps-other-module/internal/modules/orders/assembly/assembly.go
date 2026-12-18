package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/orders/internal/adapter/httpapi"
	"example.com/fx/internal/modules/orders/internal/adapter/payments"
	"example.com/fx/internal/modules/orders/internal/app"
)

type Module struct {
	svc *app.Service
	h   *httpapi.Handler
	b   billing.Service
}

func New(b billing.Service) *Module {
	svc := app.New(pay(b))
	return &Module{svc: svc, h: httpapi.New(svc), b: b}
}

func pay(b billing.Service) *payments.Adapter {
	if b == nil {
		return nil
	}
	p := b
	return payments.New(p)
}

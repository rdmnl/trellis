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
}

func New(b billing.Service) *Module {
	svc := app.New(payments.New(b))
	return &Module{svc: svc, h: httpapi.New(svc)}
}

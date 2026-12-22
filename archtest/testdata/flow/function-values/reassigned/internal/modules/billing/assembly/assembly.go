package assembly

import (
	"example.com/fx/internal/modules/billing"
	"example.com/fx/internal/modules/billing/internal/app"
)

type Module struct{ svc *app.Service }

func New() *Module { return &Module{svc: &app.Service{}} }

func (m *Module) Service() billing.Service { return m.svc }

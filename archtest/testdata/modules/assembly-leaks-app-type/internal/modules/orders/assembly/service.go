package assembly

import "example.com/fx/internal/modules/orders/internal/app"

func (m *Module) Service() *app.Service { return m.svc }

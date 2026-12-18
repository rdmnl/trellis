package assembly

import "example.com/fx/internal/modules/billing"

func (m *Module) Use(b billing.Service) {}

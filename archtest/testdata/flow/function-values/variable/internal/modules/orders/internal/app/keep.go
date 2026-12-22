package app

import "example.com/fx/internal/modules/billing"

// Keep takes another module's interface: only an adapter may be given one.
func Keep(b billing.Service) {}

package assembly

import (
	"context"

	"example.com/fx/internal/platform/bus"
)

func WithBus(p bus.Publisher) {}

func (m *Module) Run(ctx context.Context) error { return nil }

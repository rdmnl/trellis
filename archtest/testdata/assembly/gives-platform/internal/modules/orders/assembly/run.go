package assembly

import (
	"context"

	"example.com/fx/internal/platform/bus"
)

type Parts struct {
	Bus *bus.Bus
}

func WithBus(p bus.Publisher) *bus.Bus { return nil }

func (m *Module) Parts() Parts { return Parts{} }

func (m *Module) Run(ctx context.Context) error { return nil }

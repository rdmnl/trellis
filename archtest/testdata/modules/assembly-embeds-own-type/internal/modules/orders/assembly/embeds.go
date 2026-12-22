package assembly

import (
	"sync"

	"example.com/fx/internal/modules/orders/internal/app"
)

// base's own unexported fields may mention anything, embedded or not.
type base struct {
	mu   sync.Mutex
	svc  *app.Service
	Name string
}

func (b *base) Ready() bool { return b.svc != nil }

type Embeds struct {
	*base
	sync.Once
	app *app.Service
}

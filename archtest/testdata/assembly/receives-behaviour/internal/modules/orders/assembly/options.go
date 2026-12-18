package assembly

import (
	"context"
	"log/slog"
	"net/http"

	"example.com/fx/internal/modules/billing"
)

type Options struct {
	Handler http.Handler
	Logger  *slog.Logger
	Client  *http.Client
	Retries int
}

func NewWith(ctx context.Context, b billing.Service, opts Options, hook func()) *Module { return New(b) }

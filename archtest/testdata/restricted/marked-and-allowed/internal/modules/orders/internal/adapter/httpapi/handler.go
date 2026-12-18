package httpapi

import (
	"net/http"

	"example.com/fx/internal/kernel/tenant"
	"example.com/fx/internal/modules/orders/internal/adapter/httpapi/oapi"
	"example.com/fx/internal/modules/orders/internal/app"
)

type Handler struct{ svc *app.Service }

func New(svc *app.Service) *Handler { return &Handler{svc: svc} }

// ServeHTTP sets the tenant: an entry allows this method, by its key.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = oapi.Order{}
	_ = r.WithContext(tenant.With(r.Context(), "a"))
}

// Other is in the same package, but the entry names ServeHTTP only: refused.
func (h *Handler) Other(r *http.Request) *http.Request {
	return r.WithContext(tenant.With(r.Context(), "b"))
}

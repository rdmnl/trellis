package httpapi

import (
	"net/http"

	"example.com/fx/internal/modules/orders/internal/adapter/httpapi/oapi"
	"example.com/fx/internal/modules/orders/internal/app"
)

type Handler struct{ svc *app.Service }

func New(svc *app.Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { _ = oapi.Order{} }

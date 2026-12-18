package httpapi

import "example.com/fx/internal/modules/orders/internal/app"

func Build() *Handler { return &Handler{svc: app.New(nil)} }

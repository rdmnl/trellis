package assembly

import (
	"context"

	"example.com/fx/internal/modules/orders/internal/app"
)

type inner struct{ Svc *app.Service }

func (i *inner) Give() *app.Service { return i.Svc }

type service = app.Service

// Fields and methods of an embedded field are the struct's own, whatever the
// embedded type's name: the root reaches the app service through all three.
type ByField struct{ *inner }

type ByAlias struct{ *service }

// Reach is what the root could then do.
func Reach(ctx context.Context) error {
	_ = ByField{}.Svc
	return ByAlias{}.Place(ctx)
}

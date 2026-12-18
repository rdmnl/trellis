package orders

import "context"

type OrderPaid struct{ ID string }

type Lookup interface {
	Customer(ctx context.Context, id string) (string, error)
}

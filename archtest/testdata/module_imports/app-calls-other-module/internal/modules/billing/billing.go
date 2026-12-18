package billing

import (
	"context"
	"errors"

	"example.com/fx/internal/kernel/money"
)

var ErrDeclined = errors.New("declined")

type Service interface {
	Charge(ctx context.Context, m money.Money) (string, error)
}

type Invoice struct{ ID string }

func (i Invoice) String() string { return i.ID }

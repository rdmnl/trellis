package domain

import (
	"example.com/fx/internal/kernel/money"
	"fmt"
)

func Describe(m money.Money) string {
	x := 1
	x = 2
	return fmt.Sprintf("%d %s", m.Amount, x)
}

func unused() {}

package domain

import (
	"example.com/fx/internal/kernel/money/_old"
	"example.com/fx/internal/kernel/money/testdata/evil"
)

type Order struct{ ID string }

// Cancel gives up on the order.
func Cancel() int {
	evil.Stop()
	return old.Rate
}

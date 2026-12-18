package moneytest

import (
	"testing"

	"example.com/fx/internal/kernel/money"
)

func Zero(t *testing.T) money.Money { t.Helper(); return money.Money{} }

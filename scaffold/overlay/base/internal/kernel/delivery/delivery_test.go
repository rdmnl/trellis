package delivery_test

import (
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
)

func TestID(t *testing.T) {
	if _, ok := delivery.ID(t.Context()); ok {
		t.Error("a new context names a delivery")
	}
	if id, ok := delivery.ID(delivery.With(t.Context(), "orders/42")); !ok || id != "orders/42" {
		t.Errorf("ID = %q, %v", id, ok)
	}
	if _, ok := delivery.ID(delivery.With(t.Context(), "")); ok {
		t.Error("an empty ID names a delivery")
	}
}

func TestAttempt(t *testing.T) {
	if _, _, ok := delivery.Attempt(t.Context()); ok {
		t.Error("a new context names an attempt")
	}
	if n, of, ok := delivery.Attempt(delivery.WithAttempt(t.Context(), 3, 4)); !ok || n != 3 || of != 4 {
		t.Errorf("Attempt = %d of %d, %v", n, of, ok)
	}
}

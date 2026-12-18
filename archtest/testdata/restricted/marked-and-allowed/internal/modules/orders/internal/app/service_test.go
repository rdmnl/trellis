package app

import (
	"os"
	"testing"

	"example.com/fx/internal/kernel/tenant"
)

func TestPlace(t *testing.T) { _ = os.Getenv("X") }

// The Tests pattern allows test code here to set a tenant.
func TestTenant(t *testing.T) {
	if tenant.From(tenant.With(t.Context(), "a")) != "a" {
		t.Fatal("no tenant")
	}
}

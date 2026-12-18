package httpapi

import (
	"context"
	"testing"

	"example.com/fx/internal/kernel/tenant"
)

// No Tests pattern names this package: refused.
func TestHandler(t *testing.T) { _ = tenant.With(context.Background(), "a") }

package tenant_test

import (
	"testing"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
)

func TestWith(t *testing.T) {
	ctx := t.Context()
	if _, ok := tenant.From(ctx); ok {
		t.Error("a new context names a tenant")
	}
	a, b := uuid.NewV7(), uuid.NewV7()
	inA := tenanttest.With(ctx, a)
	if id, ok := tenant.From(inA); !ok || id != a {
		t.Errorf("With(a): From = %v, %v", id, ok)
	}
	if id, _ := tenant.From(tenanttest.With(inA, b)); id != b {
		t.Errorf("With(b) inside With(a): From = %v, want b", id)
	}
	if _, ok := tenant.From(tenanttest.With(inA, uuid.UUID{})); ok {
		t.Error("the zero ID names a tenant")
	}
}

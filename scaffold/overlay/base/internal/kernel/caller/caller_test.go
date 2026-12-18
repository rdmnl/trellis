package caller

import (
	"context"
	"testing"
)

func TestWithAndFrom(t *testing.T) {
	if _, ok := From(t.Context()); ok {
		t.Error("a context without a caller has one")
	}
	scopes := []Scope{"orders:read"}
	ctx := With(t.Context(), Caller{Subject: "user-1", Scopes: scopes})
	scopes[0] = "orders:admin"
	c, ok := From(ctx)
	if !ok || c.Subject != "user-1" {
		t.Fatalf("From = %+v, %v; want user-1", c, ok)
	}
	if !c.Has("orders:read") || c.Has("orders:admin") {
		t.Errorf("scopes %v: changing the slice given to With changed the caller", c.Scopes)
	}
	c.Scopes[0] = "orders:admin"
	if again, _ := From(ctx); again.Has("orders:admin") {
		t.Error("changing the scopes From returned changed the caller")
	}
	if _, ok := From(context.WithoutCancel(ctx)); !ok {
		t.Error("a derived context lost the caller")
	}
}

func TestOrigin(t *testing.T) {
	ctx := With(t.Context(), Caller{Subject: "user-1"})
	if _, ok := Origin(ctx); ok {
		t.Error("a request has an origin")
	}
	if who, ok := Origin(WithOrigin(t.Context(), "user-1")); !ok || who != "user-1" {
		t.Errorf("Origin = %q, %v; want user-1", who, ok)
	}
	if _, ok := From(WithOrigin(t.Context(), "user-1")); ok {
		t.Error("an origin is a caller")
	}
}

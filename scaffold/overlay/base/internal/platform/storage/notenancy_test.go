//go:build !tenancy

package storage_test

import (
	"context"
	"slices"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage/storagetest"
)

type contextT = context.Context

func inTenant(t *testing.T) context.Context { return t.Context() }

// TestKeys: without tenancy, a module's objects are under its name.
func TestKeys(t *testing.T) {
	scoped := storagetest.URL(t)
	c, err := storage.Open(t.Context(), scoped)
	if err != nil {
		t.Fatal(err)
	}
	put(t, c.Module("docs", nil), t.Context(), "a/x.txt", "x")
	put(t, c.Module("billing", nil), t.Context(), "a/x.txt", "y")
	if keys := storagetest.Keys(t, scoped); !slices.Equal(keys, []string{"billing/a/x.txt", "docs/a/x.txt"}) {
		t.Errorf("keys %q", keys)
	}
	if got := get(t, c.Module("docs", nil), t.Context(), "a/x.txt"); got != "x" {
		t.Errorf("docs read %q, billing's object", got)
	}
}

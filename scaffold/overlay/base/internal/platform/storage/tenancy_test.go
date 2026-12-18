//go:build tenancy

package storage_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage/storagetest"
)

type contextT = context.Context

func inTenant(t *testing.T) context.Context { return tenanttest.With(t.Context(), uuid.NewV7()) }

// TestTenantsKeptApart: a tenant's objects are under its ID, which the
// module never writes; another tenant's are not reachable, and a name of
// no tenant is one the module declared global, or an error.
func TestTenantsKeptApart(t *testing.T) {
	scoped := storagetest.URL(t)
	c, err := storage.Open(t.Context(), scoped)
	if err != nil {
		t.Fatal(err)
	}
	b := c.Module("docs", map[string]string{"templates/": "the documents' templates", "logo.png": "the service's logo"})
	a, z := uuid.NewV7(), uuid.NewV7()
	inA, inZ := tenanttest.With(t.Context(), a), tenanttest.With(t.Context(), z)
	put(t, b, inA, "report.txt", "a's")
	put(t, b, inA, "notes/1.txt", "a's note")
	put(t, b, inZ, "report.txt", "z's")
	put(t, b, t.Context(), "templates/invoice.txt", "template")
	put(t, b, inA, "logo.png", "logo") // global, whatever the tenant

	want := []string{
		"docs/" + a.String() + "/notes/1.txt",
		"docs/" + a.String() + "/report.txt",
		"docs/" + z.String() + "/report.txt",
		"docs/_global/logo.png",
		"docs/_global/templates/invoice.txt",
	}
	slices.Sort(want)
	if keys := storagetest.Keys(t, scoped); !slices.Equal(keys, want) {
		t.Errorf("keys\n%q\nwant\n%q", keys, want)
	}
	if got := get(t, b, inZ, "report.txt"); got != "z's" {
		t.Errorf("tenant z read %q", got)
	}
	if got := get(t, b, inZ, "templates/invoice.txt"); got != "template" {
		t.Errorf("a global object read in a tenant: %q", got)
	}
	var listed []string
	for info, err := range b.List(inZ, "") {
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, info.Name)
	}
	if !slices.Equal(listed, []string{"report.txt"}) {
		t.Errorf("tenant z lists %q", listed)
	}
	if err := b.Put(t.Context(), "report.txt", strings.NewReader(""), 0, ""); !errors.Is(err, storage.ErrNoTenant) {
		t.Errorf("an undeclared object of no tenant: %v, want ErrNoTenant", err)
	}
	for range b.List(t.Context(), "") {
		break
	}
	if _, err := b.PresignGet(t.Context(), "report.txt", 60e9, storage.GetOptions{}); !errors.Is(err, storage.ErrNoTenant) {
		t.Errorf("a link to an undeclared object of no tenant: %v", err)
	}

	n, err := b.DeleteAll(inA)
	if err != nil || n != 2 {
		t.Fatalf("DeleteAll(a) = %d, %v; want a's 2", n, err)
	}
	if _, err := b.DeleteAll(t.Context()); !errors.Is(err, storage.ErrNoTenant) {
		t.Errorf("DeleteAll of no tenant = %v", err)
	}
	want = []string{"docs/" + z.String() + "/report.txt", "docs/_global/logo.png", "docs/_global/templates/invoice.txt"}
	slices.Sort(want)
	if keys := storagetest.Keys(t, scoped); !slices.Equal(keys, want) {
		t.Errorf("after DeleteAll(a): %q, want z's and the globals", keys)
	}
}

// TestDeleteAllAbortsUploads: a tenant's delete aborts its uploads in
// parts too, and leaves another tenant's.
func TestDeleteAllAbortsUploads(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	a, other := inTenant(t), inTenant(t)
	for _, ctx := range []context.Context{a, other} {
		if _, err := b.StartUpload(ctx, "rec.mp4", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.DeleteAll(a); err != nil {
		t.Fatal(err)
	}
	if n, err := b.OpenUploads(a, ""); err != nil || n != 0 {
		t.Errorf("a's uploads open after its delete: %d, %v", n, err)
	}
	if n, err := b.OpenUploads(other, ""); err != nil || n != 1 {
		t.Errorf("the other tenant's uploads: %d, %v; want 1", n, err)
	}
}

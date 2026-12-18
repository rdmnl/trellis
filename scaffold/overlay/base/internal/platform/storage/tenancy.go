//go:build tenancy

package storage

import (
	"context"
	"strings"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
)

// With tenancy, an object's key is <module>/<tenant>/<name>, the tenant
// the context's, or <module>/_global/<name> for a global object the module
// declares. A name of no tenant the module has not declared global is an
// error (ErrNoTenant), never a key outside every tenant.

// scope returns the key prefix of name in ctx.
func (b *Bucket) scope(ctx context.Context, name string) (string, error) {
	if b.isGlobal(name) {
		return b.c.prefix + b.module + "/" + GlobalSegment + "/", nil
	}
	id, ok := tenant.From(ctx)
	if !ok {
		return "", ErrNoTenant
	}
	return b.c.prefix + b.module + "/" + id.String() + "/", nil
}

// DeleteAll removes every object of ctx's tenant in the module, and aborts
// every upload in parts the tenant left open: when the tenant is deleted,
// or its retention ends. It returns how many objects it removed. The
// module's global objects are not the tenant's: they stay. In a versioned
// bucket a delete only hides an object (Audit).
func (b *Bucket) DeleteAll(ctx context.Context) (int, error) {
	id, ok := tenant.From(ctx)
	if !ok {
		return 0, ErrNoTenant
	}
	return b.c.deleteUnder(ctx, b.c.prefix+b.module+"/"+id.String()+"/")
}

// isGlobal reports whether name is one of the module's declared global
// objects.
func (b *Bucket) isGlobal(name string) bool {
	for g := range b.global {
		if name == g || strings.HasSuffix(g, "/") && strings.HasPrefix(name, g) {
			return true
		}
	}
	return false
}

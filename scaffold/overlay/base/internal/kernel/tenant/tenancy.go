// Package tenant says which tenant the work a context is for belongs to.
// The service keeps tenants apart in the database: a table with a <Name>_id
// column shows a query only the rows of the tenant its context names, and a
// context that names none sees no rows. No context of the running service
// sees every tenant's rows: only cmd/migrate's login can.
//
// The auth middleware sets the tenant of a request from its token; a job
// or an event's handler runs in the tenant it was queued or published in,
// and a per-tenant job (scaffold job --per-tenant) runs once in each.
// Setting the tenant (With) is restricted (rules.md rule 23): each use
// outside the platform is an entry, with why, in the repository's
// Restricted table.
package tenant

import (
	"context"
	"uuid"
)

// idKey is the key of the context value naming the tenant.
type idKey struct{}

// With returns ctx for the work of tenant id: the rows of tenant id, and
// only those. The zero ID names no tenant. Only the platform calls it, and
// the code a Restricted entry allows.
func With(ctx context.Context, id uuid.UUID) context.Context {
	return context.WithValue(ctx, idKey{}, id)
}

// From returns the tenant ctx is for. ok is false when ctx names none.
func From(ctx context.Context) (id uuid.UUID, ok bool) {
	id, _ = ctx.Value(idKey{}).(uuid.UUID)
	return id, id != uuid.UUID{}
}

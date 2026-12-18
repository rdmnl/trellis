package tenant

import "context"

type key struct{}

type all struct{}

// With sets the tenant: restricted.
func With(ctx context.Context, id string) context.Context { return context.WithValue(ctx, key{}, id) }

// From is free to use.
func From(ctx context.Context) string {
	id, _ := ctx.Value(key{}).(string)
	return id
}

// All bypasses the tenant: restricted. It uses With in its own package,
// which rule 23 leaves alone.
func All(ctx context.Context) context.Context { return context.WithValue(With(ctx, ""), all{}, true) }

type Guard struct{}

// Open is a restricted method.
func (g *Guard) Open() {}

// Missing is not restricted; the table names one that does not exist.

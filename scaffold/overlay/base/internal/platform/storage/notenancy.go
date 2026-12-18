//go:build !tenancy

package storage

import "context"

// The service keeps no tenants apart (scaffold enable tenancy): an
// object's key is <module>/<name>.

// scope returns the key prefix of name in ctx.
func (b *Bucket) scope(context.Context, string) (string, error) {
	return b.c.prefix + b.module + "/", nil
}

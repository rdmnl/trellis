//go:build !tenancy

package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The service keeps no tenants apart (scaffold enable tenancy): a checkout
// sets a connection's module alone, and work carries nothing but its trace
// into jobs and events.

// session is what a connection is set to for the work of a context: here,
// nothing.
type session struct{}

func sessionOf(context.Context) session { return session{} }

func (session) String() string { return "the service" }

func (session) settings() []string { return nil }

func migrating(context.Context, *pgx.Conn) error { return nil }

func prepareTenancy(context.Context, pgx.Tx, string) error { return nil }

func acrossTenants(_ context.Context, _ *pgx.Conn, _ string, apply func() error) error {
	return apply()
}

func enforceTenancy(context.Context, *pgx.Conn, string, Tables) error { return nil }

// Carried is what a job or an event records of the context it was queued
// or published in: here, nothing.
type Carried struct{}

// CarriedBy returns what work queued or published in ctx carries.
func CarriedBy(context.Context) Carried { return Carried{} }

func restore(ctx context.Context, _ Carried) (context.Context, error) { return ctx, nil }

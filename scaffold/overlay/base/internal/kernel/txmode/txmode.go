// Package txmode asks the transaction the next Tx.Do begins for an
// isolation level stronger than the database's default (READ COMMITTED),
// or for read only. A report that reads several statements from one
// snapshot of the data begins its transaction as
//
//	err := s.ports.Tx.Do(txmode.ReadOnlySnapshot(ctx), func(ctx context.Context) error { … })
//
// Tx.Do takes the mode off the ctx it gives fn, so a call fn makes into
// another module begins that module's transactions in the default mode.
package txmode

import (
	"context"
	"time"
)

// Isolation is a transaction's isolation level.
type Isolation string

// The isolation levels Tx.Do begins a transaction with.
const (
	// ReadCommitted is the database's default: each statement sees what
	// was committed when it began.
	ReadCommitted Isolation = ""
	// RepeatableRead has every statement see one snapshot, taken at the
	// transaction's first.
	RepeatableRead Isolation = "repeatable read"
	// Serializable is RepeatableRead whose commit fails when a concurrent
	// transaction made its reads stale: the caller tries again.
	Serializable Isolation = "serializable"
)

// Mode is what a transaction begins with: its isolation, whether it only
// reads, and how long each of its statements may run.
type Mode struct {
	Isolation Isolation
	ReadOnly  bool
	// StatementTimeout, when over 0, is how long each statement of the
	// transaction may run, in place of the service's limit
	// (DATABASE_STATEMENT_TIMEOUT): for a job's scan known to take longer.
	StatementTimeout time.Duration
}

// modeKey is the key of the context value holding the mode.
type modeKey struct{}

// With returns ctx asking the transaction the next Tx.Do begins for m. The
// zero Mode asks for the default.
func With(ctx context.Context, m Mode) context.Context {
	return context.WithValue(ctx, modeKey{}, m)
}

// ReadOnlySnapshot returns ctx asking for a read-only transaction whose
// statements all see one snapshot.
func ReadOnlySnapshot(ctx context.Context) context.Context {
	return With(ctx, Mode{Isolation: RepeatableRead, ReadOnly: true})
}

// From returns the mode ctx asks for; ok is false for the default.
func From(ctx context.Context) (m Mode, ok bool) {
	m, _ = ctx.Value(modeKey{}).(Mode)
	return m, m != Mode{}
}

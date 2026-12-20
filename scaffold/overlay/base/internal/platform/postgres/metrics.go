package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// measureTimeout bounds the query of a metric read from the database, each
// time metrics are exported.
const measureTimeout = 5 * time.Second

// measure records the pool's metrics, for each of its parts (pool.part:
// requests or background), until the function it returns is called:
//
//   - db.client.connection.count: the connections, by state (used, idle);
//   - db.client.connection.max: how many there may be;
//   - db.client.connection.waits: how many times work waited for a
//     connection, or for its turn to begin a transaction (DB.hold);
//   - db.client.connection.wait_duration: how long it waited, in all.
func (p *Pool) measure() (func() error, error) {
	m := otel.Meter(tracerName)
	count, err1 := m.Int64ObservableUpDownCounter("db.client.connection.count", metric.WithUnit("{connection}"),
		metric.WithDescription("Connections to PostgreSQL, by part of the pool and state."))
	most, err2 := m.Int64ObservableUpDownCounter("db.client.connection.max", metric.WithUnit("{connection}"),
		metric.WithDescription("The most connections a part of the pool may have."))
	waits, err3 := m.Int64ObservableCounter("db.client.connection.waits", metric.WithUnit("{wait}"),
		metric.WithDescription("Times work waited for a connection, or to begin a transaction."))
	waited, err4 := m.Float64ObservableCounter("db.client.connection.wait_duration", metric.WithUnit("s"),
		metric.WithDescription("How long work waited for a connection, or to begin a transaction, in all."))
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	reg, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for _, part := range []struct {
			name string
			pool *pgxpool.Pool
			held *places
		}{{"requests", p.pool, p.held}, {"background", p.bg, p.bgHeld}} {
			if part.pool == nil {
				continue
			}
			s, name := part.pool.Stat(), attribute.String("pool.part", part.name)
			o.ObserveInt64(count, int64(s.AcquiredConns()), metric.WithAttributes(name, attribute.String("state", "used")))
			o.ObserveInt64(count, int64(s.IdleConns()), metric.WithAttributes(name, attribute.String("state", "idle")))
			o.ObserveInt64(most, int64(s.MaxConns()), metric.WithAttributes(name))
			o.ObserveInt64(waits, s.EmptyAcquireCount()+part.held.waits.Load(), metric.WithAttributes(name))
			o.ObserveFloat64(waited, (s.EmptyAcquireWaitTime() + time.Duration(part.held.waited.Load())).Seconds(), metric.WithAttributes(name))
		}
		return nil
	}, count, most, waits, waited)
	if err != nil {
		return nil, err
	}
	return reg.Unregister, nil
}

// measureOutbox records how many events wait in the outbox of db's module
// (outbox.events), how long the oldest has (outbox.oldest_wait), and how
// many are parked after failing every attempt (outbox.parked), until
// the function it returns is called. Every process relaying says the same:
// take the greatest, not the sum.
func measureOutbox(ctx context.Context, db *DB) (func() error, error) {
	m := otel.Meter(tracerName)
	events, err1 := m.Int64ObservableGauge("outbox.events", metric.WithUnit("{event}"),
		metric.WithDescription("Events recorded and not delivered yet, by module."))
	oldest, err2 := m.Float64ObservableGauge("outbox.oldest_wait", metric.WithUnit("s"),
		metric.WithDescription("How long the oldest event not delivered yet has waited, by module."))
	parked, err3 := m.Int64ObservableGauge("outbox.parked", metric.WithUnit("{event}"),
		metric.WithDescription("Events whose every delivery failed, no longer tried, by module."))
	if err := errors.Join(err1, err2, err3); err != nil {
		return nil, err
	}
	module := metric.WithAttributes(attribute.String("module", db.module))
	reg, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(Untraced(ctx), measureTimeout)
		defer cancel()
		var n, p int64
		var wait float64
		if err := db.QueryRow(ctx, "SELECT count(*) FILTER (WHERE attempts < $1), "+
			"coalesce(extract(epoch FROM now() - min(recorded_at) FILTER (WHERE attempts < $1)), 0)::float8, "+
			"count(*) FILTER (WHERE attempts >= $1) FROM outbox", RelayAttempts).Scan(&n, &wait, &p); err != nil {
			return err
		}
		o.ObserveInt64(events, n, module)
		o.ObserveFloat64(oldest, wait, module)
		o.ObserveInt64(parked, p, module)
		return nil
	}, events, oldest, parked)
	if err != nil {
		return nil, err
	}
	return reg.Unregister, nil
}

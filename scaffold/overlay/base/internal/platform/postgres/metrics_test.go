package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/txmode"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry/telemetrytest"
)

// TestPoolMetrics: the pool says, for each of its parts, how many
// connections it has and may have, and how long work waited for one or to
// begin a transaction.
func TestPoolMetrics(t *testing.T) {
	rec := telemetrytest.Record(t)
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	pool, err := postgres.OpenFor(t.Context(), sized(t, logins.Service, 5), postgres.Uses{Requests: true, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	tx := postgres.NewTx(pool.Module("m"))
	open, end, done := make(chan struct{}), make(chan struct{}), make(chan error, 3)
	for range 2 { // as many as the requests' part, of 3, begins at once
		go func() {
			done <- tx.Do(t.Context(), func(context.Context) error { open <- struct{}{}; <-end; return nil })
		}()
		<-open
	}
	if n := rec.Value(t, "db.client.connection.count", "pool.part", "requests", "state", "used"); n != 2 {
		t.Errorf("%v connections of requests in use, want 2", n)
	}
	for part, want := range map[string]float64{"requests": 3, "background": 2} {
		if n := rec.Value(t, "db.client.connection.max", "pool.part", part); n != want {
			t.Errorf("%s may have %v connections, want %v", part, n, want)
		}
	}
	before := rec.Value(t, "db.client.connection.wait_duration", "pool.part", "requests")
	go func() { done <- tx.Do(t.Context(), func(context.Context) error { return nil }) }()
	time.Sleep(300 * time.Millisecond)
	close(end)
	for range 3 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if d := rec.Value(t, "db.client.connection.wait_duration", "pool.part", "requests") - before; d < 0.2 {
		t.Errorf("a transaction that waited 0.3s for its turn added %vs", d)
	}
}

// TestOutboxMetrics: a relay says how many events wait, and how long the
// oldest has.
func TestOutboxMetrics(t *testing.T) {
	rec := telemetrytest.Record(t)
	db := postgrestest.New(t, "m", fstest.MapFS{})
	for range 3 {
		if err := postgres.Enqueue(t.Context(), db, "Happened", 1); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(t.Context(), "UPDATE outbox SET recorded_at = now() - interval '90 seconds' WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	delivering, stopped, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, _ string, _ []byte) error {
			select {
			case delivering <- struct{}{}:
			case <-ctx.Done():
			}
			<-stopped
			return errors.New("stopped")
		})
	}()
	<-delivering
	if n := rec.Value(t, "outbox.events", "module", "m"); n != 3 {
		t.Errorf("%v events wait, want 3", n)
	}
	if s := rec.Value(t, "outbox.oldest_wait", "module", "m"); s < 89 || s > 120 {
		t.Errorf("the oldest event has waited %vs, want about 90", s)
	}
	cancel()
	close(stopped)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TestTimeouts: PostgreSQL ends a request's statement, and one of
// background work, each at its own limit, and a transaction left idle; a
// transaction may ask for longer; a limit the URL sets stays.
func TestTimeouts(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	open := func(url string) *postgres.DB {
		pool, err := postgres.OpenFor(t.Context(), url, postgres.Uses{Requests: true, Background: true,
			Timeouts: postgres.Timeouts{Statement: 200 * time.Millisecond, Background: 1200 * time.Millisecond, IdleTransaction: 300 * time.Millisecond}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool.Module("m")
	}
	db := open(logins.Service)
	sleep := func(ctx context.Context, q postgres.Querier) error {
		_, err := q.Exec(ctx, "SELECT pg_sleep(0.6)")
		return err
	}
	if err := sleep(t.Context(), db); err == nil || !strings.Contains(err.Error(), "statement timeout") {
		t.Errorf("a request's statement over its limit: %v", err)
	}
	if err := sleep(postgres.Background(t.Context()), db); err != nil {
		t.Errorf("a statement of background work within its limit: %v", err)
	}
	longer := txmode.With(t.Context(), txmode.Mode{StatementTimeout: 5 * time.Second})
	if err := postgres.NewTx(db).Do(longer, func(ctx context.Context) error { return sleep(ctx, postgres.On(ctx, db)) }); err != nil {
		t.Errorf("a statement in a transaction that asked for longer: %v", err)
	}
	if err := sleep(t.Context(), db); err == nil {
		t.Error("the longer limit of a transaction outlived it")
	}
	err := postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
		time.Sleep(600 * time.Millisecond)
		_, err := postgres.On(ctx, db).Exec(ctx, "SELECT 1")
		return err
	})
	if err == nil {
		t.Error("a transaction left idle over its limit went on")
	}
	if err := sleep(t.Context(), open(logins.Service+"&statement_timeout=5000")); err != nil {
		t.Errorf("a limit the URL sets is not kept: %v", err)
	}
}

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/txmode"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

func count(t *testing.T, db postgres.Querier, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestTxCommitsRowsAndEventsTogether(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{"00001_t.sql": {Data: []byte(
		"-- +goose Up\nCREATE TABLE t (n int);\n-- +goose Down\nDROP TABLE t;\n")}},
		postgrestest.Global(map[string]string{"t": "a test table of no tenant"}))
	tx := postgres.NewTx(db)
	write := func(ctx context.Context) error {
		if _, err := postgres.On(ctx, db).Exec(ctx, "INSERT INTO t VALUES (1)"); err != nil {
			return err
		}
		return postgres.Enqueue(ctx, db, "Happened", map[string]int{"n": 1})
	}
	boom := errors.New("boom")
	err := tx.Do(t.Context(), func(ctx context.Context) error {
		if err := write(ctx); err != nil {
			return err
		}
		return tx.Do(ctx, func(context.Context) error { return boom }) // joins, then fails
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do = %v, want boom", err)
	}
	if count(t, db, "t") != 0 || count(t, db, "outbox") != 0 {
		t.Fatal("a failed transaction left rows or events behind")
	}
	if err := tx.Do(t.Context(), write); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "t") != 1 || count(t, db, "outbox") != 1 {
		t.Fatal("a committed transaction lost its row or its event")
	}

	ctx, cancel := context.WithCancel(t.Context())
	var got []string
	err = postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(_ context.Context, _ int64, event string, payload []byte) error {
		got = append(got, event+" "+string(payload))
		cancel()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != `Happened {"n": 1}` {
		t.Errorf("relayed %q", got)
	}
	if count(t, db, "outbox") != 0 {
		t.Error("the relay kept a delivered event")
	}
}

func TestRelayKeepsWhatFailsToDeliver(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	for range 2 {
		if err := postgres.Enqueue(t.Context(), db, "Happened", struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0
	err := postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(context.Context, int64, string, []byte) error {
		calls++
		if calls == 2 {
			cancel()
			return errors.New("subscriber down")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "outbox"); n != 1 {
		t.Errorf("%d events left in the outbox, want the 1 that failed", n)
	}
}

// TestRelayRetriesInOrderThenParks: an event that cannot be delivered waits
// to be tried again, with its error, and the events after it wait with it,
// in order; at its last attempt it is parked, and those after it go on.
func TestRelayRetriesInOrderThenParks(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	for _, name := range []string{"Broken", "Happened", "Happened"} {
		if err := postgres.Enqueue(t.Context(), db, name, struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	relay := func() (order []string) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		err := postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(_ context.Context, _ int64, event string, _ []byte) error {
			order = append(order, event)
			if event == "Broken" {
				return errors.New("no such event")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return order
	}
	// Tried at once, then after 1 s, 2 s, …: within 2 s, at most twice,
	// and nothing after it.
	if order := relay(); len(order) == 0 || slices.Contains(order, "Happened") {
		t.Errorf("delivered %v, want Broken tried and the events after it waiting", order)
	}
	var attempts int
	var lastError string
	if err := db.QueryRow(t.Context(), "SELECT attempts, last_error FROM outbox WHERE event = 'Broken'").Scan(&attempts, &lastError); err != nil {
		t.Fatal(err)
	}
	if attempts < 1 || !strings.Contains(lastError, "no such event") {
		t.Errorf("Broken: %d attempts, last error %q", attempts, lastError)
	}

	// Its last attempt parks it, and the rest go on.
	if _, err := db.Exec(t.Context(), "UPDATE outbox SET attempts = $1, retry_at = '-infinity' WHERE event = 'Broken'", postgres.RelayAttempts-1); err != nil {
		t.Fatal(err)
	}
	if order := relay(); !slices.Equal(order, []string{"Broken", "Happened", "Happened"}) {
		t.Errorf("delivered %v, want Broken once more, then the rest", order)
	}
	if order := relay(); len(order) != 0 {
		t.Errorf("delivered %v once Broken was parked, want nothing", order)
	}
	if n := count(t, db, "outbox"); n != 1 {
		t.Errorf("%d events left in the outbox, want the parked one", n)
	}
}

// TestRelayKeepsWhatItDelivered: a round of deliveries so slow that it
// would outlast a statement's time still keeps what it delivered, so a
// backlog drains, each event delivered once.
func TestRelayKeepsWhatItDelivered(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	const events = 100
	err := postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
		for range events {
			if err := postgres.Enqueue(ctx, db, "Happened", struct{}{}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	seen := map[int64]int{}
	err = postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(_ context.Context, id int64, _ string, _ []byte) error {
		time.Sleep(110 * time.Millisecond) // all of them: 11s
		if seen[id]++; len(seen) == events {
			cancel()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "outbox"); n != 0 || len(seen) != events {
		t.Errorf("%d events left in the outbox, %d of %d delivered", n, len(seen), events)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("event %d was delivered %d times", id, n)
		}
	}
}

// TestCopyAndBatch: sqlc's :copyfrom and :batch queries run on On's
// Querier, in the transaction when there is one.
func TestCopyAndBatch(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{"00001_t.sql": {Data: []byte("-- +goose Up\nCREATE TABLE t (n int);\n")}},
		postgrestest.Global(map[string]string{"t": "a test table"}))
	boom := errors.New("boom")
	for _, fail := range []error{nil, boom} {
		err := postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
			q := postgres.On(ctx, db)
			if n, err := q.CopyFrom(ctx, pgx.Identifier{"t"}, []string{"n"}, pgx.CopyFromRows([][]any{{1}, {2}})); err != nil || n != 2 {
				return fmt.Errorf("CopyFrom = %d, %w", n, err)
			}
			b := &pgx.Batch{}
			b.Queue("INSERT INTO t VALUES ($1)", 3)
			if err := q.SendBatch(ctx, b).Close(); err != nil {
				return err
			}
			return fail
		})
		if !errors.Is(err, fail) {
			t.Fatal(err)
		}
		if n := count(t, db, "t"); n != 3 {
			t.Errorf("%d rows, want the 3 of the transaction that committed", n)
		}
	}
}

// TestRelayStopsWithEventsWaiting: told to stop with events still in the
// outbox, before a round or in the middle of one, a relay delivers no more,
// ends at once, and leaves the rest for the next start.
func TestRelayStopsWithEventsWaiting(t *testing.T) {
	for _, after := range []int{0, 1, 3} {
		db := postgrestest.New(t, "m", fstest.MapFS{})
		for range 5 {
			if err := postgres.Enqueue(t.Context(), db, "Happened", struct{}{}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		var delivered atomic.Int64
		if after == 0 {
			// The stop comes while the relay waits to begin its round.
			release := make(chan struct{})
			held := make(chan struct{})
			go func() {
				defer close(held)
				if err := postgres.NewTx(db).Do(postgres.Background(t.Context()), func(ctx context.Context) error {
					_, err := postgres.On(ctx, db).Exec(ctx, "SELECT 1")
					stop()
					<-release
					return err
				}); err != nil {
					t.Error(err)
				}
			}()
			<-ctx.Done()
			defer func() { <-held }()
			defer close(release)
		}
		done := make(chan error, 1)
		go func() {
			done <- postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(context.Context, int64, string, []byte) error {
				if delivered.Add(1) == int64(after) {
					stop()
				}
				return nil
			})
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stopped after %d deliveries: %v", after, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("stopped after %d deliveries, with events waiting, the relay still runs", after)
		}
		if n := delivered.Load(); n != int64(after) {
			t.Errorf("%d events delivered, want the %d before the stop", n, after)
		}
		if n := count(t, db, "outbox"); n != 5-after {
			t.Errorf("stopped after %d deliveries: %d events wait, want %d", after, n, 5-after)
		}
	}
}

// TestRelayFinishesADelivery: the delivery under way when the service stops
// finishes, and its event is not delivered again; one that takes too long is
// cut short, and its event stays.
func TestRelayFinishesADelivery(t *testing.T) {
	for name, c := range map[string]struct {
		takes time.Duration
		left  int
	}{"soon": {300 * time.Millisecond, 1}, "too late": {time.Minute, 2}} {
		db := postgrestest.New(t, "m", fstest.MapFS{})
		for range 2 {
			if err := postgres.Enqueue(t.Context(), db, "Happened", struct{}{}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		start := time.Now()
		err := postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, _ string, _ []byte) error {
			stop()
			select {
			case <-time.After(c.takes):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
		if err != nil {
			t.Errorf("a delivery that ends %s: %v", name, err)
		}
		if n := count(t, db, "outbox"); n != c.left {
			t.Errorf("a delivery that ends %s: %d events left, want %d", name, n, c.left)
		}
		if took := time.Since(start); took > 8*time.Second {
			t.Errorf("a delivery that ends %s kept the relay %s", name, took)
		}
	}
}

func TestTraceCrossesTheOutbox(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })

	db := postgrestest.New(t, "m", fstest.MapFS{})
	ctx, span := otel.Tracer("test").Start(t.Context(), "request")
	if _, err := db.Exec(ctx, "-- name: Probe :exec\nSELECT 1"); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Enqueue(ctx, db, "Happened", struct{}{}); err != nil {
		t.Fatal(err)
	}
	span.End()

	rctx, cancel := context.WithCancel(t.Context())
	var delivered trace.SpanContext
	err := postgres.Relay(rctx, db, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, _ string, _ []byte) error {
		delivered = trace.SpanContextFromContext(ctx)
		cancel()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if delivered.TraceID() != span.SpanContext().TraceID() {
		t.Error("the delivery does not continue the trace the event was recorded in")
	}
	names := map[string]bool{}
	for _, s := range rec.Ended() {
		names[s.Name()] = true
	}
	for _, want := range []string{"Probe", "outbox deliver Happened"} {
		if !names[want] {
			t.Errorf("no span %q among %v", want, names)
		}
	}
}

// TestOnce: a message is handled once per consumer, with its ID in ctx; a
// failed handling, or one whose transaction rolls back, is not recorded;
// old messages are forgotten as new ones arrive.
func TestOnce(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	once := postgres.NewOnce(db)
	ctx := t.Context()
	var handled []string
	handle := func(ctx context.Context) error {
		id, _ := delivery.ID(ctx)
		handled = append(handled, id)
		return nil
	}
	for _, c := range []struct{ consumer, id string }{{"paid", "m-1"}, {"paid", "m-1"}, {"paid", "m-2"}, {"refunded", "m-1"}} {
		if err := once.Do(ctx, c.consumer, c.id, handle); err != nil {
			t.Fatal(err)
		}
	}
	if len(handled) != 3 || handled[0] != "m-1" || handled[1] != "m-2" || handled[2] != "m-1" {
		t.Errorf("handled %q, want m-1, m-2 (paid) and m-1 (refunded)", handled)
	}

	boom := errors.New("boom")
	if err := once.Do(ctx, "paid", "m-3", func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("Do with a failing handler = %v", err)
	}
	err := postgres.NewTx(db).Do(ctx, func(ctx context.Context) error {
		if err := once.Do(ctx, "paid", "m-4", handle); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("an outer transaction = %v", err)
	}
	handled = nil
	for _, id := range []string{"m-3", "m-4"} {
		if err := once.Do(ctx, "paid", id, handle); err != nil {
			t.Fatal(err)
		}
	}
	if len(handled) != 2 {
		t.Errorf("a failed handling, or one rolled back, was recorded: handled again %q", handled)
	}

	if _, err := db.Exec(ctx, "INSERT INTO "+postgres.Received+" (consumer, id, received_at) VALUES ('paid', 'old', now() - interval '8 days')"); err != nil {
		t.Fatal(err)
	}
	if err := once.Do(ctx, "paid", "m-5", handle); err != nil {
		t.Fatal(err)
	}
	var old int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM "+postgres.Received+" WHERE id = 'old'").Scan(&old); err != nil || old != 0 {
		t.Errorf("a message older than ReceivedFor is kept: %d, %v", old, err)
	}

	for _, c := range []struct{ consumer, id string }{{"", "m-6"}, {"paid", ""}} {
		if err := once.Do(ctx, c.consumer, c.id, handle); err == nil {
			t.Errorf("Do(%q, %q) accepted", c.consumer, c.id)
		}
	}
}

// TestOnceWhileAnotherIsHandled: a message being handled holds up no other
// of its consumer, though both find the same old messages to forget.
func TestOnceWhileAnotherIsHandled(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	once := postgres.NewOnce(db)
	if _, err := db.Exec(t.Context(), "INSERT INTO "+postgres.Received+
		" (consumer, id, received_at) SELECT 'paid', 'old-' || n, now() - interval '8 days' FROM generate_series(1, 5) n"); err != nil {
		t.Fatal(err)
	}
	err := once.Do(t.Context(), "paid", "m-1", func(context.Context) error {
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		return once.Do(ctx, "paid", "m-2", func(context.Context) error { return nil }) //nolint:contextcheck // not the handler's ctx: a transaction of its own
	})
	if err != nil {
		t.Fatalf("a message handled while another is: %v", err)
	}
	var left int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM "+postgres.Received+" WHERE id LIKE 'old-%'").Scan(&left); err != nil || left != 0 {
		t.Errorf("%d old messages are kept (%v)", left, err)
	}
}

// TestTxMode: the mode ctx asks for begins the transaction with it; fn's
// ctx asks for none; a Do joining a transaction may not ask for one.
func TestTxMode(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{"00001_t.sql": {Data: []byte("-- +goose Up\nCREATE TABLE t (n int);\n")}},
		postgrestest.Global(map[string]string{"t": "a test table"}))
	tx := postgres.NewTx(db)
	isolation := func(ctx context.Context) string {
		t.Helper()
		var level string
		if err := postgres.On(ctx, db).QueryRow(ctx, "SHOW transaction_isolation").Scan(&level); err != nil {
			t.Fatal(err)
		}
		return level
	}
	err := tx.Do(txmode.ReadOnlySnapshot(t.Context()), func(ctx context.Context) error {
		if level := isolation(ctx); level != "repeatable read" {
			t.Errorf("a snapshot's isolation: %s", level)
		}
		if _, ok := txmode.From(ctx); ok {
			t.Error("fn's ctx still asks for a mode")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = tx.Do(txmode.ReadOnlySnapshot(t.Context()), func(ctx context.Context) error {
		_, err := postgres.On(ctx, db).Exec(ctx, "INSERT INTO t VALUES (1)")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("a write in a read-only transaction: %v", err)
	}
	err = tx.Do(txmode.With(t.Context(), txmode.Mode{Isolation: txmode.Serializable}), func(ctx context.Context) error {
		if level := isolation(ctx); level != "serializable" {
			t.Errorf("a serializable transaction's isolation: %s", level)
		}
		_, err := postgres.On(ctx, db).Exec(ctx, "INSERT INTO t VALUES (2)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = tx.Do(t.Context(), func(ctx context.Context) error {
		if level := isolation(ctx); level != "read committed" {
			t.Errorf("the default isolation: %s", level)
		}
		return tx.Do(txmode.ReadOnlySnapshot(ctx), func(context.Context) error { return nil })
	})
	if err == nil || !strings.Contains(err.Error(), "outermost Do") {
		t.Errorf("a joined Do asking for a mode: %v", err)
	}
	if err := tx.Do(txmode.With(t.Context(), txmode.Mode{Isolation: "snapshot"}), func(context.Context) error { return nil }); err == nil {
		t.Error("an isolation that is no txmode constant was accepted")
	}
}

// TestLimits: uses within a key's limit are allowed, the next is refused
// until its window ends; keys count apart; a count is kept when the
// transaction around it rolls back; a new window starts afresh; ended
// windows are forgotten.
func TestLimits(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	limits := postgres.NewLimits(db)
	ctx := t.Context()
	take := func(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration) {
		t.Helper()
		ok, after, err := limits.Take(ctx, key, limit, window)
		if err != nil {
			t.Fatal(err)
		}
		return ok, after
	}
	for n := 1; n <= 2; n++ {
		if ok, _ := take(ctx, "failed:10.0.0.1", 2, time.Hour); !ok {
			t.Fatalf("use %d of 2 refused", n)
		}
	}
	ok, after := take(ctx, "failed:10.0.0.1", 2, time.Hour)
	if ok || after <= 0 || after > time.Hour {
		t.Errorf("a third use of 2: %v, retry after %s", ok, after)
	}
	if ok, _ := take(ctx, "failed:10.0.0.2", 2, time.Hour); !ok {
		t.Error("another key's first use refused")
	}

	boom := errors.New("boom")
	err := postgres.NewTx(db).Do(ctx, func(ctx context.Context) error {
		take(ctx, "rolled-back", 1, time.Hour)
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if ok, _ := take(ctx, "rolled-back", 1, time.Hour); ok {
		t.Error("a use counted in a rolled-back transaction was lost")
	}

	if ok, _ := take(ctx, "short", 1, time.Second); !ok {
		t.Fatal("a first use refused")
	}
	if ok, after := take(ctx, "short", 1, time.Second); !ok {
		time.Sleep(after + 50*time.Millisecond)
		if ok, _ := take(ctx, "short", 1, time.Second); !ok {
			t.Error("a use in a new window refused")
		}
	}

	if _, err := db.Exec(ctx, "INSERT INTO "+postgres.LimitCounts+" (key, used, window_end) VALUES ('old', 1, now() - interval '2 hours')"); err != nil {
		t.Fatal(err)
	}
	take(ctx, "any", 1, time.Hour)
	var old int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM "+postgres.LimitCounts+" WHERE key = 'old'").Scan(&old); err != nil || old != 0 {
		t.Errorf("a window ended hours ago is kept: %d, %v", old, err)
	}
	for _, c := range []struct {
		key    string
		limit  int
		window time.Duration
	}{{"", 1, time.Hour}, {"k", 0, time.Hour}, {"k", 1, time.Millisecond}} {
		if _, _, err := limits.Take(ctx, c.key, c.limit, c.window); err == nil {
			t.Errorf("Take(%q, %d, %s) accepted", c.key, c.limit, c.window)
		}
	}
}

// TestLimitsKeepsAKeyCountedAgain: a key whose window ended long ago, and
// that is used again as another use forgets such keys, keeps its new count.
func TestLimitsKeepsAKeyCountedAgain(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	ctx := t.Context()
	if _, err := db.Exec(ctx, "INSERT INTO "+postgres.LimitCounts+" (key, used, window_end) VALUES ('back', 5, now() - interval '2 hours')"); err != nil {
		t.Fatal(err)
	}
	// What Take does for the key's use, committed only once another use has
	// had time to find the key's window ended.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // committed below, unless the test failed
	if _, err := tx.Exec(ctx, "UPDATE "+postgres.LimitCounts+" SET used = 1, window_end = now() + interval '1 hour' WHERE key = 'back'"); err != nil {
		t.Fatal(err)
	}
	other := make(chan error, 1)
	go func() {
		_, _, err := postgres.NewLimits(db).Take(ctx, "other", 1, time.Hour)
		other <- err
	}()
	waited := false
	select {
	case err = <-other:
	case <-time.After(time.Second):
		waited = true
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if waited {
		t.Error("a use of one key waited for a use of another")
		err = <-other
	}
	if err != nil {
		t.Fatal(err)
	}
	var used int
	if err := db.QueryRow(ctx, "SELECT coalesce(sum(used), 0) FROM "+postgres.LimitCounts+" WHERE key = 'back'").Scan(&used); err != nil || used != 1 {
		t.Errorf("the key used again counts %d uses (%v), want 1", used, err)
	}
}

// TestPoolPing: the pool's own ping, GET /readyz's database check, needs no
// module; every other checkout for no module is still refused.
func TestPoolPing(t *testing.T) {
	logins := postgrestest.Database(t)
	pool := postgrestest.Open(t, logins.Service)
	for range 3 { // a new connection, then ones the pool keeps
		if err := pool.Ping(t.Context()); err != nil {
			t.Fatalf("Ping: %v", err)
		}
	}
	_, err := pool.Module("m").Pool().Exec(t.Context(), "SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "checked out for no module") {
		t.Errorf("a query for no module after Ping: %v, want it refused", err)
	}
}

// syncBuffer is a buffer logs are written to while the test reads them.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// TestRelayListener: an event another process records wakes the relay
// through the process's listener; with the listener's connection killed,
// the relay still finds events within RelayMaxInterval, and the listener
// reconnects by itself and wakes the relay again.
func TestRelayListener(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	db := postgrestest.Open(t, logins.Service).Module("m")
	admin, err := pgx.Connect(t.Context(), postgrestest.Admin(t, logins))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	logs := &syncBuffer{}
	got := make(chan time.Time, 16)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- postgres.Relay(ctx, db, slog.New(slog.NewTextHandler(logs, nil)), func(context.Context, int64, string, []byte) error {
			got <- time.Now()
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Relay: %v", err)
		}
	})

	// record records an event as Enqueue does in another process: with
	// the notification its commit sends.
	record := func() time.Time {
		t.Helper()
		if _, err := admin.Exec(t.Context(), "INSERT INTO m.outbox (event, payload) VALUES ('Happened', '{}'); SELECT pg_notify('outbox', 'm')"); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	}
	arrival := func(sent time.Time, within time.Duration) time.Duration {
		t.Helper()
		select {
		case at := <-got:
			return at.Sub(sent)
		case <-time.After(within):
			t.Fatalf("an event was not relayed within %s", within)
			return 0
		}
	}
	listener := func(not int32) int32 {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			var pid int32
			err := admin.QueryRow(t.Context(), "SELECT coalesce(max(pid), 0) FROM pg_stat_activity WHERE datname = current_database() AND query = 'LISTEN outbox' AND pid <> $1", not).Scan(&pid)
			if err != nil {
				t.Fatal(err)
			}
			if pid != 0 {
				return pid
			}
			if time.Now().After(deadline) {
				t.Fatalf("no listener after 30s:\n%s", logs.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	// viaNotification shows the listener woke the relay: with no ceiling,
	// a relay that found an event looks again 0.5, 1.5, 3.5 and 7.5s
	// later, so one recorded 4s on that arrives within a second came by
	// notification.
	viaNotification := func(what string) {
		t.Helper()
		postgres.SetRelayMaxWait(db, time.Hour)
		arrival(record(), 5*time.Second)
		time.Sleep(4 * time.Second)
		d := arrival(record(), 5*time.Second)
		t.Logf("%s: relayed %s after it was recorded", what, d)
		if d > time.Second {
			t.Errorf("%s: an event arrived %s after it was recorded; want a notification's, under a second", what, d)
		}
	}

	first := listener(0)
	viaNotification("listening")

	// The listener's connection killed, and kept away 20s: events arrive
	// by the relay's own looks, each within the 2s ceiling, also when
	// recorded while the relay waits at it.
	postgres.SetRelayMaxWait(db, postgres.RelayMaxInterval)
	postgres.SetListenerRetry(db, 20*time.Second)
	if _, err := admin.Exec(t.Context(), "SELECT pg_terminate_backend($1)", first); err != nil {
		t.Fatal(err)
	}
	for _, settle := range []time.Duration{4 * time.Second, 4700 * time.Millisecond, 5300 * time.Millisecond} {
		time.Sleep(settle) // looks 0.5, 1.5, 3.5s after the last event, then every 2s: at the ceiling
		var listening int
		if err := admin.QueryRow(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query = 'LISTEN outbox'").Scan(&listening); err != nil {
			t.Fatal(err)
		}
		if listening != 0 {
			t.Fatal("the listener came back before the test is done without it")
		}
		d := arrival(record(), 5*time.Second)
		t.Logf("listener gone: relayed %s after it was recorded", d)
		if d > 2500*time.Millisecond {
			t.Errorf("with the listener gone, an event arrived %s after it was recorded; want within the 2s ceiling", d)
		}
	}

	// It reconnects by itself, saying so, and wakes the relay again.
	second := listener(first)
	if !strings.Contains(logs.String(), "outbox listener") {
		t.Errorf("losing the listener logged nothing:\n%s", logs.String())
	}
	viaNotification("listening again")
	t.Logf("listener %d killed, %d listening again", first, second)
}

// TestRelaysLeaveAConnectionForDelivery: a relay holds a connection while
// it delivers, and the delivery takes another, as a subscriber queuing its
// inbox job does. Relays delivering at once never hold every connection of
// background work's part, so none waits on itself.
func TestRelaysLeaveAConnectionForDelivery(t *testing.T) {
	logins := postgrestest.Database(t)
	for _, m := range []string{"a", "b"} {
		if _, err := postgres.Migrate(t.Context(), logins, m, fstest.MapFS{}, postgres.Tables{}); err != nil {
			t.Fatal(err)
		}
	}
	// Three connections: one for requests, two for background work.
	pool, err := postgres.OpenFor(t.Context(), sized(t, logins.Service, 3), postgres.Uses{Requests: true, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	a, b := pool.Module("a"), pool.Module("b")
	for _, db := range []*postgres.DB{a, b} {
		if err := postgres.Enqueue(t.Context(), db, "Happened", struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inside := make(chan struct{}, 2)
	delivered := make(chan string, 2)
	relay := func(db, subscriber *postgres.DB) error {
		return postgres.Relay(ctx, db, slog.New(slog.DiscardHandler), func(ctx context.Context, _ int64, _ string, _ []byte) error {
			// Wait a little for the other relay to deliver too: without
			// the limit, each would now hold one of the two connections.
			inside <- struct{}{}
			deadline := time.After(300 * time.Millisecond)
			for len(inside) < 2 {
				select {
				case <-deadline:
					goto deliver
				case <-time.After(10 * time.Millisecond):
				}
			}
		deliver:
			if _, err := subscriber.Exec(ctx, "SELECT 1"); err != nil {
				return err
			}
			delivered <- db.Module()
			return nil
		})
	}
	errs := make(chan error, 2)
	go func() { errs <- relay(a, b) }()
	go func() { errs <- relay(b, a) }()
	for range 2 {
		select {
		case <-delivered:
		case <-time.After(10 * time.Second):
			t.Fatal("a relay waits for its delivery's connection, which the relays hold")
		}
	}
	cancel()
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("Relay: %v", err)
		}
	}
}

// TestEnqueueWakesARelayElsewhere: an event Enqueue records in one process
// wakes, as it commits, the relay in another, through that process's
// listener.
func TestEnqueueWakesARelayElsewhere(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	api, err := postgres.OpenFor(t.Context(), logins.Service, postgres.Uses{Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	worker, err := postgres.OpenFor(t.Context(), logins.Service, postgres.Uses{Background: true, Listener: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Close)
	recorder, relayed := api.Module("m"), worker.Module("m")
	postgres.SetRelayMaxWait(relayed, time.Hour)
	got := make(chan time.Time, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- postgres.Relay(ctx, relayed, slog.New(slog.DiscardHandler), func(context.Context, int64, string, []byte) error {
			got <- time.Now()
			return nil
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Relay: %v", err)
		}
	})
	// The relay looks 0.5, 1.5, 3.5 and 7.5s after it starts: an event
	// recorded 4s on and relayed within a second came by notification.
	time.Sleep(4 * time.Second)
	sent := time.Now()
	if err := postgres.NewTx(recorder).Do(t.Context(), func(ctx context.Context) error {
		return postgres.Enqueue(ctx, recorder, "Happened", struct{}{})
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case at := <-got:
		if d := at.Sub(sent); d > time.Second {
			t.Errorf("relayed %s after it was recorded; want a notification's, under a second", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event was not relayed")
	}
}

// TestATextPostgreSQLRefuses: what reaches a query though no text may hold it
// (a form's field, base64 decoded) is answered as the client's mistake, 400,
// in a column, a condition, jsonb or a transaction; a text it stores is not.
func TestATextPostgreSQLRefuses(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{"00001_t.sql": {Data: []byte(
		"-- +goose Up\nCREATE TABLE t (s text, v varchar(9), a text[], j jsonb);\n-- +goose Down\nDROP TABLE t;\n")}},
		postgrestest.Global(map[string]string{"t": "a test table of no tenant"}))
	const nul, notUTF8 = "a\x00b", "caf\xe9"
	for name, run := range map[string]func(ctx context.Context) error{
		"a NUL in text":     func(ctx context.Context) error { return exec(ctx, db, "INSERT INTO t (s) VALUES ($1)", nul) },
		"not UTF-8 in text": func(ctx context.Context) error { return exec(ctx, db, "INSERT INTO t (s) VALUES ($1)", notUTF8) },
		"in a varchar":      func(ctx context.Context) error { return exec(ctx, db, "INSERT INTO t (v) VALUES ($1)", nul) },
		"in an array": func(ctx context.Context) error {
			return exec(ctx, db, "INSERT INTO t (a) VALUES ($1)", []string{"ok", nul})
		},
		"in a condition": func(ctx context.Context) error { return exec(ctx, db, "DELETE FROM t WHERE s = $1", nul) },
		"in jsonb": func(ctx context.Context) error {
			return exec(ctx, db, "INSERT INTO t (j) VALUES ($1)", map[string]string{"k": nul})
		},
		"in a transaction": func(ctx context.Context) error {
			return postgres.NewTx(db).Do(ctx, func(ctx context.Context) error {
				return exec(ctx, postgres.On(ctx, db), "INSERT INTO t (s) VALUES ($1)", nul)
			})
		},
	} {
		w := httptest.NewRecorder()
		err := run(t.Context())
		httpjson.Fail(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil), slog.New(slog.DiscardHandler), err)
		if err == nil || w.Code != http.StatusBadRequest {
			t.Errorf("%s: %v, answered %d", name, err, w.Code)
		}
	}
	if err := exec(t.Context(), db, "INSERT INTO t (s, a, j) VALUES ($1, $2, $3)", "é\x07", []string{"\n"}, map[string]string{"k": "\t"}); err != nil {
		t.Errorf("a text with control characters is stored: %v", err)
	}
}

func exec(ctx context.Context, db postgres.Querier, sql string, args ...any) error {
	_, err := db.Exec(ctx, sql, args...)
	return err
}

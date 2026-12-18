package jobqueue_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"testing"
	"testing/fstest"
	"time"

	"github.com/riverqueue/river"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

// TestPeriodicAcrossRestarts: a periodic job keeps its rhythm in a service
// restarted more often than it runs, and a run missed while the service was
// down is made up for, once.
func TestPeriodicAcrossRestarts(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 100)}
	live := func(d time.Duration) {
		t.Helper()
		q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
		jobqueue.Add(q, w)
		q.Every(3*time.Second, noteArgs{N: 1})
		ctx, cancel := context.WithTimeout(t.Context(), d)
		defer cancel()
		if err := q.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 4 {
		live(2 * time.Second)
	}
	if n := len(w.runs); n < 2 || n > 3 {
		t.Errorf("a job run every 3s ran %d times in some 8s of restarts every 2s, want 2 (3 on a slow machine)", n)
	}
	if _, err := db.Exec(t.Context(), "UPDATE "+postgres.JobSchedule+" SET due_at = now() - interval '10 seconds'"); err != nil {
		t.Fatal(err)
	}
	before := len(w.runs)
	live(time.Second)
	if n := len(w.runs) - before; n != 1 {
		t.Errorf("after three runs were missed, the job ran %d times as the service started, want 1", n)
	}
}

// TestPeriodicOnceAcrossInstances: with several instances, each due time
// queues one job.
func TestPeriodicOnceAcrossInstances(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 100)}
	start := time.Now()
	for range 3 {
		q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
		jobqueue.Add(q, w)
		q.Every(time.Second, noteArgs{N: 1})
		run(t, q)
	}
	for range 3 {
		wait(t, w.runs, 1)
	}
	time.Sleep(500 * time.Millisecond)
	if n, most := 3+len(w.runs), int(time.Since(start)/time.Second); n > most {
		t.Errorf("a job run every second ran %d times in %d seconds", n, most)
	}
}

// TestFirstInsertTakesNoConnection: the first job a process queues, inside
// a request's transaction, needs no connection but the transaction's.
func TestFirstInsertTakesNoConnection(t *testing.T) {
	logins := postgrestest.Database(t)
	if _, err := postgres.Migrate(t.Context(), logins, "m", fstest.MapFS{}, postgres.Tables{}); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(logins.Service)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("pool_max_conns", "2")
	u.RawQuery = query.Encode()
	pool, err := postgres.OpenFor(t.Context(), u.String(), postgres.Uses{Requests: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := pool.Module("m")
	// Another checkout holds the second connection throughout.
	other, err := db.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Rollback(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	}()
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, &noteWorker{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := postgres.NewTx(db).Do(ctx, func(ctx context.Context) error { return q.Insert(ctx, noteArgs{N: 1}, false) }); err != nil {
		t.Errorf("the first job of a process, queued in a transaction: %v", err)
	}
}

// TestALimitRemovedDuringARollout: a job the old version queues in its
// limited queue, after the new version, without the limit, has started,
// still runs.
func TestALimitRemovedDuringARollout(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &limitedWorker{done: make(chan int, 1)}
	newer := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.SetLookEvery(newer, 200*time.Millisecond)
	jobqueue.Add(newer, w)
	run(t, newer)
	time.Sleep(time.Second)
	old := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(old, w)
	if err := old.Insert(t.Context(), limitedArgs{N: 1}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
	case <-time.After(15 * time.Second):
		t.Fatal("a job queued to a queue no limit names any more did not run")
	}
}

type queryArgs struct{}

func (queryArgs) Kind() string { return "test.query" }

type queryWorker struct {
	river.WorkerDefaults[queryArgs]
	db   *postgres.DB
	done chan error
}

func (w *queryWorker) Work(ctx context.Context, job *river.Job[queryArgs]) error {
	err := jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		_, err := w.db.Exec(ctx, "-- name: Touch :exec\nSELECT 1")
		return err
	})
	w.done <- err
	return err
}

// TestPollingIsNotTraced: an idle queue records no spans; the queries of a
// job it runs are in the job's trace.
func TestPollingIsNotTraced(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	spans := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	w := &queryWorker{db: db, done: make(chan error, 1)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	q.Every(time.Hour, queryArgs{})
	run(t, q)
	time.Sleep(time.Second)
	if n := len(spans.Ended()); n != 0 {
		t.Errorf("an idle queue recorded %d spans, the first %q", n, spans.Ended()[0].Name())
	}
	if err := errors.Join(q.Insert(t.Context(), queryArgs{}, false), <-w.done); err != nil {
		t.Fatal(err)
	}
	job := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range spans.Ended() {
		job[s.Name()] = s
	}
	if job["Touch"] == nil || job["job test.query"] == nil || job["Touch"].Parent().SpanID() != job["job test.query"].SpanContext().SpanID() {
		t.Errorf("a job's query is not in its span: %v", job)
	}
}

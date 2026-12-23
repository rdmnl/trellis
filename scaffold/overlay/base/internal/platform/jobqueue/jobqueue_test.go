package jobqueue_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/jobstats"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

type noteArgs struct {
	N int `json:"n" river:"unique"`
}

func (noteArgs) Kind() string { return "test.note" }

type noteWorker struct {
	river.WorkerDefaults[noteArgs]
	runs     chan int
	failOnce atomic.Bool
}

func (w *noteWorker) Work(ctx context.Context, job *river.Job[noteArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(context.Context) error {
		if w.failOnce.CompareAndSwap(true, false) {
			return errors.New("not yet")
		}
		w.runs <- job.Args.N
		return nil
	})
}

// NextRetry retries at once, to keep the test fast.
func (w *noteWorker) NextRetry(*river.Job[noteArgs]) time.Time { return time.Now() }

func wait(t *testing.T, runs chan int, want int) {
	t.Helper()
	select {
	case n := <-runs:
		if n != want {
			t.Fatalf("job %d ran, want %d", n, want)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("job %d did not run", want)
	}
}

// run runs q until the test ends, and fails the test when Run returns an
// error.
func run(t *testing.T, q *jobqueue.Queue) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- q.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
}

func TestJobs(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, w)
	run(t, q)

	tx := postgres.NewTx(db)
	boom := errors.New("boom")
	err := tx.Do(t.Context(), func(ctx context.Context) error {
		if err := q.Insert(ctx, noteArgs{N: 1}, false); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Do = %v", err)
	}
	if err := tx.Do(t.Context(), func(ctx context.Context) error { return q.Insert(ctx, noteArgs{N: 2}, false) }); err != nil {
		t.Fatal(err)
	}
	wait(t, w.runs, 2) // job 1 was rolled back with its transaction

	w.failOnce.Store(true)
	for range 2 {
		if err := q.Insert(t.Context(), noteArgs{N: 3}, true); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, w.runs, 3) // after one failed attempt
	select {
	case n := <-w.runs:
		t.Errorf("job %d ran again: a unique job was queued twice", n)
	case <-time.After(time.Second):
	}
}

// TestInsertAt: a job queued for later runs then, not before; one queued
// for a time past runs at once.
func TestInsertAt(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 100*time.Millisecond)
	jobqueue.Add(q, w)
	run(t, q)

	start := time.Now()
	if err := q.InsertAt(t.Context(), noteArgs{N: 1}, start.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertAt(t.Context(), noteArgs{N: 2}, start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	wait(t, w.runs, 2)
	if took := time.Since(start); took >= 2*time.Second {
		t.Errorf("a job queued for a time past ran after %s, not at once", took)
	}
	wait(t, w.runs, 1)
	if took := time.Since(start); took < 2*time.Second {
		t.Errorf("a job queued for 2s later ran after %s", took)
	}
}

// periodArgs is unique, by its fields, within each hour.
type periodArgs struct {
	N int `json:"n"`
}

func (periodArgs) Kind() string { return "test.period" }

func (periodArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByPeriod: time.Hour}}
}

type periodWorker struct {
	river.WorkerDefaults[periodArgs]
	runs chan int
}

func (w *periodWorker) Work(ctx context.Context, job *river.Job[periodArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(context.Context) error {
		w.runs <- job.Args.N
		return nil
	})
}

// TestUniqueForAPeriod: a job whose InsertOpts make it unique for a period
// is queued once in it, by Insert without unique, even after it ran; one
// with other fields is queued.
func TestUniqueForAPeriod(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &periodWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 100*time.Millisecond)
	jobqueue.Add(q, w)
	run(t, q)
	if err := q.Insert(t.Context(), periodArgs{N: 1}, false); err != nil {
		t.Fatal(err)
	}
	wait(t, w.runs, 1)
	for _, n := range []int{1, 2} {
		if err := q.Insert(t.Context(), periodArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, w.runs, 2)
	select {
	case n := <-w.runs:
		t.Errorf("job %d ran twice in its period", n)
	case <-time.After(time.Second):
	}
}

// heldWorker says when a run starts, and ends it when released.
type heldWorker struct {
	river.WorkerDefaults[noteArgs]
	started chan int
	release chan struct{}
}

func (w *heldWorker) Work(ctx context.Context, job *river.Job[noteArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		w.started <- job.Args.N
		select {
		case <-w.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
}

// queued returns how many of q's jobs have yet to start.
func queued(t *testing.T, q *jobqueue.Queue) int {
	t.Helper()
	stats, err := q.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, k := range stats {
		n += k.Waiting + k.Scheduled + k.Retrying
	}
	return n
}

// TestInsertUnlessWaiting: a job equal to one waiting is not queued; one
// equal to a running or a finished one is.
func TestInsertUnlessWaiting(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &heldWorker{started: make(chan int, 10), release: make(chan struct{})}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	insert := func(n int) {
		t.Helper()
		if err := q.InsertUnlessWaiting(t.Context(), noteArgs{N: n}); err != nil {
			t.Fatal(err)
		}
	}
	insert(1)
	insert(1)
	if n := queued(t, q); n != 1 {
		t.Fatalf("%d jobs queued, want 1: the second equals one waiting", n)
	}
	insert(2)
	if n := queued(t, q); n != 2 {
		t.Fatalf("%d jobs queued, want 2: another job is not equal", n)
	}
	run(t, q)
	<-w.started
	<-w.started
	// Both run: a change made now may have come after they read. The two
	// are queued in one transaction, so neither starts between them.
	if err := postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
		return errors.Join(q.InsertUnlessWaiting(ctx, noteArgs{N: 1}), q.InsertUnlessWaiting(ctx, noteArgs{N: 1}))
	}); err != nil {
		t.Fatal(err)
	}
	wait(t, w.started, 1)
	close(w.release)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		stats, err := q.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if stats[0].Completed == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the jobs did not end: %+v", stats)
		}
	}
	insert(1)
	wait(t, w.started, 1)
	select {
	case n := <-w.started:
		t.Errorf("job %d ran once more than it was queued", n)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestAWaitingJobStartsAfterTheChange: the waiting job that stands for one
// a transaction did not queue starts only once the transaction has ended,
// and does not hold up another transaction that finds it.
func TestAWaitingJobStartsAfterTheChange(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	for n := range 2 {
		if err := q.Insert(t.Context(), noteArgs{N: n + 1}, false); err != nil {
			t.Fatal(err)
		}
	}
	found, commit, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- postgres.NewTx(db).Do(t.Context(), func(ctx context.Context) error {
			defer close(found)
			if err := q.InsertUnlessWaiting(ctx, noteArgs{N: 1}); err != nil {
				return err
			}
			found <- struct{}{}
			<-commit
			return nil
		})
	}()
	if _, ok := <-found; !ok {
		t.Fatal(<-done)
	}
	other, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := q.InsertUnlessWaiting(other, noteArgs{N: 1}); err != nil {
		t.Errorf("another transaction finding the same job: %v", err)
	}
	run(t, q)
	wait(t, w.runs, 2) // the queue works, past the job held
	select {
	case n := <-w.runs:
		t.Errorf("job %d started before the transaction it waits for ended", n)
	case <-time.After(500 * time.Millisecond):
	}
	close(commit)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wait(t, w.runs, 1)
	select {
	case n := <-w.runs:
		t.Errorf("job %d ran again: it was queued beside an equal one waiting", n)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestInsertUnlessWaitingAndTime: a job waiting for a later time does not
// stand for one to run sooner; one waiting for an earlier time does, and so
// does one waiting to be retried, however long its wait.
func TestInsertUnlessWaitingAndTime(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, &noteWorker{})
	in := func(d time.Duration) time.Time { return time.Now().Add(d) }
	check := func(what string, err error, want int) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if n := queued(t, q); n != want {
			t.Fatalf("%s: %d jobs queued, want %d", what, n, want)
		}
	}
	check("in an hour", q.InsertAtUnlessWaiting(t.Context(), noteArgs{N: 1}, in(time.Hour)), 1)
	check("in two hours, one waiting for an hour from now", q.InsertAtUnlessWaiting(t.Context(), noteArgs{N: 1}, in(2*time.Hour)), 1)
	check("in a minute, one waiting for an hour from now", q.InsertAtUnlessWaiting(t.Context(), noteArgs{N: 1}, in(time.Minute)), 2)
	check("now, the others waiting for later", q.InsertUnlessWaiting(t.Context(), noteArgs{N: 1}), 3)
	check("for a time past, one waiting now", q.InsertAtUnlessWaiting(t.Context(), noteArgs{N: 1}, in(-time.Hour)), 3)

	check("another job", q.InsertUnlessWaiting(t.Context(), noteArgs{N: 2}), 4)
	for _, state := range []string{"retryable", "scheduled"} { // after a failure; after a retry.After
		if _, err := db.Exec(t.Context(), "UPDATE river_job SET state = $1::river_job_state, attempt = 1, attempted_at = now(), scheduled_at = now() + interval '5 hours' WHERE args = '{\"n\": 2}'", state); err != nil {
			t.Fatal(err)
		}
		check("now, one "+state+" again in five hours", q.InsertUnlessWaiting(t.Context(), noteArgs{N: 2}), 4)
	}
}

// TestRescue: a job whose run was lost with its process runs again after
// RescueAfter, not before.
func TestRescue(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	for n, ago := range map[int]time.Duration{1: jobqueue.RescueAfter - 5*time.Minute, 2: jobqueue.RescueAfter + time.Second} {
		if err := q.Insert(t.Context(), noteArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(t.Context(), "UPDATE river_job SET state = 'running', attempt = 1, attempted_at = $2, attempted_by = '{gone}' WHERE (args->>'n')::int = $1", n, time.Now().Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	run(t, q)
	select {
	case n := <-w.runs:
		if n != 2 {
			t.Errorf("job %d ran again before RescueAfter", n)
		}
	case <-time.After(time.Minute):
		t.Fatal("a job lost for RescueAfter did not run again within a minute")
	}
	select {
	case n := <-w.runs:
		t.Errorf("job %d ran again, want only the job lost for RescueAfter", n)
	case <-time.After(time.Second):
	}
}

type slowArgs struct{}

func (slowArgs) Kind() string { return "test.slow" }

type slowWorker struct {
	river.WorkerDefaults[slowArgs]
	left chan time.Duration
}

func (w *slowWorker) Work(ctx context.Context, job *river.Job[slowArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		deadline, _ := ctx.Deadline()
		w.left <- time.Until(deadline)
		return nil
	})
}

func (w *slowWorker) Timeout(*river.Job[slowArgs]) time.Duration { return 10 * time.Minute }

// TestWorkerTimeout: a worker's Timeout, not River's minute, bounds its
// runs.
func TestWorkerTimeout(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &slowWorker{left: make(chan time.Duration, 1)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, w)
	run(t, q)
	if err := q.Insert(t.Context(), slowArgs{}, false); err != nil {
		t.Fatal(err)
	}
	select {
	case left := <-w.left:
		if left < 9*time.Minute || left > 10*time.Minute {
			t.Errorf("the run's deadline is %s away, want about 10m", left)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the job did not run")
	}
}

func TestPeriodicJobs(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, w)
	q.Every(time.Second, noteArgs{N: 9})
	run(t, q)
	wait(t, w.runs, 9)
}

type traceArgs struct{}

func (traceArgs) Kind() string { return "test.trace" }

type traceWorker struct {
	river.WorkerDefaults[traceArgs]
	done chan struct{}
}

func (w *traceWorker) Work(ctx context.Context, job *river.Job[traceArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(context.Context) error {
		close(w.done)
		return nil
	})
}

func TestJobContinuesTheTrace(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })

	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &traceWorker{done: make(chan struct{})}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, w)
	run(t, q)

	reqCtx, span := tp.Tracer("test").Start(t.Context(), "request")
	if err := q.Insert(reqCtx, traceArgs{}, false); err != nil {
		t.Fatal(err)
	}
	span.End()
	select {
	case <-w.done:
	case <-time.After(15 * time.Second):
		t.Fatal("the job did not run")
	}
	time.Sleep(100 * time.Millisecond) // the job's span ends after fn returns
	for _, s := range spans.Ended() {
		if s.Name() == "job test.trace" {
			if s.SpanContext().TraceID() != span.SpanContext().TraceID() || s.Parent().SpanID() != span.SpanContext().SpanID() {
				t.Errorf("the job's span is not a child of the span it was queued in")
			}
			return
		}
	}
	t.Error("the job ran without a span")
}

// TestLocalInsertStartsAtOnce: River polls, yet a job queued outside a
// transaction by the process that works it starts at once, not when the
// poll interval (here an hour) comes round.
func TestLocalInsertStartsAtOnce(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &noteWorker{runs: make(chan int, 10)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), time.Hour)
	jobqueue.Add(q, w)
	// A first job, queued before River starts, so its first fetch finds it:
	// once it has run, River is working. A job queued while River is still
	// starting may be missed by that fetch, and wait for the next poll, an
	// hour away here (the default is a second).
	if err := q.Insert(t.Context(), noteArgs{N: 1}, false); err != nil {
		t.Fatal(err)
	}
	run(t, q)
	wait(t, w.runs, 1)
	if err := q.Insert(t.Context(), noteArgs{N: 4}, false); err != nil {
		t.Fatal(err)
	}
	wait(t, w.runs, 4)
}

type limitedArgs struct {
	N int `json:"n"`
}

func (limitedArgs) Kind() string { return "test.limited" }

func (limitedArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: "test_limited"} }

// limitedWorker runs each job 100ms, recording how many ran at once.
type limitedWorker struct {
	river.WorkerDefaults[limitedArgs]
	running, peak atomic.Int32
	done          chan int
}

func (w *limitedWorker) Work(ctx context.Context, job *river.Job[limitedArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(context.Context) error {
		n := w.running.Add(1)
		for p := w.peak.Load(); n > p && !w.peak.CompareAndSwap(p, n); p = w.peak.Load() {
		}
		time.Sleep(100 * time.Millisecond)
		w.running.Add(-1)
		w.done <- job.Args.N
		return nil
	})
}

// TestLimit: a limited queue runs at most its limit of jobs at once.
func TestLimit(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &limitedWorker{done: make(chan int, 6)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	jobqueue.Limit(q, "test_limited", 2)
	for n := range 6 {
		if err := q.Insert(t.Context(), limitedArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	run(t, q)
	for range 6 {
		select {
		case <-w.done:
		case <-time.After(15 * time.Second):
			t.Fatal("the limited jobs did not all run")
		}
	}
	if peak := w.peak.Load(); peak != 2 {
		t.Errorf("%d jobs of the queue ran at once, want its limit, 2", peak)
	}
}

// TestALimitRemovedStrandsNoJob: jobs left in a queue no limit names any
// more still run, one at a time.
func TestALimitRemovedStrandsNoJob(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	limited := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(limited, &limitedWorker{done: make(chan int, 2)})
	jobqueue.Limit(limited, "test_limited", 1)
	for n := range 2 {
		if err := limited.Insert(t.Context(), limitedArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	// The next version of the service no longer limits the kind.
	w := &limitedWorker{done: make(chan int, 2)}
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, w)
	run(t, q)
	for range 2 {
		select {
		case <-w.done:
		case <-time.After(15 * time.Second):
			t.Fatal("a job left in a queue no limit names did not run")
		}
	}
}

// TestStats: what the module's queue holds, by kind and state.
func TestStats(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 0)
	jobqueue.Add(q, &noteWorker{runs: make(chan int, 4)})
	before := time.Now().Add(-time.Second)
	for n := range 2 {
		if err := q.Insert(t.Context(), noteArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.InsertAt(t.Context(), noteArgs{N: 9}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	stats, err := q.Stats(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 1 {
		t.Fatalf("stats of %d kinds, want test.note's alone: %+v", len(stats), stats)
	}
	k := stats[0]
	if k.Module != "m" || k.Kind != "test.note" || k.Waiting != 2 || k.Scheduled != 1 || k.Running != 0 || k.OldestWaiting.Before(before) || k.OldestWaiting.After(time.Now()) {
		t.Errorf("stats %+v, want m's test.note: 2 waiting since the test began, 1 scheduled", k)
	}
	// Finished jobs are counted, and since when the oldest runs or fails,
	// from its first failure.
	began, failed := time.Now().Add(-time.Hour).UTC().Truncate(time.Second), time.Now().Add(-2*time.Hour).UTC().Truncate(time.Second)
	for n, set := range map[int]string{
		20: "state = 'completed', finalized_at = now()",
		21: "state = 'cancelled', finalized_at = now()",
		22: "state = 'running', attempted_at = @began",
		23: "state = 'running', attempted_at = now()",
		24: "state = 'retryable', attempted_at = @began, errors = ARRAY[jsonb_build_object('at', @failed::timestamptz), jsonb_build_object('at', @began::timestamptz)]",
		25: "state = 'retryable', attempted_at = @began, errors = ARRAY[jsonb_build_object('at', @began::timestamptz)]",
	} {
		if err := q.Insert(t.Context(), noteArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(t.Context(), "UPDATE river_job SET "+set+" WHERE (args->>'n')::int = @n",
			pgx.NamedArgs{"n": n, "began": began, "failed": failed}); err != nil {
			t.Fatal(err)
		}
	}
	if stats, err = q.Stats(t.Context()); err != nil {
		t.Fatal(err)
	}
	if k := stats[0]; k.Completed != 1 || k.Cancelled != 1 || k.Running != 2 || k.Retrying != 2 || !k.OldestRunning.Equal(began) || !k.OldestRetrying.Equal(failed) {
		t.Errorf("stats %+v, want 1 completed, 1 cancelled, 2 running since %v, 2 retrying since %v", k, began, failed)
	}

	// The root gathers every module's for a module watching them.
	var w jobqueue.Watched
	w.Add(q.Stats)
	w.Add(func(context.Context) ([]jobstats.Kind, error) {
		return []jobstats.Kind{{Module: "n", Kind: "n.Send"}}, nil
	})
	all, err := w.Stats(t.Context())
	if err != nil || len(all) != 2 || all[0].Module != "m" || all[1].Module != "n" {
		t.Errorf("Watched.Stats = %+v, %v; want m's kind, then n's", all, err)
	}
}

type panicArgs struct{}

func (panicArgs) Kind() string { return "m.Panics" }

type panicWorker struct {
	river.WorkerDefaults[panicArgs]
}

func (panicWorker) Work(ctx context.Context, job *river.Job[panicArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(context.Context) error { panic("boom for Sara Al Harbi") })
}

func (panicWorker) NextRetry(*river.Job[panicArgs]) time.Time { return time.Now().Add(time.Hour) }

// recorded keeps each record as the service logs it, and as it leaves the
// region.
type recorded struct{ own, sent slog.Handler }

func (h recorded) Enabled(context.Context, slog.Level) bool { return true }
func (h recorded) WithGroup(string) slog.Handler            { return h }
func (h recorded) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h recorded) Handle(ctx context.Context, r slog.Record) error {
	message, attrs := redact.Policy{}.Message(ctx, r.Message)
	r.Attrs(func(a slog.Attr) bool { attrs = append(attrs, a); return true })
	sent := slog.NewRecord(r.Time, r.Level, message, r.PC)
	sent.AddAttrs(redact.Policy{}.LogAttrs("", attrs)...)
	return errors.Join(h.own.Handle(ctx, r), h.sent.Handle(ctx, sent))
}

// lines is a buffer several goroutines log to.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *lines) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

// TestAJobsPanicIsLoggedOnce: a job that panics is logged at ERROR with what
// it panicked with and its stack, once, and only the kind of value leaves
// the region.
func TestAJobsPanicIsLoggedOnce(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	var own, sent lines
	logger := slog.New(recorded{slog.NewJSONHandler(&own, nil), slog.NewJSONHandler(&sent, nil)})
	q := jobqueue.New(db, logger, 50*time.Millisecond)
	jobqueue.Add(q, panicWorker{})
	if err := q.Insert(t.Context(), panicArgs{}, false); err != nil {
		t.Fatal(err)
	}
	run(t, q)
	for deadline := time.Now().Add(15 * time.Second); !strings.Contains(own.String(), "panic"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no panic logged: %s", own.String())
		}
	}
	if s := own.String(); !strings.Contains(s, "boom for Sara Al Harbi") || strings.Count(s, "Sara") != 1 {
		t.Errorf("the service logged:\n%s", s)
	}
	for _, want := range []string{`"level":"ERROR"`, `"msg":"job panicked"`, `"job":"m.Panics"`, `"panic_type":"string"`, "panicWorker"} {
		if !strings.Contains(sent.String(), want) {
			t.Errorf("what is sent lacks %s:\n%s", want, sent.String())
		}
	}
	if strings.Contains(sent.String(), "Sara") {
		t.Errorf("what is sent holds what the job panicked with:\n%s", sent.String())
	}
}

// TestRiversReportOfAPanic: River's report of a job's panic is dropped, as
// HandlePanic logs it; its report that HandlePanic itself panicked is not.
func TestRiversReportOfAPanic(t *testing.T) {
	var own lines
	logger := jobqueue.Quiet(slog.New(slog.NewTextHandler(&own, nil)))
	logger.Error("a job's", "job_id", 1, "kind", "m.Panics", "panic_val", "x")
	logger.Error("the handler's", "function_name", "HandlePanic", "panic_val", "x")
	if s := own.String(); strings.Contains(s, "a job's") || !strings.Contains(s, "the handler's") {
		t.Errorf("logged:\n%s", s)
	}
}

type stopArgs struct {
	Late bool `json:"late"` // panics only once it is cut short, else as soon as the service stops
}

func (stopArgs) Kind() string { return "m.PanicsAtStop" }

type stopWorker struct {
	river.WorkerDefaults[stopArgs]
	started  chan struct{}
	stopping <-chan struct{}
}

func (w *stopWorker) Work(ctx context.Context, job *river.Job[stopArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		w.started <- struct{}{}
		<-w.stopping
		if job.Args.Late {
			<-ctx.Done()
		}
		panic("boom while stopping")
	})
}

// TestAPanicAtAStop: jobs that panic while the queue stops, in the time they
// get to finish or once they are cut short, are logged, and do not keep it
// from stopping.
func TestAPanicAtAStop(t *testing.T) {
	for name, late := range map[string]bool{"in time": false, "cut short": true} {
		t.Run(name, func(t *testing.T) {
			db := postgrestest.New(t, "m", fstest.MapFS{})
			var own lines
			q := jobqueue.New(db, slog.New(slog.NewJSONHandler(&own, nil)), 50*time.Millisecond)
			jobqueue.StopWithin(q, time.Second)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			const jobs = 3
			w := &stopWorker{started: make(chan struct{}, jobs), stopping: ctx.Done()}
			jobqueue.Add(q, w)
			for range jobs {
				if err := q.Insert(t.Context(), stopArgs{Late: late}, false); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() { done <- q.Run(ctx) }()
			for range jobs {
				select {
				case <-w.started:
				case <-time.After(15 * time.Second):
					t.Fatal("the jobs did not start")
				}
			}
			stop()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("the queue does not stop; it logged:\n%s", own.String())
			}
			if n := strings.Count(own.String(), `"msg":"job panicked"`); n != jobs {
				t.Errorf("%d panics logged, want %d:\n%s", n, jobs, own.String())
			}
		})
	}
}

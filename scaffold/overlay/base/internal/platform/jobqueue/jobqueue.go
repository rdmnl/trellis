// Package jobqueue runs a module's jobs with River: its own background jobs,
// and its deliveries of other modules' events (its inbox). A module's jobs
// live in the module's own schema, and are worked by the module's own River
// client, acting as the module's role, on the process's one pool.
//
// River polls for jobs: it holds no connection of its own to listen for
// them (pollDriver). A job queued outside a transaction by the process that
// works it starts at once, once the queue is running; one queued inside a
// transaction (Tx.Do), by another process (PROCESS=api queuing for
// PROCESS=worker), or while the queue is still starting, starts within the
// poll interval (JOB_POLL_INTERVAL).
//
// A job is retried with backoff until it succeeds or runs out of attempts,
// when River keeps it as discarded. It may run more than once, so the work
// it does is idempotent. A run lost with its process, killed, is taken back
// after RescueAfter. Each failed attempt is logged (failures): at WARN
// while River retries it, at ERROR when River gives up, so that a job that
// never succeeds is reported once.
//
// A job runs with the context it was queued in restored: its trace and,
// with tenancy, its tenant and who started it (postgres.Carried). It has no
// caller.
package jobqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/jobstats"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

// MaxWorkers is how many of a module's jobs run at once, per instance.
const MaxWorkers = 10

// DefaultPollInterval is how often a module's River looks for jobs queued
// by another process, unless JOB_POLL_INTERVAL says otherwise.
const DefaultPollInterval = time.Second

// stopTimeout bounds how long running jobs get to finish when the service
// stops; then they are cancelled, and retried later.
const stopTimeout = 10 * time.Second

// RescueAfter is how long a job may stay running before River takes its run
// for lost (its process was killed) and tries it again, or discards it if
// that was its last attempt; a job whose worker's Timeout is longer, after
// that. River looks every 30 seconds, on the one instance it elects. It is
// the kernel's, so a module's app can count on it (delivery.RescueAfter).
const RescueAfter = delivery.RescueAfter

// Queue is a module's River client: build it with New, add the module's
// workers and periodic jobs to it, then Insert and Run.
type Queue struct {
	db       *postgres.DB
	module   string
	poll     time.Duration
	logger   *slog.Logger
	workers  *river.Workers
	periodic []periodic
	hasWork  bool
	limits   map[string]int // queue: how many of its jobs run at once (Limit)
	remember time.Duration  // how long jobs that are done are kept (Remember)
	stopping chan struct{}  // closed once Run is told to stop (SharedLimit)
	stop     time.Duration  // how long running jobs get to finish at a stop (StopWithin)
	look     time.Duration  // the longest tend waits between looks: lookEvery, but in tests

	// starting keeps an insert outside a transaction, which has River fetch
	// the job at once, from running while River starts to work a queue: the
	// two are not safe together (its producer.fetchLimiter).
	starting sync.RWMutex

	once   sync.Once
	client *river.Client[pgx.Tx]
	err    error
}

// New returns the Queue of db's module, which looks for jobs queued by
// another process every poll (DefaultPollInterval when 0).
func New(db *postgres.DB, logger *slog.Logger, poll time.Duration) *Queue {
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	return &Queue{db: db, module: db.Module(), poll: poll, logger: logger, workers: river.NewWorkers(), limits: map[string]int{}, stopping: make(chan struct{}), stop: stopTimeout, look: lookEvery}
}

// Limit has at most max jobs of queue (a kind of job's InsertOpts.Queue)
// run at once in this instance: its own workers, besides the MaxWorkers
// the module's other jobs share. A limit is per instance: n instances run
// up to n*max. Call it before Insert or Run.
func Limit(q *Queue, queue string, max int) {
	q.limits[queue] = max
}

// Add registers the worker of a kind of job. Call it before Insert or Run.
func Add[T river.JobArgs](q *Queue, w river.Worker[T]) {
	river.AddWorker(q.workers, w)
	q.hasWork = true
}

// StopWithin gives the module's running jobs d to finish when the service
// stops, in place of 10 seconds; then they are cancelled, and run again
// later. 0 changes nothing. Call it before Run.
func StopWithin(q *Queue, d time.Duration) {
	if d > 0 {
		q.stop = d
	}
}

// keepDone is how long River keeps a job that is done, unless Remember
// says longer.
const keepDone = 24 * time.Hour

// Remember keeps the module's jobs that are done for at least d: a job
// unique for a period (its InsertOpts) is compared with them, so it is
// unique only as long as they are kept. Call it before Insert or Run.
func Remember(q *Queue, d time.Duration) { q.remember = max(q.remember, d) }

// build makes the module's client, once. It does not reach the database,
// so it neither waits for a connection nor fails for one: the first job
// may be queued by a request, inside its transaction.
func (q *Queue) build() (*river.Client[pgx.Tx], error) {
	q.once.Do(func() {
		cfg := &river.Config{Schema: q.module, Logger: quiet(q.logger), Workers: q.workers, PollOnly: true,
			FetchPollInterval: q.poll, FetchCooldown: min(q.poll, river.FetchCooldownDefault),
			RescueStuckJobsAfter:        RescueAfter,
			CompletedJobRetentionPeriod: max(keepDone, q.remember),
			ErrorHandler:                failures{logger: q.logger, module: q.module}}
		if q.hasWork {
			if cfg.Queues, q.err = q.queues(); q.err != nil {
				return
			}
		}
		q.client, q.err = river.NewClient(pollDriver{riverpgxv5.New(q.db.Pool())}, cfg)
		if q.err != nil {
			q.err = fmt.Errorf("jobqueue: module %s: %w", q.module, q.err)
		}
	})
	return q.client, q.err
}

// Stats returns what the module's queue holds, by kind of job, in kind
// order: for a module showing the service's health (scaffold job-stats).
func (q *Queue) Stats(ctx context.Context) ([]jobstats.Kind, error) {
	return q.stats(ctx, "available", "scheduled", "running", "retryable", "discarded", "completed", "cancelled")
}

// stats is Stats of the jobs in states alone: the metrics, taken every
// minute, leave out the finished ones, which may be many.
func (q *Queue) stats(ctx context.Context, states ...string) ([]jobstats.Kind, error) {
	rows, err := q.db.Query(ctx, `SELECT kind,
			count(*) FILTER (WHERE state = 'available'),
			count(*) FILTER (WHERE state = 'scheduled'),
			count(*) FILTER (WHERE state = 'running'),
			count(*) FILTER (WHERE state = 'retryable'),
			count(*) FILTER (WHERE state = 'discarded'),
			count(*) FILTER (WHERE state = 'completed'),
			count(*) FILTER (WHERE state = 'cancelled'),
			min(scheduled_at) FILTER (WHERE state = 'available'),
			min(attempted_at) FILTER (WHERE state = 'running'),
			min(coalesce((errors[1]->>'at')::timestamptz, attempted_at)) FILTER (WHERE state = 'retryable')
		FROM river_job
		WHERE state::text = ANY($1)
		GROUP BY kind ORDER BY kind`, states)
	if err != nil {
		return nil, fmt.Errorf("jobqueue: module %s: stats: %w", q.module, err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (jobstats.Kind, error) {
		k := jobstats.Kind{Module: q.module}
		var waiting, running, retrying *time.Time
		err := r.Scan(&k.Kind, &k.Waiting, &k.Scheduled, &k.Running, &k.Retrying, &k.Discarded, &k.Completed, &k.Cancelled,
			&waiting, &running, &retrying)
		k.OldestWaiting, k.OldestRunning, k.OldestRetrying = since(waiting), since(running), since(retrying)
		return k, err
	})
	if err != nil {
		return nil, fmt.Errorf("jobqueue: module %s: stats: %w", q.module, err)
	}
	return out, nil
}

// since is at, zero for none.
func since(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

// Watched is every module's job queue, for a module that reads them
// (scaffold job-stats): the root adds each module's stats, and the module
// reads them through its JobStats port.
type Watched struct {
	stats []func(ctx context.Context) ([]jobstats.Kind, error)
}

// Add adds a module's stats (its assembly's JobStats).
func (w *Watched) Add(stats func(ctx context.Context) ([]jobstats.Kind, error)) {
	w.stats = append(w.stats, stats)
}

// Stats returns what every module's queue holds, module by module, each
// counted by its own module.
func (w *Watched) Stats(ctx context.Context) ([]jobstats.Kind, error) {
	var out []jobstats.Kind
	for _, stats := range w.stats {
		kinds, err := stats(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, kinds...)
	}
	return out, nil
}

// queues are the queues the module's jobs run in and how many of each
// one's run at once: the default one's MaxWorkers, each limited kind's
// (Limit).
func (q *Queue) queues() (map[string]river.QueueConfig, error) {
	out := map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: MaxWorkers}}
	for name, max := range q.limits {
		if max < 1 {
			return nil, fmt.Errorf("jobqueue: module %s: queue %s may run %d jobs at once: give it 1 or more", q.module, name, max)
		}
		out[name] = river.QueueConfig{MaxWorkers: max}
	}
	return out, nil
}

// workLeftQueues has client work, one job at a time, each queue that holds
// jobs but that no limit names any more, so jobs queued under a limit since
// removed still run. Run looks for them again and again: while a new
// version is rolled out, the old one still queues into them. worked are the
// queues client works already.
func (q *Queue) workLeftQueues(ctx context.Context, client *river.Client[pgx.Tx], worked map[string]bool) error {
	rows, err := q.db.Query(ctx, "SELECT DISTINCT queue FROM river_job WHERE state IN ('available', 'scheduled', 'retryable', 'running')")
	if err != nil {
		return fmt.Errorf("the queues holding jobs: %w", err)
	}
	holding, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("the queues holding jobs: %w", err)
	}
	for _, name := range holding {
		if worked[name] {
			continue
		}
		q.starting.Lock()
		err := client.Queues().Add(name, river.QueueConfig{MaxWorkers: 1})
		q.starting.Unlock()
		if err != nil {
			return fmt.Errorf("work queue %s: %w", name, err)
		}
		worked[name] = true
	}
	return nil
}

// pollDriver is River's pgx driver saying the database cannot listen:
// River then polls (holding no connection of its own, which LISTEN would,
// one per module, outside the pool), sends no NOTIFY, and has a process
// that inserts a job outside a transaction fetch it at once. PollOnly
// alone does not: with a driver that can listen, River fetches only when
// the poll interval comes round.
type pollDriver struct {
	*riverpgxv5.Driver
}

func (pollDriver) SupportsListener() bool     { return false }
func (pollDriver) SupportsListenNotify() bool { return false }

// metadata is what a job records of the context it was queued in.
type metadata struct {
	Trace map[string]string `json:"trace"`
	postgres.Carried
	// Due is when a periodic job's run was due (queueDue).
	Due time.Time `json:"due,omitzero"`
	// Snoozes is how many times River snoozed the job (snoozed).
	Snoozes int `json:"snoozes,omitempty"`
}

// Insert queues args, with ctx's trace context, which the job continues,
// and what ctx carries (postgres.CarriedBy), which the job runs with.
// Inside Tx.Do it is part of the transaction: the job exists only if the
// transaction commits. With unique, a job whose unique fields (tagged
// river:"unique") equal those of a job already queued is not queued again.
func (q *Queue) Insert(ctx context.Context, args river.JobArgs, unique bool) error {
	opts := &river.InsertOpts{}
	if unique {
		opts.UniqueOpts = river.UniqueOpts{ByArgs: true}
	}
	return q.insert(ctx, args, opts)
}

// InsertAt queues args as Insert does, to run at at, or at once when at
// is not in the future; a job unique for a period (its InsertOpts) is
// unique in the period at falls in. River moves a job due later to the
// jobs to run every 5 seconds (its scheduler), so it starts up to that
// long after at, then within the poll interval.
func (q *Queue) InsertAt(ctx context.Context, args river.JobArgs, at time.Time) error {
	if !at.After(time.Now()) {
		return q.insert(ctx, args, &river.InsertOpts{})
	}
	return q.insert(ctx, args, &river.InsertOpts{ScheduledAt: at})
}

// InsertUnlessWaiting queues args as Insert does, unless an equal job (of
// its kind, every field of its args the same) is waiting to start: that
// run, which has yet to read anything, sees what ctx's caller changed. A
// job already running does not count, as it may have read before the
// change.
//
// Inside Tx.Do, the waiting job is kept from starting until the
// transaction ends, so it starts after the change is committed. Other
// transactions finding the same job do not wait for each other. Two that
// find none, at the same time, each queue one: the runs may then be one
// more than needed, never one fewer.
//
// A job waiting to be tried again after a failure, or after a wait it asked
// for (retry.After), counts: it runs when that wait is over, with the
// attempts it has left. One queued for later (InsertAt) counts only once it
// is due.
func (q *Queue) InsertUnlessWaiting(ctx context.Context, args river.JobArgs) error {
	return q.InsertAtUnlessWaiting(ctx, args, time.Time{})
}

// InsertAtUnlessWaiting queues args as InsertAt does, unless an equal job
// is waiting to start at at or before (InsertUnlessWaiting).
func (q *Queue) InsertAtUnlessWaiting(ctx context.Context, args river.JobArgs, at time.Time) error {
	if now := time.Now(); at.Before(now) {
		at = now
	}
	waiting, err := q.waiting(ctx, args, at)
	if err != nil || waiting {
		return err
	}
	return q.InsertAt(ctx, args, at)
}

// waiting reports whether a job equal to args waits to start, at at or
// before, and locks it until ctx's transaction ends. The lock is the
// weakest: River, fetching a job with FOR UPDATE SKIP LOCKED, passes over
// it, and another transaction's waiting takes it too. A job River is
// fetching at this moment is waited for, then read again: it is running.
func (q *Queue) waiting(ctx context.Context, args river.JobArgs, at time.Time) (bool, error) {
	encoded, err := json.Marshal(args)
	if err != nil {
		return false, fmt.Errorf("jobqueue: queue %s: %w", args.Kind(), err)
	}
	// @> finds the job through River's index of args; = compares them whole.
	var id int64
	err = postgres.On(ctx, q.db).QueryRow(ctx, `SELECT id FROM river_job
		WHERE kind = $1 AND args @> $2::jsonb AND args = $2::jsonb
			AND (state = 'available'
				OR state = 'retryable'
				OR state = 'scheduled' AND (attempted_at IS NOT NULL OR scheduled_at <= $3))
		LIMIT 1
		FOR KEY SHARE`, args.Kind(), string(encoded), at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("jobqueue: queue %s: look for an equal job waiting: %w", args.Kind(), err)
	}
	return true, nil
}

func (q *Queue) insert(ctx context.Context, args river.JobArgs, opts *river.InsertOpts) error {
	client, err := q.build()
	if err != nil {
		return err
	}
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	meta, err := json.Marshal(metadata{Trace: carrier, Carried: postgres.CarriedBy(ctx)})
	if err != nil {
		return err
	}
	opts.Metadata = meta
	if tx, ok := postgres.TxOf(ctx, q.db); ok {
		_, err = client.InsertTx(ctx, tx, args, opts)
	} else {
		q.starting.RLock()
		_, err = client.Insert(q.db.Bind(ctx), args, opts)
		q.starting.RUnlock()
	}
	if err != nil {
		return fmt.Errorf("jobqueue: queue %s: %w", args.Kind(), err)
	}
	return nil
}

// Run works the module's jobs until ctx is done, then lets running jobs
// finish for a while before cancelling them.
func (q *Queue) Run(ctx context.Context) error {
	if !q.hasWork {
		return nil
	}
	client, err := q.build()
	if err != nil {
		return err
	}
	// River checks out connections with the context it starts with, and
	// the contexts it derives from it: bound, they act as the module. Its
	// polling is not traced; the jobs it runs are (Work).
	q.starting.Lock()
	err = client.Start(q.db.Bind(postgres.Untraced(postgres.Background(context.WithoutCancel(ctx)))))
	q.starting.Unlock()
	if err != nil {
		return fmt.Errorf("jobqueue: module %s: start: %w", q.module, err)
	}
	unmeasure, err := q.measure(ctx)
	if err != nil {
		q.logger.WarnContext(ctx, "jobqueue: the queue's metrics are not recorded", "module", q.module, "error", err)
	} else {
		defer func() {
			if err := unmeasure(); err != nil {
				otel.Handle(err)
			}
		}()
	}
	q.tend(postgres.Untraced(postgres.Background(ctx)), client) // until ctx is done
	close(q.stopping)
	stopCtx, cancel := context.WithTimeout(q.db.Bind(context.WithoutCancel(ctx)), q.stop)
	defer cancel()
	if err := client.Stop(stopCtx); err != nil {
		q.logger.Warn("jobqueue: jobs still running at shutdown are cancelled", "module", q.module, "error", err)
		return client.StopAndCancel(q.db.Bind(context.WithoutCancel(ctx)))
	}
	return nil
}

// failures logs the errors a module's jobs return, which River records on
// the job only: an attempt River retries at WARN, the last one, after which
// River discards the job, at ERROR. Each is logged with the trace the job
// was queued in. A snooze (retry.After), a cancel or a stop is no failure
// and never reaches HandleError; every panic is logged at ERROR.
type failures struct {
	logger *slog.Logger
	module string
}

func (f failures) HandleError(ctx context.Context, job *rivertype.JobRow, err error) *river.ErrorHandlerResult {
	ctx, attrs := f.about(ctx, job)
	attrs = append(attrs, "error", err)
	if job.Attempt >= job.MaxAttempts {
		f.logger.ErrorContext(ctx, "job failed for good: River discarded it", attrs...)
	} else {
		f.logger.WarnContext(ctx, "job failed: River retries it", attrs...)
	}
	return nil
}

func (f failures) HandlePanic(ctx context.Context, job *rivertype.JobRow, p any, trace string) *river.ErrorHandlerResult {
	ctx, attrs := f.about(ctx, job)
	err, ok := p.(error)
	if ok {
		err = fmt.Errorf("panic: %w", err)
	} else {
		err = fmt.Errorf("panic: %v", p)
	}
	f.logger.ErrorContext(ctx, "job panicked", append(attrs, "error", err, "panic_type", fmt.Sprintf("%T", p), "stack", trace)...)
	return nil
}

// about returns ctx in the trace job was queued in, and the attributes that
// say which job a record is about.
func (f failures) about(ctx context.Context, job *rivertype.JobRow) (context.Context, []any) {
	var meta metadata
	if json.Unmarshal(job.Metadata, &meta) == nil {
		ctx = otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(meta.Trace))
	}
	return ctx, []any{"module", f.module, "job", job.Kind, "job_id", job.ID,
		"attempt", job.Attempt, "max_attempts", job.MaxAttempts}
}

// quiet keeps River's warnings and errors, not its routine reports, nor its
// report of a job's panic, which HandlePanic logs with its stack.
func quiet(l *slog.Logger) *slog.Logger {
	return slog.New(warnings{redact.Library(l.Handler(), "river")})
}

type warnings struct{ slog.Handler }

func (h warnings) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn && h.Handler.Enabled(ctx, level)
}

func (h warnings) Handle(ctx context.Context, r slog.Record) error {
	// River reports a panic of HandlePanic's own too, with the function's
	// name: that one nothing else logs.
	panicked, ofHandler := false, false
	r.Attrs(func(a slog.Attr) bool {
		panicked = panicked || a.Key == "panic_val"
		ofHandler = ofHandler || a.Key == "function_name"
		return true
	})
	if panicked && !ofHandler {
		return nil
	}
	return h.Handler.Handle(ctx, r)
}

func (h warnings) WithAttrs(attrs []slog.Attr) slog.Handler {
	return warnings{h.Handler.WithAttrs(attrs)}
}

func (h warnings) WithGroup(name string) slog.Handler { return warnings{h.Handler.WithGroup(name)} }

// Work runs fn for job in a span that continues the trace job was queued
// in, with what the job carries restored: with tenancy, fn runs in the
// tenant the job was queued in, before it checks out any connection. fn's
// ctx says which attempt this is (delivery.Attempt).
// Workers call it from their Work method. An error asking for a wait
// (retry.After) snoozes the job (see NextRetry).
//
// How long the run took, and how it ended, is recorded (job.run.duration).
func Work(ctx context.Context, job *rivertype.JobRow, fn func(ctx context.Context) error) (result error) {
	start, panicked := time.Now(), true
	defer func() { recordRun(ctx, job, time.Since(start), result, panicked) }()
	result = work(ctx, job, fn)
	panicked = false
	return result
}

func work(ctx context.Context, job *rivertype.JobRow, fn func(ctx context.Context) error) error {
	var meta metadata
	metaErr := json.Unmarshal(job.Metadata, &meta)
	ctx = otel.GetTextMapPropagator().Extract(postgres.Traced(ctx), propagation.MapCarrier(meta.Trace))
	ctx, span := otel.Tracer("platform/jobqueue").Start(ctx, "job "+job.Kind,
		trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	if metaErr != nil {
		// The job still runs, in a trace of its own and in no tenant; its
		// span says why.
		span.RecordError(fmt.Errorf("read the context the job was queued in: %w", metaErr))
	}
	ctx, err := restore(ctx, meta.Carried)
	if err != nil {
		err = fmt.Errorf("jobqueue: restore what job %s carries: %w", job.Kind, err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}
	err = fn(delivery.WithAttempt(ctx, job.Attempt, job.MaxAttempts))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return snoozed(job, meta.Snoozes, err)
}

// ErrNoEventID is returned when an event reaches an inbox without the ID
// that makes its delivery idempotent.
var ErrNoEventID = errors.New("jobqueue: event without an ID")

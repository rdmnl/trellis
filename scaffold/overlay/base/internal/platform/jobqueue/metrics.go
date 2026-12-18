package jobqueue

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
)

// meterName names the metrics this package records.
const meterName = "platform/jobqueue"

// How a run of a job ended, as job.run.duration's outcome.
const (
	outcomeCompleted = "completed" // it did its work
	outcomeFailed    = "failed"    // River tries it again
	outcomeDiscarded = "discarded" // it failed on its last attempt, for good
	outcomeSnoozed   = "snoozed"   // it asked to wait (retry.After)
	outcomeCancelled = "cancelled" // it asked never to run again (river.JobCancel)
	outcomeStopped   = "stopped"   // the service stopped: it runs again
)

// outcome says how a run of job that returned err, or panicked, ended.
func outcome(ctx context.Context, job *rivertype.JobRow, err error, panicked bool) string {
	var (
		snooze *river.JobSnoozeError
		cancel *river.JobCancelError
	)
	switch {
	case err == nil && !panicked:
		return outcomeCompleted
	case errors.As(err, &snooze):
		return outcomeSnoozed
	case errors.As(err, &cancel):
		return outcomeCancelled
	case !panicked && errors.Is(ctx.Err(), context.Canceled):
		return outcomeStopped
	case job.Attempt >= job.MaxAttempts:
		return outcomeDiscarded
	}
	return outcomeFailed
}

// recordRun records a run of job: job.run.duration, by module, job and
// outcome, whose count is how many runs ended so.
func recordRun(ctx context.Context, job *rivertype.JobRow, took time.Duration, err error, panicked bool) {
	duration, merr := otel.Meter(meterName).Float64Histogram("job.run.duration", metric.WithUnit("s"),
		metric.WithDescription("How long each run of a job took, by module, job and outcome."),
		metric.WithExplicitBucketBoundaries(0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600))
	if merr != nil {
		otel.Handle(merr)
		return
	}
	module, _, _ := strings.Cut(job.Kind, ".")
	duration.Record(ctx, took.Seconds(), metric.WithAttributes(attribute.String("module", module),
		attribute.String("job", job.Kind), attribute.String("outcome", outcome(ctx, job, err, panicked))))
}

// measure records what the module's queue holds, each time metrics are
// exported, until the function it returns is called: job.queue.jobs, by job
// and state, and job.queue.oldest_wait, how long the longest-waiting ready
// job has waited. Every worker process says the same: take the greatest,
// not the sum.
func (q *Queue) measure(ctx context.Context) (func() error, error) {
	m := otel.Meter(meterName)
	jobs, err1 := m.Int64ObservableGauge("job.queue.jobs", metric.WithUnit("{job}"),
		metric.WithDescription("Jobs a module's queue holds, by job and state."))
	oldest, err2 := m.Float64ObservableGauge("job.queue.oldest_wait", metric.WithUnit("s"),
		metric.WithDescription("How long the longest-waiting job that could run has waited, by job."))
	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}
	reg, err := m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(postgres.Untraced(postgres.Background(context.WithoutCancel(ctx))), 5*time.Second)
		defer cancel()
		kinds, err := q.stats(ctx, "available", "scheduled", "running", "retryable", "discarded")
		if err != nil {
			return err
		}
		for _, k := range kinds {
			job := []attribute.KeyValue{attribute.String("module", k.Module), attribute.String("job", k.Kind)}
			for state, n := range map[string]int{"waiting": k.Waiting, "scheduled": k.Scheduled, "running": k.Running, "retrying": k.Retrying, "discarded": k.Discarded} {
				o.ObserveInt64(jobs, int64(n), metric.WithAttributes(append([]attribute.KeyValue{attribute.String("state", state)}, job...)...))
			}
			wait := 0.0
			if !k.OldestWaiting.IsZero() {
				wait = max(0, time.Since(k.OldestWaiting).Seconds())
			}
			o.ObserveFloat64(oldest, wait, metric.WithAttributes(job...))
		}
		return nil
	}, jobs, oldest)
	if err != nil {
		return nil, err
	}
	return reg.Unregister, nil
}

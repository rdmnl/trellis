package jobqueue_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/retry"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

func TestRetryWindow(t *testing.T) {
	for _, c := range []struct {
		attempts int
		after    time.Duration
		want     time.Duration
	}{
		{1, time.Minute, 0},
		{3, time.Minute, 3 * time.Minute},
		{12, time.Minute, 2047 * time.Minute},              // 1+2+...+1024 minutes
		{4, 16 * time.Hour, 16*time.Hour + 2*24*time.Hour}, // capped at a day
		{0, 0, 1763020 * time.Second},                      // River's: 1⁴+...+24⁴ s
		{3, 0, 17 * time.Second},                           // 1⁴+2⁴ s
	} {
		if got := jobqueue.RetryWindow(c.attempts, c.after); got != c.want {
			t.Errorf("RetryWindow(%d, %s) = %s, want %s", c.attempts, c.after, got, c.want)
		}
	}
}

func TestNextRetry(t *testing.T) {
	job := &rivertype.JobRow{Errors: make([]rivertype.AttemptError, 2)} // the third failure
	for range 50 {
		d := time.Until(jobqueue.NextRetry(job, time.Minute))
		if d < 215*time.Second || d > 265*time.Second {
			t.Fatalf("NextRetry after the third failure, a minute doubling: in %s, want 4m ±10%%", d)
		}
	}
	if !jobqueue.NextRetry(job, 0).IsZero() {
		t.Error("NextRetry with no wait of its own did not leave it to River")
	}
	job.Errors = make([]rivertype.AttemptError, 40)
	if d := time.Until(jobqueue.NextRetry(job, time.Minute)); d > jobqueue.MaxRetryWait {
		t.Errorf("NextRetry in %s, beyond MaxRetryWait", d)
	}
}

type laterArgs struct {
	Wait time.Duration `json:"wait"`
}

func (laterArgs) Kind() string { return "test.later" }

// InsertOpts gives the kind two attempts, as a generated args type does
// for a <Job>Attempts.
func (laterArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 2} }

type laterWorker struct {
	river.WorkerDefaults[laterArgs]
	runs atomic.Int32

	mu       sync.Mutex
	attempts [][2]int // each run's delivery.Attempt
}

func (w *laterWorker) Work(ctx context.Context, job *river.Job[laterArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		w.runs.Add(1)
		n, of, _ := delivery.Attempt(ctx)
		w.mu.Lock()
		w.attempts = append(w.attempts, [2]int{n, of})
		w.mu.Unlock()
		return retry.After(job.Args.Wait, errors.New("429 Too Many Requests"))
	})
}

func (w *laterWorker) NextRetry(*river.Job[laterArgs]) time.Time { return time.Now() }

// records keeps what is logged, with the trace of the context it was
// logged with.
type records struct {
	mu     sync.Mutex
	got    []slog.Record
	traces []trace.TraceID
}

func (*records) Enabled(context.Context, slog.Level) bool { return true }
func (h *records) WithAttrs([]slog.Attr) slog.Handler     { return h }
func (h *records) WithGroup(string) slog.Handler          { return h }
func (h *records) Handle(ctx context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.got = append(h.got, r.Clone())
	h.traces = append(h.traces, trace.SpanContextFromContext(ctx).TraceID())
	return nil
}

// failures returns the records of the failures of jobs, and their traces.
func (h *records) failures() ([]slog.Record, []trace.TraceID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var rs []slog.Record
	var ts []trace.TraceID
	for i, r := range h.got {
		if strings.HasPrefix(r.Message, "job failed") {
			rs, ts = append(rs, r), append(ts, h.traces[i])
		}
	}
	return rs, ts
}

func attr(r slog.Record, key string) string {
	var v string
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			v = a.Value.String()
		}
		return true
	})
	return v
}

// TestRetryAfterSnoozes: a job asking for a wait is snoozed, using no
// attempt, as many times as it has attempts; then the wait counts as a
// failure, and with its attempts used the job is discarded. A snooze is
// not logged; the failed attempt River retries is, at WARN, and the last
// one at ERROR, each with the trace the job was queued in.
func TestRetryAfterSnoozes(t *testing.T) {
	prevProp := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(prevProp) })
	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	queuedIn := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))

	db := postgrestest.New(t, "m", fstest.MapFS{})
	w := &laterWorker{}
	logs := &records{}
	q := jobqueue.New(db, slog.New(logs), 100*time.Millisecond)
	jobqueue.Add(q, w)
	run(t, q)
	if err := q.Insert(queuedIn, laterArgs{}, false); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempt, maxAttempts, snoozes int
	deadline := time.Now().Add(20 * time.Second)
	for state != "discarded" {
		if time.Now().After(deadline) {
			t.Fatalf("the job is %s after %d runs, want discarded", state, w.runs.Load())
		}
		time.Sleep(50 * time.Millisecond)
		err := db.QueryRow(t.Context(), `SELECT state, attempt, max_attempts, coalesce((metadata->>'snoozes')::int, 0)
			FROM river_job WHERE kind = 'test.later'`).Scan(&state, &attempt, &maxAttempts, &snoozes)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Two snoozes, then two failures.
	if runs := w.runs.Load(); runs != 4 || snoozes != 2 || attempt != 2 || maxAttempts != 2 {
		t.Errorf("runs %d, snoozes %d, attempt %d of %d; want 4 runs, 2 snoozes, attempt 2 of 2", runs, snoozes, attempt, maxAttempts)
	}
	// The work knows its attempt: the snoozes use up none, and the last run
	// is the last attempt.
	w.mu.Lock()
	seen := w.attempts
	w.mu.Unlock()
	if want := [][2]int{{1, 2}, {1, 2}, {1, 2}, {2, 2}}; !slices.Equal(seen, want) {
		t.Errorf("the runs saw attempts %v, want %v", seen, want)
	}
	rs, traces := logs.failures()
	if len(rs) != 2 {
		t.Fatalf("logged %d failures, want 2: %v", len(rs), rs)
	}
	for i, want := range []struct {
		level   slog.Level
		attempt string
	}{{slog.LevelWarn, "1"}, {slog.LevelError, "2"}} {
		r := rs[i]
		if r.Level != want.level || attr(r, "attempt") != want.attempt || attr(r, "max_attempts") != "2" ||
			attr(r, "job") != "test.later" || attr(r, "module") != "m" || !strings.Contains(attr(r, "error"), "429 Too Many Requests") {
			t.Errorf("failure %d: %s %q %v", i+1, r.Level, r.Message, r)
		}
		if traces[i] != traceID {
			t.Errorf("failure %d logged in trace %s, want the job's %s", i+1, traces[i], traceID)
		}
	}
}

// TestRetryAfterWaits: the job waits as long as it asked, at most
// MaxRetryWait.
func TestRetryAfterWaits(t *testing.T) {
	for _, c := range []struct {
		wait, want time.Duration
	}{
		{5 * time.Minute, 5 * time.Minute},
		{72 * time.Hour, jobqueue.MaxRetryWait},
	} {
		db := postgrestest.New(t, "m", fstest.MapFS{})
		w := &laterWorker{}
		q := jobqueue.New(db, slog.New(slog.DiscardHandler), 100*time.Millisecond)
		jobqueue.Add(q, w)
		run(t, q)
		if err := q.Insert(t.Context(), laterArgs{Wait: c.wait}, false); err != nil {
			t.Fatal(err)
		}
		var state string
		var in time.Duration
		deadline := time.Now().Add(20 * time.Second)
		for state != "scheduled" {
			if time.Now().After(deadline) {
				t.Fatalf("the job is %s, want scheduled", state)
			}
			time.Sleep(50 * time.Millisecond)
			var secs float64
			err := db.QueryRow(t.Context(), `SELECT state, extract(epoch FROM scheduled_at - now())::float8
				FROM river_job WHERE kind = 'test.later'`).Scan(&state, &secs)
			if err != nil {
				t.Fatal(err)
			}
			in = time.Duration(secs * float64(time.Second))
		}
		if in < c.want-time.Minute || in > c.want {
			t.Errorf("asked to wait %s: scheduled in %s, want %s", c.wait, in, c.want)
		}
	}
}

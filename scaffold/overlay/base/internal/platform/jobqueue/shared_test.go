package jobqueue_test

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/riverqueue/river"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
)

type modelArgs struct {
	N int `json:"n"`
}

func (modelArgs) Kind() string                 { return "m.Model" }
func (modelArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{Queue: "m_model"} }

// modelWorker is a kind of job sharing a limit, as jobs_gen.go declares it.
type modelWorker struct {
	river.WorkerDefaults[modelArgs]
	queue         *jobqueue.Queue
	shared        *jobqueue.SharedLimit
	own           time.Duration
	run           func(ctx context.Context) error
	running, peak *atomic.Int32
}

func (w *modelWorker) Work(ctx context.Context, job *river.Job[modelArgs]) error {
	return w.shared.Run(ctx, w.queue, w.own, func(ctx context.Context) error {
		return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
			n := w.running.Add(1)
			defer w.running.Add(-1)
			for p := w.peak.Load(); n > p && !w.peak.CompareAndSwap(p, n); p = w.peak.Load() {
			}
			return w.run(ctx)
		})
	})
}

func (w *modelWorker) Timeout(*river.Job[modelArgs]) time.Duration { return w.shared.Timeout(w.own) }

// TestSharedLimit: jobs of two modules that share a limit run at most that
// many at once together, and a job's timeout counts from when its turn
// comes, however long it waited.
func TestSharedLimit(t *testing.T) {
	logins := postgrestest.Database(t)
	for _, m := range []string{"a", "b"} {
		if _, err := postgres.Migrate(t.Context(), logins, m, fstest.MapFS{}, postgres.Tables{}); err != nil {
			t.Fatal(err)
		}
	}
	pool := postgrestest.Open(t, logins.Service)
	limits := jobqueue.NewSharedLimits()
	var running, peak atomic.Int32
	done := make(chan error, 20)
	for _, m := range []string{"a", "b"} {
		q := jobqueue.New(pool.Module(m), slog.New(slog.DiscardHandler), 50*time.Millisecond)
		jobqueue.Add(q, &modelWorker{queue: q, shared: limits.Of("model", 2, m+".Model"), own: 600 * time.Millisecond, running: &running, peak: &peak,
			run: func(ctx context.Context) error {
				select {
				case <-time.After(200 * time.Millisecond):
					done <- nil
				case <-ctx.Done(): // its own timeout, spent waiting for its turn
					done <- ctx.Err()
				}
				return nil
			}})
		jobqueue.Limit(q, "m_model", 2)
		for n := range 10 {
			if err := q.Insert(t.Context(), modelArgs{N: n}, false); err != nil {
				t.Fatal(err)
			}
		}
		run(t, q)
	}
	if err := limits.Err(); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("a job: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the jobs did not all run")
		}
	}
	if n := peak.Load(); n != 2 {
		t.Errorf("%d jobs ran at once, want the limit they share, 2", n)
	}
}

// TestSharedLimitAtAStop: jobs waiting for their turn when the service
// stops go back to their queue at once, with no attempt spent, and hold it
// up no longer than the one that runs.
func TestSharedLimitAtAStop(t *testing.T) {
	db := postgrestest.New(t, "m", fstest.MapFS{})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	limits := jobqueue.NewSharedLimits()
	shared := limits.Of("model", 1, "m.Model")
	var running, peak atomic.Int32
	started, finish := make(chan struct{}, 3), make(chan struct{})
	jobqueue.Add(q, &modelWorker{queue: q, shared: shared, running: &running, peak: &peak, run: func(context.Context) error {
		started <- struct{}{}
		<-finish
		return nil
	}})
	jobqueue.Limit(q, "m_model", 3)
	for n := range 3 {
		if err := q.Insert(t.Context(), modelArgs{N: n}, false); err != nil {
			t.Fatal(err)
		}
	}
	ctx, stop := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- q.Run(ctx) }()
	<-started
	for { // until the two others wait for their turn
		stats, err := q.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if stats[0].Running == 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	time.Sleep(200 * time.Millisecond)
	close(finish)
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("jobs waiting for their turn hold up the stop")
	}
	var back int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM river_job WHERE state = 'available' AND attempt = 0").Scan(&back); err != nil || back != 2 || len(started) != 0 {
		t.Errorf("%d jobs went back to the queue with no attempt spent, %v; %d more ran; want 2, 0", back, err, len(started))
	}
}

// TestSharedLimitDisagreement: jobs that share a limit say one number.
func TestSharedLimitDisagreement(t *testing.T) {
	l := jobqueue.NewSharedLimits()
	l.Of("model", 3, "notes.Write")
	l.Of("mail", 1, "notes.Send")
	l.Of("model", 5, "reports.Translate")
	if err := l.Err(); err == nil || !strings.Contains(err.Error(), `notes.Write and reports.Translate share the limit "model", and say 3 and 5`) {
		t.Errorf("Err = %v", err)
	}
}

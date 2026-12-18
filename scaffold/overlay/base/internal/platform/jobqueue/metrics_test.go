package jobqueue_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/fstest"
	"time"

	"github.com/riverqueue/river"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/retry"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/jobqueue"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres/postgrestest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry/telemetrytest"
)

type endArgs struct {
	How string `json:"how"`
}

func (endArgs) Kind() string { return "m.End" }

type endWorker struct{ river.WorkerDefaults[endArgs] }

func (w *endWorker) Work(ctx context.Context, job *river.Job[endArgs]) error {
	return jobqueue.Work(ctx, job.JobRow, func(ctx context.Context) error {
		switch job.Args.How {
		case "failed", "discarded":
			return errors.New("no")
		case "snoozed":
			return retry.After(time.Hour, errors.New("later"))
		case "cancelled":
			return river.JobCancel(errors.New("never"))
		case "panicked":
			panic("oops")
		}
		return nil
	})
}

func (w *endWorker) NextRetry(*river.Job[endArgs]) time.Time { return time.Now().Add(time.Hour) }

// TestJobMetrics: each run is recorded with how it ended, and the queue
// says what it holds.
func TestJobMetrics(t *testing.T) {
	rec := telemetrytest.Record(t)
	db := postgrestest.New(t, "m", fstest.MapFS{})
	q := jobqueue.New(db, slog.New(slog.DiscardHandler), 50*time.Millisecond)
	jobqueue.Add(q, &endWorker{})
	for _, how := range []string{"completed", "failed", "discarded", "snoozed", "cancelled", "panicked"} {
		if err := q.Insert(t.Context(), endArgs{How: how}, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(t.Context(), "UPDATE river_job SET max_attempts = 1 WHERE args->>'how' IN ('discarded', 'panicked')"); err != nil {
		t.Fatal(err)
	}
	if err := q.InsertAt(t.Context(), endArgs{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	run(t, q)
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		stats, err := q.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(stats) == 1 && stats[0].Waiting == 0 && stats[0].Running == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the jobs did not run: %+v", stats)
		}
	}
	for outcome, want := range map[string]float64{"completed": 1, "failed": 1, "discarded": 2, "snoozed": 1, "cancelled": 1} {
		if n := rec.Value(t, "job.run.duration", "module", "m", "job", "m.End", "outcome", outcome); n != want {
			t.Errorf("%v runs recorded as %s, want %v", n, outcome, want)
		}
	}
	for state, want := range map[string]float64{"waiting": 0, "running": 0, "retrying": 1, "discarded": 2, "scheduled": 2} {
		if n := rec.Value(t, "job.queue.jobs", "job", "m.End", "state", state); n != want {
			t.Errorf("the queue says %v jobs are %s, want %v", n, state, want)
		}
	}
}

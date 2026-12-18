package jobqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/postgres"
)

// periodic is a job queued every interval.
type periodic struct {
	args  river.JobArgs
	every time.Duration
}

// Every has the job args runs every interval, on one instance of the
// service. When each was last due is kept in the module's schema
// (postgres.JobSchedule), so a restart neither delays nor repeats it: one
// that fell due while no instance ran is queued as one starts, once however
// many times it was missed. A job's first run is an interval after the
// service first starts with it. Call it before Insert or Run.
func (q *Queue) Every(interval time.Duration, args river.JobArgs) {
	q.periodic = append(q.periodic, periodic{args: args, every: interval})
}

// lookEvery is the longest Run waits before it looks again for periodic
// jobs that are due and for queues no limit names.
const lookEvery = time.Minute

// tend queues the periodic jobs as they fall due, and has client work the
// queues left without a limit, until ctx is done. A failure is logged, and
// tried again at the next look.
func (q *Queue) tend(ctx context.Context, client *river.Client[pgx.Tx]) {
	worked := map[string]bool{river.QueueDefault: true}
	for name := range q.limits {
		worked[name] = true
	}
	var looked time.Time // when the queues were last looked at
	for {
		wait := q.look
		if time.Since(looked) >= q.look {
			looked = time.Now()
			if err := q.workLeftQueues(ctx, client, worked); err != nil && ctx.Err() == nil {
				q.logger.WarnContext(ctx, "jobqueue: tried again in a while", "module", q.module, "error", err)
				looked, wait = time.Time{}, q.retry()
			}
		}
		for _, p := range q.periodic {
			next, err := q.queueDue(ctx, client, p)
			if err != nil {
				if ctx.Err() == nil {
					q.logger.WarnContext(ctx, "jobqueue: a periodic job is not queued yet: tried again in a while", "module", q.module, "job", p.args.Kind(), "error", err)
				}
				next = q.retry()
			}
			wait = min(wait, next)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// retry is how long tend waits after a failure.
func (q *Queue) retry() time.Duration { return max(q.poll, 5*time.Second) }

// queueDue queues p's job when it is due, and returns how long until it is
// due next. Every instance asks, and the row of p in the schedule says
// which one queues it: the job and its new due time commit together. A due
// time is the last one plus whole intervals, never the moment the job was
// queued, so the runs keep their rhythm.
func (q *Queue) queueDue(ctx context.Context, client *river.Client[pgx.Tx], p periodic) (next time.Duration, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	kind, every := p.args.Kind(), p.every.Seconds()
	const left = "SELECT extract(epoch FROM due_at - now())::float8 + $2::float8 FROM " + postgres.JobSchedule + " WHERE kind = $1"
	var wait float64
	err = q.db.QueryRow(ctx, left, kind, every).Scan(&wait)
	if errors.Is(err, pgx.ErrNoRows) {
		// Its first time: due an interval from now.
		_, err = q.db.Exec(ctx, "INSERT INTO "+postgres.JobSchedule+" (kind, due_at) VALUES ($1, now()) ON CONFLICT DO NOTHING", kind)
		return p.every, err
	}
	if err != nil {
		return 0, err
	}
	if wait > 0 {
		return time.Duration(wait * float64(time.Second)), nil
	}
	tx, err := q.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() {
		if rerr := tx.Rollback(context.WithoutCancel(ctx)); rerr != nil && !errors.Is(rerr, pgx.ErrTxClosed) {
			err = errors.Join(err, rerr)
		}
	}()
	var due time.Time
	err = tx.QueryRow(ctx, "UPDATE "+postgres.JobSchedule+` SET due_at = due_at
			+ make_interval(secs => greatest(1, floor(extract(epoch FROM now() - due_at)::float8 / $2::float8)) * $2::float8)
		WHERE kind = $1 AND due_at + make_interval(secs => $2::float8) <= now()
		RETURNING due_at`, kind, every).Scan(&due)
	if errors.Is(err, pgx.ErrNoRows) {
		return min(p.every, time.Second), nil // another instance queued it
	}
	if err != nil {
		return 0, err
	}
	meta, err := json.Marshal(metadata{Due: due.UTC()})
	if err != nil {
		return 0, err
	}
	if _, err := client.InsertTx(ctx, tx, p.args, &river.InsertOpts{Metadata: meta}); err != nil {
		return 0, fmt.Errorf("queue %s: %w", kind, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return min(p.every, time.Second), nil
}

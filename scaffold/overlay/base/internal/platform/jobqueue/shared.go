package jobqueue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/riverqueue/river"
)

// SharedLimits are the limits that jobs of several kinds, of any module,
// share in this process, by name: a budget that is one for them all, such
// as the calls a model takes at once. The root makes them, and each
// module's jobs adapter asks for those its jobs name (<Job>SharedLimit).
type SharedLimits struct {
	mu     sync.Mutex
	byName map[string]*SharedLimit
	errs   []error
}

// NewSharedLimits returns the process's SharedLimits.
func NewSharedLimits() *SharedLimits {
	return &SharedLimits{byName: map[string]*SharedLimit{}}
}

// Of returns the limit called name, of max runs at once, for job, a kind of
// job. Every job that shares it says the same max: another is an error,
// which Err reports.
func (l *SharedLimits) Of(name string, max int, job string) *SharedLimit {
	l.mu.Lock()
	defer l.mu.Unlock()
	s, ok := l.byName[name]
	if !ok {
		s = &SharedLimit{name: name, max: max, job: job, places: make(chan struct{}, cmp.Or(max, 1))}
		l.byName[name] = s
	}
	if s.max != max {
		l.errs = append(l.errs, fmt.Errorf("jobqueue: %s and %s share the limit %q, and say %d and %d run at once: give both one number (a shared setting)", s.job, job, name, s.max, max))
	}
	return s
}

// Err reports the jobs that do not agree on a limit they share.
func (l *SharedLimits) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return errors.Join(l.errs...)
}

// SharedLimit is a limit several kinds of job share. Each kind has a queue
// of its own, of as many workers as the limit: a job River gives to one
// waits there for a place among them all, in turn, before its run begins.
type SharedLimit struct {
	name, job string
	max       int
	places    chan struct{}
}

// sharedWait is how long a job waits for its place before it goes back to
// its queue, to try again: so that River, which counts the wait in the
// job's timeout, has an end to it.
const sharedWait = 10 * time.Minute

// Timeout is what a worker's Timeout returns for a job whose own timeout is
// own (0: River's): the time it may wait for its place comes besides.
func (s *SharedLimit) Timeout(own time.Duration) time.Duration {
	if own < 0 {
		return own
	}
	return cmp.Or(own, river.JobTimeoutDefault) + sharedWait
}

// Run runs fn, a run of a job of q, once it has a place, with own, the
// job's own timeout (0: River's), counted from then. A job still waiting
// when the service stops, or for too long, goes back to its queue; it
// spends no attempt.
func (s *SharedLimit) Run(ctx context.Context, q *Queue, own time.Duration, fn func(ctx context.Context) error) error {
	timer := time.NewTimer(sharedWait)
	defer timer.Stop()
	select {
	case <-q.stopping: // rather than a place that is free as well
		return river.JobSnooze(0)
	default:
	}
	select {
	case s.places <- struct{}{}:
	case <-q.stopping:
		return river.JobSnooze(0)
	case <-timer.C:
		return river.JobSnooze(time.Second)
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-s.places }()
	if own = cmp.Or(own, river.JobTimeoutDefault); own > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, own)
		defer cancel()
	}
	return fn(ctx)
}

package jobqueue

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/retry"
)

// A failed job is tried again until it has used its attempts: River's 25
// (river.MaxAttemptsDefault), or its kind's <Job>Attempts, which the
// generated args type gives River (InsertOpts) on every insert of the kind.
// The wait before each next try is River's (attempt⁴ seconds), or, with a
// <Job>RetryAfter, that wait doubled after each failure (NextRetry).
//
// A job or a handler asking for a wait (retry.After: an outside service
// answered 429 or 503 with Retry-After) is snoozed: tried again after that
// wait, without using an attempt, but at most as many times as it has
// attempts; then the wait counts as a failure (snoozed).

// MaxRetryWait caps every wait before a job's next try, a retry.After's
// included.
const MaxRetryWait = 24 * time.Hour

// NextRetry returns when to try job again after a failure: after, doubled
// for each failure before it, at most MaxRetryWait, give or take 10%. The
// generated worker of a kind with a <Job>RetryAfter calls it from its
// NextRetry method.
func NextRetry(job *rivertype.JobRow, after time.Duration) time.Time {
	if after <= 0 {
		return time.Time{} // River's policy
	}
	// The failures before this one: River keeps one error per failure, and
	// a snooze adds none.
	wait := backoff(after, len(job.Errors)+1)
	jitter := time.Duration((rand.Float64()*0.2 - 0.1) * float64(wait))
	return time.Now().Add(min(wait+jitter, MaxRetryWait))
}

// backoff is the wait after the n-th failure (from 1): after doubled n-1
// times, at most MaxRetryWait.
func backoff(after time.Duration, n int) time.Duration {
	wait := after
	for range n - 1 {
		if wait >= MaxRetryWait/2 {
			return MaxRetryWait
		}
		wait *= 2
	}
	return min(wait, MaxRetryWait)
}

// RetryWindow returns how long after a job's first failure its last
// attempt may start, without the jitter and the waits retry.After asks
// for: the sum of the waits between attempts tries (0: River's 25), with
// after doubling (0: River's attempt⁴ seconds).
func RetryWindow(attempts int, after time.Duration) time.Duration {
	if attempts <= 0 {
		attempts = river.MaxAttemptsDefault
	}
	var total time.Duration
	for n := 1; n < attempts; n++ {
		if after > 0 {
			total += backoff(after, n)
		} else {
			total += time.Duration(n*n*n*n) * time.Second
		}
	}
	return total
}

// snoozed returns err as River's snooze when it is a retry.Later the job
// may still wait for: it has snoozed fewer times than it has attempts.
func snoozed(job *rivertype.JobRow, snoozes int, err error) error {
	var later *retry.Later
	if !errors.As(err, &later) || snoozes >= job.MaxAttempts {
		return err
	}
	return river.JobSnooze(min(max(later.After, 0), MaxRetryWait))
}

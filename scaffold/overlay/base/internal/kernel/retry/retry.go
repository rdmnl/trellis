// Package retry lets work ask to be tried again later than its usual
// backoff: a call to an outside service answered 429 or 503 with a
// Retry-After header. Return After(d, err) from a job, or from an event's
// handler, and the platform waits d, at most a day, before the next try;
// such a wait does not use one of the job's attempts, up to as many waits
// as it has attempts, after which it counts as a failure like any other.
package retry

import (
	"fmt"
	"time"
)

// Later is an error asking for the work to be tried again after a wait.
type Later struct {
	// After is how long to wait before the next try.
	After time.Duration
	// Err is why the work failed.
	Err error
}

func (l *Later) Error() string { return fmt.Sprintf("retry after %s: %v", l.After, l.Err) }

func (l *Later) Unwrap() error { return l.Err }

// After returns err, asking for the work to be tried again in d.
func After(d time.Duration, err error) error {
	return &Later{After: d, Err: err}
}

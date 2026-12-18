// Package delivery says which delivery a context's work is for: the ID of
// the event or the message being handled, the same each time it is
// delivered again. Delivery is at least once, so a handler whose write has
// no natural key of its own (an entry appended to a log) keys it by this
// ID, and so handles a delivery once.
//
// The platform sets it: the event inbox, for a module's event handler, and
// Once.Do, for a message from outside.
//
// It also says which attempt a job's work is (Attempt): the job queue sets
// it for every run of a job or of an event handler, so the work can give up
// cleanly on its last one.
package delivery

import (
	"context"
	"time"
)

// RescueAfter is how long a job's run may go without ending before the job
// queue takes it for lost, its process killed, and tries the job again, as
// after a failure; a job whose timeout is longer, after its timeout. The
// queue looks for lost runs every 30 seconds, on one instance: count a
// minute more. A job lost on its last attempt is discarded, and nothing
// runs for it again. So work that must be given up by a deadline, however
// its job ends, counts each of the job's attempts as the longer of its
// timeout and RescueAfter plus that minute. A run cut short by its
// process stopping in good order is not lost: it is tried again at once,
// and uses up no attempt.
const RescueAfter = time.Hour

// idKey is the key of the context value naming the delivery.
type idKey struct{}

// With returns ctx for the delivery of id. Only the platform calls it.
func With(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, idKey{}, id)
}

// ID returns the ID of the event or message ctx's work handles. ok is false
// when it handles none, or its sender gave none.
func ID(ctx context.Context) (id string, ok bool) {
	id, ok = ctx.Value(idKey{}).(string)
	return id, ok && id != ""
}

// attemptKey is the key of the context value giving the attempt: n and
// of, as a [2]int.
type attemptKey struct{}

// WithAttempt returns ctx for attempt n of at most of. Only the platform
// calls it.
func WithAttempt(ctx context.Context, n, of int) context.Context {
	return context.WithValue(ctx, attemptKey{}, [2]int{n, of})
}

// Attempt returns which attempt ctx's work is, from 1, and the most it may
// have: n == of on the last one, after which a failure is not retried. A
// wait the work asked for (retry.After) uses up no attempt: the run after
// it has the same n. ok is false outside a job's run.
func Attempt(ctx context.Context) (n, of int, ok bool) {
	a, ok := ctx.Value(attemptKey{}).([2]int)
	return a[0], a[1], ok
}

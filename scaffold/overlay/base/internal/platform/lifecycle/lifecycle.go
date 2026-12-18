// Package lifecycle runs the long-lived parts of the service together: the
// HTTP server and every module's background work.
package lifecycle

import (
	"context"
	"sync"
)

// Group runs every fn concurrently and waits for all of them. The first
// error cancels the context the others run with, and is what Group returns.
//
// Each fn is long-lived work: it runs until ctx is done and then returns nil,
// or returns an error when it cannot go on; returning nil before ctx is done
// means it has nothing (more) to do. Its type is a plain func type, not one
// declared here, so a module's Run method is handed over as itself and no
// module's behaviour becomes a platform type (rules.md, rule 2).
func Group(ctx context.Context, fns ...func(ctx context.Context) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	for _, fn := range fns {
		wg.Go(func() {
			if err := fn(ctx); err != nil {
				once.Do(func() {
					first = err
					cancel()
				})
			}
		})
	}
	wg.Wait()
	return first
}

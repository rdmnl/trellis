// Package jobstats is what the modules' job queues hold, for a module that
// shows the service's health (scaffold job-stats): its JobStats port
// returns a Kind for each kind of job a module's queue holds.
package jobstats

import "time"

// Kind is what one module's queue holds of one kind of job. A finished job
// is counted as long as the queue keeps it: a day, or longer where a job is
// remembered longer, and a discarded one a week.
type Kind struct {
	Module    string // the module whose queue it is
	Kind      string // the job's kind: "<module>.<Job>", or an inbox's "<module>.<from>.<Event>"
	Waiting   int    // ready to run, waiting for a worker
	Scheduled int    // to run later: queued for a time, or waiting to be retried
	Running   int    // being worked
	Retrying  int    // failed, to be tried again
	Discarded int    // failed for good, kept a while for a look
	Completed int    // done
	Cancelled int    // given up before it was done
	// OldestWaiting is when the longest-waiting ready job could have
	// started; zero when none waits.
	OldestWaiting time.Time
	// OldestRunning is when the attempt running longest began; zero when
	// none runs.
	OldestRunning time.Time
	// OldestRetrying is when the job that has been failing longest first
	// failed, of those to be tried again; zero when there is none.
	OldestRetrying time.Time
}

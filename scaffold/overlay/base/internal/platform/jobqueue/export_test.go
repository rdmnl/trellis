package jobqueue

import "time"

// SetLookEvery sets the longest q waits between its looks for queues no
// limit names.
func SetLookEvery(q *Queue, d time.Duration) { q.look = d }

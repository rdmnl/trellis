package jobqueue

import (
	"log/slog"
	"time"
)

// SetLookEvery sets the longest q waits between its looks for queues no
// limit names.
func SetLookEvery(q *Queue, d time.Duration) { q.look = d }

// Quiet is the logger River gets for l.
func Quiet(l *slog.Logger) *slog.Logger { return quiet(l) }

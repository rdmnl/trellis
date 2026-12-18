package sse

import "time"

// SetHeartbeat sets how often streams send a heartbeat, for a test.
func SetHeartbeat(d time.Duration) (restore func()) {
	old := heartbeat
	heartbeat = d
	return func() { heartbeat = old }
}

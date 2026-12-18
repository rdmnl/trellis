package postgres

import (
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// CheckExtensions is checkExtensions, for the tests of package postgres_test.
var CheckExtensions = checkExtensions

// SetRelayMaxWait sets the longest db's relays wait between looks.
func SetRelayMaxWait(db *DB, d time.Duration) { db.w.maxWait.Store(int64(d)) }

// SetListenerRetry sets how long db's pool's listener waits to reconnect.
func SetListenerRetry(db *DB, d time.Duration) { db.w.retry.Store(int64(d)) }

// Split is split, for the tests of package postgres_test.
var Split = split

// Stats returns the statistics of p's parts: requests', and background
// work's (nil when the process runs none).
func Stats(p *Pool) (requests, background *pgxpool.Stat) {
	if p.bg != nil {
		background = p.bg.Stat()
	}
	return p.pool.Stat(), background
}

package testutil

import (
	"database/sql"
	"time"
)

// testPoolIdle is how long a pooled connection of a test database may sit idle before database/sql
// closes it. Many tests open a pool with TestDB and never close it, so without a bound each such pool
// keeps its idle connections (database/sql keeps two) until the test binary exits, and a long run
// accumulates them until PostgreSQL refuses a new login with 53300 (cleat#5307).
//
// 5s is chosen, not measured: a test's back-to-back queries reuse a connection well inside it, and it
// is a sixth of the 30s a restricted login waits for a slot, so that wait ending means a slot stayed
// held and not that one was merely slow to be reaped.
const testPoolIdle = 5 * time.Second

// boundTestPool makes db close connections idle for testPoolIdle. A pool nobody closes is then reaped
// by database/sql's own cleaner, and a pool still in use simply reconnects on demand.
func boundTestPool(db *sql.DB) {
	db.SetConnMaxIdleTime(testPoolIdle)
}

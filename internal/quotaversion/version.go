// Package quotaversion gives quota writers a shared timestamp revision rule.
package quotaversion

import "time"

// Next returns a UTC microsecond revision strictly after the previous revision.
// A zero previous time denotes a newly created row.
func Next(now, previous time.Time) time.Time {
	now = now.UTC().Truncate(time.Microsecond)
	if !now.After(previous) {
		return previous.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	return now
}

package engine

import (
	"testing"
	"time"
)

// cleat#4621: the MySQL store writes next_wake_at into a timestamp(6) column, which ends at 2038-01-19 03:14:07 UTC. capMySQLWakeTime bounds what it writes. The cap must stay inside
// that range with room for a time zone, must leave every time before it alone, and must leave the zero time (which means "no wake time") alone.
func TestTheMySQLWakeTimeIsCappedInsideTheTimestampRange(t *testing.T) {
	timestampMax := time.Date(2038, time.January, 19, 3, 14, 7, 999999000, time.UTC)
	if !mysqlMaxWakeTime.Before(timestampMax.Add(-24 * time.Hour)) {
		t.Fatalf("the cap %s is not at least a day inside the TIMESTAMP maximum %s; a connection time zone would push it out of range", mysqlMaxWakeTime, timestampMax)
	}
	now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		in, want time.Time
	}{
		{"the zero time stays the zero time", time.Time{}, time.Time{}},
		{"a time before the cap is untouched", now.Add(24 * time.Hour), now.Add(24 * time.Hour)},
		{"the cap itself is untouched", mysqlMaxWakeTime, mysqlMaxWakeTime},
		{"a sleep of 20 years is capped", now.AddDate(20, 0, 0), mysqlMaxWakeTime},
		{"WaitForever (clamped to 100 years) is capped", now.Add(100 * 365 * 24 * time.Hour), mysqlMaxWakeTime},
		{"a time in the TIMESTAMP range but past the cap is capped", timestampMax, mysqlMaxWakeTime},
	} {
		if got := capMySQLWakeTime(c.in); !got.Equal(c.want) {
			t.Errorf("%s: capMySQLWakeTime(%s) = %s, want %s", c.name, c.in, got, c.want)
		}
	}
}

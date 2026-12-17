package quotaversion

import (
	"testing"
	"time"
)

func TestNextQuotaRevision(t *testing.T) {
	base := time.Date(2025, 1, 2, 3, 4, 5, 123456000, time.UTC)
	for _, tc := range []struct {
		name                string
		now, previous, want time.Time
	}{
		{"create", base.Add(900), time.Time{}, base},
		{"same tick", base.Add(900), base, base.Add(time.Microsecond)},
		{"legacy SQL Server precision", base.Add(900), base.Add(700), base.Add(time.Microsecond)},
		{"backward clock", base.Add(-time.Second), base, base.Add(time.Microsecond)},
		{"later tick", base.Add(time.Second + 900), base, base.Add(time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Next(tc.now, tc.previous); got != tc.want {
				t.Errorf("Next = %s, want %s", got, tc.want)
			}
		})
	}
}

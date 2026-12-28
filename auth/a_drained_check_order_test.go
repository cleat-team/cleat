package auth_test

import (
	"errors"
	"testing"
	"time"

	"github.com/cleat-team/cleat/auth"
)

// cleat#3552 S5c-2b, steps 3 to 6 of the guarded-write route contract, as a pure function: the ORDER of the
// four checks, both ways. Each row names the one check that must win when more than one applies, so a
// reordering reds the row whose answer it changes.
func TestDrainedCheckOrder(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	later, earlier := now.Add(time.Hour), now.Add(-time.Hour)
	const rowInc, rowFence = 7, 41

	cases := []struct {
		name         string
		notAfter     time.Time
		fence        *int64
		inc          int64
		requireFence bool
		want         string // "", "expired", "required", "moved", "incarnation"
	}{
		{"all current", later, i64(rowFence), rowInc, true, ""},
		{"expired and no fence: expired first", earlier, nil, rowInc, true, "expired"},
		{"expired and a stale fence: expired first", earlier, i64(rowFence - 1), rowInc, true, "expired"},
		{"expired and a stale incarnation: expired first", earlier, i64(rowFence), rowInc + 1, true, "expired"},
		{"not_after equal to now is expired", now, i64(rowFence), rowInc, true, "expired"},
		{"live, no fence, required: fence_required", later, nil, rowInc, true, "required"},
		{"live, no fence, required, stale incarnation: fence_required before incarnation", later, nil, rowInc + 1, true, "required"},
		{"a stale fence and a stale incarnation: fence_moved first", later, i64(rowFence - 1), rowInc + 1, true, "moved"},
		{"a current fence and a stale incarnation: incarnation_moved", later, i64(rowFence), rowInc + 1, true, "incarnation"},
		{"no fence, not required, current incarnation", later, nil, rowInc, false, ""},
		{"no fence, not required, stale incarnation reaches step 6", later, nil, rowInc + 1, false, "incarnation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := auth.CheckDrained(rowInc, rowFence, tc.notAfter, tc.fence, tc.inc, now, tc.requireFence)
			var got string
			switch {
			case err == nil:
			case errors.Is(err, auth.ErrRequestExpired):
				got = "expired"
			case errors.Is(err, auth.ErrFenceRequired):
				got = "required"
			case errors.Is(err, auth.ErrFenceMoved):
				got = "moved"
			case isIncarnationMoved(err, tc.inc):
				got = "incarnation"
			default:
				t.Fatalf("unexpected error %v", err)
			}
			if got != tc.want {
				t.Fatalf("CheckDrained = %q (%v), want %q", got, err, tc.want)
			}
		})
	}
}

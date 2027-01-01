package engine

import (
	"math"
	"sync/atomic"
	"testing"
)

// cleat#5182. A component wait's timeout is a u64, read as 2^63-1 when it is above that (readU64MsArg), so the deadline sum `now + timeout` overflows for
// every such wait. The sum is the recorded, carried deadline (`beginWaitForEvent`'s `own`, owed to a continue-as-new successor and handed back to the
// guest as the resume deadline): a wrapped one is negative, which a u64 cannot carry and the carried-deadline checks read as "took nothing".

func TestSaturateU64ToMsReadsAboveMaxInt64AsMaxInt64(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   uint64
		want int64
	}{
		{"zero", 0, 0},
		{"an ordinary timeout", 900_000, 900_000},
		{"the largest i64", math.MaxInt64, math.MaxInt64},
		{"2^63, the first value that wrapped to -2^63", 1 << 63, math.MaxInt64},
		{"the largest u64", math.MaxUint64, math.MaxInt64},
	} {
		if got := saturateU64ToMs(tc.in); got != tc.want {
			t.Errorf("%s: saturateU64ToMs(%d) = %d, want %d", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestSaturatingDeadlineMsChangesNothingThatDidNotOverflow(t *testing.T) {
	const now = int64(1_900_000_000_000)
	for _, tc := range []struct {
		name         string
		now, timeout int64
		want         int64
	}{
		{"an ordinary timeout", now, 900_000, now + 900_000},
		{"zero", now, 0, now},
		{"a negative timeout", now, -5, now - 5},
		{"the sum is exactly MaxInt64", now, math.MaxInt64 - now, math.MaxInt64},
		{"one past", now, math.MaxInt64 - now + 1, math.MaxInt64},
		{"a timeout of MaxInt64", now, math.MaxInt64, math.MaxInt64},
	} {
		if got := saturatingDeadlineMs(tc.now, tc.timeout); got != tc.want {
			t.Errorf("%s: saturatingDeadlineMs(%d, %d) = %d, want %d", tc.name, tc.now, tc.timeout, got, tc.want)
		}
	}
}

func TestBeginWaitForEventDeadlineSaturatesInsteadOfWrapping(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_900_000_000_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
	for _, tc := range []struct {
		name    string
		timeout int64
		want    int64
	}{
		{"MaxInt64, as a component timeout of 2^63 or more is read", math.MaxInt64, math.MaxInt64},
		{"an ordinary timeout is now plus itself", 900_000, 1_900_000_000_000 + 900_000},
	} {
		w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, tc.timeout, 0)
		if w.DeadlineMs != tc.want {
			t.Errorf("%s: DeadlineMs = %d, want %d", tc.name, w.DeadlineMs, tc.want)
		}
	}
}

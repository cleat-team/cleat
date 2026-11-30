package engine

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"
)

// cleat#4632. A guest picks a concurrency key's TTL and engine/locking.go clamps it at 100 years. On SQL Server the expiry was DATEADD(SECOND, <int seconds>, ...), an int, so
// a TTL past 2^31 seconds (about 68.05 years) failed the acquire with "Arithmetic overflow error converting expression to data type int (8115)". It is now added in days, then
// seconds, then microseconds, so every part fits.

func TestSplitTTLForDateAddReconstructsTheTTLAndEveryPartFitsAnInt(t *testing.T) {
	const day = 24 * time.Hour
	year := 365 * day
	for name, ttl := range map[string]time.Duration{
		"zero":                          0,
		"one microsecond":               time.Microsecond,
		"under a second":                999 * time.Millisecond,
		"a second and a half":           1500 * time.Millisecond,
		"exactly a day":                 day,
		"a day and a microsecond":       day + time.Microsecond,
		"one second short of a day":     day - time.Second,
		"20 years (the old test's)":     20 * year,
		"just past 2^31 seconds":        time.Duration(math.MaxInt32+1) * time.Second,
		"90 years":                      90 * year,
		"100 years (the guest clamp)":   100 * year,
		"the longest a Duration holds":  time.Duration(math.MaxInt64),
		"negative: a minute":            -time.Minute,
		"negative: a day and a second":  -(day + time.Second),
		"negative: 100 years and a bit": -(100*year + 1500*time.Millisecond),
	} {
		t.Run(name, func(t *testing.T) {
			days, seconds, micros := splitTTLForDateAdd(ttl)
			got := time.Duration(days)*day + time.Duration(seconds)*time.Second + time.Duration(micros)*time.Microsecond
			// Duration holds microseconds exactly except for sub-microsecond digits, which the old code dropped the same way (Microseconds() truncates).
			if want := ttl - ttl%time.Microsecond; got != want {
				t.Errorf("days %d + seconds %d + micros %d = %v, want %v", days, seconds, micros, got, want)
			}
			for what, v := range map[string]int{"days": days, "seconds": seconds, "micros": micros} {
				if int64(v) > math.MaxInt32 || int64(v) < math.MinInt32 {
					t.Errorf("%s = %d does not fit the int argument of DATEADD", what, v)
				}
			}
		})
	}
	// The control that this is the case the old form could not take: the old argument for 90 years does not fit an int, so the test above is not passing for want of a big TTL.
	if old := int64((90 * year) / time.Second); old <= math.MaxInt32 {
		t.Fatalf("PRECONDITION FAILED: 90 years is %d seconds, which fits an int, so this does not exercise the defect", old)
	}
}

// On every dialect: a key held for 90 years, and for the 100-year clamp, is acquired, excludes another holder, and (where the database stores the time it was asked for) says so.
// PostgreSQL and SQL Server must store the TTL asked for; MySQL's timestamp column cannot hold 2116, and caps it at 2038-01-01 (cleat#4621), so there the assertion is only that the
// key is held and its stored expiry is in the future.
func TestAConcurrencyKeyHeldPast68YearsIsAcquiredAndStoredOnEveryDialect(t *testing.T) {
	const year = 365 * 24 * time.Hour
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			adminDB := adminDBFor(t, backend)

			for _, ttl := range []time.Duration{20 * year, 90 * year, 100 * year} {
				ttl := ttl
				t.Run(fmt.Sprintf("%dy", int(ttl/year)), func(t *testing.T) {
					holder := seedWorkflowForLock(t, store)
					intruder := seedWorkflowForLock(t, store)
					key := fmt.Sprintf("past68-%s-%d-%d", backend.Name(), int(ttl/year), time.Now().UnixNano())

					got, err := store.AcquireConcurrencyKey(ctx, key, holder, ttl)
					if err != nil || !got {
						t.Fatalf("the first acquire of a key with a %v TTL = (%v, %v); want (true, nil)", ttl, got, err)
					}
					t.Cleanup(func() { _, _ = store.ReleaseConcurrencyKey(ctx, key, holder) })

					again, err := store.AcquireConcurrencyKey(ctx, key, intruder, ttl)
					if err != nil {
						t.Fatalf("the second acquire errored: %v", err)
					}
					if again {
						t.Fatalf("a second workflow acquired a key held for %v", ttl)
					}

					stored := readConcurrencyKeyTTLMicros(t, adminDB, backend, key)
					if backend.Name() == "mysql" {
						if stored <= 0 {
							t.Errorf("MySQL stored a TTL of %dus for a %v request: the key is already expired", stored, ttl)
						}
						return
					}
					diff := stored - ttl.Microseconds()
					if diff < 0 {
						diff = -diff
					}
					if diff > 1000 {
						t.Errorf("stored TTL = %dus, want %dus (+/- 1000us): the database disagrees with the caller about how long the key is held", stored, ttl.Microseconds())
					}
				})
			}
		})
	}
}

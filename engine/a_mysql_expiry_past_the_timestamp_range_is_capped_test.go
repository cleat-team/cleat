package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// cleat#4621, the other MySQL columns. next_wake_at was not the only timestamp(6) column that takes a time a guest or an API caller controls; a read of every writer (listed in the PR)
// found two more where a correct call reaches past 2038-01-19, and both are capped the same way (LEAST(..., 2038-01-01)):
//
//   - concurrency_keys.expires_at: a guest picks the TTL (engine/locking.go clamps it to 100 years). The insert is INSERT IGNORE, which turns the out-of-range value into a warning and
//     stores 0000-00-00 00:00:00, an expiry in the PAST: measured on MySQL 8.4, the key is acquired and is already expired, so the next caller deletes it and acquires it too.
//   - queue_rate_tokens.expires_at: a queue's rate period is validated only for >= 1 second, so an operator can register a period of decades; the token insert (no IGNORE) failed with
//     Error 1292 and the whole claim with it.
//
// Both run on every registered backend: PostgreSQL and SQL Server never had the limit, so they are the control that the assertions are about the contract and not about MySQL.

func TestAConcurrencyKeyHeldForDecadesStillExcludesAnotherHolder(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()

			holder := seedWorkflowForLock(t, store)
			intruder := seedWorkflowForLock(t, store)
			key := fmt.Sprintf("decades-%s-%d", backend.Name(), time.Now().UnixNano())
			// 20 years: past 2038 on a MySQL timestamp column. (SQL Server's DATEADD took its seconds as an int, so a TTL past about 68 years was an error there, measured as
			// "Arithmetic overflow error converting expression to data type int (8115)", until cleat#4632; the 90- and 100-year cases are in
			// a_concurrency_key_ttl_past_68_years_is_held_on_every_dialect_test.go.)
			hundredYears := 20 * 365 * 24 * time.Hour
			got, err := store.AcquireConcurrencyKey(ctx, key, holder, hundredYears)
			if err != nil || !got {
				t.Fatalf("the first acquire of a key with a 20-year TTL = (%v, %v); want (true, nil)", got, err)
			}
			// The control that matters: an acquire by someone else must be REFUSED. With the expiry stored as 0000-00-00 the key looks expired, the cleanup deletes it, and this succeeds.
			got, err = store.AcquireConcurrencyKey(ctx, key, intruder, hundredYears)
			if err != nil {
				t.Fatalf("the second acquire errored: %v", err)
			}
			if got {
				t.Fatalf("a second workflow acquired a key that is held for 20 years: the first holder's expiry was stored in the past")
			}
		})
	}
}

func TestAQueueRatePeriodOfDecadesStillLimitsTheClaim(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			const (
				rateLimit         = 2
				ratePeriodSeconds = 20 * 365 * 24 * 3600 // 20 years: past 2038 on a MySQL timestamp column
				perQueue          = 6
			)
			db := queueClaimTestDB(t, store)
			qs := NewQueueStore(db, backend.Name())
			name := queueTestName("rate-decades")
			rl, rp := rateLimit, ratePeriodSeconds
			if err := qs.CreateQueue(ctx, DefaultTenantUUID, name, 100, &rl, &rp, nil); err != nil {
				t.Fatalf("CreateQueue: %v", err)
			}
			starter, ok := store.(claimQueueConcurrencyKeyStarter)
			if !ok {
				t.Fatalf("%T cannot record a concurrency key", store)
			}
			for i := 0; i < perQueue; i++ {
				if _, _, err := starter.StartNewRunWithConcurrencyKey(ctx, fmt.Sprintf("rate-decades-%d", i), "test-workflow", 1, json.RawMessage(`{}`),
					"", DefaultTenantUUID, 0, name); err != nil {
					t.Fatalf("start run %d: %v", i, err)
				}
			}
			claimed, err := store.ClaimWorkflows(ctx, "worker-1", 100)
			if err != nil {
				t.Fatalf("ClaimWorkflows with a 20-year rate period: %v", err)
			}
			if len(claimed) != rateLimit {
				t.Fatalf("claimed %d runs; want exactly %d (the rate limit)", len(claimed), rateLimit)
			}
			if got := mustCountQueueRateTokens(t, ctx, db, backend.Name(), name); got != rateLimit {
				t.Fatalf("%d rate tokens recorded; want %d", got, rateLimit)
			}
			next, err := store.ClaimWorkflows(ctx, "worker-2", 100)
			if err != nil {
				t.Fatalf("second ClaimWorkflows: %v", err)
			}
			for _, wf := range next {
				if strings.HasPrefix(wf.ID, "rate-decades-") {
					t.Fatalf("a second claim took %s although the 20-year window has not closed", wf.ID)
				}
			}
		})
	}
}

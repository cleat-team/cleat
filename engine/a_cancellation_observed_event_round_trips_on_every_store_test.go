package engine

// cleat#4691. A cancellation_observed event is written by the shared payload encoder (eventRecordToPayload) and read by the shared decoder, so one
// round trip per dialect is what shows that the reason and the poll ordinal survive each store's own columns, and that the checksum chain, which hashes
// that same payload, verifies over them.
//
// Each case is a field combination the replay depends on: ordinal 0 (absent from the payload, the common case) and 2 (present); a reason with
// non-ASCII characters, which has to come back byte for byte; and an empty reason, which PostgreSQL stores as NULL in the response column (nullif) and
// must still read back as "" with the same checksum.
//
// On PostgreSQL the same events are also written through the AdaptiveFlusher's batch path (jsonb_populate_recordset into batch_flush_events), which is a
// different writer from the per-step one (READ: engine/adaptive_flush.go prepareEntry, batchEntryJSONRow; migrations/postgres/003_procedures.sql).

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// forceBatchArm puts af on the batch arm in a way the rate sampler cannot undo (cleat#4921). Setting batchMode alone is a timing bet: Flush calls
// updateRate first, which samples at most every 100 ms and clears batchMode when rateEWMA < exitThreshold. With no fresh steps the EWMA decays to 0, so
// a runner stalled past one sample interval (-race) exits batch mode and Flush refuses the arm. exitThreshold = 0 makes that condition impossible,
// because rateEWMA is never negative (rate is clamped to >= 0 and rateAlpha is a positive weight), whatever the scheduling. NewAdaptiveFlusher
// cannot be asked for 0 (it replaces <= 0 with the default), so it is set under the lock afterwards. READ: engine/adaptive_flush.go updateRate.
func forceBatchArm(af *AdaptiveFlusher) {
	af.mu.Lock()
	defer af.mu.Unlock()
	af.batchMode = true
	af.exitThreshold = 0
}

func TestACancellationObservedEventRoundTripsOnEveryStore(t *testing.T) {
	cases := []EventRecord{
		{Step: 0, EventType: EventTypeCancellationObserved, Response: "stop", TimestampMs: 1_700_000_000_000},
		{Step: 1, EventType: EventTypeCancellationObserved, Response: "arrêt — 停止", CancelPollOrdinal: 2, TimestampMs: 1_700_000_001_000},
		{Step: 2, EventType: EventTypeCancellationObserved, Response: "", CancelPollOrdinal: 2, TimestampMs: 1_700_000_002_000},
		{Step: 3, EventType: EventTypeCancellationObserved, Response: "", TimestampMs: 1_700_000_003_000},
	}
	check := func(t *testing.T, store WorkflowStore, id string) {
		t.Helper()
		ctx := context.Background()
		if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
			t.Fatalf("the checksum chain does not verify: %v", err)
		}
		got, err := store.LoadEventHistory(ctx, id)
		if err != nil {
			t.Fatalf("LoadEventHistory: %v", err)
		}
		if len(got) != len(cases) {
			t.Fatalf("read back %d events, wrote %d", len(got), len(cases))
		}
		for i, want := range cases {
			g := got[i]
			if g.EventType != EventTypeCancellationObserved || g.Step != want.Step || g.Response != want.Response || g.CancelPollOrdinal != want.CancelPollOrdinal {
				t.Errorf("step %d read back as type %q response %q ordinal %d, want %q %q %d", i, g.EventType, g.Response, g.CancelPollOrdinal,
					EventTypeCancellationObserved, want.Response, want.CancelPollOrdinal)
			}
		}
	}
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			id := fmt.Sprintf("cancel-observed-%d", time.Now().UnixNano())
			if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			for _, ev := range cases {
				if err := store.AppendEventHistory(ctx, id, ev); err != nil {
					t.Fatalf("AppendEventHistory step %d: %v", ev.Step, err)
				}
			}
			t.Run("the per-step writer", func(t *testing.T) { check(t, store, id) })

			pg, ok := store.(*PostgresStore)
			if !ok {
				return
			}
			batchID := id + "-batch"
			if _, _, err := store.StartNewRun(ctx, batchID, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun (batch): %v", err)
			}
			af := NewAdaptiveFlusher(pg.db, DefaultTenantUUID, 8*time.Millisecond, 1, 0, 0, 0)
			forceBatchArm(af)
			// The measurement that would have caught cleat#4921: fake the slow sample a stalled runner (-race) produces, so updateRate takes its
			// sample, and require that the arm survives it. Deterministic: no sleep, the elapsed time is set rather than waited for.
			af.mu.Lock()
			af.lastSample = time.Now().Add(-200 * time.Millisecond)
			af.mu.Unlock()
			af.updateRate()
			af.mu.Lock()
			stillBatch := af.batchMode
			af.mu.Unlock()
			if !stillBatch {
				t.Fatalf("PRECONDITION FAILED: a rate sample cleared the forced batch arm")
			}
			prev := ""
			for _, ev := range cases {
				prev = computeEventChecksum(ev, prev)
				done, queued := af.Flush(ctx, batchID, ev, prev, "", 0)
				if !queued {
					t.Fatalf("PRECONDITION FAILED: the flusher did not take step %d onto the batch arm", ev.Step)
				}
				if err := <-done; err != nil {
					t.Fatalf("the batch flush of step %d returned %v", ev.Step, err)
				}
			}
			t.Run("the batch writer", func(t *testing.T) { check(t, store, batchID) })
		})
	}
}

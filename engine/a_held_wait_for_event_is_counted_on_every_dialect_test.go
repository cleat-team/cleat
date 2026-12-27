package engine

import (
	"context"
	"database/sql"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#5108, on every dialect. The DB-free rows (a_held_wait_for_event_counts_toward_the_event_cap_test.go) pin the rule in memory; these read the
// database back. A segment's rows are appended with AppendEventHistoryBatch, which is appendEventsInTx on every dialect and is what the segment-end
// append is, so event_count here is the value a real claim would seed the next segment from.
//
// THE RULE UNDER TEST: the database count is the highest step + 1 over every record; the in-memory count covers a WaitForEvent's claims, slices and
// deliveries and not a plain plugin_call. They agree at the next seed because replay ending raises the count to the history's length.

const quotaWaitTimeoutMs int64 = 7_200_000

// quotaHoldN answers the first n wakes with a hold (the clock moves to the slice's deadline) and then refuses, so the wait parks and the segment ends.
func quotaHoldN(n int) func(r *quotaHeldRun, i int, req parkRequest) parkOutcome {
	return func(r *quotaHeldRun, i int, req parkRequest) parkOutcome {
		if i >= n {
			return parkRefused
		}
		r.clock = req.DeadlineMs
		return parkDeadline
	}
}

// quotaPlainCall is the guest's first call in every segment: a plain plugin_call, which is recorded and is not counted.
func quotaPlainCall(t *testing.T, r *quotaHeldRun) {
	t.Helper()
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	if res := r.s.PluginCall(ctx, nil, "webhook-ingest", "await_webhook", "{}", 0, 400); byte(res) != 0 || byte(res>>8) != 0 {
		t.Fatalf("the plain call answered %#x", res)
	}
}

// quotaSegmentA is the first segment: one PLAIN plugin_call (not counted), then a WaitForEvent held six times and parked on its seventh slice. 15 rows,
// 14 of them counted.
func quotaSegmentA(t *testing.T) *quotaHeldRun {
	t.Helper()
	a := newQuotaHeldRun(t, 1000, nil, 0, nil, quotaHoldN(6))
	quotaPlainCall(t, a)
	if word, _ := a.wait(quotaWaitTimeoutMs); word != callSuspendSentinel || a.s.suspendErr == nil || a.holds != 6 {
		t.Fatalf("segment A: word=%#x suspendErr=%v holds=%d, want the stop after six holds", word, a.s.suspendErr, a.holds)
	}
	if n := len(a.s.history); n != 15 || a.s.eventCount != 14 || a.s.autoContinueAsNewTriggered || len(a.s.stepViolations) != 0 {
		t.Fatalf("segment A: %d rows eventCount=%d triggered=%v violations=%v, want 15 rows, 14 counted, no continue-as-new", n, a.s.eventCount, a.s.autoContinueAsNewTriggered, a.s.stepViolations)
	}
	return a
}

// quotaSegmentB is the successor: it replays hist, is seeded with seed, and holds its WaitForEvent until the cap (cap − seed counted fresh rows).
// Its clock starts at the deadline of the slice A parked on, so that slice reads as expired and the loop claims again.
func quotaSegmentB(t *testing.T, hist []EventRecord, seed, capN int) *quotaHeldRun {
	t.Helper()
	b := newQuotaHeldRun(t, capN, hist, seed, nil, quotaHoldN(1000))
	last := hist[len(hist)-1]
	if last.EventType != EventTypeAwaitSignals {
		t.Fatalf("segment A's history does not end in the slice it parked on: %s", quotaTypes(hist))
	}
	quotaPlainCall(t, b) // replayed: the same guest runs again from the top
	b.clock = last.TimestampMs + last.TimeoutMs
	b.start = b.s.nowMs
	b.wait(quotaWaitTimeoutMs)
	return b
}

func setEventCountSQL(d testutil.Dialect) string {
	switch d {
	case testutil.DialectMySQL:
		return `UPDATE workflow_instances SET event_count = ? WHERE id = ?`
	case testutil.DialectMSSQL:
		return `UPDATE workflow_instances SET event_count = @p1 WHERE id = @p2`
	}
	return `UPDATE workflow_instances SET event_count = $1 WHERE id = $2`
}

func quotaFreshWorkflow(t *testing.T, d testutil.Dialect, db *sql.DB) string {
	t.Helper()
	wfID := uuid.NewString()
	seedWorkflowInstance(t, db, d, wfID)
	return wfID
}

// D1 and D2: a held wait advances the database count and the in-memory count by the rule, and a run of held waits reaches the quota.
func TestAHeldWaitForEventIsCountedInMemoryAndInTheDatabase(t *testing.T) {
	eachDialectWithCountFixture(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore, _ string) {
		ctx := context.Background()
		wfID := quotaFreshWorkflow(t, d, db)
		count := eventCountReader(t, db, d, wfID)

		// D1. Segment A is appended as a segment end appends it.
		a := quotaSegmentA(t)
		if err := store.AppendEventHistoryBatch(ctx, wfID, a.s.history); err != nil {
			t.Fatal(err)
		}
		if got := count(); got != int64(len(a.s.history)) || got != 15 {
			t.Fatalf("after segment A: database event_count = %d, want 15 (the highest step + 1, the held rows included)", got)
		}
		if int64(a.s.eventCount) != count()-1 {
			t.Fatalf("in-memory count = %d, database = %d: they must differ by exactly the one plain plugin_call, which is not counted", a.s.eventCount, count())
		}

		// D2. Segment B is seeded as a claim seeds it, replays A, and holds until the cap: six counted rows more.
		seed, err := store.GetEventCount(ctx, wfID)
		if err != nil || seed != 15 {
			t.Fatalf("GetEventCount = %d (%v), want 15", seed, err)
		}
		b := quotaSegmentB(t, a.s.history[:15:15], seed, seed+6)
		fresh := b.s.history[15:]
		if got := quotaTypes(fresh); got != "[pc,aw,pc,aw,pc,aw,can]" {
			t.Fatalf("segment B's fresh rows = %s, want exactly cap-seed (6) counted rows and then the continue_as_new", got)
		}
		b.mustBeCleanStop(t, quotaTypes(b.s.history))
		if err := store.AppendEventHistoryBatch(ctx, wfID, fresh); err != nil {
			t.Fatal(err)
		}
		if got := count(); got != int64(len(b.s.history)) {
			t.Fatalf("after segment B: database event_count = %d, want %d (the whole history: replayed A and B's fresh rows)", got, len(b.s.history))
		}
	})
}

// D3: a replay from a compacted state arrives at the count the live run had. Compaction rewrites the rows, never event_count, and keeps the steps.
func TestAHeldWaitForEventReplayedFromCompactionKeepsTheLiveCount(t *testing.T) {
	eachDialectWithCountFixture(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore, _ string) {
		ctx := context.Background()
		wfID := quotaFreshWorkflow(t, d, db)
		count := eventCountReader(t, db, d, wfID)
		rows := eventRowCounter(t, db, d, wfID)

		a := quotaSegmentA(t)
		if err := store.AppendEventHistoryBatch(ctx, wfID, a.s.history); err != nil {
			t.Fatal(err)
		}
		before, rowsBefore := count(), rows()
		if err := CompactWorkflowHistory(ctx, store, wfID, 10, nil); err != nil {
			t.Fatal(err)
		}
		if rowsAfter := rows(); rowsAfter >= rowsBefore {
			t.Fatalf("precondition: compaction removed no live rows (%d -> %d), so the replay below is not from a compacted state", rowsBefore, rowsAfter)
		}
		if got := count(); got != before {
			t.Fatalf("compaction moved event_count %d -> %d: it must write none", before, got)
		}
		state, err := store.LoadCompactionState(ctx, wfID)
		if err != nil || state == nil {
			t.Fatalf("checkpoint = %v, error = %v", state, err)
		}
		tail, err := store.LoadEventHistory(ctx, wfID)
		if err != nil {
			t.Fatal(err)
		}
		compacted := buildFullHistoryFromCompaction(tail, state)

		seed := int(before)
		live := quotaSegmentB(t, a.s.history[:15:15], seed, seed+6)
		fromCompaction := quotaSegmentB(t, compacted, seed, seed+6)
		if len(compacted) != 15 {
			t.Fatalf("the rebuilt history has %d rows, want the 15 A wrote", len(compacted))
		}
		if live.s.eventCount != fromCompaction.s.eventCount || quotaTypes(live.s.history) != quotaTypes(fromCompaction.s.history) ||
			live.counter.calls != fromCompaction.counter.calls || len(live.s.history) != len(fromCompaction.s.history) {
			t.Fatalf("live: count=%d claims=%d %s\ncompacted: count=%d claims=%d %s", live.s.eventCount, live.counter.calls, quotaTypes(live.s.history),
				fromCompaction.s.eventCount, fromCompaction.counter.calls, quotaTypes(fromCompaction.s.history))
		}
		fromCompaction.mustBeCleanStop(t, quotaTypes(fromCompaction.s.history))
	})
}

// D4: a lost segment. A worker that dies after a held wait wrote its rows leaves event_count where the last flush put it, behind rows that ARE in history
// (flush_dialect.go reads the count and never writes it). The next claim's seed is therefore short; replay ending raises it, so the successor stops at
// the same row a seed read from a complete append would, and does so every time it is claimed again.
func TestAHeldWaitForEventAfterALostWorkerKeepsItsCount(t *testing.T) {
	eachDialectWithCountFixture(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore, _ string) {
		ctx := context.Background()
		wfID := quotaFreshWorkflow(t, d, db)
		count := eventCountReader(t, db, d, wfID)

		a := quotaSegmentA(t)
		if err := store.AppendEventHistoryBatch(ctx, wfID, a.s.history); err != nil {
			t.Fatal(err)
		}
		complete := int(count())
		admin := testutil.AdminDB(t, db, d)
		if _, err := admin.Exec(setEventCountSQL(d), 2, wfID); err != nil {
			t.Fatalf("setting event_count: %v", err)
		}
		if got := count(); got != 2 {
			t.Fatalf("precondition: event_count reads %d after the update, want 2", got)
		}
		stale, err := store.GetEventCount(ctx, wfID)
		if err != nil || stale != 2 {
			t.Fatalf("GetEventCount = %d (%v), want the stale 2", stale, err)
		}

		want := quotaSegmentB(t, a.s.history[:15:15], complete, complete+6)
		for claim := 1; claim <= 2; claim++ {
			got := quotaSegmentB(t, a.s.history[:15:15], stale, complete+6)
			if got.s.eventCount != want.s.eventCount || quotaTypes(got.s.history) != quotaTypes(want.s.history) || got.counter.calls != want.counter.calls {
				t.Fatalf("claim %d from the stale seed: count=%d claims=%d %s\nfrom a complete seed: count=%d claims=%d %s", claim, got.s.eventCount, got.counter.calls,
					quotaTypes(got.s.history), want.s.eventCount, want.counter.calls, quotaTypes(want.s.history))
			}
			got.mustBeCleanStop(t, quotaTypes(got.s.history))
		}
	})
}

package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

const idleWaitTimeoutMs int64 = 7_200_000

// Keep virtual stamps ahead of the real clock used to stamp fresh records.
var idleWaitStartMs = time.Now().Add(time.Hour).UnixMilli()

func idleWaitSegment(t *testing.T, hist []EventRecord, elapsed int64, counter *eventClaimCounter, opts ...EngineOption) (*execSession, int64, []byte) {
	t.Helper()
	s := waitForEventSession(t, counter, hist, len(hist) > 0)
	s.nowMs = idleWaitStartMs
	now := idleWaitStartMs + elapsed
	s.engine.nowFn = func() int64 { return now }
	// recordEvent floors its wall-clock stamp to the durable clock. Advance
	// that floor at the fresh claim, after replay has consumed old timestamps.
	onCall := counter.onCall
	counter.onCall = func(n int) {
		s.nowMs = now
		if onCall != nil {
			onCall(n)
		}
	}
	for _, opt := range opts {
		opt(s.engine)
	}
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	word := s.WaitForEvent(ctx, nil, "webhook-ingest", "await_webhook", "{}",
		`["__evt:payment"]`, idleWaitTimeoutMs, 0, 400)
	return s, word, buf
}

func TestALongIdleWaitForEventHasBoundedQuota(t *testing.T) {
	eachDialectWithCountFixture(t, func(t *testing.T, d testutil.Dialect, db *sql.DB, store WorkflowStore, _ string) {
		// A previous run of this test can leave a durable checkpoint behind.
		wfID := uuid.NewString()
		seedWorkflowInstance(t, db, d, wfID)
		ctx := context.Background()
		count := eventCountReader(t, db, d, wfID)
		rows := eventRowCounter(t, db, d, wfID)
		var hist []EventRecord
		var elapsed, due int64
		advance := func(until int64) {
			t.Helper()
			for due <= until {
				elapsed = due
				counter := &eventClaimCounter{}
				prior := len(hist)
				s, word, _ := idleWaitSegment(t, hist, elapsed, counter)
				if word != callSuspendSentinel || s.suspendErr == nil || counter.calls != 1 || len(s.history) != prior+2 {
					t.Fatalf("at +%d ms: word=%d suspend=%v calls=%d new records=%d", elapsed, word, s.suspendErr, counter.calls, len(s.history)-prior)
				}
				hist = s.history
				if err := store.AppendEventHistoryBatch(ctx, wfID, hist[prior:]); err != nil {
					t.Fatal(err)
				}
				due = s.suspendErr.Until.UnixMilli() - idleWaitStartMs
				if due <= elapsed {
					t.Fatalf("await did not advance the scheduled wake: %d -> %d", elapsed, due)
				}
			}
		}
		compact := func() []byte {
			t.Helper()
			if err := CompactWorkflowHistory(ctx, store, wfID, 10, nil); err != nil {
				t.Fatal(err)
			}
			state, err := store.LoadCompactionState(ctx, wfID)
			if err != nil || state == nil {
				t.Fatalf("checkpoint = %v, error = %v", state, err)
			}
			raw, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			tail, err := store.LoadEventHistory(ctx, wfID)
			if err != nil {
				t.Fatal(err)
			}
			hist = buildFullHistoryFromCompaction(tail, state)
			return raw
		}

		advance(0)
		if got := count(); got != 2 {
			t.Fatalf("initial event_count = %d, want 2", got)
		}
		advance(600_000)
		beforeRows := rows()
		checkpoint := compact()
		if got := rows(); got != 5 || got >= beforeRows {
			t.Fatalf("compaction live rows: %d -> %d, want 5 remaining", beforeRows, got)
		}

		advance(720_000)
		atRamp := count()
		advance(1_500_000)
		late := count()
		after := compact()
		if atRamp != 16 || late != atRamp {
			t.Errorf("event_count at +720s and +1500s = %d -> %d, want 16 -> 16", atRamp, late)
		}
		if !bytes.Equal(after, checkpoint) {
			t.Errorf("checkpoint changed after ramp: %d -> %d bytes", len(checkpoint), len(after))
		}

		last := hist[len(hist)-1]
		counter := &eventClaimCounter{}
		s, word, _ := idleWaitSegment(t, hist, 1_500_000, counter)
		if last.EventType != EventTypeAwaitSignals || last.TimeoutMs != 6_522_000 ||
			word != callSuspendSentinel || s.suspendErr == nil ||
			s.suspendErr.Until.UnixMilli() != last.TimestampMs+last.TimeoutMs ||
			s.suspendErr.Until.UnixMilli() != idleWaitStartMs+idleWaitTimeoutMs ||
			counter.calls != 0 || len(s.history) != 16 {
			t.Fatalf("replayed frontier: timeout=%d word=%d suspend=%v claims=%d records=%d", last.TimeoutMs, word, s.suspendErr, counter.calls, len(s.history))
		}
	})
}

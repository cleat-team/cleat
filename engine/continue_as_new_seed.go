package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"time"
)

// The seed row (cleat#5050). When the event cap continues a run while a WaitForEvent is in flight, the successor is created with ONE row already in
// its history, an admin_action row (a row the guest never sees: operator_audit_rows.go) whose request column carries the deadlines the successor is
// owed. The carry therefore lives in the successor's own durable state, not in its guest input, and is available to a successor that starts after
// the predecessor's history is gone.
const (
	seedOperator = "cleat-engine"
	seedAction   = "carry_wait_deadlines"
)

// continueAsNewSeed returns the row(s) a successor's history starts with, or nil. The ONE construction, called from every dialect's ContinueAsNew
// before its transaction begins. It reads NOTHING from the store and returns no error: the continuation record comes from newEvents, or from the
// record the worker already loaded and attached to ctx (WithContinuationRecordFrom), and a record it cannot find or parse means nothing is owed, so
// the successor gets today's window (the safe direction). No failure of this builder can reach the worker's terminal ContinueAsNew branch.
func continueAsNewSeed(ctx context.Context, log *slog.Logger, predecessorID string, newEvents []EventRecord) []EventRecord {
	var rec *EventRecord
	for i := len(newEvents) - 1; i >= 0; i-- { // the LAST continue_as_new: a defer drain records after it
		if newEvents[i].EventType == EventTypeContinueAsNew {
			rec = &newEvents[i]
			break
		}
	}
	if rec == nil {
		// The crash window: the continuation was flushed by an earlier attempt that died before ContinueAsNew committed, so it is in the history
		// the worker loaded and not in this segment's new events.
		if c, ok := ContinuationRecordFrom(ctx); ok {
			rec = &c
		}
	}
	if rec == nil || rec.WaitDeadlinesOwed == "" {
		return nil
	}
	if _, ok := parseWaitDeadlineCarry(rec.WaitDeadlinesOwed); !ok {
		if log != nil {
			log.WarnContext(ctx, "continue-as-new: the recorded wait deadlines do not parse; the successor gets its own window (cleat#5050)", "workflow_id", predecessorID)
		}
		return nil
	}
	return []EventRecord{{
		Step:        0,
		EventType:   EventTypeAdminAction,
		Service:     seedOperator,
		Op:          seedAction,
		Err:         "deadlines of WaitForEvent calls in flight when run " + predecessorID + " reached its event cap (cleat#5050)",
		Request:     rec.WaitDeadlinesOwed,
		TimestampMs: time.Now().UnixMilli(),
	}}
}

// isCarrySeed is the ONE recogniser of a seed row, applied to a stored or compaction-expanded record and to a compacted event: an admin_action whose
// request parses strictly as a carry. It reads neither Service nor Op, which compaction drops.
func isCarrySeed(t EventType, request string) bool {
	if t != EventTypeAdminAction || request == "" {
		return false
	}
	_, ok := parseWaitDeadlineCarry(request)
	return ok
}

// carriedWaitsFrom returns the entries this run's seed hands it, or nil. It looks only at history[0]. Pure: no store.
func carriedWaitsFrom(history []EventRecord) []carriedWait {
	if len(history) == 0 || !isCarrySeed(history[0].EventType, history[0].Request) {
		return nil
	}
	waits, _ := parseWaitDeadlineCarry(history[0].Request)
	return waits
}

type continuationRecordKey struct{}

// WithContinuationRecordFrom returns ctx carrying the LAST continue_as_new record in history, or ctx unchanged when there is none. The worker calls
// it with the history it loaded to replay the run, so a continuation whose record was flushed by an earlier attempt that died before ContinueAsNew
// committed reaches the store's seed builder without a second read (cleat#5050).
func WithContinuationRecordFrom(ctx context.Context, history []EventRecord) context.Context {
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].EventType == EventTypeContinueAsNew {
			return context.WithValue(ctx, continuationRecordKey{}, history[i])
		}
	}
	return ctx
}

// ContinuationRecordFrom returns the record WithContinuationRecordFrom attached. continueAsNewSeed is its production caller.
func ContinuationRecordFrom(ctx context.Context) (EventRecord, bool) {
	rec, ok := ctx.Value(continuationRecordKey{}).(EventRecord)
	return rec, ok
}

// runCreatedInThisTxKey marks the one run whose row the current transaction inserted. previousStoredChecksum answers "" for it without a query:
// no event can precede step 0 of a run created a statement earlier in the same transaction. Set by ContinueAsNew around the seed append and by ResetRun (cleat#1985) around the copy of the prefix, and by nothing else: each is a transaction that inserted the run row itself.
type runCreatedInThisTxKey struct{}

func withRunCreatedInThisTx(ctx context.Context, runID string) context.Context {
	return context.WithValue(ctx, runCreatedInThisTxKey{}, runID)
}

func runCreatedInThisTx(ctx context.Context, runID string) bool {
	v, _ := ctx.Value(runCreatedInThisTxKey{}).(string)
	return runID != "" && v == runID
}

// strictJSONDecode decodes b into v refusing unknown fields and trailing data.
func strictJSONDecode(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	return !dec.More()
}

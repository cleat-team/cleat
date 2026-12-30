package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// eventHistoryLoader is the one store method the worker's history load calls.
// engine.WorkflowStore satisfies it; the seam exists so the timing wrapper can
// be tested without a database or the package-level engine.DebugTiming flag.
type eventHistoryLoader interface {
	LoadEventHistory(ctx context.Context, workflowID string) ([]engine.EventRecord, error)
}

// loadEventHistoryTimed makes exactly one LoadEventHistory call with the given
// ctx and id and returns its result and error unchanged. When timed is true it
// also returns how long that call took, read immediately after the call and
// before any caller branch; when timed is false it reads no clock and returns
// 0, so a worker with CLEAT_DEBUG_TIMING off does the same work as before
// (cleat#5172).
func loadEventHistoryTimed(ctx context.Context, s eventHistoryLoader, workflowID string, timed bool) ([]engine.EventRecord, time.Duration, error) {
	if !timed {
		history, err := s.LoadEventHistory(ctx, workflowID)
		return history, 0, err
	}
	start := time.Now()
	history, err := s.LoadEventHistory(ctx, workflowID)
	return history, time.Since(start), err
}

// logHistoryLoaded writes the CLEAT_DEBUG_TIMING "loaded history events" line.
// The first four fields are the ones the line carried before cleat#5172, in the
// same order. elapsed_ms is the worker-path history load (the store call only)
// as a float in milliseconds, at microsecond resolution: unlike the int64
// elapsed_ms fields elsewhere in this package, which truncate with
// .Milliseconds(), this quantity is sub-millisecond (the store proxy for the
// same read was 0.7 ms at K=0 on PostgreSQL, docs/benchmarks/resident-latency-breakdown.md),
// and a truncating int would log it as 0.
func logHistoryLoaded(logger *slog.Logger, workerID string, wf *engine.WorkflowInstance, count int, elapsed time.Duration) {
	logger.InfoContext(context.Background(), "loaded history events",
		"worker_id", workerID, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "count", count,
		"elapsed_ms", float64(elapsed.Microseconds())/1000)
}

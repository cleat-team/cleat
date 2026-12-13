package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// The bound on a run no worker can serve because of a capability its binary requires (cleat#4946 slice 3c).
//
// This is the claim-time backstop behind the deploy admission check (design docs/design/tier-capabilities.md §9.9/§9.10). A worker that
// does not serve a call id the run's module imports releases the run for another worker, exactly as it does for a missing plugin
// (cleat#1710). Unbounded, that re-creates the loop cleat#4857 fixed: the run cycles for ever, one claim per backoff, when no worker in
// the pool serves the capability. The count of consecutive capability_check releases is stored on the run
// (engine.CapabilityCheckReleaser; WorkflowInstance.CapabilityCheckReleases is what the claim reads back), the release that counts is
// the same UPDATE that releases, and a claim that passes the check sets it to zero. It is its own column, never the plugin counter: the
// two bounds are independent, and a release for one must not consume the other's budget.
//
// What the bound costs, stated because it is a choice: a run it fails ends `failed`, not `dead_lettered`, so RetryWorkflow does not
// bring it back when a capable worker is deployed later. It is not a retry exhaustion, which is the dead letter queue's meaning. And
// because the bound counts claims rather than time, it assumes the workers that serve the capability are not a small minority of the
// pool that claims (see engine.MaxConsecutiveCapabilityCheckReleases).

// opCapabilityCheck is the release reason that is counted. setup.go's call site keeps its literal "capability_check" on purpose: the
// guard TestNeitherPreflightCheckTerminatesTheRun reads that literal, and it must keep meaning what it says.
const opCapabilityCheck = "capability_check"

// capabilityCheckExhausted is the ONLY predicate that lets a capability_check failure end a run. A count that was not read (nil) never
// does: a path that does not project the column can cause an extra clear, and never a failure.
func capabilityCheckExhausted(n *int64) bool {
	return n != nil && *n >= engine.MaxConsecutiveCapabilityCheckReleases
}

// capabilityCheckReleasesExhaustedMessage is the named error a run ends with at the bound. It is a message prefix with error_op =
// "capability_check", not a new error_code value: a new code reaches API, SDK and doc enumerations that this change does not touch.
func capabilityCheckReleasesExhaustedMessage(n, limit int64, workerID string, missing []string) string {
	return fmt.Sprintf("capability_check_releases_exhausted: no worker served this run in %d consecutive capability_check releases (limit %d); required capabilities no claiming worker served, as seen by worker %s: %s",
		n, limit, workerID, strings.Join(missing, "; "))
}

// failRunForCapabilityCheckExhausted ends the run at the bound, through the ordinary terminal-failure path, so the failure is the run's
// sealed error_msg/error_code/error_op like any other.
//
// The run is failed WITHOUT its defers. A defer segment needs the same missing capability, so it would be claimed and stopped by this
// same check. It is not eligible for the dead-letter queue: this is not a retry exhaustion.
func (w *Worker) failRunForCapabilityCheckExhausted(wf *engine.WorkflowInstance, startedAt time.Time, n int64, missing []string) {
	ctx := context.Background()
	msg := capabilityCheckReleasesExhaustedMessage(n, engine.MaxConsecutiveCapabilityCheckReleases, w.id, missing)
	applied, _ := w.writeTerminalFailure(wf, msg, engine.ErrPermanent.String(), opCapabilityCheck, false, nil, nil)
	if !applied {
		return
	}
	w.logger.ErrorContext(ctx, "capability check bound: no worker served this run, so it is failed naming the required capabilities no claiming worker served",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"count", n, "limit", engine.MaxConsecutiveCapabilityCheckReleases, "missing", missing)
	w.notifyTerminal(wf, "failed")
	w.Metrics.RecordWorkflowFailed(ctx, wf.DefName, "")
	w.Metrics.RecordWorkflowDuration(ctx, time.Since(startedAt), wf.DefName, "failed", "")
}

// releaseCountingCapabilityCheck is the release function returnToQueueWith gets for a capability_check release. It releases the run and
// adds one to its stored count in one UPDATE. Only "this store cannot count" falls back to the plain release: a lost fence or a store
// error must not trigger a second release.
func (w *Worker) releaseCountingCapabilityCheck(ctx context.Context, wf *engine.WorkflowInstance, reason string, st engine.WorkflowStore, until time.Time) error {
	if r, ok := st.(engine.CapabilityCheckReleaser); ok {
		err := r.ReleaseForCapabilityCheck(ctx, wf.ID, w.id, wf.Generation, until)
		if !errors.Is(err, engine.ErrCapabilityCheckCounterUnsupported) {
			return err // nil, ErrFenceLost, or a store error: returnToQueueWith handles each exactly as it does for a plain release
		}
	}
	w.noteUncountedCapabilityCheckRelease(wf, reason)
	return st.ReleaseWorkflow(ctx, wf.ID, w.id, wf.Generation, until) // the run is still released
}

// noteUncountedCapabilityCheckRelease says out loud that a release could not be counted, so the run is not bounded on this store. It is
// throttled like the release's own WARN (one per run per unservableWarnEvery per worker), because this fires every backoff. No new
// metric: cleat_workflow_releases_total{check="capability_check"} already counts the release.
func (w *Worker) noteUncountedCapabilityCheckRelease(wf *engine.WorkflowInstance, reason string) {
	level := slog.LevelDebug
	if w.shouldWarnUnservable(wf.ID, "capability_check_uncounted", time.Now()) {
		level = slog.LevelWarn
	}
	w.logger.Log(context.Background(), level,
		"this capability_check release could not be counted; the run is not bounded on this store",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "reason", reason)
}

// clearCapabilityCheckReleases sets the stored count to zero after a claim that passed the capability check. No error ever fails the
// run: a missed clear can only over-count, and the next passing claim clears it.
func (w *Worker) clearCapabilityCheckReleases(wf *engine.WorkflowInstance, execStore engine.WorkflowStore) {
	r, ok := execStore.(engine.CapabilityCheckReleaser)
	if !ok {
		return // the expected state for a store that does not count
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.dbCallDeadline())
	defer cancel()
	err := r.ClearCapabilityCheckReleases(ctx, wf.ID, w.id, wf.Generation)
	switch {
	case err == nil:
	case errors.Is(err, engine.ErrCapabilityCheckCounterUnsupported):
		w.logger.DebugContext(context.Background(), "capability check counter: the shard holding this run does not count",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
	default:
		w.logger.WarnContext(context.Background(), "could not clear the capability_check release count; it may be high until the next passing claim",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
}

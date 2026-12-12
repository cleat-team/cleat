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

// The bound on a run no worker can serve because of a plugin it names (cleat#4857).
//
// cleat#1710 made a worker that lacks a plugin the run's binary names release the run for another worker instead of failing it. That is
// right for a mixed-version pool, and unbounded when no worker in the pool has the plugin: the run cycled for ever, one claim per backoff,
// with only a throttled per-worker WARN. The count of consecutive plugin_check releases is now stored on the run
// (engine.PluginCheckReleaser; WorkflowInstance.PluginCheckReleases is what the claim reads back), the release that counts is the same
// UPDATE that releases, and a claim that passes the check sets it to zero.
//
// What the bound costs, stated because it is a choice: a run it fails ends `failed`, not `dead_lettered`, so RetryWorkflow (which moves
// only dead_lettered runs back to ready) does not bring it back when the plugin is deployed later. It is not a retry exhaustion, which is
// the dead letter queue's meaning. And because the bound counts claims rather than time, it assumes the workers that have the plugin are
// not a small minority of the pool that claims (see engine.MaxConsecutivePluginCheckReleases).

// opPluginCheck is the release reason that is counted. setup.go's call site keeps its literal "plugin_check" on purpose: the guard
// TestNeitherPreflightCheckTerminatesTheRun reads that literal, and it must keep meaning what it says.
const opPluginCheck = "plugin_check"

// pluginCheckExhausted is the ONLY predicate that lets a plugin_check failure end a run. A count that was not read (nil) never does: a
// path that does not project the column can cause an extra clear, and never a failure.
func pluginCheckExhausted(n *int64) bool {
	return n != nil && *n >= engine.MaxConsecutivePluginCheckReleases
}

// pluginCheckReleasesExhaustedMessage is the named error a run ends with at the bound. It is a message prefix with error_op =
// "plugin_check", not a new error_code value: a new code reaches API, SDK and doc enumerations that this change does not touch.
func pluginCheckReleasesExhaustedMessage(n, limit int64, workerID string, problems []string) string {
	return fmt.Sprintf("plugin_check_releases_exhausted: no worker served this run in %d consecutive plugin_check releases (limit %d); unmet plugin dependencies, as seen by worker %s: %s",
		n, limit, workerID, strings.Join(problems, "; "))
}

// failRunForPluginCheckExhausted ends the run at the bound, through the ordinary terminal-failure path, so the failure is the run's
// sealed error_msg/error_code/error_op like any other.
//
// The run is failed WITHOUT its defers. A defer segment needs the same missing plugin, so it would be claimed and stopped by this same
// check. It is not eligible for the dead-letter queue: this is not a retry exhaustion.
func (w *Worker) failRunForPluginCheckExhausted(wf *engine.WorkflowInstance, startedAt time.Time, n int64, problems []string) {
	ctx := context.Background()
	msg := pluginCheckReleasesExhaustedMessage(n, engine.MaxConsecutivePluginCheckReleases, w.id, problems)
	applied, _ := w.writeTerminalFailure(wf, msg, engine.ErrPermanent.String(), opPluginCheck, false, nil, nil)
	if !applied {
		return
	}
	w.logger.ErrorContext(ctx, "plugin check bound: no worker served this run, so it is failed naming its unmet plugin dependencies",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"count", n, "limit", engine.MaxConsecutivePluginCheckReleases, "problems", problems)
	w.notifyTerminal(wf, "failed")
	w.Metrics.RecordWorkflowFailed(ctx, wf.DefName, "")
	w.Metrics.RecordWorkflowDuration(ctx, time.Since(startedAt), wf.DefName, "failed", "")
}

// releaseCountingPluginCheck is the release function returnToQueueWith gets for a plugin_check release. It releases the run and adds one
// to its stored count in one UPDATE. Only "this store cannot count" falls back to the plain release: a lost fence or a store error must
// not trigger a second release.
func (w *Worker) releaseCountingPluginCheck(ctx context.Context, wf *engine.WorkflowInstance, reason string, st engine.WorkflowStore, until time.Time) error {
	if r, ok := st.(engine.PluginCheckReleaser); ok {
		err := r.ReleaseForPluginCheck(ctx, wf.ID, w.id, wf.Generation, until)
		if !errors.Is(err, engine.ErrPluginCheckCounterUnsupported) {
			return err // nil, ErrFenceLost, or a store error: returnToQueueWith handles each exactly as it does for a plain release
		}
	}
	w.noteUncountedPluginCheckRelease(wf, reason)
	return st.ReleaseWorkflow(ctx, wf.ID, w.id, wf.Generation, until) // the run is still released
}

// noteUncountedPluginCheckRelease says out loud that a release could not be counted, so the run is not bounded on this store. It is
// throttled like the release's own WARN (one per run per unservableWarnEvery per worker), because this fires every backoff. No new
// metric: cleat_workflow_releases_total{check="plugin_check"} already counts the release.
func (w *Worker) noteUncountedPluginCheckRelease(wf *engine.WorkflowInstance, reason string) {
	level := slog.LevelDebug
	if w.shouldWarnUnservable(wf.ID, "plugin_check_uncounted", time.Now()) {
		level = slog.LevelWarn
	}
	w.logger.Log(context.Background(), level,
		"this plugin_check release could not be counted; the run is not bounded on this store",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "reason", reason)
}

// clearPluginCheckReleases sets the stored count to zero after a claim that passed the plugin check. No error ever fails the run: a
// missed clear can only over-count, and the next passing claim clears it.
func (w *Worker) clearPluginCheckReleases(wf *engine.WorkflowInstance, execStore engine.WorkflowStore) {
	r, ok := execStore.(engine.PluginCheckReleaser)
	if !ok {
		return // the expected state for a store that does not count
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.dbCallDeadline())
	defer cancel()
	err := r.ClearPluginCheckReleases(ctx, wf.ID, w.id, wf.Generation)
	switch {
	case err == nil:
	case errors.Is(err, engine.ErrPluginCheckCounterUnsupported):
		w.logger.DebugContext(context.Background(), "plugin check counter: the shard holding this run does not count",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
	default:
		w.logger.WarnContext(context.Background(), "could not clear the plugin_check release count; it may be high until the next passing claim",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
}

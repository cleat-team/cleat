package engine

// Reset a run to a step (cleat#1985): the operator verb that starts a NEW run of the same workflow whose history is the first N events of
// an existing run, and closes the old run if it is still open.
//
// Why a new run and not a rewind. Retention and settlement made a failed run's history final (cleat#1973, cleat#1975), and a worker
// that still holds the old run is fenced by its generation. The new run is a continuation in the one sense every reader of
// `continued_from` already understands ("this workflow's live run is now X"), so signals, cancels and the terminal-run walk follow it
// with no new link column and no migration. The cost is that a reset of an already settled run cannot be told from a
// continue-as-new by the link alone; the reply and the request's audit row carry the step.
//
// The pure rules live here, once, so the three dialects differ only in SQL (cleat#826): what a prefix may contain, where a cut may
// fall, which keys the new run must hold, and what is dropped.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

// RunResetter is implemented by a store that can reset a run to a step. It is optional, as SignalReceiptStore is: WorkflowStore is a
// public interface and an out-of-tree store that lacks it answers ErrAdminOpNotImplemented.
type RunResetter interface {
	ResetRun(ctx context.Context, req ResetRunRequest) (ResetRunResult, error)
}

// ResetRunRequest is one reset. Step is an EVENT step, as the history listing shows it: steps 0..Step-1 are copied and step Step runs again.
type ResetRunRequest struct {
	WorkflowID string
	Generation int64
	Step       int
	Operator   string
}

// ResetStepRef names the event the new run executes first, so a caller can see what it is about to re-do.
type ResetStepRef struct {
	Step      int
	EventType string
	Service   string
	Op        string
}

// ResetRunResult says what a reset did and what it left behind.
type ResetRunResult struct {
	NewRunID  string
	OldStatus string
	// OldClosed is true when the old run was open and the reset closed it; a settled run is left exactly as it was.
	OldClosed bool
	// CancelRequestDropped is true when a settled run carried a cancellation request that the new run does not inherit.
	CancelRequestDropped bool
	Step                 int
	// ReexecutesFrom is the event at Step in the old history; nil when Step is the length of the history.
	ReexecutesFrom *ResetStepRef
	// DroppedSignals counts signal_received events recorded at or after Step. PendingSignalsLeft counts signals still unconsumed on the old
	// run, which stay there. DroppedPromises and DroppedChildren count the old run's promises and its (non-continuation) children,
	// every one of which was created at or after Step because a prefix holding one is refused.
	DroppedSignals     int
	PendingSignalsLeft int
	DroppedPromises    int
	DroppedChildren    int
}

// ResetRun validates a reset as ForceFail validates its request and hands it to the store.
func ResetRun(ctx context.Context, store WorkflowStore, req ResetRunRequest) (ResetRunResult, error) {
	if req.WorkflowID == "" {
		return ResetRunResult{}, adminErrorf(ErrAdminBadRequest, "reset: workflow ID is required")
	}
	if req.Generation < 0 {
		return ResetRunResult{}, adminErrorf(ErrAdminBadRequest, "reset: generation must be >= 0")
	}
	if req.Step < 1 {
		return ResetRunResult{}, adminErrorf(ErrAdminBadRequest,
			"reset: step must be >= 1 (step 0 would start the workflow over: start a new run instead)")
	}
	if req.Operator == "" {
		req.Operator = "unknown"
	}
	rr, ok := store.(RunResetter)
	if !ok {
		return ResetRunResult{}, fmt.Errorf("reset: %w", ErrAdminOpNotImplemented)
	}
	res, err := rr.ResetRun(ctx, req)
	if err != nil {
		return ResetRunResult{}, fmt.Errorf("reset: %w", err)
	}
	slog.WarnContext(ctx, "admin: reset workflow to a step",
		"workflow_id", req.WorkflowID,
		"new_run_id", res.NewRunID,
		"operator", req.Operator,
		"generation", req.Generation,
		"step", req.Step,
		"old_status", res.OldStatus,
		"old_closed", res.OldClosed,
	)
	return res, nil
}

// resetMultiShardKey is set by ShardedStore.ResetRun when the store has more than one shard. A lock or scope row lives on the shard its KEY
// hashes to, not on the run's shard, so a reset that would have to move or re-take one cannot do it inside the run's one transaction.
type resetMultiShardKey struct{}

func withResetMultiShard(ctx context.Context) context.Context {
	return context.WithValue(ctx, resetMultiShardKey{}, true)
}

func resetIsMultiShard(ctx context.Context) bool {
	v, _ := ctx.Value(resetMultiShardKey{}).(bool)
	return v
}

// resetFailAfterMoveKey carries a test's failpoint: an error returned after every move and before the commit, to prove one transaction.
type resetFailAfterMoveKey struct{}

func withResetFailAfterMove(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, resetFailAfterMoveKey{}, err)
}

// resetFailAfterMove is nil unless a test set it.
func resetFailAfterMove(ctx context.Context) error {
	err, _ := ctx.Value(resetFailAfterMoveKey{}).(error)
	return err
}

// resetBeforeKeyMoveKey carries a test's hook: a function run after the old run is closed and before any held key is moved, which is where a
// concurrent release or the expiry reaper can take a row the early ownership read saw.
type resetBeforeKeyMoveKey struct{}

func withResetBeforeKeyMove(ctx context.Context, f func()) context.Context {
	return context.WithValue(ctx, resetBeforeKeyMoveKey{}, f)
}

// resetBeforeKeyMove runs the test's hook, if any.
func resetBeforeKeyMove(ctx context.Context) {
	if f, _ := ctx.Value(resetBeforeKeyMoveKey{}).(func()); f != nil {
		f()
	}
}

// The refusals. Each is wrapped in a classifiedError at its use, so the HTTP layer reads the class and a test reads the sentinel.
var (
	errResetChainBroken         = errors.New("the stored checksum chain does not verify")
	errResetKeyHeldElsewhere    = errors.New("a lock the run held at that step is now held by another workflow")
	errResetScopeUnknown        = errors.New("whether the run still held its scope at that step cannot be told")
	errResetMultiShardKey       = errors.New("a lock or scope would have to move between shards")
	errResetCompacted           = errors.New("the run's history is compacted")
	errResetHistoryRemoved      = errors.New("the run's history was removed by retention")
	errResetNoHistory           = errors.New("the run has no history to copy")
	errResetHasSuccessor        = errors.New("the run already has a successor")
	errResetUnreplayable        = errors.New("the prefix holds an event a reset cannot carry")
	errResetCutsACall           = errors.New("the step falls inside a multi-record call")
	errResetStepOutOfRange      = errors.New("the step is outside the history")
	errResetStatusNotResettable = errors.New("the run is in a status a reset does not act on")
)

// resetKey is a concurrency key the prefix says the run held at step N.
type resetKey struct {
	Key  string
	Step int // the step of the acquiring event
	// Scope is true for the last successful scope_acquired; false for an acquire_lock.
	Scope bool
}

// resetPair says whether record next continues the multi-record call prev belongs to. Every row is one spec's Role (see
// TestEveryMultiRecordStepIsKnownToTheResetCut): a record of that spec's PREFIX role, followed by one the same call goes on with.
type resetPair struct {
	spec string
	// continues reports whether next belongs to the same call as prev, given that prev is a prefix record of the spec.
	continues func(prev, next *EventRecord) bool
}

// resetMultiRecordSteps is the cut table (D6): one entry per stepSpec that sets Role. A cut between prev and next is refused when
// continues(prev, next) holds.
var resetMultiRecordSteps = []resetPair{
	{"call_with_retry", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeCallAttemptFailed &&
			(n.EventType == EventTypeCallAttemptFailed || n.EventType == EventTypeCall || n.EventType == EventTypeCallRetryRefused)
	}},
	{"call_with_heartbeat", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeHeartbeat && (n.EventType == EventTypeHeartbeat || n.EventType == EventTypeCall)
	}},
	{"plugin_call_streaming", func(p, n *EventRecord) bool {
		return p.EventType == EventTypePluginCallStreamChunk && !IsEmptyStreamMarker(*p) && !p.StreamFinish &&
			n.EventType == EventTypePluginCallStreamChunk
	}},
	{"await_signals", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeAwaitSignals && p.TimeoutMs > 0 && n.EventType == EventTypeSignalReceived
	}},
	{"await_promise", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeAwaitPromise && p.TimeoutMs > 0 &&
			(n.EventType == EventTypePromiseResolved || n.EventType == EventTypePromiseRejected)
	}},
	{"set_scope", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeScopeAcquired && p.Err != "" && n.EventType == EventTypeScopeAcquired
	}},
	{"await_any_child", func(p, n *EventRecord) bool {
		return p.EventType == EventTypeAwaitAnyChild && p.Response == "" && n.EventType == EventTypeAwaitAnyChild
	}},
}

// resetStepContinues reports whether the record at i+1 continues the multi-record call the record at i belongs to.
func resetStepContinues(history []EventRecord, i int) bool {
	if i < 0 || i+1 >= len(history) {
		return false
	}
	for _, p := range resetMultiRecordSteps {
		if p.continues(&history[i], &history[i+1]) {
			return true
		}
	}
	return false
}

// resetCallStart returns the first step of the call a cut at n would split, or n when it splits none. n is the step that runs again, so
// the cut falls between history[n-1] and history[n].
func resetCallStart(history []EventRecord, n int) int {
	if !resetStepContinues(history, n-1) {
		return n
	}
	start := n - 1
	for start > 0 && resetStepContinues(history, start-1) {
		start--
	}
	return start
}

// resetStepRef names the event at index i, or nil past the end.
func resetStepRef(history []EventRecord, i int) *ResetStepRef {
	if i < 0 || i >= len(history) {
		return nil
	}
	h := history[i]
	return &ResetStepRef{Step: h.Step, EventType: string(h.EventType), Service: h.Service, Op: h.Op}
}

// resetDroppedSignalEvents counts the signal_received events at or after n: signals the old run consumed that the new run will not see.
func resetDroppedSignalEvents(history []EventRecord, n int) int {
	c := 0
	for i := n; i < len(history); i++ {
		if history[i].EventType == EventTypeSignalReceived {
			c++
		}
	}
	return c
}

// resetHeldKeys is what the PREFIX says the run holds at step n: each acquire_lock that took its key and has no later release_lock for it,
// and the key of the last scope_acquired when it succeeded. The scope is only a CANDIDATE: a clear records no event, so whether it is still
// held is a fact about the store (see checkResetPrefix and the dialect's ResetRun).
func resetHeldKeys(prefix []EventRecord) []resetKey {
	locks := map[string]resetKey{}
	var scope *resetKey
	for i := range prefix {
		rec := &prefix[i]
		switch rec.EventType {
		case EventTypeAcquireLock:
			if rec.LockAcquired != 0 && rec.Err == "" {
				locks[rec.LockKey] = resetKey{Key: rec.LockKey, Step: rec.Step}
			}
		case EventTypeReleaseLock:
			if rec.Err == "" {
				delete(locks, rec.LockKey)
			}
		case EventTypeScopeAcquired:
			// Every acquire or switch releases the previous scope first, a failed one included, so the LAST record decides.
			if rec.Err == "" {
				scope = &resetKey{Key: rec.ScopeKey, Step: rec.Step, Scope: true}
			} else {
				scope = nil
			}
		}
	}
	out := make([]resetKey, 0, len(locks)+1)
	for _, k := range locks {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Step < out[j].Step })
	if scope != nil {
		out = append(out, *scope)
	}
	return out
}

// checkResetPrefix is every refusal that can be decided from the history and the stored checksums alone. history is the run's whole
// history, stored the checksum column by step. A refusal names the step it is about. It returns the keys the new run must hold.
func checkResetPrefix(workflowID string, history []EventRecord, stored map[int]string, n int) ([]resetKey, error) {
	if err := validateReplayStepDensity(history); err != nil {
		return nil, adminErrorf(ErrAdminStateConflict, "reset: workflow %s: %v", workflowID, err)
	}
	if n < 1 || n > len(history) {
		return nil, classifiedError{
			err: fmt.Errorf("reset: step %d is outside workflow %s's history (it has %d events, so the step must be from 1 to %d)",
				n, workflowID, len(history), len(history)),
			class: errors.Join(ErrAdminBadRequest, errResetStepOutOfRange),
		}
	}
	if start := resetCallStart(history, n); start != n {
		return nil, classifiedError{
			err: fmt.Errorf("reset: step %d falls inside a multi-record call that began at step %d, so the new run could not replay it. Reset to step %d",
				n, start, start),
			class: errors.Join(ErrAdminBadRequest, errResetCutsACall),
		}
	}
	prefix := history[:n]
	for i := range prefix {
		rec := &prefix[i]
		var why string
		switch {
		case rec.isPendingIntent():
			why = fmt.Sprintf("an unresolved ambiguous call (%s.%s). Resolve it with POST /api/admin/instances/%s/steps/%d/resolve first",
				rec.Service, rec.Op, workflowID, rec.Step)
		case rec.InDeferPhase || rec.InDeferSegment:
			why = "a defer-phase event, which belongs to the run's cleanup and cannot be replayed into a new run"
		case rec.EventType == EventTypeChildWorkflow:
			why = "a child workflow, which is keyed to the old run's id"
		case rec.EventType == EventTypeCreatePromise:
			why = "a promise, which is keyed to the old run's id"
		case rec.EventType == EventTypeUpdateReceived:
			why = "an update request, which is keyed to the old run's id"
		case rec.EventType == EventTypeContinueAsNew:
			why = "a continue-as-new, which means the run has a successor"
		}
		if why != "" {
			return nil, classifiedError{
				err:   fmt.Errorf("reset: workflow %s step %d is %s; reset to a step before it", workflowID, rec.Step, why),
				class: errors.Join(ErrAdminStateConflict, errResetUnreplayable),
			}
		}
	}
	// The chain is verified, strictly, BEFORE it is copied: recomputing it over a tampered source would launder the tamper into a
	// chain that verifies. verifyEventChain skips a step with no stored checksum, so an empty one is refused here first.
	for i := range prefix {
		if stored[prefix[i].Step] == "" {
			return nil, classifiedError{
				err:   fmt.Errorf("reset: workflow %s: chain broken at step %d (the event has no stored checksum)", workflowID, prefix[i].Step),
				class: errors.Join(ErrAdminStateConflict, errResetChainBroken),
			}
		}
	}
	if err := verifyEventChain(workflowID, prefix, stored, nil); err != nil {
		return nil, classifiedError{
			err:   fmt.Errorf("reset: workflow %s: chain broken: %v", workflowID, strings.TrimPrefix(err.Error(), "verify events: ")),
			class: errors.Join(ErrAdminStateConflict, errResetChainBroken),
		}
	}
	held := resetHeldKeys(prefix)
	// A scope held at the cut cannot be carried when the old run recorded ANY scope event at or after it: that event released the scope.
	if len(held) > 0 && held[len(held)-1].Scope {
		x := held[len(held)-1]
		first := x.Step
		for i := range prefix {
			if prefix[i].EventType == EventTypeScopeAcquired {
				first = prefix[i].Step
				break
			}
		}
		for i := n; i < len(history); i++ {
			if history[i].EventType == EventTypeScopeAcquired {
				return nil, resetScopeUnknown(workflowID, x, first)
			}
		}
	}
	return held, nil
}

// resetScopeUnknown is the refusal for a scope the prefix says was held and the store cannot confirm. first is the step of the run's
// first scope event, which is always accepted: no scope is in the prefix before it.
func resetScopeUnknown(workflowID string, x resetKey, first int) error {
	return classifiedError{
		err: fmt.Errorf("reset: workflow %s took scope %q at step %d and whether it still held it at the cut cannot be told "+
			"(releasing a scope records no event). Reset to step %d or earlier, which is before the run's first scope",
			workflowID, x.Key, x.Step, first),
		class: errors.Join(ErrAdminStateConflict, errResetScopeUnknown),
	}
}

// resetClassified wraps a sentinel with a message and a class.
func resetClassified(class, sentinel error, format string, args ...any) error {
	return classifiedError{err: fmt.Errorf(format, args...), class: errors.Join(class, sentinel)}
}

// resetOldRunMessage is the error_msg the old run is closed with.
func resetOldRunMessage(step int, newRunID, operator string) string {
	return fmt.Sprintf("reset to step %d as run %s by %s", step, newRunID, operator)
}

// resetCompactedRefusal is the refusal for a compacted run, which cannot be reset at any step: every step needs step 0, and compaction
// deleted the rows below its first retained step.
func resetCompactedRefusal(workflowID string, firstRetained int) error {
	where := ""
	if firstRetained > 0 {
		where = fmt.Sprintf(" (steps below %d were removed and survive only in the compaction state)", firstRetained)
	}
	return resetClassified(ErrAdminStateConflict, errResetCompacted,
		"reset: workflow %s's history is compacted%s, and a reset needs the run's first events; copying the compaction state is not supported", workflowID, where)
}

// resetHistoryRemovedRefusal is the refusal for a swept history.
func resetHistoryRemovedRefusal(workflowID string) error {
	return resetClassified(ErrAdminStateConflict, errResetHistoryRemoved,
		"reset: workflow %s's event history was already removed by the retention sweep (--retention-days), so there is nothing to copy. "+
			"Start a new run from the workflow's input instead", workflowID)
}

// resetNoHistoryRefusal is the refusal for a run with no events and no retention sweep. The common case is a run that finished: the worker's
// finalize deletes a completed run's event history (FinalizeWorkflowSegment, "done"), so there is nothing to replay at any step.
func resetNoHistoryRefusal(workflowID, status string) error {
	why := "it has no recorded events"
	if status == statusDone {
		why = "a completed run's event history is removed when it finishes"
	}
	return resetClassified(ErrAdminStateConflict, errResetNoHistory,
		"reset: workflow %s has no event history to copy (%s), so no step can be reset to. Start a new run from the workflow's input instead", workflowID, why)
}

// resetKeyHeldElsewhere is the refusal for a lock the new run could not take.
func resetKeyHeldElsewhere(workflowID string, k resetKey) error {
	return resetClassified(ErrAdminStateConflict, errResetKeyHeldElsewhere,
		"reset: workflow %s held lock %q at step %d and another workflow holds it now, so the new run could not take it. Nothing was changed", workflowID, k.Key, k.Step)
}

// resetLockTTL is the lease a moved or re-taken hold gets: the ttl its acquiring event recorded for a lock (the guest's own, bounded as
// AcquireLock bounds it), and the 24 hours SetScope takes a scope for.
func resetLockTTL(prefix []EventRecord, k resetKey) time.Duration {
	if k.Scope {
		return 24 * time.Hour
	}
	return guestMsDuration(prefix[k.Step].LockTTLMs)
}

// resetFirstRetained reads the first retained step out of a stored compaction state, or 0 when it cannot be read.
func resetFirstRetained(decrypt func(string) (string, error), raw string) int {
	plain, err := decrypt(raw)
	if err != nil {
		return 0
	}
	var cs CompactionState
	if json.Unmarshal([]byte(plain), &cs) != nil {
		return 0
	}
	return cs.firstRetainedStep()
}

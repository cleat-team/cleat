package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// DefaultCompactionThreshold IS NOT THE DEFAULT AND NOTHING READS IT. The
// worker's threshold is cmd/cleat-worker/config.go's `compaction-threshold`
// flag, default 100, threaded to CompactWorkflowHistory by the compaction loop in
// cmd/cleat-worker/setup.go (the call is `engine.CompactWorkflowHistory(w.ctx, st, wfID,
// w.compactionThreshold, ...)`; this comment cited a line number there until cleat#1985, and it had drifted to unrelated code). This
// constant has no non-test reference beyond this declaration, so a reader who
// takes its name at face value is off by 10x -- which happened on 2026-09-05,
// in a correction to a defect report, in the direction that understated how
// reachable the defect was.
//
// Left rather than deleted only until someone decides which number is
// intended; the name is the hazard, not the value. See IMPROVEMENT-PLAN 3.217
// and #769 on dead symbols whose names assert behaviour they do not control.
//
// DefaultCompactionThreshold is the default number of events before history
// compaction triggers. A workflow with more than this many events is eligible.
const DefaultCompactionThreshold = 1000

// DefaultMaxCompactedEvents caps the number of compacted events stored in a
// single compaction state JSONB, which keeps the state's size bounded. Compaction
// stops filling a state at this number (cleat#5059): a state that dropped its
// oldest events into a summary, as an earlier build's did past it, cannot be
// replayed from its start.
const DefaultMaxCompactedEvents = 10000

// Event type codes for compact JSONB storage. Short int codes minimize
// storage size when a workflow has thousands of compacted events.
const (
	// EventCodeInvalid is 0 AND IS NEVER A VALID CODE. It exists because 0 used
	// to be EventCodeCall, and a Go map miss returns 0: an event type absent
	// from eventTypeToCode was therefore relabelled as a durable call rather
	// than rejected. EventTypeAwaitAnyChild was absent, is emitted with the
	// completed child's result in Response, and came back from compaction as an
	// empty call -- permanent, silent, and proven by execution
	// (IMPROVEMENT-PLAN 3.217).
	//
	// Reserving 0 removes the whole class: any missing lookup, zero-valued
	// struct field or unset column now decodes to something that cannot be a
	// real event, instead of to the most common one.
	EventCodeInvalid          = 0
	EventCodeCall             = 30
	EventCodeSleep            = 1
	EventCodeAwaitSignals     = 2
	EventCodeSignalReceived   = 3
	EventCodeDefer            = 4
	EventCodeChildWorkflow    = 5
	EventCodeAwaitChild       = 6
	EventCodeContinueAsNew    = 7
	EventCodeHeartbeat        = 8
	EventCodeAwaitAllChildren = 9
	EventCodePluginCall       = 10
	EventCodeCreatePromise    = 11
	EventCodeAwaitPromise     = 12
	EventCodePromiseResolved  = 13
	EventCodePromiseRejected  = 14
	EventCodeUpdateHandler    = 15
	// RETIRED 2026-09-05 with the durable-state family (IMPROVEMENT-PLAN 3.216).
	// Nothing produces this event any more -- the six host calls are gone -- but
	// the code and its decode case below are KEPT, and 16 must never be reused.
	//
	// The decoder has no default case: an unknown code falls through the switch
	// and yields a record with only the common fields set. So deleting this arm
	// would make any history recorded before today decode SILENTLY into empty
	// state records rather than failing loudly. Reserving the number costs a
	// constant; reusing it would corrupt old histories without a symptom.
	EventCodeStateMutation         = 16
	EventCodeRunDetached           = 17
	EventCodeAcquireLock           = 18
	EventCodeReleaseLock           = 19
	EventCodePluginCallStreamChunk = 20
	EventCodeSideEffect            = 21
	EventCodeScopeAcquired         = 22
	EventCodeFetch                 = 23
	EventCodeDurableLog            = 24
	EventCodeDurableSend           = 25
	EventCodeDurableScheduleInvoke = 26
	EventCodeScheduleCron          = 27
	EventCodeDeleteCron            = 28
	EventCodeListCrons             = 29
	EventCodeAwaitAnyChild         = 31
	EventCodePollChild             = 32
	EventCodeAdminAction           = 33
	EventCodeUpdateReceived        = 34
	EventCodeCallAttemptFailed     = 36
	EventCodeUpdateCompleted       = 35
	// 37, because 36 is CallAttemptFailed and the numbers are a stored format:
	// a code that already means something must never be reused.
	EventCodeCallRetryRefused = 37
	// 38, the next free number (cleat#4691): a cancel poll that answered true.
	EventCodeCancellationObserved = 38
)

// EventCodeSleep (1) is defined above but has no corresponding EventType
// — sleep events are handled locally in the engine and are never recorded
// to event history, so the code is reserved/unused.

// ErrCompactionRefused marks a compaction refused because of the run's own data:
// an event the compacted state cannot represent, or history rows that do not
// start where the stored state says they do (cleat#4318). The history stays
// uncompacted, which costs space and loses nothing. The first two give the same
// answer on every retry. The third usually does too, but a compaction committed
// by another worker between this one's two reads can make it fire once on a
// healthy run. The worker parks a run that returns this error for one skip
// window, so that case costs one window, not a lost compaction.
// Wrap ONLY a refusal decided from the data. A load, store, context or marshal
// failure is transient and must never carry this.
//
// A third case (cleat#5059): the run's state holds the event cap untruncated, so the pass stops rather than drop the run's oldest events. It writes nothing
// and recurs for the rest of the run; it also carries ErrCompactionAtCap.
var ErrCompactionRefused = errors.New("compaction refused")

// ErrCompactionAtCap is carried with ErrCompactionRefused when a run's compaction
// state already holds DefaultMaxCompactedEvents events and was never truncated
// (cleat#5059). Compacting more would drop the run's oldest events, and a run
// without them cannot be replayed from its start. The history stays as it is. It
// writes nothing, is expected, and recurs on every pass for the rest of the run,
// so a caller that logs a refusal can tell it from one that needs attention.
var ErrCompactionAtCap = errors.New("compaction state is at its event cap")

var eventTypeToCode = map[EventType]int{
	EventTypeCall:                  EventCodeCall,
	EventTypeCallAttemptFailed:     EventCodeCallAttemptFailed,
	EventTypeCallRetryRefused:      EventCodeCallRetryRefused,
	EventTypeAwaitSignals:          EventCodeAwaitSignals,
	EventTypeSignalReceived:        EventCodeSignalReceived,
	EventTypeDefer:                 EventCodeDefer,
	EventTypeChildWorkflow:         EventCodeChildWorkflow,
	EventTypeAwaitChild:            EventCodeAwaitChild,
	EventTypeContinueAsNew:         EventCodeContinueAsNew,
	EventTypeHeartbeat:             EventCodeHeartbeat,
	EventTypeAwaitAllChildren:      EventCodeAwaitAllChildren,
	EventTypePluginCall:            EventCodePluginCall,
	EventTypeCreatePromise:         EventCodeCreatePromise,
	EventTypeAwaitPromise:          EventCodeAwaitPromise,
	EventTypePromiseResolved:       EventCodePromiseResolved,
	EventTypePromiseRejected:       EventCodePromiseRejected,
	EventTypeUpdateHandler:         EventCodeUpdateHandler,
	EventTypeUpdateReceived:        EventCodeUpdateReceived,
	EventTypeUpdateCompleted:       EventCodeUpdateCompleted,
	EventTypeCancellationObserved:  EventCodeCancellationObserved,
	EventTypeStateMutation:         EventCodeStateMutation,
	EventTypeAwaitAnyChild:         EventCodeAwaitAnyChild,
	EventTypePollChild:             EventCodePollChild,
	EventTypeAdminAction:           EventCodeAdminAction,
	EventTypeRunDetached:           EventCodeRunDetached,
	EventTypeAcquireLock:           EventCodeAcquireLock,
	EventTypeReleaseLock:           EventCodeReleaseLock,
	EventTypePluginCallStreamChunk: EventCodePluginCallStreamChunk,
	EventTypeSideEffect:            EventCodeSideEffect,
	EventTypeScopeAcquired:         EventCodeScopeAcquired,
	EventTypeFetch:                 EventCodeFetch,
	EventTypeDurableLog:            EventCodeDurableLog,
	EventTypeDurableSend:           EventCodeDurableSend,
	EventTypeDurableScheduleInvoke: EventCodeDurableScheduleInvoke,
	EventTypeScheduleCron:          EventCodeScheduleCron,
	EventTypeDeleteCron:            EventCodeDeleteCron,
	EventTypeListCrons:             EventCodeListCrons,
}

var codeToEventType = map[int]EventType{
	EventCodeCall:                  EventTypeCall,
	EventCodeCallAttemptFailed:     EventTypeCallAttemptFailed,
	EventCodeCallRetryRefused:      EventTypeCallRetryRefused,
	EventCodeAwaitSignals:          EventTypeAwaitSignals,
	EventCodeSignalReceived:        EventTypeSignalReceived,
	EventCodeDefer:                 EventTypeDefer,
	EventCodeChildWorkflow:         EventTypeChildWorkflow,
	EventCodeAwaitChild:            EventTypeAwaitChild,
	EventCodeContinueAsNew:         EventTypeContinueAsNew,
	EventCodeHeartbeat:             EventTypeHeartbeat,
	EventCodeAwaitAllChildren:      EventTypeAwaitAllChildren,
	EventCodePluginCall:            EventTypePluginCall,
	EventCodeCreatePromise:         EventTypeCreatePromise,
	EventCodeAwaitPromise:          EventTypeAwaitPromise,
	EventCodePromiseResolved:       EventTypePromiseResolved,
	EventCodePromiseRejected:       EventTypePromiseRejected,
	EventCodeUpdateHandler:         EventTypeUpdateHandler,
	EventCodeUpdateReceived:        EventTypeUpdateReceived,
	EventCodeUpdateCompleted:       EventTypeUpdateCompleted,
	EventCodeCancellationObserved:  EventTypeCancellationObserved,
	EventCodeStateMutation:         EventTypeStateMutation,
	EventCodeAwaitAnyChild:         EventTypeAwaitAnyChild,
	EventCodePollChild:             EventTypePollChild,
	EventCodeAdminAction:           EventTypeAdminAction,
	EventCodeRunDetached:           EventTypeRunDetached,
	EventCodeAcquireLock:           EventTypeAcquireLock,
	EventCodeReleaseLock:           EventTypeReleaseLock,
	EventCodePluginCallStreamChunk: EventTypePluginCallStreamChunk,
	EventCodeSideEffect:            EventTypeSideEffect,
	EventCodeScopeAcquired:         EventTypeScopeAcquired,
	EventCodeFetch:                 EventTypeFetch,
	EventCodeDurableLog:            EventTypeDurableLog,
	EventCodeDurableSend:           EventTypeDurableSend,
	EventCodeDurableScheduleInvoke: EventTypeDurableScheduleInvoke,
	EventCodeScheduleCron:          EventTypeScheduleCron,
	EventCodeDeleteCron:            EventTypeDeleteCron,
	EventCodeListCrons:             EventTypeListCrons,
}

// CompactionState holds the minimal state needed to reconstruct the compacted
// portion of a workflow's event history for deterministic replay.
type CompactionState struct {
	Version       int               `json:"version"`
	CompactedStep int               `json:"compacted_step"`
	Events        []CompactedEvent  `json:"events"`
	PendingDefers []CompactedDefer  `json:"pending_defers,omitempty"`
	OpenChildren  []CompactedChild  `json:"open_children,omitempty"`
	QueryState    map[string]string `json:"query_state,omitempty"`

	// PrevChecksum is the stored checksum of the last event row the compaction
	// deleted: the predecessor of the first row it kept. Verification and replay
	// both start the checksum chain from it (cleat#3837). Set by CompactHistory,
	// in the transaction that deletes the row, so the store has not been
	// compacted without it; empty on a state written before that fix.
	PrevChecksum string `json:"prev_checksum,omitempty"`

	// Summary is populated on a state an earlier build truncated: it exceeded
	// DefaultMaxCompactedEvents and its oldest events were dropped. It records
	// how many, and Events then holds the steps Summary.TruncatedCount and up. A
	// state is never truncated now (cleat#5059), and one that was cannot be
	// replayed (validateReplayHistory).
	Summary *TruncationSummary `json:"summary,omitempty"`

	// StampedFrom is the index in Events of the first event that was captured by a build that carries the drain stamps (InDeferPhase, InDeferSegment) and a signal send's
	// target (cleat#4310, cleat#4231). Events BEFORE it were compacted by an earlier build and have those fields UNKNOWN, not absent; events from it on have them.
	// nil means no event in this state is stamped, which is what every state written before this field decodes to, so the old behaviour is the default.
	//
	// It is per EVENT RANGE and not per state, because a state is EXTENDED by every compaction: a run first compacted by an old build and compacted again after an
	// upgrade holds both kinds, and a single version number would either judge the old events by stamps they never had (refusing a healthy drain) or leave the new ones
	// exempt forever. It is a pointer so that 0 ("every event is stamped") can be told from absent. It is an ADDITIVE field on purpose: a 0.5.x decoder ignores
	// unknown fields and never reads Version, and when it rewrites the state it drops this field and the per-event stamps TOGETHER, so a rolled-back state degrades to
	// "none stamped" (the old exempt behaviour), never to a marker that claims stamps a rewrite removed. See unstampedRecords.
	StampedFrom *int `json:"stamped_from,omitempty"`
}

// unstampedRecords is how many records at the front of the history this state expands whose drain stamps (and send target) are unknown. A nil state expands nothing.
func (cs *CompactionState) unstampedRecords() int {
	if cs == nil {
		return 0
	}
	if cs.StampedFrom == nil {
		return len(cs.Events)
	}
	return min(max(*cs.StampedFrom, 0), len(cs.Events))
}

// TruncationSummary records how many compacted events an earlier build's
// compaction dropped from the front of a state to keep its JSONB size bounded.
// The dropped records exist nowhere, and this count is the whole of how a state
// represents them.
type TruncationSummary struct {
	TruncatedCount int `json:"truncated_count"`
}

// CompactedEvent is a sparse representation of a single event in the compacted
// portion of a workflow's history. Only fields relevant to the event type are
// populated; omitempty keeps JSONB storage compact. Short JSON tags minimize
// storage size for workflows with thousands of compacted events.
type CompactedEvent struct {
	Type          int    `json:"t"`
	Service       string `json:"svc,omitempty"`
	Op            string `json:"op,omitempty"`
	Request       string `json:"req,omitempty"`
	Response      string `json:"resp,omitempty"`
	Error         string `json:"err,omitempty"`
	DurationMs    int64  `json:"dur,omitempty"`
	SignalNames   string `json:"sigs,omitempty"`
	TimeoutMs     int64  `json:"to,omitempty"`
	SignalName    string `json:"sn,omitempty"`
	SignalPayload string `json:"sp,omitempty"`
	DeferID       string `json:"did,omitempty"`
	DeferDesc     string `json:"dd,omitempty"`
	ChildName     string `json:"cn,omitempty"`
	ChildInput    string `json:"ci,omitempty"`
	RunID         string `json:"rid,omitempty"`
	NewInput      string `json:"ni,omitempty"`
	PromiseName   string `json:"prom_name,omitempty"`
	PromiseID     string `json:"prom_id,omitempty"`
	PromiseResult string `json:"prom_res,omitempty"`
	// FirstRead mirrors EventRecord.FirstRead on a promise_resolved or promise_rejected: it is what tells an await's own answer from the next call's
	// first-read settlement (cleat#4277). A compaction that dropped it would turn every such pair back into the ambiguous one on the first replay of a
	// compacted history, which nothing else would notice: the record still reads as a settlement.
	FirstRead    bool   `json:"fr,omitempty"`
	PromiseError string `json:"prom_err,omitempty"`
	// WaitDeadlineMs mirrors EventRecord.WaitDeadlineMs on a plugin_call (cleat#5050): the carried deadline a WaitForEvent's claim took. A compaction
	// that dropped it would replay the claim as one that took nothing.
	WaitDeadlineMs int64 `json:"wdl,omitempty"`
	// UpdateInterruptsWait mirrors EventRecord.UpdateInterruptsWait on an update_received (cleat#4511). A compaction that dropped it would turn the pair it
	// marks back into the ambiguous one on the first replay of a compacted history, and the update would be handed to no poll.
	UpdateInterruptsWait bool `json:"uiw,omitempty"`
	// Caller mirrors EventRecord.Caller on a signal_received delivery and on an update_received (cleat#4514), as a STRING for the reason that field gives
	// (the compaction state is jsonb on PostgreSQL and json on MySQL, which rewrite a nested object). A compaction that dropped it would lose the
	// caller of every compacted delivery and update, and nothing else would notice.
	Caller string `json:"cl,omitempty"`
	// CancelPollOrdinal mirrors EventRecord.CancelPollOrdinal on a cancellation_observed (cleat#4691). A compaction that dropped it would hand the record to
	// the FIRST cancel poll at its step position on the first replay of a compacted history, and the guest would see the cancel too early.
	CancelPollOrdinal int `json:"cpo,omitempty"`

	// ErrNonRetryable mirrors EventRecord.ErrNonRetryable for a call event
	// (call or call_heartbeat -- both use EventTypeCall). Its omission here
	// was S4a: without it, a compacted-region call classified non-retryable
	// on first execution could only reconstruct as the Go zero value, false,
	// and replayed as an ordinary retryable failure. omitempty is safe for
	// this bool for the same reason it is on EventRecord itself: the zero
	// value already matches "not recorded" / "retryable", so a missing key
	// on decode reads back exactly as it always did pre-2.35.
	ErrNonRetryable bool `json:"nr,omitempty"`

	// ErrCode mirrors EventRecord.ErrCode for a call event, for the same
	// reason ErrNonRetryable is here: a compacted region that dropped it would
	// reconstruct the event with no class at all, so compaction would quietly
	// undo IMPROVEMENT-PLAN 2.35 for exactly the old history most likely to be
	// compacted. omitempty is safe because "" is already the "not recorded"
	// value rather than a classification -- see recordedErrorClass.
	ErrCode string `json:"ec,omitempty"`

	// RetriesExhausted mirrors EventRecord.RetriesExhausted, for the same
	// reason the two fields above are here: a compacted region that dropped it
	// would reconstruct an exhaustion as an ordinary failure, so compaction
	// would silently un-dead-letter exactly the oldest history -- the history
	// most likely to have been compacted. omitempty is safe because false is
	// already "not recorded", never a classification.
	RetriesExhausted bool `json:"rx,omitempty"`

	// ResolvedBy mirrors EventRecord.ResolvedBy. Dropping it in compaction
	// would erase, for the oldest history, the fact that a response was
	// asserted by a human rather than observed from the service.
	ResolvedBy string `json:"rb,omitempty"`

	// TimestampMs mirrors EventRecord.TimestampMs and is set for every event
	// type, not just the ones with a dedicated case below -- Now() during
	// replay reads it off the *previous* history event (execSession.Now,
	// lifecycle.go), so any compacted event with TimestampMs left at zero
	// makes replay fall back to session-start or wall-clock time instead of
	// the recorded virtual clock. That is engine-introduced non-determinism
	// exactly like S4a, just triggered by Now() instead of Retryable().
	TimestampMs int64 `json:"ts,omitempty"`

	// Attempt mirrors EventRecord.Attempt, the 1-based attempt number of a call_attempt_failed event (cleat#4316). Replay does not branch on it, but the store
	// persists it and `cleatctl replay` prints it, so a compacted failed attempt would otherwise read as attempt 0.
	Attempt int `json:"att,omitempty"`

	// InDeferPhase and InDeferSegment mirror the same-named EventRecord fields, and like TimestampMs they are set for EVERY event type and not inside a per-type case: a
	// record's stamp says WHEN it was recorded (by a defer drain, by a defer segment), not what it is (cleat#4310). They were left out, so a compacted record read as
	// "written by the workflow body" whatever it was, and everything that reads the stamps (lastStoppableIndex, fastForwardToStop, the redrive refusal, and the check for
	// a call recorded after a pending child await) was blind to the compacted part of a history. omitempty is safe: false is already "not stamped", and a state written
	// before this field existed reads back false, which for it means UNKNOWN and not "recorded by the body": the stamps of events compacted before the fix are gone and
	// cannot be recovered.
	InDeferPhase   bool `json:"idp,omitempty"`
	InDeferSegment bool `json:"ids,omitempty"`

	// NewVersion mirrors EventRecord.NewVersion for a continue_as_new event.
	// ContinueAsNewWithVersion reads rec.NewVersion straight off the replayed
	// event to decide which workflow version to restart as (lifecycle.go); a
	// missing value silently restarts version 0 (== "current version"),
	// which can run the wrong code for a versioned continue-as-new that fell
	// into the compacted region.
	NewVersion int `json:"nv,omitempty"`

	// StreamChunkIndex and StreamFinish mirror the same-named EventRecord
	// fields for a plugin_call_stream_chunk event. plugins.go reads them
	// back during replay to reconstruct stream position and completion;
	// without them every compacted stream chunk replays as chunk 0,
	// unfinished.
	StreamChunkIndex int  `json:"sci,omitempty"`
	StreamFinish     bool `json:"scf,omitempty"`

	// StreamErrCode mirrors EventRecord.StreamErrCode: the call error code the
	// guest was told for a stream-level failure. Without it a compacted stream
	// error replays as callErrorUnknown regardless of what the fresh run
	// reported, so the same step would be retryable before compaction and not
	// after -- engine-introduced non-determinism of the same shape as the
	// TimestampMs note above.
	StreamErrCode int `json:"sec,omitempty"`

	// StreamData mirrors EventRecord.StreamData (cleat#4117). Without it a compacted one-chunk stream that succeeded replays as the failure
	// whose message is the chunk, which is the defect that field exists to prevent.
	StreamData bool `json:"sd,omitempty"`

	// StateKeys mirrors EventRecord.StateKeys for a state_mutation event with
	// StateOp=="list" (ListState). lifecycle.go's ListState replay path reads
	// it back verbatim; the other state_mutation ops (set/increment/has)
	// never populate it.
	StateKeys string `json:"sks,omitempty"`

	// ParentWorkflowID and ParentClosePolicy mirror the same-named
	// EventRecord fields for a child_workflow event. Neither is read back
	// from history during replay (children.go's replay path only consumes
	// RunID); ParentClosePolicy is enforced against live store state when a
	// parent terminates (store_lifecycle.go's enforceParentClosePolicy).
	// Preserved anyway so the reconstructed event is a faithful copy rather
	// than a replay-sufficient-but-lossy one, and so the general round-trip
	// property check (FuzzCompactionEquivalence, via eventFieldsMatch and
	// compactionExemptFields) does not need a bespoke exemption for a field
	// that is, in fact, cheap to carry through. The same argument is why
	// engine/store_events.go now carries both keys in the child_workflow
	// payload arm.
	ParentWorkflowID  string `json:"pwid,omitempty"`
	ParentClosePolicy string `json:"pcp,omitempty"`

	// Plugin call fields.
	PluginName   string `json:"pn,omitempty"`
	PluginFunc   string `json:"pf,omitempty"`
	PluginInput  string `json:"pi,omitempty"`
	PluginOutput string `json:"po,omitempty"`
	PluginError  string `json:"pe,omitempty"`
}

// CompactedDefer represents a deferred cleanup callback registered in the
// compacted portion of history that has not yet been executed.
type CompactedDefer struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// CompactedChild represents a child workflow started in the compacted portion
// that is still running (not yet completed).
type CompactedChild struct {
	RunID string `json:"run_id"`
	Name  string `json:"name"`
	Input string `json:"input"`
}

// CompactWorkflowHistory compacts the event history for a workflow.
// It loads all events, extracts a compaction checkpoint from events before
// the compaction point, deletes those events from the database, and stores
// the compaction state on the workflow_instances row.
func CompactWorkflowHistory(ctx context.Context, store WorkflowStore, workflowID string, threshold int, metrics *prometheus.Metrics) error {
	// Resolve the effective threshold FIRST, before the early return below.
	//
	// workflow_defs.max_history_length overrides the worker's global
	// --compaction-threshold for this definition, and 0 means "no override".
	// It has to be resolved before `len(events) <= threshold` because a cap
	// LOWER than the global one must compact where the global would not --
	// which is the direction a chatty workflow would actually set it, and the
	// direction that did nothing until cleat#889.
	//
	// The candidate query (GetCompactionCandidates) applies the same override,
	// so the two agree about which workflows are eligible. Both halves are
	// needed: that query decides what is CONSIDERED, this decides what is
	// COMPACTED, and a per-definition cap wired into only one of them is
	// either never reached or never honoured.
	effective := threshold
	wf, err := store.GetWorkflowByID(ctx, workflowID)
	if err != nil {
		return fmt.Errorf("compact: look up workflow to resolve its history limit: %w", err)
	}
	if wf == nil {
		// Deleted between candidate selection and now. Not an error, and there
		// is nothing left to compact.
		return nil
	}
	perDefinition, err := store.LoadWorkflowConfig(ctx, wf.DefName, wf.DefVersion)
	if err != nil {
		// Deliberately NOT a silent fallback to the global threshold. A failed
		// lookup and "no override configured" would then be the same outcome,
		// and compaction would quietly use the wrong limit for as long as the
		// failure lasted. The caller logs and retries on the next tick.
		return fmt.Errorf("compact: load per-definition history limit for %s v%d: %w",
			wf.DefName, wf.DefVersion, err)
	}
	if perDefinition > 0 {
		effective = perDefinition
	}

	// A run that has been compacted before already has a state covering steps
	// 0..first-retained-1. This pass extends it (cleat#3838). A state that cannot
	// be read is not "no state": compacting without it would replace it.
	prev, err := store.LoadCompactionState(ctx, workflowID)
	if err != nil {
		return fmt.Errorf("compact: load existing compaction state: %w", err)
	}

	// Room under the cap (cleat#5059). A state that holds DefaultMaxCompactedEvents
	// cannot take another event without dropping its oldest, and a run whose
	// oldest are dropped cannot be replayed from its start: the first calls'
	// results exist nowhere. So a state that has not been truncated is never
	// extended past the cap. This sits before the rows load, so a refused attempt
	// reads nothing, and before the threshold return, which also writes nothing: a
	// direct call over a state at the cap with few rows therefore returns this
	// refusal where it once returned nil. The worker's candidate query never
	// offers such a run (it offers runs with more rows than the threshold).
	// A state an earlier build already truncated is past saving and compacts as it
	// always did.
	room := -1 // no limit: the state is already truncated
	if truncatedCompactedEvents(prev) == 0 {
		prevLen := 0
		if prev != nil {
			prevLen = len(prev.Events)
		}
		room = DefaultMaxCompactedEvents - prevLen
		if room < 1 {
			return fmt.Errorf("compact: workflow %s holds the %d-event compaction cap untruncated, so its history stays as it is (cleat#5059): %w: %w",
				workflowID, DefaultMaxCompactedEvents, ErrCompactionRefused, ErrCompactionAtCap)
		}
	}

	events, err := store.LoadEventHistory(ctx, workflowID)
	if err != nil {
		return fmt.Errorf("compact: load events: %w", err)
	}
	if len(events) <= effective {
		return nil // Not enough events to compact.
	}

	// Determine the compaction point: keep the most recent effective/2 events
	// as the tail, compact everything before that.
	//
	// keepIdx is a position in the rows loaded, which after an earlier compaction
	// start at the first retained step and not at 0. keepStep is the STEP of the
	// first row kept, and it is what CompactHistory deletes below and what the
	// state records. They were one number until a second compaction made them
	// differ (cleat#3838): the index was used as a step, the store deleted
	// nothing, and the state was written for rows it had not removed.
	keepIdx := len(events) - effective/2
	if keepIdx < 1 {
		return nil // nothing to remove
	}
	// Clamp to the room left under the cap, before keepStep is read, so the step
	// the store deletes up to, the step the state records and the compaction_step
	// column the candidate query reads are one number (cleat#3838). A pass below
	// the cap is unchanged.
	if room > 0 && keepIdx > room {
		keepIdx = room
	}
	keepStep := events[len(events)-1].Step + 1
	if keepIdx < len(events) {
		keepStep = events[keepIdx].Step
	}
	if prev != nil && events[0].Step != prev.firstRetainedStep() {
		// The rows and the state disagree about where the history starts. Not
		// compacting is always safe; extending a state from the wrong place is not.
		return fmt.Errorf("compact: workflow %s history starts at step %d but its compaction state says the first retained step is %d: %w",
			workflowID, events[0].Step, prev.firstRetainedStep(), ErrCompactionRefused)
	}
	compactedStep := keepStep

	// Extend the state with the events being removed.
	cs, err := extractCompactionStateFrom(prev, events[:keepIdx])
	if err != nil {
		// Not compacting is always safe; compacting wrongly is not.
		return err
	}

	// json.Marshal cannot fail for CompactionState's current field types (ints,
	// strings, slices, string-keyed maps, no custom MarshalJSON), so this return is
	// unreachable: neither a refusal nor transient, and deliberately not wrapped in
	// ErrCompactionRefused. A field-type change should re-check that.
	csJSON, err := json.Marshal(cs)
	if err != nil {
		return fmt.Errorf("compact: marshal state: %w", err)
	}

	// Retry compact history on deadlock errors (up to 3 attempts, exponential backoff).
	var compactErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			delay := time.Duration(100*(1<<(attempt-1))) * time.Millisecond
			select {
			case <-ctx.Done():
				return fmt.Errorf("compact: context cancelled during retry: %w", ctx.Err())
			case <-time.After(delay):
			}
		}
		compactErr = store.CompactHistory(ctx, workflowID, csJSON, compactedStep, keepStep)
		if compactErr == nil {
			break
		}
		if !isCompactionDeadlockError(compactErr) {
			break // Don't retry non-deadlock errors.
		}
	}
	// A lost fence is not a failure (cleat#3409). CompactHistory now returns
	// ErrFenceLost, having rolled back, when a reclaim moved the generation under
	// it; ErrFenceLost's own contract is that the workflow belongs to someone else
	// now. Nothing was deleted, so the workflow stays a candidate and the next tick
	// compacts it. Reported as an error it would be logged as one by the worker's
	// loop every time the race is hit, for something that is expected.
	if errors.Is(compactErr, ErrFenceLost) {
		slog.InfoContext(ctx, "compact skipped: the workflow was reclaimed while compacting; nothing was deleted",
			"workflow_id", workflowID, "events", len(events))
		return nil
	}
	if compactErr != nil {
		return fmt.Errorf("compact: store: %w", compactErr)
	}

	if metrics != nil {
		metrics.AddCompactionEventsDeleted(ctx, int64(keepIdx))
	}
	slog.InfoContext(ctx, "compact completed",
		"workflow_id", workflowID, "events", len(events), "compacted", keepIdx, "kept", len(events)-keepIdx, "state_size", len(csJSON))
	return nil
}

// isCompactionDeadlockError returns true if the error is a database deadlock error.
// Recognizes PostgreSQL (40P01), MySQL (1213), and MSSQL (1205) deadlock codes.
func isCompactionDeadlockError(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "40P01" {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "1213") || // MySQL deadlock
		strings.Contains(msg, "deadlock") ||
		strings.Contains(msg, "Deadlock")
}

// extractCompactionState builds a CompactionState from the events being
// compacted away.
// extractCompactionStateFrom builds the state that covers prev's events and then
// the rows in events, which must be the rows that directly follow them. With a
// nil prev it builds the state for a first compaction.
//
// CompactedStep always means "the events for steps 0..CompactedStep-1 are in
// Events" (less any an earlier build truncated from the front, which leaves
// steps T..CompactedStep+T-1 there), which is what a second
// compaction has to preserve: a state built from the removed rows alone covers
// only those, and the replay that rebuilds the prefix from it hands the guest
// events from the wrong steps (cleat#3838).
func extractCompactionStateFrom(prev *CompactionState, events []EventRecord) (*CompactionState, error) {
	cs := &CompactionState{
		Version:       1,
		CompactedStep: len(events),
		Events:        make([]CompactedEvent, 0, len(events)),
		PendingDefers: make([]CompactedDefer, 0),
		OpenChildren:  make([]CompactedChild, 0),
	}

	defersSeen := make(map[string]string) // deferID -> description
	openChildren := make(map[string]bool) // runID -> still open
	childDetails := make(map[string]CompactedChild)
	prevTruncated := 0
	// Where the events captured BY THIS BUILD begin in the extended list: after everything the previous state held when it held no stamped events (a state written
	// by an earlier build), where it said they begin when it did, and at the start for a first compaction.
	stampedFrom := 0
	if prev != nil {
		if prev.StampedFrom == nil {
			stampedFrom = len(prev.Events)
		} else {
			stampedFrom = *prev.StampedFrom
		}
		cs.Events = append(cs.Events, prev.Events...)
		cs.CompactedStep = prev.CompactedStep + len(events)
		for _, d := range prev.PendingDefers {
			defersSeen[d.ID] = d.Description
		}
		for _, c := range prev.OpenChildren {
			openChildren[c.RunID] = true
			childDetails[c.RunID] = c
		}
		if len(prev.QueryState) > 0 {
			cs.QueryState = make(map[string]string, len(prev.QueryState))
			for k, v := range prev.QueryState {
				cs.QueryState[k] = v
			}
		}
		prevTruncated = truncatedCompactedEvents(prev)
	}

	for _, ev := range events {
		// CHECKED, not a bare lookup. A map miss used to yield 0 -- which was
		// EventCodeCall -- so an unmapped event type was silently relabelled as
		// a durable call and its payload dropped. Compaction REWRITES stored
		// history, so that was permanent. See IMPROVEMENT-PLAN 3.217.
		code, ok := eventTypeToCode[ev.EventType]
		if !ok {
			// Refusing is the only safe answer: compaction that cannot
			// represent an event must not claim to have compacted it. The
			// caller aborts and the history stays uncompacted, which costs
			// space and loses nothing.
			return nil, fmt.Errorf("compact: event type %q has no compaction code; "+
				"refusing to compact rather than storing it as something else "+
				"(IMPROVEMENT-PLAN 3.217): %w", ev.EventType, ErrCompactionRefused)
		}
		ce := CompactedEvent{
			Type: code,
			// TimestampMs is set for every event, not inside the per-type
			// switch below: Now() during replay needs it regardless of
			// which event carried it. See the field doc on CompactedEvent.
			TimestampMs: ev.TimestampMs,
			// The drain stamps are universal in the same way (cleat#4310).
			InDeferPhase:   ev.InDeferPhase,
			InDeferSegment: ev.InDeferSegment,
		}
		switch ev.EventType {
		case EventTypeCall:
			ce.Service = ev.Service
			ce.Op = ev.Op
			ce.Request = ev.Request
			ce.Response = ev.Response
			ce.Error = ev.Err
			ce.DurationMs = ev.DurationMs
			ce.ErrNonRetryable = ev.ErrNonRetryable
			ce.ErrCode = ev.ErrCode
			ce.RetriesExhausted = ev.RetriesExhausted
			ce.ResolvedBy = ev.ResolvedBy
		case EventTypeCallAttemptFailed:
			// cleat#4316: this type had a code and NO arm, so a history holding one (any call that retried) refused to compact at all, and the run grew without bound.
			// The four fields are exactly what the store persists for it (store_events.go), and replay reads the record by type and Service/Op.
			ce.Service = ev.Service
			ce.Op = ev.Op
			ce.Attempt = ev.Attempt
			ce.Error = ev.Err
		case EventTypeCallRetryRefused:
			// Kept so a compacted history can still say WHICH call was refused; replay matches on the type, and the
			// two fields are what a divergence report needs to name the call.
			ce.Service = ev.Service
			ce.Op = ev.Op
		case EventTypeAwaitSignals:
			ce.SignalNames = ev.SignalNames
			ce.TimeoutMs = ev.TimeoutMs
		case EventTypeSignalReceived:
			ce.SignalName = ev.SignalName
			ce.SignalPayload = ev.SignalPayload
			// A send's outcome (cleat#4102) is what replay returns to the guest. Without these a compacted region would replay a failed
			// send as the success every send used to be reported as. Empty for a delivery, so omitempty leaves its bytes unchanged.
			ce.Service = ev.Service
			ce.Op = ev.Op
			ce.Response = ev.Response
			// A send's TARGET (cleat#4231). Compaction dropped it, so the identity check on replay of a compacted send could only compare the signal name: a send to
			// another workflow with the same name replayed as the recorded one. The store keeps it in the run_id column, and the event checksum does not read it for a
			// signal, so capturing it changes no hash. Empty for a delivery.
			ce.RunID = ev.RunID
			ce.Caller = ev.Caller
		case EventTypeDefer:
			ce.DeferID = ev.DeferID
			ce.DeferDesc = ev.DeferDescription
			defersSeen[ev.DeferID] = ev.DeferDescription
		case EventTypeChildWorkflow:
			ce.ChildName = ev.ChildName
			ce.ChildInput = ev.ChildInput
			ce.RunID = ev.RunID
			ce.ParentWorkflowID = ev.ParentWorkflowID
			ce.ParentClosePolicy = ev.ParentClosePolicy
			openChildren[ev.RunID] = true
			if _, ok := childDetails[ev.RunID]; !ok {
				childDetails[ev.RunID] = CompactedChild{RunID: ev.RunID, Name: ev.ChildName, Input: ev.ChildInput}
			}
		case EventTypeAwaitChild:
			ce.RunID = ev.RunID
			ce.Response = ev.Response
			ce.Error = ev.Err
			if ev.Response != "" || ev.Err != "" {
				// Child completed — remove from open list.
				delete(openChildren, ev.RunID)
			}
		case EventTypeContinueAsNew:
			ce.NewInput = ev.NewInput
			ce.NewVersion = ev.NewVersion
		case EventTypeHeartbeat:
			ce.Service = ev.Service
			ce.Op = ev.Op
		case EventTypeAwaitAllChildren:
			ce.Response = ev.Response
			// The request, which is the call's IDENTITY: awaitAllChildrenStep compares it on replay, and a compacted record that had lost it replayed as a divergence
			// (cleat#4325, measured: result 0x1 and the step not consumed where the uncompacted record replays 0x0).
			ce.Request = ev.Request
			// All children resolved.
			openChildren = make(map[string]bool)
		case EventTypePluginCall:
			ce.PluginName = ev.PluginName
			ce.PluginFunc = ev.PluginFunc
			ce.PluginInput = ev.PluginInput
			ce.PluginOutput = ev.PluginOutput
			ce.PluginError = ev.PluginError
			ce.WaitDeadlineMs = ev.WaitDeadlineMs
		case EventTypeCreatePromise:
			ce.PromiseName = ev.PromiseName
			ce.PromiseID = ev.PromiseID
			// A store write that failed (cleat#4335): replay answers the call from it, so a compacted region that dropped it would answer success.
			ce.Error = ev.Err
		case EventTypeAwaitPromise:
			ce.PromiseID = ev.PromiseID
		case EventTypePromiseResolved:
			ce.PromiseID = ev.PromiseID
			ce.PromiseResult = ev.PromiseResult
			ce.Error = ev.Err // see EventTypeCreatePromise above (cleat#4335)
			ce.FirstRead = ev.FirstRead
			// Service and Op are what tell a resolve_promise CALL from an await of a promise that was already settled, which records
			// this same event type (cleat#4079): a killed run's stop point is chosen by them (isStoppableEvent). A compacted region
			// that dropped them would make every settlement in it a non-stop-point, so the cleanup of exactly the oldest runs would
			// silently miss the effect. They are not in the event checksum (eventRecordToPayload hashes the promise fields only),
			// so dropping them breaks no chain, which is also why nothing else would notice.
			ce.Service = ev.Service
			ce.Op = ev.Op
		case EventTypePromiseRejected:
			ce.PromiseID = ev.PromiseID
			ce.PromiseError = ev.PromiseError
			ce.Error = ev.Err // see EventTypeCreatePromise above (cleat#4335)
			ce.FirstRead = ev.FirstRead
			ce.Service = ev.Service
			ce.Op = ev.Op
		case EventTypeUpdateHandler:
			// Reuse PromiseName/PromiseID fields for storage efficiency.
			ce.PromiseName = ev.UpdateHandlerName
		case EventTypeUpdateReceived:
			// Same reuse. All three are required for replay: the name selects
			// the handler, the payload is its input, and the request id is what
			// the completion settles.
			ce.PromiseName = ev.UpdateHandlerName
			ce.PromiseID = ev.UpdateRequestID
			ce.Request = ev.UpdatePayload
			ce.UpdateInterruptsWait = ev.UpdateInterruptsWait
			ce.Caller = ev.Caller
		case EventTypeCancellationObserved:
			// The reason the guest was told, and which poll at this step position it was (cleat#4691).
			ce.Response = ev.Response
			ce.CancelPollOrdinal = ev.CancelPollOrdinal
		case EventTypeUpdateCompleted:
			ce.PromiseName = ev.UpdateHandlerName
			ce.PromiseID = ev.UpdateRequestID
			ce.Response = ev.UpdateResponse
			ce.Error = ev.UpdateError
		case EventTypeAwaitAnyChild, EventTypePollChild:
			// Both carry the run IDs asked about and the outcome, in the same
			// two fields AwaitAllChildren uses.
			ce.Request = ev.Request
			ce.Response = ev.Response
		case EventTypeAdminAction:
			ce.Response = ev.Response
			ce.Request = ev.Request
		case EventTypeStateMutation:
			ce.ChildName = ev.StateKey
			ce.Response = ev.StateValue
			ce.DurationMs = ev.StateDelta
			ce.PromiseName = ev.StateOp
			ce.StateKeys = ev.StateKeys
		case EventTypeRunDetached:
			ce.ChildName = ev.DetachedName
			ce.ChildInput = ev.DetachedInput
			ce.RunID = ev.DetachedRunID
			ce.Error = ev.Err
		case EventTypeDurableLog:
			ce.Response = ev.Message
			ce.Service = ev.LogLevel
			ce.Op = ev.LogKV
		case EventTypeFetch:
			ce.Service = ev.FetchMethod
			ce.Op = ev.FetchURL
			ce.Request = ev.FetchHeaders
			ce.ChildInput = ev.FetchBody
			ce.Response = ev.FetchResponse
			ce.Error = ev.Err
		case EventTypeScheduleCron, EventTypeDeleteCron, EventTypeListCrons:
			ce.ChildName = ev.CronWorkflowName
			ce.Service = ev.CronExpr
			ce.Op = ev.CronTimezone
			ce.ChildInput = ev.CronInput
			ce.RunID = ev.CronScheduleID
			ce.Response = ev.CronResult
			ce.Error = ev.Err
		case EventTypeAcquireLock:
			ce.ChildName = ev.LockKey
			ce.DurationMs = ev.LockTTLMs
			ce.Response = fmt.Sprintf("%d", ev.LockAcquired)
		case EventTypeReleaseLock:
			ce.ChildName = ev.LockKey
		case EventTypeSideEffect:
			ce.Response = ev.SideEffectResult
		case EventTypeScopeAcquired:
			ce.ChildName = ev.ScopeKey
		case EventTypePluginCallStreamChunk:
			ce.PluginName = ev.PluginName
			ce.PluginFunc = ev.PluginFunc
			ce.PluginInput = ev.PluginInput
			ce.PluginOutput = ev.PluginOutput
			ce.PluginError = ev.PluginError
			ce.StreamChunkIndex = ev.StreamChunkIndex
			ce.StreamFinish = ev.StreamFinish
			ce.StreamErrCode = ev.StreamErrCode
			ce.StreamData = ev.StreamData
		case EventTypeDurableSend:
			ce.Service = ev.Service
			ce.Op = ev.Op
			ce.Request = ev.Request
		case EventTypeDurableScheduleInvoke:
			ce.Service = ev.Service
			ce.Op = ev.Op
			ce.Request = ev.Request
			ce.DurationMs = ev.DurationMs
		default:
			// Reached only by a type that IS in eventTypeToCode but has no arm
			// above: it would be stored with a correct code and an empty payload.
			// Quieter than the relabel this section is about, and still wrong, so
			// it is a refusal rather than a partial write.
			return nil, fmt.Errorf("compact: event type %q maps to code %d but has "+
				"no field-copy arm; refusing to compact rather than storing an "+
				"empty record (IMPROVEMENT-PLAN 3.217): %w", ev.EventType, code, ErrCompactionRefused)
		}
		cs.Events = append(cs.Events, ce)
	}

	// Build list of pending defers (defers that were registered but not yet
	// executed in the compacted portion).
	for id, desc := range defersSeen {
		cs.PendingDefers = append(cs.PendingDefers, CompactedDefer{
			ID: id, Description: desc,
		})
	}

	// Build list of still-open children with their details.
	for runID := range openChildren {
		if c, ok := childDetails[runID]; ok {
			cs.OpenChildren = append(cs.OpenChildren, c)
		}
	}

	// Cap the compacted events list to prevent unbounded JSONB growth.
	if len(cs.Events) > DefaultMaxCompactedEvents {
		truncated := len(cs.Events) - DefaultMaxCompactedEvents
		cs.Events = cs.Events[truncated:]
		stampedFrom = max(stampedFrom-truncated, 0) // the oldest events are what is dropped, so the boundary moves up with them
		cs.CompactedStep -= truncated
		cs.Summary = &TruncationSummary{TruncatedCount: truncated + prevTruncated}
	} else if prevTruncated > 0 {
		cs.Summary = &TruncationSummary{TruncatedCount: prevTruncated}
	}
	cs.StampedFrom = &stampedFrom

	return cs, nil
}

// buildFullHistoryFromCompaction reconstructs the full event history by
// prepending virtual events reconstructed from the compaction state to the
// tail events loaded from the database. This gives the engine a complete,
// contiguous history for deterministic replay, from step 0 unless an earlier
// build's compaction dropped the oldest events (see truncatedCompactedEvents).
func buildFullHistoryFromCompaction(tail []EventRecord, cs *CompactionState) []EventRecord {
	totalLen := len(cs.Events) + len(tail)
	full := make([]EventRecord, 0, totalLen)

	// A prefix record carries the step it was recorded at: Events[i] is step i
	// plus the records an earlier build's compaction dropped from the front. With
	// none dropped that is i, and the history is byte-identical to what it always
	// was (cleat#5059).
	truncated := truncatedCompactedEvents(cs)

	for i, ce := range cs.Events {
		rec := EventRecord{
			Step:      i + truncated,
			EventType: codeToEventType[ce.Type],
			// TimestampMs is restored for every event, mirroring the
			// universal (not per-type) assignment in extractCompactionState.
			TimestampMs: ce.TimestampMs,
			// And the drain stamps (cleat#4310).
			InDeferPhase:   ce.InDeferPhase,
			InDeferSegment: ce.InDeferSegment,
		}
		switch ce.Type {
		case EventCodeCall:
			rec.Service = ce.Service
			rec.Op = ce.Op
			rec.Request = ce.Request
			rec.Response = ce.Response
			rec.Err = ce.Error
			rec.DurationMs = ce.DurationMs
			rec.ErrNonRetryable = ce.ErrNonRetryable
			rec.ErrCode = ce.ErrCode
			rec.RetriesExhausted = ce.RetriesExhausted
			rec.ResolvedBy = ce.ResolvedBy
		case EventCodeCallAttemptFailed:
			rec.Service = ce.Service
			rec.Op = ce.Op
			rec.Attempt = ce.Attempt
			rec.Err = ce.Error
		case EventCodeCallRetryRefused:
			rec.Service = ce.Service
			rec.Op = ce.Op
		case EventCodeAwaitSignals:
			rec.SignalNames = ce.SignalNames
			rec.TimeoutMs = ce.TimeoutMs
		case EventCodeSignalReceived:
			rec.SignalName = ce.SignalName
			rec.SignalPayload = ce.SignalPayload
			rec.Service = ce.Service
			rec.Op = ce.Op
			rec.Response = ce.Response
			rec.RunID = ce.RunID
			rec.Caller = ce.Caller
		case EventCodeDefer:
			rec.DeferID = ce.DeferID
			rec.DeferDescription = ce.DeferDesc
		case EventCodeChildWorkflow:
			rec.ChildName = ce.ChildName
			rec.ChildInput = ce.ChildInput
			rec.RunID = ce.RunID
			rec.ParentWorkflowID = ce.ParentWorkflowID
			rec.ParentClosePolicy = ce.ParentClosePolicy
		case EventCodeAwaitChild:
			rec.Response = ce.Response
			rec.Err = ce.Error
			rec.RunID = ce.RunID
		case EventCodeContinueAsNew:
			rec.NewInput = ce.NewInput
			rec.NewVersion = ce.NewVersion
		case EventCodeHeartbeat:
			rec.Service = ce.Service
			rec.Op = ce.Op
		case EventCodeAwaitAllChildren:
			rec.Response = ce.Response
			rec.Request = ce.Request
		case EventCodePluginCall:
			rec.PluginName = ce.PluginName
			rec.PluginFunc = ce.PluginFunc
			rec.PluginInput = ce.PluginInput
			rec.PluginOutput = ce.PluginOutput
			rec.PluginError = ce.PluginError
			rec.WaitDeadlineMs = ce.WaitDeadlineMs
		case EventCodeCreatePromise:
			rec.PromiseName = ce.PromiseName
			rec.PromiseID = ce.PromiseID
			rec.Err = ce.Error
		case EventCodeAwaitPromise:
			rec.PromiseID = ce.PromiseID
		case EventCodePromiseResolved:
			rec.PromiseID = ce.PromiseID
			rec.PromiseResult = ce.PromiseResult
			rec.Err = ce.Error
			rec.FirstRead = ce.FirstRead
			rec.Service = ce.Service
			rec.Op = ce.Op
		case EventCodePromiseRejected:
			rec.PromiseID = ce.PromiseID
			rec.PromiseError = ce.PromiseError
			rec.Err = ce.Error
			rec.FirstRead = ce.FirstRead
			rec.Service = ce.Service
			rec.Op = ce.Op
		case EventCodeUpdateHandler:
			rec.UpdateHandlerName = ce.PromiseName
		case EventCodeUpdateReceived:
			rec.UpdateHandlerName = ce.PromiseName
			rec.UpdateRequestID = ce.PromiseID
			rec.UpdatePayload = ce.Request
			rec.UpdateInterruptsWait = ce.UpdateInterruptsWait
			rec.Caller = ce.Caller
		case EventCodeCancellationObserved:
			rec.Response = ce.Response
			rec.CancelPollOrdinal = ce.CancelPollOrdinal
		case EventCodeUpdateCompleted:
			rec.UpdateHandlerName = ce.PromiseName
			rec.UpdateRequestID = ce.PromiseID
			rec.UpdateResponse = ce.Response
			rec.UpdateError = ce.Error
		case EventCodeAwaitAnyChild, EventCodePollChild:
			rec.Request = ce.Request
			rec.Response = ce.Response
		case EventCodeAdminAction:
			rec.Request = ce.Request
			rec.Response = ce.Response
		case EventCodeStateMutation:
			rec.StateKey = ce.ChildName
			rec.StateValue = ce.Response
			rec.StateDelta = ce.DurationMs
			rec.StateOp = ce.PromiseName
			rec.StateKeys = ce.StateKeys
		case EventCodeRunDetached:
			rec.DetachedName = ce.ChildName
			rec.DetachedInput = ce.ChildInput
			rec.DetachedRunID = ce.RunID
			rec.Err = ce.Error
		case EventCodeDurableLog:
			rec.Message = ce.Response
			rec.LogLevel = ce.Service
			rec.LogKV = ce.Op
		case EventCodeFetch:
			rec.FetchMethod = ce.Service
			rec.FetchURL = ce.Op
			rec.FetchHeaders = ce.Request
			rec.FetchBody = ce.ChildInput
			rec.FetchResponse = ce.Response
			rec.Err = ce.Error
		case EventCodeScheduleCron, EventCodeDeleteCron, EventCodeListCrons:
			rec.CronWorkflowName = ce.ChildName
			rec.CronExpr = ce.Service
			rec.CronTimezone = ce.Op
			rec.CronInput = ce.ChildInput
			rec.CronScheduleID = ce.RunID
			rec.CronResult = ce.Response
			rec.Err = ce.Error
		case EventCodeAcquireLock:
			rec.LockKey = ce.ChildName
			rec.LockTTLMs = ce.DurationMs
			_, _ = fmt.Sscanf(ce.Response, "%d", &rec.LockAcquired)
		case EventCodeReleaseLock:
			rec.LockKey = ce.ChildName
		case EventCodeScopeAcquired:
			rec.ScopeKey = ce.ChildName
		case EventCodeSideEffect:
			rec.SideEffectResult = ce.Response
		case EventCodePluginCallStreamChunk:
			rec.PluginName = ce.PluginName
			rec.PluginFunc = ce.PluginFunc
			rec.PluginInput = ce.PluginInput
			rec.PluginOutput = ce.PluginOutput
			rec.PluginError = ce.PluginError
			rec.StreamChunkIndex = ce.StreamChunkIndex
			rec.StreamFinish = ce.StreamFinish
			rec.StreamErrCode = ce.StreamErrCode
			rec.StreamData = ce.StreamData
		case EventCodeDurableSend:
			// extractCompactionState has captured Service/Op/Request for this
			// type since it was added; this reconstruction case was simply
			// never written, so every durable_send event in the compacted
			// region silently reconstructed as {Step,EventType} only, losing
			// which service/operation/payload the fire-and-forget call was
			// for. Found by FuzzCompactionEquivalence within the first second
			// of real mutation after the round-trip comparator was made
			// reflection-based (see eventFieldsMatch).
			rec.Service = ce.Service
			rec.Op = ce.Op
			rec.Request = ce.Request
		case EventCodeDurableScheduleInvoke:
			// Same gap as EventCodeDurableSend, plus the scheduling delay.
			rec.Service = ce.Service
			rec.Op = ce.Op
			rec.Request = ce.Request
			rec.DurationMs = ce.DurationMs
		}
		full = append(full, rec)
	}

	// Append tail events. Their Step fields already reflect their original
	// positions, which continue from the last prefix record's. They align with
	// the array indices only when nothing was dropped from the front; a history
	// whose front was dropped cannot be replayed, and validateReplayHistory says so
	// before any guest code runs.
	full = append(full, tail...)

	return full
}

package engine

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// MaxRetryAttempts is the worker-enforced ceiling for DurableCallWithRetry
// maxAttempts, preventing a misconfigured WASM module from retrying forever.
const MaxRetryAttempts = 100

// maxPayloadLen limits payload text included in divergence error messages
// to prevent log explosion. Full content is represented by its SHA-256 hash.
const maxPayloadLen = 4096

// EventType classifies event history records.
type EventType string

const (
	EventTypeCall EventType = "call"
	// EventTypeCallAttemptFailed is one failed attempt of a host-path retry
	// policy that is about to make another. It exists so MaxAttempts bounds
	// attempts per WORKFLOW rather than per incarnation: nothing was recorded
	// until the call finished, so a worker lost mid-backoff restarted the
	// policy at attempt 1 and re-spent the whole budget (cleat#1145).
	//
	// Always followed by a terminal EventTypeCall for the same step unless the
	// run was interrupted -- which is exactly the case replay has to read.
	EventTypeCallAttemptFailed EventType = "call_attempt_failed"
	// EventTypeCallRetryRefused records that the host DECLINED a retry policy
	// as too long for one segment, before making any call. It exists so a
	// replay can tell "the guest made this call itself, because we refused"
	// from "the host ran the policy and this is its result": the first is
	// followed by the guest's own EventTypeCall records, and without a marker
	// of its own the refusal was indistinguishable from a host-run policy
	// whose FIRST attempt succeeded. cleat#4032.
	//
	// Recording it costs one step, and it buys the property the refusals rely
	// on: the answer a replay gives is the one the recording segment gave,
	// even though the tenant's budget is writable in between. Histories
	// written before it carry no such record and keep the older behaviour.
	EventTypeCallRetryRefused EventType = "call_retry_refused"
	EventTypeAwaitSignals     EventType = "await_signals"
	EventTypeSignalReceived   EventType = "signal_received"
	EventTypeDefer            EventType = "defer"
	EventTypeChildWorkflow    EventType = "child_workflow"
	EventTypeAwaitChild       EventType = "await_child"
	EventTypeContinueAsNew    EventType = "continue_as_new"
	EventTypeHeartbeat        EventType = "heartbeat"
	EventTypeAwaitAllChildren EventType = "await_all_children"
	EventTypePluginCall       EventType = "plugin_call"
	EventTypeCreatePromise    EventType = "create_promise"
	EventTypeAwaitPromise     EventType = "await_promise"
	EventTypePromiseResolved  EventType = "promise_resolved"
	EventTypePromiseRejected  EventType = "promise_rejected"
	EventTypeUpdateHandler    EventType = "update_handler"
	// EventTypeUpdateReceived records that a pending update request was
	// delivered to the guest at this step. It is what makes an update
	// replayable: on replay the poll reads this event rather than the
	// workflow_update_requests table, so the handler sees the same payload at
	// the same point in the program. See execSession.DurablePollUpdate.
	EventTypeUpdateReceived EventType = "update_received"
	// EventTypeCancellationObserved records that a cancel poll answered TRUE (cleat#4691). A poll that answers false records nothing.
	// Response carries the reason the guest was given; CancelPollOrdinal says which poll at this step position it was. Without the record, a replay
	// through the poll could not tell the poll that saw the cancel from the polls before it, and answered 0 for all of them.
	EventTypeCancellationObserved EventType = "cancellation_observed"
	// EventTypeUpdateCompleted records the handler's outcome. Without it every
	// replay would settle the caller's promise again (before cleat#4662 that
	// rewrote it, as TestAReplayedUpdateCompletionDoesNotRewriteItsPromise measures; it now changes nothing).
	EventTypeUpdateCompleted       EventType = "update_completed"
	EventTypeStateMutation         EventType = "state_mutation"
	EventTypeRunDetached           EventType = "run_detached"
	EventTypePluginCallStreamChunk EventType = "plugin_call_stream_chunk"
	EventTypeDurableLog            EventType = "durable_log"
	EventTypeAcquireLock           EventType = "acquire_lock"
	EventTypeReleaseLock           EventType = "release_lock"
	EventTypeSideEffect            EventType = "side_effect"
	EventTypeScopeAcquired         EventType = "scope_acquired"
	EventTypeDurableSend           EventType = "durable_send"
	EventTypeDurableScheduleInvoke EventType = "durable_schedule_invoke"
	EventTypeFetch                 EventType = "fetch"
	EventTypePollChild             EventType = "poll_child"
	EventTypeAwaitAnyChild         EventType = "await_any_child"
	EventTypeAdminAction           EventType = "admin_action"
	EventTypeScheduleCron          EventType = "schedule_cron"
	EventTypeDeleteCron            EventType = "delete_cron"
	EventTypeListCrons             EventType = "list_crons"
)

// EventRecord is a single event in a workflow's execution history.
// It generalizes the previous CallRecord to support sleep, signal, and defer events.
type EventRecord struct {
	Step      int       `json:"step"`
	EventType EventType `json:"type"`

	// TimestampMs is the virtual time (ms since Unix epoch) that Now()
	// should return after this event completes: the wall-clock time when the
	// event was recorded.
	//
	// This used to add "for sleep events it is the pre-sleep time plus the
	// sleep duration" -- there are no sleep events. Sleep has recorded nothing
	// since 0a02a84 (2026-05-08), and it is this field on the *last recorded*
	// event that a sleep now anchors its deadline to. See DurableSleep.
	TimestampMs int64 `json:"timestamp_ms"`

	// CreatedAt is the wall-clock time when the event was recorded in the
	// database. Used for timeline visualization; may be zero for events
	// loaded without timestamps or for events created before this field
	// was added.
	CreatedAt time.Time `json:"created_at,omitempty"`

	// Call fields.
	Service  string `json:"service,omitempty"`
	Op       string `json:"op,omitempty"`
	Request  string `json:"request,omitempty"`
	Response string `json:"response,omitempty"`
	Err      string `json:"err,omitempty"`

	// ErrNonRetryable records that Err was classified as non-retryable when
	// the call was first made, so replay can reproduce that classification
	// instead of guessing at it from the message string.
	//
	// This is one bit rather than the full error class IMPROVEMENT-PLAN 2.35
	// describes. It used to be the only part of a classification the engine
	// could populate, on the grounds that ServiceCaller returns a bare `error`
	// whose sole machine-readable signal is the optional RetryableError
	// interface; that stopped being the whole story when dbServiceCaller began
	// returning CleatError, and the class is now recorded beside this in
	// ErrCode below.
	//
	// This field remains the authoritative one for retryability, and the two
	// are not redundant -- see ErrCode for why they can disagree.
	//
	// The zero value is the pre-2.35 behaviour: an event recorded before this
	// field existed carries no such key, reads back as false, and replays as
	// callFailureCode exactly as it always did. That is why this is a bool and
	// not a code -- a code field's zero value would collide with
	// callErrorUnknown, which is a real classification.
	ErrNonRetryable bool `json:"err_non_retryable,omitempty"`

	// ErrCode records the engine's error classification for Err -- the
	// ErrorCode a ServiceCaller supplied through CleatError -- so the class the
	// fresh run derived survives into history instead of being collapsed to the
	// single bit above at write time. IMPROVEMENT-PLAN 2.35.
	//
	// It does NOT feed the code the guest sees. ErrNonRetryable remains
	// authoritative for that, because the two can legitimately disagree:
	// DurableCallWithRetry's nonRetryableErrors list comes from the *guest's*
	// retry policy across the ABI, so a workflow author can declare a substring
	// non-retryable for an error whose CleatError says ErrTransient. The bool
	// records what the engine actually did; this field records how the caller
	// classified it. Deriving retryability from this one would let an upgrade
	// change the retry behaviour of workflows already in flight -- which is the
	// determinism bug 2.35 exists to prevent, reintroduced from the other side.
	//
	// It stores ErrorCode.String() rather than the int, for three reasons.
	// The int's zero value is ErrUnknown, a real classification, so an absent
	// field and a genuinely unknown one would be indistinguishable -- the same
	// collision that made ErrNonRetryable a bool (see above); the empty string
	// has no such clash. workflow_instances.error_code already stores exactly
	// these strings, and ErrorCode.String()'s own doc says it is "suitable for
	// storage in the error_code column", so one vocabulary spans both tables
	// and an operator's query matches in both. And a string survives a value
	// being inserted into the ErrorCode iota block, which an int would not.
	//
	// Empty means the event predates this field or the failure carried no
	// CleatError. Nothing downstream requires it to be set.
	ErrCode string `json:"err_code,omitempty"`

	// RetriesExhausted records that this call failed because its retry budget
	// ran out, as opposed to failing once.
	//
	// It exists because that fact had NO durable channel, and the two fields
	// above are not it. ErrCode holds the class the *caller* supplied, and
	// exhaustion is the engine's own conclusion, not the caller's. And
	// ErrNonRetryable is the near-miss worth naming: durablecalls.go sets it
	// as `!exhausted`, so on that one path `!ErrNonRetryable` does mean
	// "exhausted" -- but the field means "retryable OR unclassified" across
	// the codebase as a whole, and callintent.go leaves it unset on a plain
	// failed call ON PURPOSE, so reading exhaustion out of it would classify
	// an ordinary write-ahead-intent failure as one. See cleat#902.
	//
	// Zero value is the pre-existing behaviour: an event written before this
	// field existed carries no such key and reads back false, which is what
	// every such event was -- unclassified, and therefore not dead-lettered.
	// Written only when true, so an ordinary failure's payload stays
	// byte-identical and its checksum does not move.
	RetriesExhausted bool `json:"retries_exhausted,omitempty"`

	// ResolvedBy names the operator who supplied this event's outcome, when it
	// did not come from the service. It is set only by admin step-resolution
	// (IMPROVEMENT-PLAN 1.4 phase F): a call left pending by a crash, whose real
	// outcome a human went and checked.
	//
	// It lives on the event rather than only in the separate audit record
	// because the two are written by different statements and cannot be made
	// atomic without per-dialect SQL. If the audit append fails, this still
	// says the response was asserted rather than observed -- and that
	// distinction is permanent, because replay reads this row as the call's
	// outcome forever. An audit row that can go missing is a worse place for
	// the one fact a reader must not lose.
	//
	// Empty is the normal case: the service answered, and nobody asserted
	// anything.
	ResolvedBy string `json:"resolved_by,omitempty"`

	// Pending records that this event is a write-ahead call intent whose
	// outcome was never written: the external call was dispatched and the
	// process died before the response came back. It is read from the row --
	// intent_at IS NOT NULL AND checksum IS NULL -- and never written as part
	// of one, which is why it carries no json tag. See store_intent.go.
	//
	// It is a derived read rather than a stored flag on purpose. The two
	// columns are set and cleared by the same statements that write the
	// outcome, so they cannot disagree with it; a third column recording
	// "pending" could.
	Pending bool `json:"-"`

	// Sleep fields.
	DurationMs int64 `json:"duration_ms,omitempty"`

	// AwaitSignals fields.
	SignalNames   string `json:"signal_names,omitempty"`
	TimeoutMs     int64  `json:"timeout_ms,omitempty"`
	SignalName    string `json:"signal_name,omitempty"`
	SignalPayload string `json:"signal_payload,omitempty"`

	// Defer fields.
	DeferDescription string `json:"defer_description,omitempty"`
	DeferID          string `json:"defer_id,omitempty"`

	// InDeferPhase records that this event was produced while the guest was
	// DRAINING its defer table, rather than by the workflow body.
	//
	// It exists because the two were indistinguishable, and one consumer of
	// the history cannot do its job without telling them apart: dead-lettering
	// asks what the workflow's last durable act was, and a defer's own host
	// calls are durable calls appended after it. So a workflow that exhausted
	// its retries and then cleaned up looked, to that question, exactly like a
	// workflow that exhausted its retries and carried on working -- and was
	// classified `failed` rather than `dead_lettered`, which is the difference
	// between being retained for an operator and being deleted by retention.
	// cleat#1155.
	//
	// GUEST-ASSERTED, not host-observed, and that is a real limitation rather
	// than an oversight. On the ordinary failure path the guest's own wrapper
	// drains the table (wasm/exports.go), so the host is not in the loop and
	// cannot infer the boundary; the guest already tracks it internally and
	// now reports it. A guest that never reports gets the old behaviour, which
	// fails toward the existing defect rather than a new one.
	//
	// A FLAG RATHER THAN A MARKER EVENT, deliberately. Replay is positional --
	// s.history[s.stepCount] -- so an event marking the transition would
	// consume a step, and a workflow already in flight when this shipped would
	// replay an old history whose step N is not the marker the new guest
	// emits. A field on events that are recorded anyway shifts nothing.
	//
	// Emitted into the checksum payload only when true (see
	// eventRecordToPayload), so every event ever written keeps its checksum.
	InDeferPhase bool `json:"in_defer_phase,omitempty"`

	// InDeferSegment records that this event was recorded by a DEFER SEGMENT: a later execution of the run whose only job
	// is to run its cleanup after the run was stopped (terminated, cancelled, or killed with defers owed). cleat#4079.
	//
	// HOST-OBSERVED, which is the difference from InDeferPhase above. That one is the guest's own claim that it was draining
	// its table, and an ordinary failure does the same, so it cannot tell a segment from a run that simply cleaned up after
	// itself. This one is set by the engine when its execution is a segment (WithDeferPhase) and the event is recorded
	// fresh, so it is true for every event a segment writes, drain or not, and never for the guest's own ordinary drain.
	//
	// WHY IT EXISTS: a segment's events are appended after the last event the body recorded, so a redrive of the run
	// (RetryWorkflow, ReReplay) replays the body into a step the segment already filled and fails with a replay divergence.
	// Refusing that redrive up front needs to know which runs ran a segment, and no existing field says (cleat#4094).
	//
	// Emitted into the checksum payload only when true, so every event ever written keeps its checksum, and carried in the
	// event's JSON like InDeferPhase, so there is no column and no migration. Absent on every event written before this
	// field, which reads back false: an old segment's events are not marked, and that is a known limit, not a guess.
	InDeferSegment bool `json:"in_defer_segment,omitempty"`

	// Promise fields.
	PromiseName   string `json:"promise_name,omitempty"`
	PromiseID     string `json:"promise_id,omitempty"`
	PromiseResult string `json:"promise_result,omitempty"`
	PromiseError  string `json:"promise_error,omitempty"`

	// FirstRead marks a promise_resolved or promise_rejected record that an await wrote because its FIRST read of the promise store found the promise
	// settled, so no await record of THIS call precedes it (cleat#4277). Without it that record is byte-for-byte what an await records when it is
	// answered on a wake, and a history [await P, promise_resolved P] could be either ONE call answered, or a first call that timed out followed by a
	// second whose first read found P settled; a replay handed the first await the resolution in both cases.
	//
	// Emitted into the checksum payload only when true, so every event ever written keeps its checksum, and carried in the event's JSON, so there is no
	// column and no migration. Absent on every event written before this field, which reads back false: such a history stays ambiguous and replays as it
	// always did, resolved. That is a known limit and not a guess.
	FirstRead bool `json:"first_read,omitempty"`

	// WaitDeadlinesOwed is set on ONE kind of record: the continue_as_new the event cap writes (continueAsNewStep.Fresh with
	// autoContinueAsNewTriggered). It is the JSON list of WaitForEvent deadlines the next run is owed (cleat#5050); the store's ContinueAsNew
	// copies it into the successor's seed row (continueAsNewSeed). In the payload only, emitted only when set.
	WaitDeadlinesOwed string `json:"wait_deadlines_owed,omitempty"`
	// WaitDeadlineMs is set on the plugin_call claims of a WaitForEvent that took a carried deadline from its run's seed (cleat#5050): the
	// carried deadline, epoch ms, durable clock. A replay reads it from the claim it consumes, so the decision survives the seed being lost.
	// 0 = the call took nothing. In the payload only, emitted only when set; compaction carries it.
	WaitDeadlineMs int64 `json:"wait_deadline_ms,omitempty"`

	// Child workflow fields.
	ChildName         string `json:"child_name,omitempty"`
	ChildInput        string `json:"child_input,omitempty"`
	RunID             string `json:"run_id,omitempty"`
	ParentWorkflowID  string `json:"parent_workflow_id,omitempty"`
	ParentClosePolicy string `json:"parent_close_policy,omitempty"`

	// ContinueAsNew fields.
	NewInput   string `json:"new_input,omitempty"`
	NewVersion int    `json:"new_version,omitempty"` // for versioned continue_as_new

	// Plugin call fields.
	PluginName   string `json:"plugin_name,omitempty"`
	PluginFunc   string `json:"plugin_func,omitempty"`
	PluginInput  string `json:"plugin_input,omitempty"`
	PluginOutput string `json:"plugin_output,omitempty"`
	PluginError  string `json:"plugin_error,omitempty"`
	// Idempotent and SameValueOnReplay are the two halves cleat#1318 split
	// apart. Neither is persisted: event_history has dedicated plugin_*
	// columns and none for these, so both read false on any record loaded
	// from the database and the registry decides instead. They carry the
	// policy only for an in-process replay.
	Idempotent        bool `json:"idempotent,omitempty"`
	SameValueOnReplay bool `json:"same_value_on_replay,omitempty"`

	// Stream chunk fields.
	StreamChunkIndex int  `json:"stream_chunk_index,omitempty"`
	StreamFinish     bool `json:"stream_finish,omitempty"`
	// StreamErrCode is the call error code the guest was told when this chunk
	// records a stream-level failure -- what recordStreamError packed into the
	// durable-call result, not a classification derived again later.
	//
	// The code rather than the cause, deliberately. replayPluginCallStreaming
	// has to hand the guest the same code the fresh run did, and reading back
	// what was reported is the only version of that which cannot drift: a
	// stored cause would still need a cause-to-code mapping on the replay
	// side, and changing that mapping would silently change the retryability
	// of steps already recorded.
	//
	// Zero means "not recorded", which is also callErrorUnknown -- and that is
	// the right reading for every stream chunk written before IMPROVEMENT-PLAN
	// 2.35's plugin half, because callErrorUnknown is exactly what those
	// failures reported when they were fresh.
	StreamErrCode int `json:"stream_err_code,omitempty"`
	// StreamData marks a chunk the plugin PRODUCED, as opposed to the one synthetic chunk recordStreamError writes for a stream-level failure
	// (cleat#4117). Both are one chunk at index 0 with Finish true, and a stream function that sends a single final chunk writes the same
	// record a failure does, so the chunk count cannot tell them apart on replay. Before this field replay read every one-chunk finished stream
	// as a failure whose message was the chunk's content: a successful stream turned into an error the moment its run was resumed.
	//
	// It is set on the SUCCESS side, not the failure side, on purpose. A history written before this field holds failure chunks with no marker,
	// and a marker on failures alone could not tell those from a successful chunk written after it. Marking the data keeps one rule for both
	// eras: a lone finished chunk is a failure unless it says it is data, so every pre-existing record replays as it always did and only a
	// chunk recorded from now on can replay as the success it was. (A one-chunk success recorded BEFORE this field still replays as a
	// failure; nothing recorded then distinguishes it.)
	StreamData bool `json:"stream_data,omitempty"`

	// Update handler fields.
	//
	// UpdateHandlerName carries the handler name on all three update events.
	// UpdatePayload/UpdateResponse/UpdateError were declared here long before
	// anything assigned them -- compaction_fuzz_test.go exempted all three as
	// dead fields on 2026-08-09. They are live as of the end-to-end update
	// implementation and those exemptions are gone.
	UpdateHandlerName string `json:"update_handler_name,omitempty"`
	UpdatePayload     string `json:"update_payload,omitempty"`
	UpdateResponse    string `json:"update_response,omitempty"`
	UpdateError       string `json:"update_error,omitempty"`

	// UpdateRequestID identifies the workflow_update_requests row a delivery
	// came from, so the completion can settle the right caller's promise.
	UpdateRequestID string `json:"update_request_id,omitempty"`

	// UpdateInterruptsWait marks an update_received that the poll in FRONT of a wait delivered after the run had already suspended in that wait: the wait's own
	// row is the record just before this one, unanswered, and the guest has not yet made the wait call that row belongs to again (cleat#4511). Without it
	// [wait row, update_received] is ambiguous: it is also what a wait that TIMED OUT followed by the next call's poll finding an update records, and a
	// replay that read the second as the first would hand an update to a poll that did not deliver it on the original run.
	//
	// The same convention as FirstRead (cleat#4277): inside the checksum payload and only when true, so every event written before it keeps its checksum;
	// carried in the event's JSON, so there is no column and no migration; absent, so false, on every event written before it, which therefore replays as it
	// always did. A worker that does not know the key reads the row without it and recomputes a different checksum, so it fails verification before any
	// guest code runs (cleat#4511, "Rolling back").
	UpdateInterruptsWait bool `json:"update_interrupts_wait,omitempty"`

	// Caller is, on a signal_received that DELIVERED a signal or on an update_received, the TEXT of an opaque JSON document naming who made the request,
	// {"sub":"<subject>"} in this release (cleat#4514; docs/design/attested-actor.md rows 1, 4 and 8). "" means no caller: every event written before
	// cleat#4514, a run-to-run SEND, and any request the edge resolved no subject for.
	//
	// The engine never decodes it, so a later claim added inside the same document verifies without a second read-side release (design row 8). It is a
	// JSON STRING inside the payload and the compaction state, never a nested object: the payload and the compaction state are jsonb on PostgreSQL (the
	// compaction state is json on MySQL), and a jsonb value is normalised on the way out (object keys reordered and re-spaced, MEASURED in
	// engine/event_caller_store_test.go's PostgreSQL arm), while verification recomputes each checksum from the DECODED record, so a nested object would
	// fail verification once rewritten. A jsonb string keeps its characters.
	//
	// The same convention as UpdateInterruptsWait: inside the checksum payload and only when set, so every event written before it keeps its checksum. A
	// worker that does not know the key reads the row without it and recomputes a different checksum, so it fails verification; the decoder half of that
	// is MEASURED in engine/event_caller_checksum_test.go, and an old binary verifying a row a new worker wrote is UNMEASURED.
	//
	// Egress: classified as data in eventDataFields, so the history API runs it through Redact. A {"sub":...} document has nothing Redact rewrites and
	// comes out byte for byte (engine/event_caller_egress_test.go); a later claim under a secret-named key is scrubbed without revisiting that table. The
	// stored event is not redacted: only the egress copy is.
	Caller string `json:"caller,omitempty"`

	// CancelPollOrdinal is, on a cancellation_observed, how many cancel polls this execution had made at the same step position before the one that
	// answered true (cleat#4691). A guest that polls in a sleep loop makes several polls at ONE step position (a poll that answers false records nothing,
	// and Sleep records nothing), and only the last answered true: a replay that handed the record to the first would answer true too early.
	// The same convention as UpdateInterruptsWait: 0, the common case, is absent from the JSON and from the payload, so no existing event changes its
	// bytes; a worker that does not know the key recomputes a different checksum and fails verification before any guest code runs.
	CancelPollOrdinal int `json:"cancel_poll_ordinal,omitempty"`

	// State mutation fields.
	StateKey   string `json:"state_key,omitempty"`
	StateValue string `json:"state_value,omitempty"`
	StateDelta int64  `json:"state_delta,omitempty"`
	StateOp    string `json:"state_op,omitempty"`

	// State list fields.
	StateKeys string `json:"state_keys,omitempty"`

	// HTTP fetch fields.
	FetchMethod   string `json:"fetch_method,omitempty"`
	FetchURL      string `json:"fetch_url,omitempty"`
	FetchHeaders  string `json:"fetch_headers,omitempty"`
	FetchBody     string `json:"fetch_body,omitempty"`
	FetchResponse string `json:"fetch_response,omitempty"`

	// Cron schedule fields.
	CronWorkflowName string `json:"cron_workflow_name,omitempty"`
	CronExpr         string `json:"cron_expr,omitempty"`
	CronTimezone     string `json:"cron_timezone,omitempty"`
	CronInput        string `json:"cron_input,omitempty"`
	CronScheduleID   string `json:"cron_schedule_id,omitempty"`
	CronResult       string `json:"cron_result,omitempty"`

	// Detached workflow fields.
	DetachedName  string `json:"detached_name,omitempty"`
	DetachedInput string `json:"detached_input,omitempty"`
	DetachedRunID string `json:"detached_run_id,omitempty"`

	// Lock fields.
	LockKey      string `json:"lock_key,omitempty"`
	LockTTLMs    int64  `json:"lock_ttl_ms,omitempty"`
	LockAcquired int    `json:"lock_acquired,omitempty"`
	// Attempt is the 1-based attempt number of an EventTypeCallAttemptFailed.
	// Replay could count the events instead; recording it makes a history
	// self-describing for `cleatctl replay` and lets replay notice a gap.
	Attempt int `json:"attempt,omitempty"`
	// LockNotHeld marks a release that matched no row the caller held -- an
	// expired key, or a key belonging to someone else. Not an error; recorded
	// so the no-op leaves a trace (cleat#1188).
	LockNotHeld bool `json:"lock_not_held,omitempty"`

	// ReplacedOutcome is the terminal outcome an admin action erased, carried
	// on the audit event that records the action. Set only by AdminReReplay,
	// and only when the row had an outcome to lose -- see
	// eventRecordToPayload's admin_action arm, where an unconditional key
	// would rewrite the checksum of every admin event already written.
	ReplacedStatus      string `json:"replaced_status,omitempty"`
	ReplacedErrorMsg    string `json:"replaced_error_msg,omitempty"`
	ReplacedErrorCode   string `json:"replaced_error_code,omitempty"`
	ReplacedErrorOp     string `json:"replaced_error_op,omitempty"`
	ReplacedCompletedAt string `json:"replaced_completed_at,omitempty"`

	// SideEffect fields.
	SideEffectResult string `json:"side_effect_result,omitempty"`

	// Scope / virtual object fields.
	ScopeKey string `json:"scope_key,omitempty"`

	// Durable log fields.
	Message  string `json:"message,omitempty"`
	LogLevel string `json:"log_level,omitempty"`
	LogKV    string `json:"log_kv,omitempty"`
}

// CallRecord is kept for backward compatibility in tests.
type CallRecord = EventRecord

// ServiceCaller makes actual external API calls on behalf of cleat workflows.
type ServiceCaller interface {
	Call(ctx context.Context, service, operation, requestJSON string) (responseJSON string, err error)
}

// Fetcher makes HTTP requests on behalf of cleat workflows (Stream R).
type Fetcher interface {
	Fetch(ctx context.Context, method, url, headersJSON, body string) (responseJSON string, err error)
}

// SignalStore provides signal delivery capabilities for running workflows.
type SignalStore interface {
	// DeliverSignal stores a signal for a workflow.
	DeliverSignal(ctx context.Context, workflowID, signalName, payload string) error
	// PollSignal returns the oldest unconsumed delivery with this name,
	// without consuming it. See WorkflowStore.PollSignal for why it does not
	// consume and ConsumeSignal is separate.
	PollSignal(ctx context.Context, workflowID, signalName string) (delivery SignalDelivery, found bool, err error)
	// ConsumeSignal removes one delivery by id. Removing an id that is
	// already gone is not an error.
	ConsumeSignal(ctx context.Context, workflowID string, id int64) error
	// PollCancellation checks whether the workflow has been cancelled.
	PollCancellation(ctx context.Context, workflowID string) (cancelled bool, reason string, err error)
}

// UpdateStore provides update-request delivery for running workflows.
//
// Every method is already on WorkflowStore, so a store satisfies this by
// assertion and no dialect had to change to support updates -- the same
// composition move IMPROVEMENT-PLAN 3.220 used for request/reply signals.
type UpdateStore interface {
	// GetPendingUpdateRequests returns the requests still awaiting delivery,
	// oldest first. Delivery does not consume the row: the guest's completion
	// call is what moves it out of 'pending', so a handler that traps leaves
	// the request to be redelivered on the next segment.
	GetPendingUpdateRequests(ctx context.Context, workflowID string) ([]UpdateRequestInfo, error)
	// CompleteUpdateRequest records the handler's outcome on the request row.
	CompleteUpdateRequest(ctx context.Context, workflowID, requestID, result, errMsg string) error
	// ResolvePromise and RejectPromise settle the promise the caller is
	// holding. Both are keyed by promise ID alone; see PromiseStore.
	ResolvePromise(ctx context.Context, promiseID, value string) error
	RejectPromise(ctx context.Context, promiseID, errMsg string) error
}

// PromiseStore provides promise resolution capabilities for running workflows.
type PromiseStore interface {
	CreatePromise(ctx context.Context, workflowID, promiseName, promiseID string) error
	// Settled by promise ID alone, with no workflow ID.
	//
	// A promise exists so that something OTHER than the waiter can complete
	// it, and the settler holds only the ID -- it has no way to know which
	// workflow created the promise. Requiring a workflow ID could therefore
	// only ever be satisfied with the wrong one, the caller's own, which is
	// what these used to do: a child settling its parent's promise updated a
	// row that did not exist and then woke ITSELF. The parent waited forever.
	//
	// #818 made that failure loud (ErrPromiseNotFound instead of nil); this is
	// what makes it reachable. Knowing the ID is the authority to settle it,
	// bounded by tenant -- by RLS on PostgreSQL and by an explicit tenant
	// predicate elsewhere. See #813.
	ResolvePromise(ctx context.Context, promiseID, result string) error
	RejectPromise(ctx context.Context, promiseID, errMsg string) error
	GetPromise(ctx context.Context, workflowID, promiseID string) (status string, result string, errMsg string, err error)
}

// WorkflowState provides access to workflow instance state.
type WorkflowState interface {
	// Version returns the workflow definition version for this instance.
	Version() int
	// MinVersion returns the minimum version this code supports.
	MinVersion() int
	// ChildVersion returns the pinned version for a child workflow name
	// from compile-time WASM metadata. Returns (0, false) if no pin exists.
	ChildVersion(name string) (int, bool)
	// Priority returns the scheduling priority of this workflow instance.
	Priority() int
}

// SuspendError signals that the workflow should be suspended.
type SuspendError struct {
	Reason     string
	Until      time.Time // if non-zero, the workflow should wake at this time
	NewInput   string    // for continue_as_new: the new input payload
	NewVersion int       // for continue_as_new with version: the new workflow version

	// ChildWake names the children an await_child, await_any_child or await_all_children suspension is waiting on, so the finalize can wake the parent at
	// once when one already settled (cleat#3782). Empty for every other suspension.
	ChildWake ChildWake
}

func (e *SuspendError) Error() string {
	if !e.Until.IsZero() {
		return fmt.Sprintf("cleat: suspend until %s: %s", e.Until, e.Reason)
	}
	return fmt.Sprintf("cleat: suspend: %s", e.Reason)
}

// SuspendResult holds the outcome of a suspended workflow execution.
type SuspendResult struct {
	History      []EventRecord
	SuspendUntil time.Time
	Reason       string
	NewInput     string            // for continue_as_new: the new input payload
	NewVersion   int               // for continue_as_new with version: the new workflow version
	Deferrals    map[string]string // registered defers (deferID -> description)

	// ContinueAsNewHandled is true when the engine has already persisted the
	// ContinueAsNew transition (events + new run + old run completion) as part
	// of the suspend path. The worker should NOT call store.ContinueAsNew again.
	ContinueAsNewHandled bool

	// NewRunID is the new workflow run ID when ContinueAsNew has been handled
	// by the engine. Empty if not handled or if the suspend is for another reason.
	NewRunID string

	// EventWriteFailure is the first non-quota failure to persist a recorded event in this segment (cleat#4160), as text; empty when
	// there was none. The worker counts it across suspensions (cleat#4167) and does not parse Reason to learn it.
	EventWriteFailure string

	// ChildWake is SuspendError.ChildWake, carried to the worker's finalize (cleat#3782). Empty for every suspension that is not a child await.
	ChildWake ChildWake
}

// ExecutionResult holds the complete outcome of a workflow run.
type ExecutionResult struct {
	Result     string
	History    []EventRecord
	Suspended  *SuspendResult
	Deferrals  map[string]string
	QueryState map[string]string
}

// ConcurrencyKeyStore provides concurrency key acquisition and release for the engine.
type ConcurrencyKeyStore interface {
	// AcquireConcurrencyKey tries to acquire a concurrency key for a workflow.
	// Returns true if acquired, false if already held by another workflow.
	// Automatically releases expired keys during acquisition.
	AcquireConcurrencyKey(ctx context.Context, key, workflowID string, ttl time.Duration) (acquired bool, err error)

	// ReleaseConcurrencyKey releases a concurrency key HELD BY workflowID.
	//
	// The holder is a parameter because it is part of the identity of the thing
	// being released. Without it the statement deleted any row with a matching
	// key in the tenant, so one workflow could release a lock another held and
	// both would then be inside the critical section, with no error on any side
	// (cleat#1188).
	//
	// released reports whether a row was actually removed. False is an ordinary
	// outcome, not an error: a key whose TTL has passed is already gone, and a
	// workflow releasing it has done nothing wrong.
	ReleaseConcurrencyKey(ctx context.Context, key, workflowID string) (released bool, err error)
}

// ChildOutcome is what a child run left behind, as its parent sees it.
//
// The parent asks one question -- "is my child finished, and how did it go" --
// and it has three answers, not two. Before cleat#1115 the store returned
// (resultJSON, completed, err) where err meant a STORE failure, so "the child
// failed" had no representation at all and arrived as (empty result, completed,
// nil): indistinguishable from a child that succeeded and returned nothing.
type ChildOutcome struct {
	// Completed is true once the child has reached a terminal status.
	Completed bool

	// Failed is true when the child reached a terminal status by failing.
	//
	// Cancellation is an ERROR CODE rather than a status here (see
	// WorkflowFilter.ErrorCode), so a cancelled child is a failed one and
	// needs no third case.
	Failed bool

	// Result is the child's result, and is empty when it failed -- a failed
	// run's `result` column is never written (migration 053 routes the
	// finalize parameter to `error_msg` on the 'failed' branch).
	Result string

	// Error is the child's own error message, read from `error_msg`. It is
	// what the parent can act on, and what replay returns on the next
	// execution; a failure flag with no message moves the defect rather than
	// fixing it.
	Error string
}

type ChildWorkflowStore interface {
	// StartChildWorkflow creates a child workflow instance linked to a parent.
	// defVersion is the explicit workflow definition version to use, or 0 to use
	// default resolution (SELECT MAX(version)).
	StartChildWorkflow(ctx context.Context, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, priority int) (string, error)

	// StartChildWorkflowAtomic creates a child workflow and records the parent's
	// child_workflow event in a single database transaction, guaranteeing
	// exactly-once creation even if the worker crashes mid-execution.
	// The event is written to event_history atomically with the child row.
	// The caller should still append the event to the in-memory history for
	// same-execution replay. The later event flush will skip it via
	// ON CONFLICT (tenant_id, workflow_id, step) DO NOTHING.
	StartChildWorkflowAtomic(ctx context.Context, childID, parentID, defName, inputJSON string, defVersion int, parentClosePolicy string, event EventRecord, priority int) (runID string, err error)

	// GetChildResult reports what a child run left behind. The returned error
	// is a STORE error; a child that ran and FAILED is a successful call with
	// Outcome.Failed set, and conflating the two is cleat#1115 -- the triple
	// this used to return had nowhere to say "completed, and failed", so every
	// caller reported a failed child to its parent as a success with an empty
	// result.
	GetChildResult(ctx context.Context, runID string) (outcome ChildOutcome, err error)

	// GetChildCompletedAtMs returns the child's completion time in Unix
	// milliseconds, and whether it has one. A child that is still running
	// returns ok=false.
	//
	// PollChild needs this and GetChildResult's `completed` is not enough,
	// because "is it complete NOW" is not a replayable question -- see
	// IMPROVEMENT-PLAN.md and issue #847. The replayable question is "was it
	// complete as of the parent's durable time", which needs the instant.
	//
	// CLOCK DOMAIN: this is the DATABASE clock (`completed_at` is written by
	// `now()` inside finalize_workflow_status), while the parent's durable
	// clock is the WORKER clock. Callers comparing the two must read the note
	// on PollChild before assuming the comparison is exact.
	GetChildCompletedAtMs(ctx context.Context, runID string) (completedAtMs int64, ok bool, err error)

	// ResolveVersionByTag resolves a workflow version by tag name (e.g. "stable", "canary").
	// Returns the version number and nil error on success, or 0 and an error if the tag
	// is not found.
	ResolveVersionByTag(ctx context.Context, workflowName string, tag string) (int, error)
}

// RetryableError is optionally implemented by errors to indicate retryability.
type RetryableError interface {
	Retryable() bool
}

// ReplayStepCallback is called after each event is consumed during replay.
// step is the 0-based index within the replay history.
// event is a pointer to the EventRecord that was just consumed (may be nil for
// inline paths that don't construct a full record).
// queryState is a snapshot (cloned copy) of the current key-value state.
// Return ReplayQuit to abort the replay immediately (cancels the execution context).
type ReplayStepCallback func(step int, event *EventRecord, queryState map[string]string) ReplayStepAction

// ReplayStepAction is the return value from a ReplayStepCallback.
type ReplayStepAction int

const (
	// ReplayNext continues replay to the next event.
	ReplayNext ReplayStepAction = iota
	// ReplayQuit aborts the replay immediately.
	ReplayQuit
)

// EngineOption configures an Engine.
type EngineOption func(*Engine)

// PluginCallObserver is called after every plugin function invocation with the
// call details and duration. On a unary call the duration and error are the
// function's own; on a streaming call it fires once the stream has finished
// draining, so its duration includes the drain (and on a cancelled stream can
// outlast the function by however long the producer takes to close; it does not
// fire at all on a stream that never closes). Set via WithPluginCallObserver to
// record metrics.
type PluginCallObserver func(pluginName, functionName string, d time.Duration, err error)

const (
	sleepStatusCompleted = 0
	sleepStatusSuspend   = 1
)

// unflushedEvent is an event the engine held back because per-step flush is off, with the checksum it chains from.
type unflushedEvent struct {
	rec  EventRecord
	prev string
}

// execSession implements HostHandler for a single execution or replay.
type execSession struct {
	hostCallTrace *hostCallTrace
	// cleat#5050 (wait_deadline_carry.go). waitsInFlight: WaitForEvent calls not returned, plus those yielded to an update handler and not resumed.
	// rolloverWaits: what this run's seed handed it, not yet taken. pathProjections: test seam, records projected by pathDigestAt. seedRows: 1 when
	// history[0] is this run's seed, an engine row and not a guest event. visCursor/visCount: the forward-only cursor of visibleAtFrontier.
	waitsInFlight   []*inFlightWait
	rolloverWaits   []carriedWait
	pathProjections int
	seedRows        int
	visCursor       int
	visCount        int
	// claimStampMs is the carried deadline the WaitForEvent claim in progress took; freshPluginCall writes it onto that claim's record (cleat#5050).
	claimStampMs int64
	// waitForEventCall is set by waitForEventLoop around the claim and the await slice it makes, and cleared after each (cleat#5108). A held WaitForEvent
	// writes plugin_call, await_signals and signal_received rows that no other call counts, so with the flag set freshPluginCall, the timed await and the
	// delivery count them toward --max-quota-events (see atEventCap). A plain plugin_call or timed await never sees it set, so neither changes.
	waitForEventCall bool

	// cancelObserved is set once this execution has answered a cancel poll TRUE: fresh, when it recorded the cancellation_observed, or in replay, when it
	// consumed one. Later polls answer from it and record nothing (cleat#4691). cancelPollAt is the stepCount at which cancelPollOrdinal was last reset, and
	// cancelPollOrdinal is how many polls have been made at that step; the reset is lazy, in PollCancellation, because only that call needs the count.
	cancelObserved    bool
	cancelReason      string
	cancelPollAt      int
	cancelPollOrdinal int

	// operatorRows holds the indices that are not guest steps: the operator audit rows the eager skip has passed, and a child-await pending record that was
	// superseded past them (operator_audit_rows.go, cleat#4535, cleat#4728). Atomic and copy-on-write because
	// callService reads it from goroutines that can start during replay.
	operatorRows atomic.Pointer[[]int]

	engine       *Engine
	history      []EventRecord
	stepCount    int
	isReplay     bool
	nowMs        int64
	randomSeq    int64 // monotonic counter for deterministic Random()
	suspendErr   *SuspendError
	deferrals    map[string]string // registered defer callbacks (deferID -> description)
	inDeferPhase bool              // true while the guest is draining its defer table (cleat#1155)
	// deferPhaseBeganSuspended is whether the execution had ALREADY suspended when the guest's current drain began (SetDeferPhase(true)). A drain that began before
	// the suspension is a cleanup that is still in progress (cleat#3429); one that began after it is a wrapper that ran its defers because the guest swallowed
	// the suspension (cleat#4285). Meaningful only while inDeferPhase.
	// unstampedRecords is how many records at the front of history were expanded from a compaction state by a build that did NOT carry the drain stamps
	// (InDeferPhase, InDeferSegment), so a record below this index has no stamp to read: unknown, not absent (cleat#4285 step 3). CompactionState.StampedFrom says where
	// the stamped events of a state begin, so this is that boundary and not the whole expanded prefix (cleat#4323); zero for a history that was not compacted.
	unstampedRecords int

	deferPhaseBeganSuspended bool
	awaitRejected            bool // the last AwaitPromise ended in a rejection (cleat#3425)
	// updateCarry holds, per update request id, the deadline of the wait that update's delivery interrupted; waitCarry is what the update's completion
	// readied for the first wait after it. Both are rebuilt on a replay by the code that fills them on the original run (cleat#4511, waitCarry).
	updateCarry map[string]waitCarry
	waitCarry   *waitCarry
	// openUpdates are the update requests delivered and not yet completed: a wait made while one is open is that update's HANDLER's, and does not take the carry.
	openUpdates map[string]bool
	// waitInterrupt is check I's or check F's decision (cleat#4539): pollOverWait honours it at the same step instead of deciding again.
	waitInterrupt *waitInterruptDecision
	// completedUpdates are the update requests this execution completed or settled from a record, whatever the store then did with it. poll_update never offers one of them again: a
	// request whose outcome could not be written stays pending in the store, and offering it again would run its handler again, forever (cleat#4611). A replayed completion was once
	// deliberately NOT counted, and the poll at the frontier of the replay then found the still-pending request and ran its handler a second time. Since cleat#4662 a promise is settled
	// only after its completion is durable, so a replayed completion can be the only thing that ever settles its request: settleReplayedCompletion settles it from the record and notes it here.
	completedUpdates map[string]bool
	// reinvokedCompletion is the update_completed record whose complete_update step is being re-invoked (completeUpdateStep.Reinvoke stashes it, settleReplayedCompletion takes it).
	reinvokedCompletion *EventRecord
	// pendingRowSet is the set of request-row ids the store listed as pending when the first replayed completion of this execution was settled, and pendingRowsLoaded says it was
	// read. Only a successful read is cached: a failed one is read again at the next replayed completion, and is never taken for "nothing is pending".
	pendingRowSet     map[string]bool
	pendingRowsLoaded bool
	// unflushed is every event this execution recorded that the engine did NOT write because per-step flush is off, in the order
	// recorded, each with the predecessor checksum it was chained from. A successful or suspended segment hands these to the
	// worker, which writes them at finalization. A FAILED one has no finalization: nothing wrote them, and the worker's
	// terminal-failure write carries no events, so a killed run lost its whole history. flushUnflushedEvents writes them
	// before Execute returns. cleat#4079.
	unflushed  []unflushedEvent
	workflowID string            // parent workflow instance ID (for child workflows)
	defName    string            // workflow definition name (for metrics labels)
	execRunID  string            // current execution run ID
	queryState map[string]string // key-value state set via SetQueryState
	tenantID   string            // tenant ID injected into plugin function context

	// callerPluginName is read by pluginCallGuard.Check at both call_plugin
	// sites in plugins.go, but nothing outside a _test.go file assigns it.
	// Grepping the bare name also matches this explanation, so exclude
	// comment lines rather than just _test.go ones: `grep -n callerPluginName
	// engine/*.go | grep -v _test.go | grep -vE '^\S+:[0-9]+:\s*//'` returns
	// the two read sites and the field declaration and nothing else. So the
	// guard's trigger condition, `callerPluginName != ""`, is false on every
	// real invocation, and Check is never actually consulted outside a test
	// that sets this field by hand. See WithPluginCallGuard for why.
	callerPluginName string // for WASM plugins, the calling plugin's name (for call_plugin enforcement)
	// queryHandlers was removed in cleat#4108 with RegisterQueryHandler.

	// Scope management for virtual object instances.
	scopePrefix  string   // "vo:<type>:<key>:" prefix, empty if no scope
	scopeObjType string   // current object type in scope
	scopeInstKey string   // current instance key in scope
	scopeSet     bool     // true when scope is active
	heldScopes   []string // concurrency keys held for virtual object scopes

	// originalInput stores the initial workflow input for auto-ContinueAsNew.
	originalInput string

	// inDeferDrain is true only while the host is running the guest's defer
	// table itself, inside a defer segment. It is what lets a defer body make
	// the durable calls its cleanup needs while the workflow body's own calls
	// are stopped -- see stopBeforeNewWork.
	inDeferDrain bool

	// stopIdx is the history index replay stops at in a stop-at-last-stoppable segment, or -1. See stop_at_last_stoppable.go.
	stopIdx int

	// stopArmed is true when this session is a stop-at-last-stoppable segment over a component guest.
	stopArmed bool

	// autoContinueAsNewTriggered is set to true after the event cap is hit
	// to prevent repeated triggers during the same execution segment.
	autoContinueAsNewTriggered bool

	// lastCancellationCheck is the wall-clock time of the last cancellation
	// poll. Used to throttle checks to at most once per interval.
	lastCancellationCheck time.Time

	// eventWriteFailure is the first failure to persist a recorded event that is not a lost fence (cleat#4160), or to complete a
	// write-ahead intent outside a hard stop (cleat#5405). While it is set the session is stopping: stopBeforeNewWork answers true, so the
	// NEXT fresh host call refuses the guest instead of doing more work on top of a hole in the durable record. It is cleared by nothing:
	// the run suspends and is reclaimed, and for a recorded event the segment-end write persists it if the database is back. A failed intent
	// completion has no such event in the history: a reclaimed run's replay finds the pending intent row instead.
	eventWriteFailure error

	// stepViolations are the spec disagreements step() noted (a spec that recorded other than it declared, a step that left replay with history
	// unread). Production only logs them; the dispatcher's tests assert there are none. cleat#4152.
	stepViolations []string
	// parkViolations are the park requests parkOrSuspend found invalid and suspended anyway (park.go). Test-visible, like stepViolations.
	parkViolations []string
	// claimCheckFailures are the reasons a held run was suspended at its wake instead of resumed: the store no longer had it assigned to this worker, or could not
	// be asked (park.go, cleat#4162). Test-visible, like parkViolations.
	claimCheckFailures []string
	// publishedQueryState is the query state the store was last given by a hold admission (park.go publishForHold) or by an update's settlement (updater.go
	// publishQueryStateBeforeSettling, cleat#4546), so the next one writes only if the guest has changed it since. Nil until the first publish.
	publishedQueryState map[string]string
	// holdPublishFailures are the reasons a wait was NOT held because what a suspension would have written could not be written first: the publish failed, the handle cannot
	// publish, or events are unflushed under noPerStepFlush (park.go, cleat#4162). The run suspended instead, and a suspension writes all of it. Test-visible, like claimCheckFailures.
	holdPublishFailures []string

	// handlingEventWriteFailure is set while stopAfterFailedEventWrite is acting on a failure, so the continue-as-new it triggers for a
	// refused quota cannot re-enter it through its own failed write (the quota refuses that event too).
	handlingEventWriteFailure bool

	// eventCount tracks the number of durable call events in this session.
	// Incremented per freshCall; compared against maxEventsPerWorkflow for
	// auto-ContinueAsNew without querying the database.
	eventCount int

	// ambiguity records the first replayed call whose outcome could not be
	// determined -- dispatched before a crash, no response recorded, and no
	// resolver able to answer. It is set at the moment the "[AMBIGUOUS]"
	// result is handed to the guest, so that if the workflow goes on to fail,
	// the executor can classify the failure as ErrAmbiguous rather than
	// leaving it indistinguishable from every other error. See
	// execSession.classifyFailure and IMPROVEMENT-PLAN 3.24.
	ambiguity *ambiguousCall

	// lastChecksum tracks the checksum of the most recently flushed event,
	// avoiding a DB round-trip to re-fetch it for the next step's chain.
	lastChecksum string

	// chainAnchor is set when the run resumed from a compaction. It keeps
	// lastChecksum from chaining over the virtual prefix, which has no rows.
	chainAnchor *chainAnchor

	// mu protects maps (queryState, deferrals) from
	// concurrent access when wasmtime host functions race with Go dispatch.
	mu sync.Mutex

	// stepCallback is the installed ReplayStepCallback (nil means no callback).
	stepCallback ReplayStepCallback

	// stepCancel cancels the execution context when the step callback returns
	// ReplayQuit.
	stepCancel context.CancelFunc

	// execCtx is the context this execution runs under, AFTER the workflow deadline and the wall-clock ceiling were applied to it. A host call does
	// not receive it: the wasmtime paths call the handler with context.Background() (wasmtime_hostfuncs_core.go, component_callbacks.go), so a wait
	// that holds a run on the worker (park.go) would otherwise never see the ceiling, a cancel or a terminate. nil means "not set", and then the
	// host call's own context is used, which is what every test that builds a session by hand gets.
	execCtx context.Context
}

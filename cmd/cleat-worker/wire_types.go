package main

// The wire components this child owns (cleat#4877, child C1): the two mirrors
// over the storage types the run/history surface returns, and the shared trivial
// reply.
//
// # The mirror rule
//
// A mirror's fields are EXPORTED, always. scripts/check-test-only-code.sh runs
// staticcheck U1000 with -tests=false; U1000's rule 6.2 exempts exported fields
// but reports unexported ones, and a mirror read only by reflection is
// invisible to the compiler -- so a mirror with lower-case fields would be legal
// Go, correct at runtime, and add one `field ...` deadcode-baseline entry per
// field. Exported fields keep the baseline flat.
//
// A mirror's tags are copied FIELD FOR FIELD from the storage type, omitempty
// included: the schema emitter derives a response field's requiredness from
// those tags, so a dropped omitempty would publish a required field the server
// may omit, and a dropped tag would publish the Go field name as the wire key.
// wire_schema_test.go compares the two sides in both directions, so a field
// added to either side without the other fails by name.
//
// # x-cleat-non-contract: the criterion and the decided cases
//
// Criterion: a field exists on the wire because of how the ENGINE STORES OR
// LEASES a row, not because a client contracts on it. Those fields are marked
// cleat:"non-contract" today; cleat#4935 replaces these mirrors with declared
// wire types and the marking goes away with this interim.
//
// Applied through the per-field classification in
// docs/design/implementation-boundary.md (the DERIVED table), the criterion
// selects NINE fields, not the minimum six the contract named:
//
//	WorkflowInstanceWire  assigned_to, completed_by, generation, next_wake_at,
//	                      pending_terminal_status, reclaim_count
//	EventRecordWire       in_defer_phase, in_defer_segment, created_at
//
// The event rows are the ones a reader may not expect. in_defer_phase and
// in_defer_segment are how the engine records which segment of a defer phase a
// step ran in; created_at is the row's wall-clock write stamp, while the event's
// CONTRACT time is timestamp_ms (virtual time), so a client reading an event's
// time reads timestamp_ms and never created_at.
//
// Two cases decided and recorded rather than left to the next reader:
//
//   - trace_id is CONTRACT. It is carried to plugins and is caller-visible
//     observability, not a lease artefact.
//   - min_version is CONTRACT. The design doc leaves it undecided; this task's
//     contract is authoritative for the document, and a minimum version a client
//     may ask for is a client-meaningful statement about a run.
//
// priority, def_version and tenant_id stay contract: they are user- or
// client-meaningful, not storage mechanics.

import (
	"encoding/json"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// WorkflowInstanceWire is the wire shape of engine.WorkflowInstance:
// 29 fields (measured 2026-12-13; the storage struct carries 31 backtick json
// tags, 2 of them json:"-", which are not wire fields).
//
// Re-derive rather than counting tags by eye -- the struct bodies carry the
// literal json:"-" in prose comments, so a naive `grep -c 'json:"'` reads 33:
//
//	python3 -c "
//	import re
//	for p,n in [('engine/store_types.go','WorkflowInstance'),('engine/types.go','EventRecord')]:
//	    s=open(p).read(); i=s.index('type '+n+' struct {'); d=0; j=i
//	    while True:
//	        if s[j]=='{': d+=1
//	        elif s[j]=='}':
//	            d-=1
//	            if d==0: break
//	        j+=1
//	    t=re.findall(r'json:\"([^\"]*)\"`', s[i:j]); dash=[x for x in t if x=='-']
//	    print(n, len(t)-len(dash))"
type WorkflowInstanceWire struct {
	ID                    string            `json:"id"`
	DefName               string            `json:"def_name"`
	DefVersion            int               `json:"def_version"`
	MinVersion            int               `json:"min_version"`
	Status                string            `json:"status"`
	Input                 json.RawMessage   `json:"input"`
	Result                string            `json:"result,omitempty"`
	Error                 string            `json:"error,omitempty"`
	ErrorCode             string            `json:"error_code,omitempty"`
	ErrorOp               string            `json:"error_op,omitempty"`
	AssignedTo            string            `json:"assigned_to" cleat:"non-contract"`
	CompletedBy           string            `json:"completed_by,omitempty" cleat:"non-contract"`
	State                 map[string]string `json:"state,omitempty"`
	StateUnreadable       bool              `json:"state_unreadable,omitempty"`
	StateVersion          *int64            `json:"state_version,omitempty"`
	NextWakeAt            time.Time         `json:"next_wake_at" cleat:"non-contract"`
	TenantID              string            `json:"tenant_id,omitempty"`
	CreatedAt             time.Time         `json:"created_at,omitempty"`
	CompletedAt           *time.Time        `json:"completed_at,omitempty"`
	CancellationRequested bool              `json:"cancellation_requested"`
	CancellationReason    string            `json:"cancellation_reason,omitempty"`
	StartedAt             *time.Time        `json:"started_at,omitempty"`
	ParentWorkflowID      *string           `json:"parent_workflow_id,omitempty"`
	Generation            int64             `json:"generation" cleat:"non-contract"`
	Priority              int               `json:"priority"`
	TraceID               string            `json:"trace_id,omitempty"`
	PendingTerminalStatus string            `json:"pending_terminal_status,omitempty" cleat:"non-contract"`
	ContinuedFrom         string            `json:"continued_from,omitempty"`
	ReclaimCount          int64             `json:"reclaim_count" cleat:"non-contract"`
}

// EventRecordWire is the wire shape of engine.EventRecord: 87 fields (measured
// 2026-12-13; 88 backtick json tags, 1 json:"-"; re-derive with the command above).
type EventRecordWire struct {
	Step                 int              `json:"step"`
	EventType            engine.EventType `json:"type"`
	TimestampMs          int64            `json:"timestamp_ms"`
	CreatedAt            time.Time        `json:"created_at,omitempty" cleat:"non-contract"`
	Service              string           `json:"service,omitempty"`
	Op                   string           `json:"op,omitempty"`
	Request              string           `json:"request,omitempty"`
	Response             string           `json:"response,omitempty"`
	Err                  string           `json:"err,omitempty"`
	ErrNonRetryable      bool             `json:"err_non_retryable,omitempty"`
	ErrCode              string           `json:"err_code,omitempty"`
	RetriesExhausted     bool             `json:"retries_exhausted,omitempty"`
	ResolvedBy           string           `json:"resolved_by,omitempty"`
	DurationMs           int64            `json:"duration_ms,omitempty"`
	SignalNames          string           `json:"signal_names,omitempty"`
	TimeoutMs            int64            `json:"timeout_ms,omitempty"`
	SignalName           string           `json:"signal_name,omitempty"`
	SignalPayload        string           `json:"signal_payload,omitempty"`
	DeferDescription     string           `json:"defer_description,omitempty"`
	DeferID              string           `json:"defer_id,omitempty"`
	InDeferPhase         bool             `json:"in_defer_phase,omitempty" cleat:"non-contract"`
	InDeferSegment       bool             `json:"in_defer_segment,omitempty" cleat:"non-contract"`
	PromiseName          string           `json:"promise_name,omitempty"`
	PromiseID            string           `json:"promise_id,omitempty"`
	PromiseResult        string           `json:"promise_result,omitempty"`
	PromiseError         string           `json:"promise_error,omitempty"`
	FirstRead            bool             `json:"first_read,omitempty"`
	ChildName            string           `json:"child_name,omitempty"`
	ChildInput           string           `json:"child_input,omitempty"`
	RunID                string           `json:"run_id,omitempty"`
	ParentWorkflowID     string           `json:"parent_workflow_id,omitempty"`
	ParentClosePolicy    string           `json:"parent_close_policy,omitempty"`
	NewInput             string           `json:"new_input,omitempty"`
	NewVersion           int              `json:"new_version,omitempty"`
	PluginName           string           `json:"plugin_name,omitempty"`
	PluginFunc           string           `json:"plugin_func,omitempty"`
	PluginInput          string           `json:"plugin_input,omitempty"`
	PluginOutput         string           `json:"plugin_output,omitempty"`
	PluginError          string           `json:"plugin_error,omitempty"`
	Idempotent           bool             `json:"idempotent,omitempty"`
	SameValueOnReplay    bool             `json:"same_value_on_replay,omitempty"`
	StreamChunkIndex     int              `json:"stream_chunk_index,omitempty"`
	StreamFinish         bool             `json:"stream_finish,omitempty"`
	StreamErrCode        int              `json:"stream_err_code,omitempty"`
	StreamData           bool             `json:"stream_data,omitempty"`
	UpdateHandlerName    string           `json:"update_handler_name,omitempty"`
	UpdatePayload        string           `json:"update_payload,omitempty"`
	UpdateResponse       string           `json:"update_response,omitempty"`
	UpdateError          string           `json:"update_error,omitempty"`
	UpdateRequestID      string           `json:"update_request_id,omitempty"`
	UpdateInterruptsWait bool             `json:"update_interrupts_wait,omitempty"`
	Caller               string           `json:"caller,omitempty"`
	CancelPollOrdinal    int              `json:"cancel_poll_ordinal,omitempty"`
	StateKey             string           `json:"state_key,omitempty"`
	StateValue           string           `json:"state_value,omitempty"`
	StateDelta           int64            `json:"state_delta,omitempty"`
	StateOp              string           `json:"state_op,omitempty"`
	StateKeys            string           `json:"state_keys,omitempty"`
	FetchMethod          string           `json:"fetch_method,omitempty"`
	FetchURL             string           `json:"fetch_url,omitempty"`
	FetchHeaders         string           `json:"fetch_headers,omitempty"`
	FetchBody            string           `json:"fetch_body,omitempty"`
	FetchResponse        string           `json:"fetch_response,omitempty"`
	CronWorkflowName     string           `json:"cron_workflow_name,omitempty"`
	CronExpr             string           `json:"cron_expr,omitempty"`
	CronTimezone         string           `json:"cron_timezone,omitempty"`
	CronInput            string           `json:"cron_input,omitempty"`
	CronScheduleID       string           `json:"cron_schedule_id,omitempty"`
	CronResult           string           `json:"cron_result,omitempty"`
	DetachedName         string           `json:"detached_name,omitempty"`
	DetachedInput        string           `json:"detached_input,omitempty"`
	DetachedRunID        string           `json:"detached_run_id,omitempty"`
	LockKey              string           `json:"lock_key,omitempty"`
	LockTTLMs            int64            `json:"lock_ttl_ms,omitempty"`
	LockAcquired         int              `json:"lock_acquired,omitempty"`
	Attempt              int              `json:"attempt,omitempty"`
	LockNotHeld          bool             `json:"lock_not_held,omitempty"`
	ReplacedStatus       string           `json:"replaced_status,omitempty"`
	ReplacedErrorMsg     string           `json:"replaced_error_msg,omitempty"`
	ReplacedErrorCode    string           `json:"replaced_error_code,omitempty"`
	ReplacedErrorOp      string           `json:"replaced_error_op,omitempty"`
	ReplacedCompletedAt  string           `json:"replaced_completed_at,omitempty"`
	SideEffectResult     string           `json:"side_effect_result,omitempty"`
	ScopeKey             string           `json:"scope_key,omitempty"`
	Message              string           `json:"message,omitempty"`
	LogLevel             string           `json:"log_level,omitempty"`
	LogKV                string           `json:"log_kv,omitempty"`
}

// StatusReplyWire is the shared trivial reply: one status string and nothing
// else. The promise resolve/reject, schedule enable/disable/delete, routing
// remove, tag remove, versions deprecate/restore/purge and admin
// force-complete/force-fail/re-replay operations answer exactly this shape (each
// verified against its handler by the surface children before $ref-ing it).
//
// Only the plain {status} shape lives here. A reply carrying more fields owns its
// own component in the family child; the tenant lifecycle replies
// (confirm/suspend/recovery-key/drop/tombstone-delete) each return a richer body
// and are not users.
//
// # The known remainder
//
// This component has two ways to drift, and they are caught by different things:
//
//   - a COMPONENT-side rename (this struct's json tag) is caught here, by the
//     exact-shape literal in wire_schema_test.go;
//   - a HANDLER-side rename is caught by the surface children's response-shape
//     probes (one representative call per reply, asserting every served key is a
//     component property). This child cannot catch it: it drives no handler.
//
// Stated rather than left to be discovered, so a later reader does not read the
// exact-shape test as covering both directions.
type StatusReplyWire struct {
	Status string `json:"status"`
}

func init() {
	registerMirror("WorkflowInstanceWire", WorkflowInstanceWire{}, engine.WorkflowInstance{})
	registerMirror("EventRecordWire", EventRecordWire{}, engine.EventRecord{})
	registerComponent("StatusReplyWire", StatusReplyWire{})
}

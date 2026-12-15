package main

// The run and history responses are declared here alongside the shared
// status reply.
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

import (
	"encoding/json"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// WorkflowInstanceWire is the declared run response, built at egress after
// any requested redaction. TraceID carries caller-visible observability to
// plugins. MinVersion, DefVersion, Priority and TenantID describe the run
// for clients and callers.
type WorkflowInstanceWire struct {
	ID         string          `json:"id"`
	DefName    string          `json:"def_name"`
	DefVersion int             `json:"def_version"`
	MinVersion int             `json:"min_version"`
	Status     string          `json:"status"`
	Input      json.RawMessage `json:"input"`
	Result     string          `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	ErrorCode  string          `json:"error_code,omitempty"`
	ErrorOp    string          `json:"error_op,omitempty"`
	// Non-contract: the database tier tracks the worker holding the lease.
	// A second implementation may omit it.
	AssignedTo string `json:"assigned_to"`
	// Non-contract: the database tier records the worker that settled the run.
	// A second implementation may omit it.
	CompletedBy     string            `json:"completed_by,omitempty"`
	State           map[string]string `json:"state,omitempty"`
	StateUnreadable bool              `json:"state_unreadable,omitempty"`
	StateVersion    *int64            `json:"state_version,omitempty"`
	// Non-contract: the database tier schedules when the run can be reclaimed.
	// A second implementation may omit it.
	NextWakeAt            time.Time  `json:"next_wake_at"`
	TenantID              string     `json:"tenant_id,omitempty"`
	CreatedAt             time.Time  `json:"created_at,omitempty"`
	CompletedAt           *time.Time `json:"completed_at,omitempty"`
	CancellationRequested bool       `json:"cancellation_requested"`
	CancellationReason    string     `json:"cancellation_reason,omitempty"`
	StartedAt             *time.Time `json:"started_at,omitempty"`
	ParentWorkflowID      *string    `json:"parent_workflow_id,omitempty"`
	// Non-contract: the database tier fences writes from previous claims.
	// A second implementation may omit it.
	Generation int64  `json:"generation"`
	Priority   int    `json:"priority"`
	TraceID    string `json:"trace_id,omitempty"`
	// Non-contract: the database tier records an outcome awaiting finalization.
	// A second implementation may omit it.
	PendingTerminalStatus string `json:"pending_terminal_status,omitempty"`
	ContinuedFrom         string `json:"continued_from,omitempty"`
	// Non-contract: the database tier counts lease reclaims.
	// A second implementation may omit it.
	ReclaimCount int64 `json:"reclaim_count"`
}

// EventRecordWire is one event in a history response. The history routes use
// row-offset pagination and report an exact X-Total-Count as listing semantics.
// Other storage implementations can use their own storage layout to produce
// the page and count.
type EventRecordWire struct {
	Step        int              `json:"step"`
	EventType   engine.EventType `json:"type"`
	TimestampMs int64            `json:"timestamp_ms"`
	// Non-contract: the database tier stamps when the row was written. Clients
	// use TimestampMs for event time, and a second implementation may omit CreatedAt.
	CreatedAt        time.Time `json:"created_at,omitempty"`
	Service          string    `json:"service,omitempty"`
	Op               string    `json:"op,omitempty"`
	Request          string    `json:"request,omitempty"`
	Response         string    `json:"response,omitempty"`
	Err              string    `json:"err,omitempty"`
	ErrNonRetryable  bool      `json:"err_non_retryable,omitempty"`
	ErrCode          string    `json:"err_code,omitempty"`
	RetriesExhausted bool      `json:"retries_exhausted,omitempty"`
	ResolvedBy       string    `json:"resolved_by,omitempty"`
	DurationMs       int64     `json:"duration_ms,omitempty"`
	SignalNames      string    `json:"signal_names,omitempty"`
	TimeoutMs        int64     `json:"timeout_ms,omitempty"`
	SignalName       string    `json:"signal_name,omitempty"`
	SignalPayload    string    `json:"signal_payload,omitempty"`
	DeferDescription string    `json:"defer_description,omitempty"`
	DeferID          string    `json:"defer_id,omitempty"`
	// Non-contract: the database tier records that the step ran during defer execution.
	// A second implementation may omit it.
	InDeferPhase bool `json:"in_defer_phase,omitempty"`
	// Non-contract: the database tier records the per-segment defer execution scope.
	// A second implementation may omit it.
	InDeferSegment       bool   `json:"in_defer_segment,omitempty"`
	PromiseName          string `json:"promise_name,omitempty"`
	PromiseID            string `json:"promise_id,omitempty"`
	PromiseResult        string `json:"promise_result,omitempty"`
	PromiseError         string `json:"promise_error,omitempty"`
	FirstRead            bool   `json:"first_read,omitempty"`
	WaitDeadlinesOwed    string `json:"wait_deadlines_owed,omitempty"`
	WaitDeadlineMs       int64  `json:"wait_deadline_ms,omitempty"`
	ChildName            string `json:"child_name,omitempty"`
	ChildInput           string `json:"child_input,omitempty"`
	RunID                string `json:"run_id,omitempty"`
	ParentWorkflowID     string `json:"parent_workflow_id,omitempty"`
	ParentClosePolicy    string `json:"parent_close_policy,omitempty"`
	NewInput             string `json:"new_input,omitempty"`
	NewVersion           int    `json:"new_version,omitempty"`
	PluginName           string `json:"plugin_name,omitempty"`
	PluginFunc           string `json:"plugin_func,omitempty"`
	PluginInput          string `json:"plugin_input,omitempty"`
	PluginOutput         string `json:"plugin_output,omitempty"`
	PluginError          string `json:"plugin_error,omitempty"`
	Idempotent           bool   `json:"idempotent,omitempty"`
	SameValueOnReplay    bool   `json:"same_value_on_replay,omitempty"`
	StreamChunkIndex     int    `json:"stream_chunk_index,omitempty"`
	StreamFinish         bool   `json:"stream_finish,omitempty"`
	StreamErrCode        int    `json:"stream_err_code,omitempty"`
	StreamData           bool   `json:"stream_data,omitempty"`
	UpdateHandlerName    string `json:"update_handler_name,omitempty"`
	UpdatePayload        string `json:"update_payload,omitempty"`
	UpdateResponse       string `json:"update_response,omitempty"`
	UpdateError          string `json:"update_error,omitempty"`
	UpdateRequestID      string `json:"update_request_id,omitempty"`
	UpdateInterruptsWait bool   `json:"update_interrupts_wait,omitempty"`
	Caller               string `json:"caller,omitempty"`
	CancelPollOrdinal    int    `json:"cancel_poll_ordinal,omitempty"`
	StateKey             string `json:"state_key,omitempty"`
	StateValue           string `json:"state_value,omitempty"`
	StateDelta           int64  `json:"state_delta,omitempty"`
	StateOp              string `json:"state_op,omitempty"`
	StateKeys            string `json:"state_keys,omitempty"`
	FetchMethod          string `json:"fetch_method,omitempty"`
	FetchURL             string `json:"fetch_url,omitempty"`
	FetchHeaders         string `json:"fetch_headers,omitempty"`
	FetchBody            string `json:"fetch_body,omitempty"`
	FetchResponse        string `json:"fetch_response,omitempty"`
	CronWorkflowName     string `json:"cron_workflow_name,omitempty"`
	CronExpr             string `json:"cron_expr,omitempty"`
	CronTimezone         string `json:"cron_timezone,omitempty"`
	CronInput            string `json:"cron_input,omitempty"`
	CronScheduleID       string `json:"cron_schedule_id,omitempty"`
	CronResult           string `json:"cron_result,omitempty"`
	DetachedName         string `json:"detached_name,omitempty"`
	DetachedInput        string `json:"detached_input,omitempty"`
	DetachedRunID        string `json:"detached_run_id,omitempty"`
	LockKey              string `json:"lock_key,omitempty"`
	LockTTLMs            int64  `json:"lock_ttl_ms,omitempty"`
	LockAcquired         int    `json:"lock_acquired,omitempty"`
	Attempt              int    `json:"attempt,omitempty"`
	LockNotHeld          bool   `json:"lock_not_held,omitempty"`
	ReplacedStatus       string `json:"replaced_status,omitempty"`
	ReplacedErrorMsg     string `json:"replaced_error_msg,omitempty"`
	ReplacedErrorCode    string `json:"replaced_error_code,omitempty"`
	ReplacedErrorOp      string `json:"replaced_error_op,omitempty"`
	ReplacedCompletedAt  string `json:"replaced_completed_at,omitempty"`
	SideEffectResult     string `json:"side_effect_result,omitempty"`
	ScopeKey             string `json:"scope_key,omitempty"`
	Message              string `json:"message,omitempty"`
	LogLevel             string `json:"log_level,omitempty"`
	LogKV                string `json:"log_kv,omitempty"`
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

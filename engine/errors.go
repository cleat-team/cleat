package engine

import (
	"errors"
	"fmt"
)

// ErrWorkflowDefNotFound is returned by the stores' workflow-definition reads (LoadDAGSpec, the history-limit
// lookup) when no definition exists for the name and version in the caller's tenant. Its text is unchanged:
// "workflow def not found: <name> v<version>" still reads the same, and is now matchable with errors.Is, so
// an HTTP handler can answer 404 for it instead of a 500 carrying the sentence (cleat#3883).
var ErrWorkflowDefNotFound = errors.New("workflow def not found")

// ErrFenceLost is returned by the generation-fenced workflow lifecycle
// methods (CompleteWorkflow, FailWorkflow, MoveToDeadLetterQueue,
// ContinueAsNew, FinalizeWorkflowSegment) when the fencing UPDATE affected
// zero rows -- i.e. the (workflow_id, worker_id, generation) tuple the
// caller presented no longer matches the row in the database. This happens
// when a worker stalls long enough to be reaped (ReapStaleInstances resets
// status/assigned_to and bumps generation) and is then reclaimed by another
// worker before the stalled worker's segment finishes and tries to persist
// its result. It is an expected, normal occurrence under reaping -- callers
// should treat it as "someone else now owns this workflow" and return
// cleanly rather than retrying or surfacing it as a failure.
var ErrFenceLost = errors.New("fence lost: workflow reassigned to another worker (generation mismatch)")

// ErrEventQuotaExceeded is what a write of a recorded event returns when the run's stored event count has reached
// --max-quota-events. It is a refusal every later attempt would repeat, so it is not retried (errFlushRetryPointless), and the
// session answers it with the event cap's continue-as-new rather than a suspend that would be refused again (cleat#4160).
var ErrEventQuotaExceeded = errors.New("event quota exceeded")

// ErrSearchUnavailableUnderEncryption is returned by ListWorkflows when a
// caller asks for InputContains or ErrorContains while
// --encrypt-sensitive-payloads is on.
//
// cleat#2312. Both filters compile to a SQL LIKE against the input/error_msg
// COLUMN, and an encrypted column holds ciphertext, not the plaintext a
// substring search is written against -- so the search would not error, it
// would silently return zero rows (or, once in an astronomically unlikely
// while, a false match on ciphertext that happens to contain the substring).
// A caller reading "no matching workflows" would have no way to tell that
// apart from "I was right, there are none" -- the result LOOKS like an
// answer. Refusing the call outright is the fail-loud alternative: it tells
// the caller the filter cannot do what it says, rather than letting the
// absence of an error stand in for a false "no".
var ErrSearchUnavailableUnderEncryption = errors.New(
	"input/error substring search is not available with --encrypt-sensitive-payloads: " +
		"these columns are ciphertext on disk, so a LIKE search against them cannot find a match")

// ErrQueryStateFilterUnavailableUnderEncryption is returned by ListWorkflows and CountWorkflows when a
// caller filters by published query state while --encrypt-sensitive-payloads is on. cleat#3775.
//
// With the flag on, query_state is not an object but a JSON string literal wrapping base64
// ciphertext, so `query_state @> '{"order_id":"123"}'` is false for every row: the filter would not
// fail, it would answer "no run has that", which is exactly what a caller would read as "there is
// no such run". Refusing it outright is the same choice ErrSearchUnavailableUnderEncryption made.
//
// The stores keep refusing. What changed in part 2 is the HTTP layer: where the store is a
// QueryStateWindowSearcher and --query-state-search-window is not 0, GET /api/workflows does not call
// ListWorkflows for this filter at all and answers from a window search that says what it covered. This
// error is still what a store that cannot search a window, or a worker with the window switched off, returns.
var ErrQueryStateFilterUnavailableUnderEncryption = errors.New(
	"filtering by published state is not available with --encrypt-sensitive-payloads: " +
		"query_state is ciphertext on disk, so the database cannot match a key and value in it")

// MaxQueryStateFilterPairs bounds how many conditions one query-state filter may carry: the equalities
// (`state.<k>=v`) and the operators (`state_ne.`, `state_in.`, `state_not_in.`) count together, one each.
// Each is a predicate every row is tested against (on SQL Server, a subquery per condition), and a caller
// who needs more than a few is looking for something this filter is not.
const MaxQueryStateFilterPairs = 4

// ErrQueryStateFilterTooManyPairs is returned for a query-state filter over MaxQueryStateFilterPairs.
var ErrQueryStateFilterTooManyPairs = fmt.Errorf(
	"a query-state filter takes at most %d conditions (state.<key>, state_ne.<key>, state_in.<key> and state_not_in.<key> count one each)",
	MaxQueryStateFilterPairs)

// MaxQueryStateFilterValues bounds how many values one `state_in.<key>` or `state_not_in.<key>` set may
// carry. A set is one OR (or one IN) per value in the statement, so it is bounded for the same reason the
// conditions are, and by a number a caller choosing among a handful of statuses never reaches.
const MaxQueryStateFilterValues = 20

// ListOrderCreatedAt orders runs by creation time, using ID to break ties.
const ListOrderCreatedAt = "created_at"

// ErrListOrderUnsupported reports an unsupported order or incompatible position.
var ErrListOrderUnsupported = errors.New("order_by must be created_at or a supported published state key (state.<key>)")

// ErrListCursorWithOffset is returned for a filter that sets both After and Offset. A keyset position and a row
// count to skip answer the same question two ways, and honouring both would skip rows after a position that
// already skipped them.
var ErrListCursorWithOffset = errors.New("a cursor and an offset cannot be combined: use one to page")

// ErrQueryStateWindowOrder is returned for a cursor or an ascending created-at order on the window.
var ErrQueryStateWindowOrder = errors.New(
	"a published-state search over sealed payloads pages by offset and orders by created_at newest first; direction=asc requires order_by=state.<key>")

// ErrQueryStateFilterEmptySet is returned for a state_in or state_not_in set with no value. HTTP cannot produce
// one (a repeated parameter has at least one), but a Go caller building a set from a list can, and "in the empty
// set" read as "no condition" is the WIDER answer: every run, for a caller who asked for none. It is refused
// rather than given a meaning, so the caller's bug is a failure and not a listing.
var ErrQueryStateFilterEmptySet = errors.New("a state_in or state_not_in set needs at least one value")

// ErrQueryStateFilterTooManyValues is returned for a state_in or state_not_in set over MaxQueryStateFilterValues.
var ErrQueryStateFilterTooManyValues = fmt.Errorf(
	"a state_in or state_not_in set takes at most %d values", MaxQueryStateFilterValues)

// ListedStateTooLargeError is returned by a listing that asked for published state (WorkflowFilter.IncludeState)
// when the state of the runs scanned so far passed WorkflowFilter.MaxStateBytes (cleat#4541). The store stops
// scanning at the run that crossed the line, so the rest of the page is never read into memory: Runs says how
// many runs it had read, which is also how a test can tell the scan stopped early rather than finished and
// counted afterwards.
type ListedStateTooLargeError struct {
	// Limit is the byte budget, summed over keys and values.
	Limit int
	// Runs is the number of runs in page order through the one that crosses the budget.
	Runs int
}

func (e *ListedStateTooLargeError) Error() string {
	return fmt.Sprintf("the published state of the first %d runs of this page is over the %d-byte limit on one listing", e.Runs, e.Limit)
}

// ErrorCode classifies errors for retry decisions.
type ErrorCode int

const (
	ErrUnknown          ErrorCode = iota
	ErrTransient                  // retryable (DB connection, timeout)
	ErrPermanent                  // non-retryable (invalid input, not found)
	ErrCancelled                  // workflow cancelled
	ErrTimeout                    // execution timeout
	ErrAmbiguous                  // call outcome unknown after crash (replay found pending intent)
	ErrRetriesExhausted           // retries exhausted
	ErrResultRejected             // the store refused the workflow result as it was written
	ErrOperator                   // an operator's manual force-fail, not a classification the engine derived (cleat#1977, D5)
)

// namedErrorCodes is every ErrorCode with a String() case below, i.e. every
// code an operator-supplied error_code is allowed to name (cleat#1977, D5).
// This is a second, hand-written list beside the switch in String() --
// ErrorCode has no iota range to range over safely, since String()'s default
// case exists precisely because ErrorCode(99) is a legal, if unclassified,
// value, so there is no way to derive one list from the other the way
// isSettledStatus derives from settledStatusList. TestErrorCode_String pins
// every case in the switch by name; keep this list in step with it by hand
// when either changes.
var namedErrorCodes = []ErrorCode{
	ErrUnknown, ErrTransient, ErrPermanent, ErrCancelled, ErrTimeout,
	ErrAmbiguous, ErrRetriesExhausted, ErrResultRejected, ErrOperator,
}

// IsRecognizedErrorCodeString reports whether s is the String() form of a
// named ErrorCode -- the set an operator-supplied force-fail error_code must
// belong to (cleat#1977, D5). Empty string is not recognized; ForceFail
// substitutes ErrOperator.String() for an empty code before this is ever
// asked.
func IsRecognizedErrorCodeString(s string) bool {
	for _, c := range namedErrorCodes {
		if c.String() == s {
			return true
		}
	}
	return false
}

// String returns a human-readable representation of the error code
// suitable for storage in the error_code column.
func (c ErrorCode) String() string {
	switch c {
	case ErrTransient:
		return "transient"
	case ErrPermanent:
		return "permanent"
	case ErrCancelled:
		return "cancelled"
	case ErrTimeout:
		return "timeout"
	case ErrAmbiguous:
		return "ambiguous"
	case ErrRetriesExhausted:
		return "retries_exhausted"
	case ErrResultRejected:
		return "result_rejected_by_store"
	case ErrOperator:
		return "operator"
	default:
		return "unknown"
	}
}

// CleatError is a typed error with classification for retry decisions.
type CleatError struct {
	Code       ErrorCode
	Op         string // operation that failed
	WorkflowID string
	Err        error // underlying error
}

func (e *CleatError) Error() string {
	if e.WorkflowID != "" {
		return fmt.Sprintf("%s: workflow=%s: %v", e.Op, e.WorkflowID, e.Err)
	}
	// A CleatError with neither Op nor WorkflowID is a classification-only
	// wrap: it exists to carry a Code that errors.As can find, over an error
	// whose message is already complete. Prefixing it would produce ": <msg>",
	// and adding an Op would produce a third redundant prefix on a message
	// that already carries two (IMPROVEMENT-PLAN 3.23). Pass it through.
	if e.Op == "" {
		return fmt.Sprintf("%v", e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Op, e.Err)
}

func (e *CleatError) Unwrap() error { return e.Err }

// Retryable returns true if the error is transient and can be retried.
func (e *CleatError) Retryable() bool { return e.Code == ErrTransient }

// NewTransientError creates a retryable error (DB connection, timeout).
func NewTransientError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrTransient, Op: op, WorkflowID: workflowID, Err: err}
}

// NewPermanentError creates a non-retryable error (invalid input, not found).
func NewPermanentError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrPermanent, Op: op, WorkflowID: workflowID, Err: err}
}

// NewTimeoutError creates a timeout error.
func NewTimeoutError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrTimeout, Op: op, WorkflowID: workflowID, Err: err}
}

// NewCancelledError creates a cancellation error.
func NewCancelledError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrCancelled, Op: op, WorkflowID: workflowID, Err: err}
}

// NewAmbiguousError creates an ambiguous-outcome error — the call may have
// succeeded but the response was never persisted. The caller should check
// the external service before retrying.
//
// Passing "" for both op and workflowID produces a classification-only wrap
// that leaves the underlying message untouched; see CleatError.Error. That is
// how execSession.classifyFailure tags a failed execution whose replay hit an
// unresolved pending intent, where the message is already built and the only
// thing missing is the code.
func NewAmbiguousError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrAmbiguous, Op: op, WorkflowID: workflowID, Err: err}
}

// NewRetriesExhaustedError creates an error indicating retries were exhausted.
func NewRetriesExhaustedError(op, workflowID string, err error) *CleatError {
	return &CleatError{Code: ErrRetriesExhausted, Op: op, WorkflowID: workflowID, Err: err}
}

// ErrDeferPhaseInProgress is what a GUARDED cancel returns for a run whose pending_terminal_status is set: a `terminating` run, or a defer segment a worker has claimed (`running`
// with the marker still set). Both are mid-way through a terminal transition that the cancel would race, so the guarded form refuses and writes nothing (cleat#3552 S5c-1). The
// unguarded verbs do not read the marker and never return it.
//
// It does NOT wrap ErrAdminStateConflict, on purpose: the worker maps that one to 409 `state_conflict`, and a caller that has to tell "the run is already settled" from "the run is
// finishing its cleanup" must not be handed the same detail for both. It is not a deadlock or lock-wait class either, so no store retries it.
var ErrDeferPhaseInProgress = errors.New("workflow is in its defer phase")

// ErrTenantSuspended is what a GUARDED cancel returns when the caller's tenant is suspended or dropped, read under the tenant row's own lock (cleat#3552 S5c-1). Like
// ErrDeferPhaseInProgress it wraps nothing, so it can never be reported as `state_conflict`, and no store retries it.
var ErrTenantSuspended = errors.New("tenant is suspended")

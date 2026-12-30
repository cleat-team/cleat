package main

// The workflow-family components describe the responses the run surface
// serves and the request bodies it decodes.
//
// # Three kinds of component, and why they are registered differently
//
//   - ENGINE MIRROR (registerMirror): PromiseInfoWire over engine.PromiseInfo.
//     It has a distinct named storage type, so the two-way tag comparison in
//     wire_schema_test.go can compare the two sides and red a field added to
//     either one alone. This is the family's only real tag-test row.
//
//   - EXTRACTED HANDLER TYPES (registerComponent): the named type IS what the
//     handler marshals (DAGWire, SettleReplyWire, WorkflowTagsWire, ...). There
//     is no second type to compare against -- the mirror and the "storage" side
//     are the same type -- so a tag row would compare a type with itself and
//     guard nothing beyond the compile. Their names are pinned by the
//     decode-equality test (wire_workflows_test.go), which decodes each served
//     body and compares it to a written-out literal of today's JSON.
//
//   - HAND-DECLARED REPLIES (registerComponent): SignalReplyWire and
//     ReprocessReplyWire. The handler keeps building
//     withReplayFlag(map[string]any{...}, req) -- see the idempotent_replay
//     ruling below -- so no struct is compiled against them. The response-shape
//     probe is their only handler-side guard, and each carries the comment
//     saying so.
//
// # Requiredness
//
// Response components are emitted under rule (a): a field is required iff its
// json tag carries no omitempty or its Go kind is struct. Every tag here is
// therefore copied from what the handler actually writes -- an omitempty on a
// key the handler always sends would publish it optional, and its absence on a
// key the handler sometimes omits would publish a required field the server
// may leave out.
//
// Request mirrors are emitted under rule (b): a field is required iff it
// carries cleat:"required", and that tag is set from what the HANDLER ENFORCES,
// never from omitempty. omitempty describes Go marshalling; an endpoint's
// validation is a different question, and every request body in this family is
// a decode target (see # Request mirrors), so the two can be checked against
// each other.
//
// # The idempotent_replay ruling
//
// The signal and reprocess replies stay withReplayFlag(map[string]any{...}, req)
// at every call site. TestEveryKeyBearingEndpointCarriesTheReplayFlag requires
// the literal withReplayFlag( in the body of any handler that reads
// Idempotency-Key, and handleSignal and handleDeadLetterReprocess both do. The
// two components below are documentation and a probe target, not the type the
// handler marshals.

import (
	"time"

	"github.com/cleat-team/cleat/engine"
)

// PromiseInfoWire is the wire shape of engine.PromiseInfo: seven fields, all
// client-meaningful. Registered with registerMirror, so wire_schema_test.go
// compares it field for field against the storage type in both directions.
type PromiseInfoWire struct {
	PromiseID   string     `json:"promise_id"`
	PromiseName string     `json:"promise_name"`
	Status      string     `json:"status"`
	Result      string     `json:"result,omitempty"`
	ErrorMsg    string     `json:"error_msg,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	ResolvedAt  *time.Time `json:"resolved_at,omitempty"`
}

// SignalReplyWire is the 200 body of POST /api/workflows/{id}/signal.
//
// Hand-declared, and the handler is NOT compiled against it: the three branches
// (delivered, stored, forwarded) each build a map[string]any and the whole thing
// goes through withReplayFlag, because any handler that reads Idempotency-Key
// must. The response-shape probe in wire_workflows_test.go drives all three
// branches and asserts each served key set EXACTLY, then that the union of the
// three sets is this component's property set -- which is what makes a rename on
// either side red. What the probe does not cover is value semantics
// (idempotent_replay's true/false meaning, detail's wording); that remainder is
// stated in the PR body rather than tightened into a flaky assertion.
type SignalReplyWire struct {
	Status           string `json:"status"`
	RunStatus        string `json:"run_status,omitempty"`
	Detail           string `json:"detail,omitempty"`
	WorkflowID       string `json:"workflow_id,omitempty"`
	ForwardedFrom    string `json:"forwarded_from,omitempty"`
	IdempotentReplay bool   `json:"idempotent_replay"`
}

// ReprocessReplyWire is the 201 body of POST /api/dead-letters/{id}/reprocess.
//
// Hand-declared for the same reason as SignalReplyWire: the handler answers
// withReplayFlag(map[string]any{"id": runID}, ...), and the flag is added by
// the wrapper. The response-shape probe drives one reprocess and asserts the key
// set exactly {id, idempotent_replay}.
type ReprocessReplyWire struct {
	ID               string `json:"id"`
	IdempotentReplay bool   `json:"idempotent_replay"`
}

// SSEStream is the body of GET /api/workflows/{id}/stream: the SSE text itself,
// which no JSON schema can constrain. It is a named string so the stream slot
// can carry a component $ref like every other slot, rather than inlining
// {"type":"string"} as the one exception.
//
// HAND-DECLARED WITH NO MECHANICAL GUARD, by design and stated here so a later
// reader does not read the slot-$ref test as covering the event shapes: the
// payloads of the attached / chunk / gap / end / lagged / error events are
// prose in the stream slot's description. A test cannot red a drift in prose,
// and inventing per-event JSON components is not this child's change.
type SSEStream string

// DAGWire is the body of GET /api/workflows/{id}/dag: the stored DAG
// specification (an arbitrary JSON object) plus the run it belongs to.
type DAGWire struct {
	WorkflowID string         `json:"workflow_id"`
	Dag        map[string]any `json:"dag"`
}

// AllowedSignalsWire is the body of both GET and PUT on
// /api/workflows/{id}/allowed-signals. The list is nullable in the schema
// because the PUT echoes what it was sent, and a caller may send none; the GET
// coerces a nil column to [] before writing, so it can never send null.
type AllowedSignalsWire struct {
	AllowedSignals []string `json:"allowed_signals"`
}

// WorkflowTagsWire is the body of GET /api/workflows/{name}/tags: a bare JSON
// object mapping tag name to the version it points at.
//
// It is a named map rather than a struct because that is what the handler
// writes, and wrapping it in a struct would change the response. The emitter
// makes every map nullable, so the document publishes
// {"type":["object","null"],"additionalProperties":{"type":"integer"}} while
// the handler coerces a nil map to {} and can never send null -- the one place
// this family's document is more permissive than the server. Recorded in the PR
// body rather than fixed, because wire_schema.go is not this child's to edit.
type WorkflowTagsWire map[string]int

// TagWriteReplyWire is the 200 body of PUT /api/workflows/{name}/tags.
type TagWriteReplyWire struct {
	WorkflowName string `json:"workflow_name"`
	Tag          string `json:"tag"`
	Version      int    `json:"version"`
}

// RoutingRuleWire is one element of GET /api/workflows/{name}/routing.
//
// engine.RoutingRule has no json tags -- the handler builds the snake-case keys
// by hand -- so this is a normal tagged struct, NOT an untagged mirror over it.
type RoutingRuleWire struct {
	ID            string  `json:"id"`
	WorkflowName  string  `json:"workflow_name"`
	TargetVersion int     `json:"target_version"`
	Weight        float64 `json:"weight"`
}

// RoutingWriteReplyWire is the 201 body of POST /api/workflows/{name}/routing:
// the rule as stored, without the id the store assigns.
type RoutingWriteReplyWire struct {
	WorkflowName  string  `json:"workflow_name"`
	TargetVersion int     `json:"target_version"`
	Weight        float64 `json:"weight"`
}

// SettleReplyWire is the 200 body of both settle verbs: POST
// /api/workflows/{id}/cancel and POST /api/dead-letters/{id}/terminate.
//
// workflow_id and forwarded_from are present only when the verb was forwarded to
// the end of a ContinueAsNew chain, which is what the omitempty says.
type SettleReplyWire struct {
	Status        string `json:"status"`
	WorkflowID    string `json:"workflow_id,omitempty"`
	ForwardedFrom string `json:"forwarded_from,omitempty"`
}

// GuardedSettleReplyWire is the 200 body of POST /api/workflows/{id}/cancel-guarded: SettleReplyWire, plus `guarded`, which is always true. The field is how a caller tells a reply of
// the guarded route from one of a worker that has no such route (cleat#3552 S5c-1); every reply the route writes carries it, errors included.
type GuardedSettleReplyWire struct {
	Status        string `json:"status"`
	WorkflowID    string `json:"workflow_id,omitempty"`
	ForwardedFrom string `json:"forwarded_from,omitempty"`
	Guarded       bool   `json:"guarded"`
}

// GuardedErrorWire is the error body of POST /api/workflows/{id}/cancel-guarded: {"error"} as every error body, `detail` where the refusal has a machine-readable name
// (`state_conflict`, `defer_phase_in_progress`, `tenant_suspended`, `incarnation_moved`, `incarnation_unauthenticated`, `incarnation_lock_unavailable`), and `guarded`, which is always true. A 404 for a foreign run and one for an internal run are the same bytes.
type GuardedErrorWire struct {
	Error   string `json:"error"`
	Detail  string `json:"detail,omitempty"`
	Guarded bool   `json:"guarded"`
}

// GuardedScheduleReplyWire is the 200 body of POST /api/schedules/{name}/set-enabled-guarded: `status` is `enabled` or `disabled`, and `guarded` is always true, as on every reply of the route
// (cleat#3552 S5e).
type GuardedScheduleReplyWire struct {
	Status  string `json:"status"`
	Guarded bool   `json:"guarded"`
}

// RetryReplyWire is the 200 body of POST /api/workflows/{id}/retry.
type RetryReplyWire struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// UpdateReplyWire is the 202 body of POST /api/workflows/{id}/update/{name}.
type UpdateReplyWire struct {
	PromiseID string `json:"promise_id"`
}

// QueryStateKeyWire is the {key, value} reply, served by the non-empty ?key=
// branch of GET /api/workflows/{id} and by the with-key branch of GET
// /api/workflows/{id}/query.
//
// state_version is a pointer with omitempty because the handlers omit it
// entirely when the store keeps no state version (writeStateReply's have flag).
type QueryStateKeyWire struct {
	Key          string `json:"key"`
	Value        string `json:"value"`
	StateVersion *int64 `json:"state_version,omitempty"`
}

// QueryStateMapWire is the {state} reply served by GET
// /api/workflows/{id}/query when the request carries NO ?key parameter at all.
//
// It is a different shape from QueryStateKeyWire, and pairing the two wrongly is
// the mistake this comment exists to prevent: the no-key reply carries the whole
// published map under `state` and never carries `key` or `value`.
type QueryStateMapWire struct {
	State        map[string]string `json:"state"`
	StateVersion *int64            `json:"state_version,omitempty"`
}

// setStateVersion stamps the version into the body. See stateReplyBody.
func (b *QueryStateKeyWire) setStateVersion(v int64) { b.StateVersion = &v }

// setStateVersion stamps the version into the body. See stateReplyBody.
func (b *QueryStateMapWire) setStateVersion(v int64) { b.StateVersion = &v }

// ChangeFeedPageWire is the body of GET /api/workflows/changes: one page of the
// change feed and the cursor for the next one.
type ChangeFeedPageWire struct {
	Changes []changeFeedWireRow `json:"changes"`
	Next    string              `json:"next"`
}

// ---------------------------------------------------------------------------
// Request mirrors
//
// Each of these IS the type its handler decodes into, so a rename on either side
// is a compile error rather than a silently drifting document -- the complete
// guard for request property names, which the slot-$ref test cannot give on its
// own. cleat:"required" is set from the handler's own validation, never from
// omitempty.
// ---------------------------------------------------------------------------

// SignalRequest is the body of POST /api/workflows/{id}/signal. The handler
// enforces signal_name only and accepts an empty payload, so payload is
// optional despite carrying no omitempty (rule (b) ignores omitempty).
type SignalRequest struct {
	SignalName string `json:"signal_name" cleat:"required"`
	Payload    string `json:"payload"`
}

// CancelRequest is the body of POST /api/workflows/{id}/cancel. The handler
// enforces nothing: an empty object is a cooperative cancel and preemptive
// defaults to false.
type CancelRequest struct {
	Reason     string `json:"reason"`
	Preemptive bool   `json:"preemptive"`
}

// CancelGuardedRequest is the body of POST /api/workflows/{id}/cancel-guarded (cleat#3552 S5e-3): CancelRequest's two optional fields and the incarnation the caller believes the run's
// tenant has, which is REQUIRED. A value field, so the published schema says `integer` and not a nullable one; ABSENT, `null` and a value below 1 are each a 400, detected by key
// presence in decodeCancelGuarded. Unknown fields are a 400 as well, which /cancel's body does not enforce.
type CancelGuardedRequest struct {
	Reason      string `json:"reason"`
	Preemptive  bool   `json:"preemptive"`
	Incarnation int64  `json:"incarnation" cleat:"required"`
}

// PromiseResolveRequest is the body of POST
// /api/workflows/{id}/promises/{promise_id}/resolve. The BODY is required (the
// handler 400s an absent one) but result is an optional field.
type PromiseResolveRequest struct {
	Result string `json:"result"`
}

// PromiseRejectRequest is the body of POST
// /api/workflows/{id}/promises/{promise_id}/reject. As with resolve, the body is
// required and reason is an optional field.
type PromiseRejectRequest struct {
	Reason string `json:"reason"`
}

// RoutingRuleRequest is the body of POST /api/workflows/{name}/routing. The
// handler requires target_version to be positive; weight is a pointer so an
// omitted weight (meaning 1.0) is distinguishable from an explicit 0.
type RoutingRuleRequest struct {
	TargetVersion int      `json:"target_version" cleat:"required"`
	Weight        *float64 `json:"weight"`
}

// TagSetRequest is the body of PUT /api/workflows/{name}/tags. The handler
// requires both tag (non-empty) and version (positive).
type TagSetRequest struct {
	Tag     string `json:"tag" cleat:"required"`
	Version int    `json:"version" cleat:"required"`
}

// AllowedSignalsRequest is the body of PUT
// /api/workflows/{id}/allowed-signals. The handler enforces no field presence --
// only that every entry is non-empty -- so the list is optional.
type AllowedSignalsRequest struct {
	AllowedSignals []string `json:"allowed_signals"`
}

// TerminateDeadLetterRequestWire is the body of POST
// /api/dead-letters/{id}/terminate. An ABSENT body is a supported call (the
// handler uses decodeOptionalJSONBody, cleat#1337), so requestBody.required is
// false and reason is an optional field.
type TerminateDeadLetterRequestWire struct {
	Reason string `json:"reason"`
}

// jsonRequestBody is the slot's requestBody for an operation whose handler
// decodes JSON into a declared mirror: one component $ref, and requiredness set
// from the decode helper (see the operations in routes_workflows.go).
func jsonRequestBody(name string, required bool) map[string]any {
	return map[string]any{
		"required": required,
		"content": map[string]any{
			"application/json": map[string]any{"schema": refSchema(name)},
		},
	}
}

// opaqueRequestBody is the slot's requestBody for POST
// /api/workflows/{id}/update/{name}, whose body is an opaque update payload
// rather than JSON (the handler uses readBody, not decodeJSONBody, and treats an
// empty body as {}). It is documented as a description, not a JSON schema, and
// it is the family's ONE request body with no component $ref -- the slot-$ref
// test names the exemption.
func opaqueRequestBody(description string) map[string]any {
	return map[string]any{
		"required":    false,
		"description": description,
		"content": map[string]any{
			"*/*": map[string]any{"schema": map[string]any{"type": "string"}},
		},
	}
}

// anyOfSchemas is an anyOf over component references, used by the two slots
// whose reply has two shapes. anyOf, not oneOf: the branch is decided by an
// input the schema cannot see, and oneOf would demand exactly one match from
// branches that can overlap -- the same argument openapi.go makes for the start
// operations' input schemas.
func anyOfSchemas(names ...string) map[string]any {
	branches := make([]any, 0, len(names))
	for _, name := range names {
		branches = append(branches, refSchema(name))
	}
	return map[string]any{"anyOf": branches}
}

func init() {
	// The engine mirror: the family's one real two-way tag row.
	registerMirror("PromiseInfoWire", PromiseInfoWire{}, engine.PromiseInfo{})

	// The declared row type the page references, so changes emits a $ref
	// rather than inlining nine fields. Registering an unexported type is legal
	// (reflection sees its exported fields) and it is already used in
	// production, so it needs no deadcode grant.
	registerComponent("ChangeFeedRowWire", changeFeedWireRow{})

	// Hand-declared replies (the idempotent_replay ruling).
	registerComponent("SignalReplyWire", SignalReplyWire{})
	registerComponent("ReprocessReplyWire", ReprocessReplyWire{})

	// The stream body: a named string, so the stream slot carries a $ref.
	registerComponent("SSEStream", SSEStream(""))

	// Extracted handler types.
	registerComponent("DAGWire", DAGWire{})
	registerComponent("AllowedSignalsWire", AllowedSignalsWire{})
	registerComponent("WorkflowTagsWire", WorkflowTagsWire{})
	registerComponent("TagWriteReplyWire", TagWriteReplyWire{})
	registerComponent("RoutingRuleWire", RoutingRuleWire{})
	registerComponent("RoutingWriteReplyWire", RoutingWriteReplyWire{})
	registerComponent("SettleReplyWire", SettleReplyWire{})
	registerComponent("GuardedSettleReplyWire", GuardedSettleReplyWire{})
	registerComponent("GuardedErrorWire", GuardedErrorWire{})
	registerComponent("GuardedScheduleReplyWire", GuardedScheduleReplyWire{})
	registerComponent("RetryReplyWire", RetryReplyWire{})
	registerComponent("UpdateReplyWire", UpdateReplyWire{})
	registerComponent("QueryStateKeyWire", QueryStateKeyWire{})
	registerComponent("QueryStateMapWire", QueryStateMapWire{})
	registerComponent("ChangeFeedPageWire", ChangeFeedPageWire{})

	// Request mirrors: rule (b), requiredness from the handler only. Never
	// registerMirror -- a request mirror becomes the decode target, so there is
	// no distinct storage type, and rule (a) would derive requiredness from
	// omitempty, which is exactly the wrong answer for every one of these.
	registerRequest("SignalRequest", SignalRequest{})
	registerRequest("CancelRequest", CancelRequest{})
	registerRequest("CancelGuardedRequest", CancelGuardedRequest{})
	registerRequest("PromiseResolveRequest", PromiseResolveRequest{})
	registerRequest("PromiseRejectRequest", PromiseRejectRequest{})
	registerRequest("RoutingRuleRequest", RoutingRuleRequest{})
	registerRequest("TagSetRequest", TagSetRequest{})
	registerRequest("AllowedSignalsRequest", AllowedSignalsRequest{})
	registerRequest("TerminateDeadLetterRequestWire", TerminateDeadLetterRequestWire{})
}

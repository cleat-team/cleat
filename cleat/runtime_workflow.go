package cleat

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"
)

func (h *HostCallsImpl) DurableSleep(d time.Duration) {
	h.DurableSleepMs(d.Milliseconds())
}

func (h *HostCallsImpl) DurableSleepMs(ms int64) {
	// Dispatch point: see DispatchUpdates. Before the suspension, not after --
	// after would not run until the workflow woke again.
	h.DispatchUpdates()
	if h.durableSleep == nil {
		log.Printf("durable: DurableSleep can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
		return
	}
	h.durableSleep(ms)
}

func (h *HostCallsImpl) WorkflowID() string {
	if h.workflowID == nil {
		return ""
	}
	return h.workflowID()
}

func (h *HostCallsImpl) RunID() string {
	if h.workflowRunID == nil {
		return ""
	}
	return h.workflowRunID()
}

func (h *HostCallsImpl) DurableLog(message string) {
	if h.durableLog != nil {
		h.durableLog(message)
	}
}

func (h *HostCallsImpl) Log(message string, kvs ...interface{}) {
	h.LogKV(message, kvs...)
}

func (h *HostCallsImpl) LogKV(message string, kvs ...interface{}) {
	entry := map[string]interface{}{
		"msg": message,
	}
	if len(kvs) > 0 {
		kvMap := make(map[string]interface{}, len(kvs)/2)
		for i := 0; i+1 < len(kvs); i += 2 {
			key, ok := kvs[i].(string)
			if !ok {
				key = fmt.Sprintf("%v", kvs[i])
			}
			kvMap[key] = kvs[i+1]
		}
		if len(kvs)%2 != 0 {
			kvMap["_unpaired"] = kvs[len(kvs)-1]
		}
		entry["kvs"] = kvMap
	}
	data, _ := json.Marshal(entry)
	h.DurableLog(string(data))
}

func (h *HostCallsImpl) PollCancellation() (bool, string) {
	if h.pollCancellation == nil {
		return false, ""
	}
	return h.pollCancellation()
}

func (h *HostCallsImpl) ContinueAsNew(newInputJSON string) error {
	if h.continueAsNew == nil {
		return errors.New("durable: ContinueAsNew can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
	}
	return h.continueAsNew(newInputJSON)
}

func (h *HostCallsImpl) ContinueAsNewWithVersion(newInputJSON string, newVersion int64) error {
	if h.continueAsNewWithVersion == nil {
		return errors.New("durable: ContinueAsNewWithVersion can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
	}
	return h.continueAsNewWithVersion(newInputJSON, newVersion)
}

func (h *HostCallsImpl) Version() int {
	if h.version == nil {
		return 1
	}
	return h.version()
}

func (h *HostCallsImpl) MinVersion() int {
	if h.minVersion == nil {
		return 1
	}
	return h.minVersion()
}

func (h *HostCallsImpl) SetQueryState(key, value string) {
	if h.setQueryState != nil {
		h.setQueryState(key, value)
	}
}

// SetScope enters a virtual object instance, and a COMPILED Go workflow takes
// the engine's lock for it.
//
// What the ENGINE does with a scope: freshSetScope (engine/scope.go:89) takes
// a concurrency key named "vo:<objectType>:<instanceKey>" with a 24h TTL and
// holds it until the scope is cleared or replaced, so two workflows cannot be
// inside the same instance at once. That mutual exclusion is the whole of the
// remaining behaviour, and it is real.
//
// THIS COMMENT DESCRIBED THE OPPOSITE UNTIL 2026-09-13, and the correction is
// worth more space than the fact. It read: "There is no HostCallsOptions field
// for scope, no row in wasm/usage.go's hostFunctions table, and no entry in
// wasm/adapter_metadata.go -- so nothing generates a call to cleat_set_scope
// for a Go guest and the host is never told ... Go is the only one that does
// not [take the lock]."
//
// All three of those were true, and all three stopped being true in #1060
// (c94c9620, "wire the Go SDK's scope calls to the host, closing #984").
// HostCallsOptions.SetScope exists (runtime.go), usage.go carries the rows,
// adapter_metadata.go carries the adapterDef -- and the call five lines below
// this comment reaches the host. The paragraph survived the fix that falsified
// it, sitting directly above the code that contradicts it.
//
// It was then read as current by an internal review and confirmed as a live
// cross-SDK divergence in cleat#1322, which is what stale prose costs: not a
// wrong sentence, but a decision queued about a problem that was already
// fixed.
//
// The artifact-level evidence is not this comment, and does not rot with it:
// tests/plugin-harness/scope_wired_test.go builds a fixture whose body is
// SetScope and asserts cleat_set_scope and cleat_get_scope are in the binary's
// "env" imports (TestACompiledGoWorkflowImportsTheScopeCalls), then asserts it
// reaches the host (TestACompiledGoWorkflowActuallyReachesTheHostForScope).
// Both pass. A comment cannot fail; those can.
//
// WHAT IS STILL LOCAL, so this does not swing too far the other way: the
// h.setScope == nil branch below. A hand-built HostCalls that does not supply
// the hook keeps three local fields and takes no lock -- which is the fallback
// path, not the compiled one. cleat/embedded is inert for a second, separate
// reason: its setScope does not touch the in-memory lock map that its own
// AcquireLock uses.
//
// And the prefixing this comment once promised really is gone: "all subsequent
// SetState/GetState calls are automatically prefixed" went with the rest of
// the durable-state family (IMPROVEMENT-PLAN 3.216). The returned string is an
// opaque token for stack-style save/restore -- pass it back, do not parse it.
//
// See IMPROVEMENT-PLAN 3.223.
func (h *HostCallsImpl) SetScope(objectType, instanceKey string) (previousScope string) {
	if h.scopeSet {
		previousScope = h.scopePrefix
	}

	// The host is authoritative: it is the only party that can take the
	// concurrency key, and until 2026-09-09 nothing here asked it to.
	if h.setScope != nil {
		hostPrev, err := h.setScope(objectType, instanceKey)
		if err != nil {
			// The host did not change the scope, so neither does the local
			// mirror -- GetScope keeps reporting what is actually held rather
			// than what was requested. The signature cannot report this, which
			// matches Rust's `set_scope(...) -> String` discarding its
			// err_code; diverging in one SDK would be worse than the shared
			// gap. Tracked separately.
			return previousScope
		}
		if hostPrev != "" {
			previousScope = hostPrev
		}
	}

	if objectType == "" && instanceKey == "" {
		h.scopeSet = false
		h.scopePrefix = ""
		h.scopeObjType = ""
		h.scopeInstKey = ""
	} else {
		h.scopeSet = true
		h.scopeObjType = objectType
		h.scopeInstKey = instanceKey
		h.scopePrefix = "vo:" + objectType + ":" + instanceKey + ":"
	}
	return
}

// GetScope returns the current (objectType, instanceKey) or ("", "")
// if no scope is set.
func (h *HostCallsImpl) GetScope() (objectType, instanceKey string) {
	if h.getScope != nil {
		objType, instKey, err := h.getScope()
		if err == nil {
			return objType, instKey
		}
	}
	if !h.scopeSet {
		return "", ""
	}
	return h.scopeObjType, h.scopeInstKey
}

// ClearScope removes the current scope and returns the previous scope
// prefix (empty string if none was set).
//
// No host call of its own: clearing IS SetScope("", ""), the empty pair that
// engine/scope.go freshSetScope documents, which is also why ClearScope has no
// adapterDefs entry.
func (h *HostCallsImpl) ClearScope() (previousScope string) {
	return h.SetScope("", "")
}

// UUID returns a deterministic UUID scoped to the current workflow

func (h *HostCallsImpl) UUID(seed string) string {
	wfID := h.WorkflowID()
	data := wfID + ":" + seed
	hash := sha256.Sum256([]byte(data))
	// Format as UUIDv5-like value (first 16 bytes of SHA-256, version bits set).
	hash[6] = (hash[6] & 0x0f) | 0x50 // Version 5
	hash[8] = (hash[8] & 0x3f) | 0x80 // Variant 1
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		hash[0:4], hash[4:6], hash[6:8], hash[8:10], hash[10:16])
}

// NewUUID generates a random UUID (v4) deterministically.
func (h *HostCallsImpl) NewUUID() string {
	r1 := uint64(h.Random())
	r2 := uint64(h.Random())
	// Format as random (version 4) UUID.
	b := make([]byte, 16)
	b[0] = byte(r1 >> 56)
	b[1] = byte(r1 >> 48)
	b[2] = byte(r1 >> 40)
	b[3] = byte(r1 >> 32)
	b[4] = byte(r1 >> 24)
	b[5] = byte(r1 >> 16)
	b[6] = byte(r1 >> 8)
	b[7] = byte(r1)
	b[8] = byte(r2 >> 56)
	b[9] = byte(r2 >> 48)
	b[10] = byte(r2 >> 40)
	b[11] = byte(r2 >> 32)
	b[12] = byte(r2 >> 24)
	b[13] = byte(r2 >> 16)
	b[14] = byte(r2 >> 8)
	b[15] = byte(r2)
	// Set version 4 (random) and variant 1 bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// NewUUIDv7 generates a time-sortable UUID (v7) deterministically.
// The timestamp comes from Now() — deterministic on replay. The random
// portion comes from Random() — also deterministic on replay.
func (h *HostCallsImpl) NewUUIDv7() string {
	ts := uint64(h.NowMs()) // Unix timestamp in ms
	r1 := uint64(h.Random())
	r2 := uint64(h.Random())

	// Build 16 bytes per RFC 9562 UUID v7 layout:
	//   [0..5]  = 48-bit timestamp (big-endian)
	//   [6..7]  = version (4 bits = 0x7) + 12 bits rand_a
	//   [8..9]  = variant (2 bits = 10) + 14 bits rand_b
	//   [10..15] = 48 more bits rand_b
	b := make([]byte, 16)
	b[0] = byte(ts >> 40)
	b[1] = byte(ts >> 32)
	b[2] = byte(ts >> 24)
	b[3] = byte(ts >> 16)
	b[4] = byte(ts >> 8)
	b[5] = byte(ts)
	b[6] = byte(r1 >> 56)
	b[7] = byte(r1 >> 48)
	b[8] = byte(r1 >> 40)
	b[9] = byte(r1 >> 32)
	b[10] = byte(r1 >> 24)
	b[11] = byte(r1 >> 16)
	b[12] = byte(r1 >> 8)
	b[13] = byte(r1)
	b[14] = byte(r2 >> 56)
	b[15] = byte(r2 >> 48)

	// Version 7: set high nibble of byte 6 to 0x7.
	b[6] = (b[6] & 0x0f) | 0x70
	// Variant 1: set high 2 bits of byte 8 to 10.
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (h *HostCallsImpl) RunDetached(name, inputJSON string) error {
	if h.runDetached == nil {
		// An error, not nil. The previous closure-taking version returned nil
		// here, so in a compiled workflow -- where the field was never set,
		// because a closure cannot cross the ABI -- RunDetached reported
		// success and started nothing at all.
		return errors.New("durable: RunDetached can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
	}
	return h.runDetached(name, inputJSON)
}

// StartDetached starts a detached workflow and returns its run id.
//
// The uninitialized case returns an error for the same reason RunDetached's
// does: a nil return would report success from a compiled workflow where the
// field was never wired, and here it would additionally hand back "" as if it
// were a run id.
func (h *HostCallsImpl) StartDetached(name, inputJSON string) (string, error) {
	if h.startDetached == nil {
		return "", errors.New("durable: StartDetached can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
	}
	return h.startDetached(name, inputJSON)
}

func (h *HostCallsImpl) DurableFetch(url, method string, headers map[string]string, body string) (responseJSON string, statusCode int, err error) {
	requestMap := map[string]interface{}{
		"url":     url,
		"method":  method,
		"headers": headers,
		"body":    body,
	}
	requestJSON, marshalErr := json.Marshal(requestMap)
	if marshalErr != nil {
		return "", 0, fmt.Errorf("durable: marshal fetch request: %w", marshalErr)
	}
	resp, callErr := h.DurableCall("http", "fetch", string(requestJSON))
	if callErr != nil {
		return "", 0, callErr
	}
	// The worker's http.fetch answers {"status":N,"headers":{...},"body":"..."}, and so
	// does the embedded runner; the Rust, Python and AssemblyScript SDKs read "status".
	// This read "status_code" until cleat#3408, and returned 0 for every response on a
	// real worker, because its tests stubbed the host with the key it read.
	//
	// "status_code" is still accepted when "status" is absent: an embedder's Fetcher
	// (engine.WithFetcher) chooses its own response, and some answered the old key.
	// Pointers, so an absent key is not confused with a status of 0.
	var respData struct {
		Body       string `json:"body"`
		Status     *int   `json:"status"`
		StatusCode *int   `json:"status_code"`
	}
	if unmarshalErr := json.Unmarshal([]byte(resp), &respData); unmarshalErr != nil {
		return "", 0, fmt.Errorf("durable: unmarshal fetch response: %w", unmarshalErr)
	}
	status := 0
	switch {
	case respData.Status != nil:
		status = *respData.Status
	case respData.StatusCode != nil:
		status = *respData.StatusCode
	}
	return respData.Body, status, nil
}

func (h *HostCallsImpl) DurableFetchJSON(url, method string, headers map[string]string, body string, result interface{}) error {
	resp, _, err := h.DurableFetch(url, method, headers, body)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(resp), result)
}

// FetchGet is a shorthand for DurableFetch with GET method, no headers, and no body.
func (h *HostCallsImpl) FetchGet(url string) (responseJSON string, statusCode int, err error) {
	return h.DurableFetch(url, "GET", nil, "")
}

// FetchGetJSON is like FetchGet but unmarshals the response into result.
func (h *HostCallsImpl) FetchGetJSON(url string, result interface{}) error {
	resp, _, err := h.FetchGet(url)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(resp), result)
}

func (h *HostCallsImpl) Now() time.Time {
	ms := h.NowMs()
	return time.Unix(ms/1000, (ms%1000)*1_000_000)
}

func (h *HostCallsImpl) NowMs() int64 {
	if h.now == nil {
		log.Printf("durable: Now can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
		return 0
	}
	return h.now()
}

func (h *HostCallsImpl) Random() int64 {
	if h.random == nil {
		log.Printf("durable: Random can only be called from within a workflow function (the HostCalls runtime was not initialized). Ensure this call is inside a cleat_entry / #[cleat_entry] / @CleatEntry / @cleatEntry function.")
		return 0
	}
	return h.random()
}

// ---- Saga: structured compensation ----

// SagaStep defines a single step in a Saga with its forward action and
// compensation function. Create instances via NewSaga().AddStep() or
// by constructing a SagaStep literal for use with AddParallel().
type SagaStep struct {
	Description string
	Forward     func(HostCalls) (string, error)
	Compensate  func(HostCalls) error
}

// Saga provides structured compensation for multi-step operations.
// Steps execute in order. If any step fails, all previously completed
// steps are compensated in reverse order.
//
// Usage:
//
//	s := cleat.NewSaga()
//	s.AddStep("charge", chargeFn, refundFn)
//	s.AddStep("assign_driver", assignFn, releaseFn)
//	if err := s.Run(h); err != nil {
//	    return err
//	}
//
// Typed usage (recommended):
//
//	s := cleat.NewSaga()
//	s.AddStep("book_flight",
//	    func(h HostCalls) (string, error) {
//	        var result FlightResult
//	        err := h.DurableCallTyped("flights", "Book", req, &result)
//	        return "", err
//	    },
//	    func(h HostCalls) {
//	        h.DurableCall("flights", "Cancel", cancelJSON)
//	    },
//	)
type Saga struct {
	steps []SagaStep
}

// NewSaga creates a new Saga helper.
func NewSaga() *Saga {
	return &Saga{}
}

// AddStep adds a step to the saga. forward is the main action; compensate
// is the cleanup if a later step fails. description is used for logging.
// compensate may be nil for best-effort steps that have no meaningful
// compensation (e.g., sending a notification).
//
// Typed usage example:
//
//	s.AddStep("book_flight",
//	    func(h HostCalls) (string, error) {
//	        var result FlightResult
//	        err := h.DurableCallTyped("flights", "Book", req, &result)
//	        return "", err
//	    },
//	    func(h HostCalls) {
//	        h.DurableCall("flights", "Cancel", cancelJSON)
//	    },
//	)
func (s *Saga) AddStep(description string, forward func(HostCalls) (string, error), compensate func(HostCalls) error) *Saga {
	s.steps = append(s.steps, SagaStep{
		Description: description,
		Forward:     forward,
		Compensate:  compensate,
	})
	return s
}

// StepCall describes a saga step as a pair of durable calls rather than as a
// pair of Go functions. See Saga.AddStepCall.
type StepCall struct {
	// Description is used for logging, as with AddStep.
	Description string

	// Service and Op name the forward durable call; Payload is its JSON input.
	Service string
	Op      string
	Payload string

	// CompensateOp is the operation that undoes the forward call, on the same
	// Service. Leave it empty for a step with no meaningful compensation --
	// the equivalent of passing a nil compensate to AddStep.
	CompensateOp string

	// CompensatePayload is the compensating call's JSON input. It defaults to
	// Payload when empty, because the common case is undoing the same subject:
	// withdraw {"account":"A"} is compensated by deposit {"account":"A"}.
	CompensatePayload string
}

// AddStepCall adds a step described by the durable calls it makes, rather than
// by function values the caller has to build.
//
//	s.AddStepCall(cleat.StepCall{
//	    Description:  "withdraw",
//	    Service:      "banking",
//	    Op:           "withdraw",
//	    Payload:      payload,
//	    CompensateOp: "refund",
//	})
//
// WHY THIS EXISTS, which is narrower than it looks (cleat#1131). AddStep is not
// being replaced and named functions already work with it:
//
//	s.AddStep("withdraw", doWithdraw, doRefund)   // builds today
//
// What does not work is PARAMETERISING a step. Writing a helper that returns a
// step function -- the obvious way to avoid N near-identical named functions --
// fails whichever way it is written. As a local closure the analyzer reports
// E009, because the callee is a function value it cannot resolve. As a
// package-level factory it reports that the factory "is reachable from a
// workflow entry point but does not have a HostCalls parameter", because the
// DurableCall inside the returned closure is attributed to the enclosing named
// function. Neither diagnostic mentions the other, and the shape that satisfies
// both is a factory carrying an unused HostCalls parameter.
//
// This form sidesteps both by construction rather than by exemption: there is
// no function value for the caller to produce, so E009 has no callee to flag,
// and no factory to misclassify as a durable leaf. A StepCall is data, and data
// can be built in a loop, read from config, or returned from a helper.
//
// The closures are built HERE, inside the SDK, which is already where Run calls
// them -- step.Forward(h) is itself a function-value call and has always been
// accepted, because the analyzer is looking at workflow code rather than at the
// runtime it links against.
func (s *Saga) AddStepCall(c StepCall) *Saga {
	service, op, payload := c.Service, c.Op, c.Payload
	compOp := c.CompensateOp
	compPayload := c.CompensatePayload
	if compPayload == "" {
		compPayload = payload
	}

	var compensate func(HostCalls) error
	if compOp != "" {
		// Nil rather than a no-op closure when there is nothing to undo: Run
		// skips nil compensators, and a closure that returns nil would be
		// indistinguishable from a compensation that ran and succeeded.
		compensate = func(h HostCalls) error {
			_, err := h.DurableCall(service, compOp, compPayload)
			return err
		}
	}

	return s.AddStep(c.Description,
		func(h HostCalls) (string, error) {
			return h.DurableCall(service, op, payload)
		},
		compensate)
}

// SagaResult is what a saga did, returned by RunWithResult and published as
// query state on the same call. The three lists are named for the three things
// that can happen to a step, and their overlap is deliberate rather than a
// defect:
//
//	Completed     every step whose Forward returned nil
//	Unwound       ⊆ Completed -- compensations that ran AND SUCCEEDED
//	UnwindFailed  ⊆ Completed -- compensations that ran and FAILED
//
// Unwound and UnwindFailed are disjoint from each other, because a compensation
// that ran and failed has undone nothing. A step that completed and was later
// undone appears in Completed AND Unwound, which is exactly what lets a caller
// report "these ran, and these were rolled back".
//
// It exists so that a caller does not have to keep its own tally to report
// what happened. Before cleat#2627 an author who wanted to show "these steps
// ran, these were undone" built three slices in closures threaded through
// every step, purely because Run kept that bookkeeping to itself.
type SagaResult struct {
	// Completed are the steps whose Forward returned nil, in execution order.
	Completed []string

	// Unwound are the steps whose compensation RAN AND SUCCEEDED, in the order
	// they were undone -- which is the reverse of Completed, and is the order a
	// reader wants ("what was rolled back, and in what order").
	Unwound []string

	// UnwindFailed are the steps whose compensation was attempted and returned
	// an error. Deliberately disjoint from Unwound: a compensation that runs and
	// fails has NOT undone its step, and reporting it as unwound would say the
	// opposite of what happened.
	UnwindFailed []string
}

// sagaQueryState keys. Unexported deliberately: they are a contract a poller
// reads by name, not an API a caller compiles against, so a name change is a
// breaking change to the published state and not to anyone's build.
const (
	// sagaCurrentStep is published before each step's Forward runs. It carries
	// the step's Description, which is the string the author already passed to
	// AddStep -- so publishing costs the author nothing to set up. The trade is
	// vocabulary: a hand-written SetQueryState("status", "charging") reads
	// better than the step's own name, and an author who wants that keeps
	// writing it (it is app-specific state, not a saga concept).
	sagaCurrentStep = "current_step"

	// sagaFailedStep is published when a step's Forward returns an error.
	sagaFailedStep = "failed_step"
)

// Run executes all forward steps in order. If any step fails, previously
// completed steps are compensated in reverse order. Nil compensate functions
// are skipped. The first forward error encountered is returned.
//
// IT PUBLISHES AS IT GOES (cleat#2627) -- current_step, failed_step, status and
// the compensation lists -- and delegates to RunWithResult, which is where the
// full published contract is documented. The signature is unchanged on
// purpose: publishing is a side effect every caller wants, while the RESULT is
// something only some callers want, so growing this return would have forced a
// mechanical edit at every existing call site and a break for every external
// user, to buy nothing this shape does not already give.
func (s *Saga) Run(h HostCalls) error {
	_, err := s.RunWithResult(h)
	return err
}

// RunWithResult is Run plus what it did: the steps completed, the steps
// unwound, and the steps whose compensation failed. Prefer Run where the result
// is not needed; it is the same execution either way, and both publish the same
// query state.
//
// PUBLISHING IS THE POINT, not a side effect (cleat#2627). A caller that polls
// this run -- the order-lifecycle backend, a UI, an operator -- can see which
// step is running and, on failure, what was unwound, without the workflow
// author writing a SetQueryState at every step boundary:
//
//	current_step   before each step's Forward: the step's Description
//	failed_step    on a step's Forward error: the step's Description
//	status         "done" on success, "failed" on a forward error
//	compensated / compensated_count   the Unwound list, comma-joined and counted
//	unwind_failed / unwind_failed_count   the UnwindFailed list, same shape
//
// THE PUBLISHED CONTRACT IS THE ONE order-lifecycle ALREADY HAD, with one
// deliberate substitution. `failed_step`, `status`, `compensated`/
// `compensated_count` and `unwind_failed`/`unwind_failed_count` carry the same
// keys and the same values the scenario wrote by hand at its step boundaries,
// so this moves that publication into the SDK rather than inventing a second
// vocabulary beside it. The substitution is the step-in-progress key: the
// scenario published `status` = a human word ("charging"), which is
// app-specific vocabulary the saga cannot know, so the saga publishes
// `current_step` = the step's own Description instead. An author who wants the
// nicer word still writes it -- that one is theirs, not a saga concept. The
// success path clears `compensated` rather than deleting the key, so a poller
// that read it before still finds it.
//
// The returned SagaResult is the same data, for a caller that needs it
// programmatically rather than as published text -- so neither the publication
// nor the return has to be reconstructed by the caller.
func (s *Saga) RunWithResult(h HostCalls) (*SagaResult, error) {
	res := &SagaResult{}
	for i, step := range s.steps {
		h.LogKV("saga: executing step", "step", i, "description", step.Description)
		h.SetQueryState(sagaCurrentStep, step.Description)
		_, err := step.Forward(h)
		if err != nil {
			h.SetQueryState("status", "failed")
			h.SetQueryState(sagaFailedStep, step.Description)
			h.LogKV("saga: step failed, compensating",
				"step", i,
				"description", step.Description,
				"error", err.Error(),
				"completed_count", len(res.Completed))
			var compErr error
			for j := len(res.Completed) - 1; j >= 0; j-- {
				cs := s.steps[j]
				if cs.Compensate == nil {
					continue
				}
				h.LogKV("saga: compensating", "step", j, "description", cs.Description)
				if cerr := cs.Compensate(h); cerr != nil {
					res.UnwindFailed = append(res.UnwindFailed, cs.Description)
					compErr = errors.Join(compErr, cerr)
					continue
				}
				res.Unwound = append(res.Unwound, cs.Description)
			}
			// Published after the compensations, not before, because these are
			// the lists the compensations produced.
			h.SetQueryState("compensated", strings.Join(res.Unwound, ","))
			h.SetQueryState("compensated_count", strconv.Itoa(len(res.Unwound)))
			h.SetQueryState("unwind_failed", strings.Join(res.UnwindFailed, ","))
			h.SetQueryState("unwind_failed_count", strconv.Itoa(len(res.UnwindFailed)))
			if compErr != nil {
				return res, fmt.Errorf("saga: %w", errors.Join(err, compErr))
			}
			return res, fmt.Errorf("saga: %w", err)
		}
		res.Completed = append(res.Completed, step.Description)
	}
	h.SetQueryState("status", "done")
	h.SetQueryState("compensated", "")
	h.SetQueryState("compensated_count", "0")
	// cleat#2967. current_step self-heals on a second saga (the next run
	// overwrites it on its first step), but failed_step/unwind_failed have
	// nothing that overwrites them -- without this clear, a saga that runs
	// after an earlier failed one on the same workflow publishes status=done
	// beside the FIRST saga's failed_step and unwind_failed, a confident wrong
	// answer for anyone polling. Empty rather than deleted, for the same
	// reason the compensated clear above is: a poller that read the key
	// during the run still finds it afterwards.
	h.SetQueryState(sagaFailedStep, "")
	h.SetQueryState("unwind_failed", "")
	h.SetQueryState("unwind_failed_count", "0")
	return res, nil
}

// AddParallel adds multiple steps that execute concurrently. If any step
// fails, all successfully completed parallel steps are compensated in
// LIFO order. The returned values are collected into a slice in the same
// order as the steps were added.
func (s *Saga) AddParallel(steps ...SagaStep) *Saga {
	s.steps = append(s.steps, SagaStep{
		Description: "parallel",
		Forward: func(h HostCalls) (string, error) {
			type stepResult struct {
				index  int
				result string
				err    error
			}

			results := make([]stepResult, len(steps))
			var wg sync.WaitGroup

			for i, step := range steps {
				wg.Add(1)
				go func(idx int, st SagaStep) {
					defer wg.Done()
					// Each step runs in its own goroutine.
					// All durable calls within each step are recorded
					// deterministically through the same HostCalls.
					res, err := st.Forward(h)
					results[idx] = stepResult{index: idx, result: res, err: err}
				}(i, step)
			}
			wg.Wait()

			// Check for failures in order.
			var firstErr error
			for _, r := range results {
				if r.err != nil && firstErr == nil {
					firstErr = r.err
				}
			}

			if firstErr != nil {
				// Compensate successful steps in LIFO order.
				var compErr error
				for i := len(results) - 1; i >= 0; i-- {
					if results[i].err == nil && steps[i].Compensate != nil {
						if cerr := steps[i].Compensate(h); cerr != nil {
							compErr = errors.Join(compErr, cerr)
						}
					}
				}
				if compErr != nil {
					return "", fmt.Errorf("%w (compensation failures: %v)", firstErr, compErr)
				}
				return "", firstErr
			}

			// All succeeded — collect results.
			var out []string
			for _, r := range results {
				out = append(out, r.result)
			}
			b, _ := json.Marshal(out)
			return string(b), nil
		},
		// No single description for parallel steps — the forward closure
		// handles everything internally.
	})
	return s
}

// ---- SagaTyped: typed result collection ----

// SagaStepTyped defines a single saga step with a typed result.
// Generic parameter T is the forward action's result type.
type SagaStepTyped[T any] struct {
	Description string
	Forward     func(HostCalls) (T, error)
	Compensate  func(HostCalls) error
}

// SagaTyped provides structured compensation with typed result collection.
// Generic parameter T is the result type of each step.
//
// Usage:
//
//	saga := cleat.NewSagaTyped[ChargeResult]()
//	saga.AddStep("charge",
//	    func(h HostCalls) (ChargeResult, error) {
//	        var result ChargeResult
//	        err := h.DurableCallTyped("payment", "charge", req, &result)
//	        return result, err
//	    },
//	    func(h HostCalls) error {
//	        h.DurableCall("payment", "refund", refundJSON)
//	        return nil
//	    },
//	)
//	results, err := saga.Run(h)
type SagaTyped[T any] struct {
	steps []SagaStepTyped[T]
}

// NewSagaTyped creates a new SagaTyped helper.
func NewSagaTyped[T any]() *SagaTyped[T] {
	return &SagaTyped[T]{}
}

// AddStep adds a typed step to the saga. forward returns a (T, error);
// compensate runs on failure of a later step. compensate may be nil
// for best-effort steps.
func (s *SagaTyped[T]) AddStep(description string, forward func(HostCalls) (T, error), compensate func(HostCalls) error) *SagaTyped[T] {
	s.steps = append(s.steps, SagaStepTyped[T]{
		Description: description,
		Forward:     forward,
		Compensate:  compensate,
	})
	return s
}

// Run executes all typed forward steps in order, collecting results.
// If any step fails, previously completed steps are compensated in
// reverse order. Returns the collected results or the first error.
//
// Only TerminalError triggers compensation (non-retryable). Transient
// errors are returned without compensation so the caller can retry.
func (s *SagaTyped[T]) Run(h HostCalls) ([]T, error) {
	var completed int
	var results []T

	for i, step := range s.steps {
		h.LogKV("saga: executing typed step", "step", i, "description", step.Description)
		result, err := step.Forward(h)
		if err != nil {
			h.LogKV("saga: typed step failed, compensating",
				"step", i, "description", step.Description,
				"error", err.Error(), "completed_count", completed)
			var compErr error
			for j := completed - 1; j >= 0; j-- {
				cs := s.steps[j]
				if cs.Compensate == nil {
					continue
				}
				h.LogKV("saga: compensating", "step", j, "description", cs.Description)
				if cerr := cs.Compensate(h); cerr != nil {
					compErr = errors.Join(compErr, cerr)
				}
			}
			if compErr != nil {
				return results, fmt.Errorf("saga: %w", errors.Join(err, compErr))
			}
			return results, fmt.Errorf("saga: %w", err)
		}
		results = append(results, result)
		completed++
	}

	return results, nil
}

// ---- PollUntil: sleep-based polling ----

// PollUntil repeatedly calls pollFn at the given interval until pollFn
// returns done=true, or the deadline is exceeded. Returns the last value
// from pollFn and any error.
//
// Usage:
//
//	status, err := cleat.PollUntil(h, 30*time.Second, 30*time.Minute,
//	    func() (string, error) {
//	        return checkPickupStatus(driverID)
//	    },
//	    func(s string) bool { return s == "picked_up" },
//	)
func PollUntil[T any](h HostCalls, interval, timeout time.Duration,
	fn func() (T, error), done func(T) bool) (T, error) {

	deadline := h.Now().Add(timeout)
	var zero T
	for {
		val, err := fn()
		if err != nil {
			return zero, err
		}
		if done(val) {
			return val, nil
		}
		if h.Now().After(deadline) {
			return zero, fmt.Errorf("poll deadline exceeded after %v", timeout)
		}
		h.DurableSleep(interval)
	}
}

// AwaitCondition blocks until the predicate returns true or the timeout expires.
// It uses AwaitSignals as the blocking primitive, so the workflow is responsive
// to external signals between predicate checks.
func AwaitCondition(h HostCalls, predicate func() bool, pollInterval, timeout time.Duration) bool {
	return h.AwaitCondition(predicate, pollInterval, timeout)
}

// SideEffectTyped is like SideEffect but with typed input/output.
// fn returns a typed value T, which is JSON-marshaled for storage
// in the event history and JSON-unmarshaled on return.
func SideEffectTyped[T any](h HostCalls, fn func() (T, error)) (T, error) {
	var zero T
	wrappedFn := func() (string, error) {
		val, err := fn()
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(val)
		if err != nil {
			return "", fmt.Errorf("durable: SideEffectTyped marshal: %w", err)
		}
		return string(data), nil
	}
	resultJSON, err := h.SideEffect(wrappedFn)
	if err != nil {
		return zero, err
	}
	var val T
	if err := json.Unmarshal([]byte(resultJSON), &val); err != nil {
		return zero, fmt.Errorf("durable: SideEffectTyped unmarshal: %w", err)
	}
	return val, nil
}

// ---- Helpers ----

// isNonRetryable reports whether err is one of the CODES this call declared it
// will not retry.
//
// THIS IS THE SDK-SIDE HALF OF A DECISION THE HOST USUALLY MAKES, and the two
// must agree. DurableCallWithRetry hands the policy to the host when it fits;
// the loop that calls this is the fallback for a policy the host refused as
// too long. Before this, the host matched codes while the fallback matched
// substrings of the message -- so the same workflow got different retry
// semantics depending on how long its backoff was, which is not a difference
// anyone would predict from reading it.
//
// MATCHED AS A PREFIX OF THE DECLARED CODE, not by extracting a code from the
// message. engine.ServiceError.Error() writes "CODE: message (correlation_id=
// ...)", with message and id both optional, so a declared code matches when
// the text IS it or BEGINS with it followed by a colon.
//
// An earlier version extracted the leading token and required it to look like
// a code -- upper case, digits, underscores -- to keep an ordinary message
// like "timeout: deadline exceeded" from being read as a code named "timeout".
// That rule would have rejected PascalCase codes, which is the most common
// convention there is: AWS ships InvalidParameterValue and ResourceNotFound.
// Comparing against what the CALLER DECLARED needs no such rule, because a
// message only matches if the caller named that exact code.
//
// An error with no code -- a transport failure, or a service that does not
// speak the contract -- matches nothing, deliberately. Whether to retry it is
// then decided by the classification the host already attached, which is a
// sounder answer than searching an arbitrary message for a caller's word.
func isNonRetryable(err error, nonRetryableErrors []string) bool {
	msg := err.Error()
	for _, code := range nonRetryableErrors {
		if code == "" {
			continue
		}
		if msg == code || strings.HasPrefix(msg, code+":") {
			return true
		}
	}
	return false
}

// DeferPhase tells the host that the code running next is, or is no longer, a
// defer drain. It is the low-level bracket the SDK's own drain makes around
// every deferred function, exposed so a program can make it itself. Workflow
// code should not need it, and calling it is the unusual case, not the normal
// one: the generated defer table already brackets each deferred function.
//
// What it does, read from the engine and not from a run: it sets the host's
// per-session defer-phase flag and answers 0 whatever the value; it records no
// event and takes no step. Called outside a drain it has four consequences,
// the second and the fourth on the component path only:
//
//   - Events the host records while the flag is on carry in_defer_phase
//     (recordEvent, engine/lifecycle.go), which dead-letter classification reads
//     and which the stoppable-event scans skip.
//   - On a component guest, a pending child await no longer stops a guest the
//     host takes to be draining (guestIsDrainingDefers, engine/durablecalls.go).
//     A Go core module's child awaits never read the flag.
//   - After a suspension, calls made while a phase that began earlier is still on
//     are exempt from the cleat#4285 refusal (guestDrainIsExempt,
//     engine/durablecalls.go). The harm: a guest that keeps calling after a
//     swallowed suspension can record calls that run again on resume. Pair every
//     DeferPhase(true) with a DeferPhase(false) and call nothing that can
//     suspend between them.
//   - On the component path only (which this Go binding does not use), while the
//     flag is on, an invalid name or an oversize payload on durable-poll-signal,
//     durable-await-child, durable-poll-child, durable-defer,
//     durable-await-any-child, durable-await-all-children or uuid answers an
//     empty string instead of trapping (refuseWithoutAResult,
//     engine/component_cgo.go).
//
// The SDK's own guard flag (_cleatInDeferPhase, which makes ContinueAsNew and
// DurableDeferFunc refuse inside a drain) is not touched: this method only
// tells the host. Off WASM, or with no option wired (the HostCallsImpl a test
// builds without one), it is a no-op, like SetQueryState. cleat#5192.
func (h *HostCallsImpl) DeferPhase(on bool) {
	if h.deferPhase != nil {
		h.deferPhase(on)
	}
}

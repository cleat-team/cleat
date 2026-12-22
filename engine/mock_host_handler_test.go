//go:build cgo

// mockHostHandler is shared test scaffolding for the wasmtime backend tests.
// It lives in its own file (tagged plain "cgo", not wasmtime_component_cgo)
// because it is used both by backend_wasmtime_test.go, which builds under
// plain cgo, and by component_cgo_test.go, which only builds under the
// opt-in wasmtime_component_cgo tag (see component_cgo.go).

package engine

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// mockCall is one host-handler invocation as the handler actually saw it:
// the method name, and the string arguments the wasmtime wrapper decoded out
// of guest memory and passed in.
type mockCall struct {
	method string
	args   []string
}

// mockHostHandler is a minimal HostHandler implementation for testing.
// Each method records the call and returns the configured ret value.
//
// The recording exists because returning `ret` is not, on its own, an
// observable a test can assert anything useful about. Every method returns the
// same canned value whatever happens, so a test that checks only the return
// value passes identically against a correct wrapper, a wrapper that decodes
// its arguments wrongly, and a wrapper that never reaches the handler at all.
// That is IMPROVEMENT-PLAN §2.16, and the same blind spot produced real
// defects in §2.14 (a nil dereference on every call), §2.18 (18 wrappers
// writing zero bytes back to the guest) and §2.22.
//
// What the wrapper is *for* is transporting arguments across the guest/host
// boundary. Recording them makes that property assertable; see
// closureSetup.expectCall.
type mockHostHandler struct {
	ret int64

	// fill is how many bytes a method that takes a response pointer writes there before returning ret. The component dispatchers size their
	// buffer to what the host call wrote (cleat#4132), so a mock whose packed word CLAIMS n response bytes has to write them, as the real
	// handlers do; before, the dispatcher's zero-filled 64 KiB buffer made a claim of n bytes look like n zero bytes.
	fill int

	// waitEventText is what WaitForEvent/WaitForEventResumable write back, when
	// set. It exists because the code-9 payload ("D,K") has to be an exact
	// string for the interrupted-outcome test to read, and fill repeats one
	// byte: a fill-based mock cannot express it.
	waitEventText string

	// Guarded because wasmtime may invoke a handler from any goroutine, and
	// the tests run under -race.
	mu    sync.Mutex
	calls []mockCall
}

func (h *mockHostHandler) record(method string, args ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, mockCall{method: method, args: args})
}

// recorded returns a copy of the calls seen so far.
func (h *mockHostHandler) recorded() []mockCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]mockCall(nil), h.calls...)
}

// reset drops the recorded calls, so table-driven subtests can each assert
// against their own invocation rather than the accumulated total.
func (h *mockHostHandler) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = nil
}

func (h *mockHostHandler) DurableCall(ctx context.Context, m api.Module, service, operation, requestJSON string, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("DurableCall", service, operation, requestJSON)
	return h.ret
}
func (h *mockHostHandler) DurableSleep(ctx context.Context, m api.Module, durationMs int64) int64 {
	h.record("DurableSleep")
	return h.ret
}
func (h *mockHostHandler) DurableAwaitSignals(ctx context.Context, m api.Module, signalNames string, timeoutMs int64, sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen uint32) int64 {
	h.fillResponse(ctx, m, payloadPtr, payloadMaxLen)
	h.record("DurableAwaitSignals", signalNames)
	return h.ret
}
func (h *mockHostHandler) WaitForEvent(ctx context.Context, m api.Module, pluginName, functionName, inputJSON, signalNames string, timeoutMs int64, outPtr, outMaxLen uint32) int64 {
	h.fillText(ctx, m, outPtr, outMaxLen)
	h.record("WaitForEvent", pluginName, functionName, inputJSON, signalNames, strconv.FormatInt(timeoutMs, 10))
	return h.ret
}
func (h *mockHostHandler) WaitForEventResumable(ctx context.Context, m api.Module, pluginName, functionName, inputJSON, signalNames string, timeoutMs, deadlineMs, startAttempt int64, outPtr, outMaxLen uint32) int64 {
	h.fillText(ctx, m, outPtr, outMaxLen)
	h.record("WaitForEventResumable", pluginName, functionName, inputJSON, signalNames,
		strconv.FormatInt(timeoutMs, 10), strconv.FormatInt(deadlineMs, 10), strconv.FormatInt(startAttempt, 10))
	return h.ret
}
func (h *mockHostHandler) DurableDefer(ctx context.Context, m api.Module, description string, deferIDPtr, deferIDMaxLen uint32) int64 {
	h.fillResponse(ctx, m, deferIDPtr, deferIDMaxLen)
	h.record("DurableDefer", description)
	return h.ret
}
func (h *mockHostHandler) DurableLog(ctx context.Context, m api.Module, message string) int64 {
	h.record("DurableLog", message)
	return h.ret
}
func (h *mockHostHandler) PollCancellation(ctx context.Context, m api.Module, reasonPtr, reasonMaxLen uint32) int64 {
	h.fillResponse(ctx, m, reasonPtr, reasonMaxLen)
	h.record("PollCancellation")
	return h.ret
}
func (h *mockHostHandler) PollSignal(ctx context.Context, m api.Module, signalName string, payloadPtr, payloadMaxLen uint32) int64 {
	h.fillResponse(ctx, m, payloadPtr, payloadMaxLen)
	h.record("PollSignal", signalName)
	return h.ret
}
func (h *mockHostHandler) ContinueAsNew(ctx context.Context, m api.Module, newInputJSON string) int64 {
	h.record("ContinueAsNew", newInputJSON)
	return h.ret
}
func (h *mockHostHandler) ContinueAsNewWithVersion(ctx context.Context, m api.Module, newInputJSON string, newVersion int) int64 {
	h.record("ContinueAsNewWithVersion", newInputJSON)
	return h.ret
}
func (h *mockHostHandler) ChildWorkflow(ctx context.Context, m api.Module, name, inputJSON string, runIDPtr, runIDMaxLen uint32) int64 {
	h.fillResponse(ctx, m, runIDPtr, runIDMaxLen)
	h.record("ChildWorkflow", name, inputJSON)
	return h.ret
}
func (h *mockHostHandler) ChildWorkflowWithOptions(ctx context.Context, m api.Module, name, inputJSON string, version int64, priority int64, parentClosePolicy string, runIDPtr, runIDMaxLen uint32) int64 {
	h.fillResponse(ctx, m, runIDPtr, runIDMaxLen)
	h.record("ChildWorkflowWithOptions", name, inputJSON, parentClosePolicy)
	return h.ret
}
func (h *mockHostHandler) AwaitChild(ctx context.Context, m api.Module, runID string, resultPtr, resultMaxLen uint32) int64 {
	h.fillResponse(ctx, m, resultPtr, resultMaxLen)
	h.record("AwaitChild", runID)
	return h.ret
}
func (h *mockHostHandler) AwaitAllChildren(ctx context.Context, m api.Module, runIDsJSON string, resultsPtr, resultsMaxLen uint32) int64 {
	h.fillResponse(ctx, m, resultsPtr, resultsMaxLen)
	h.record("AwaitAllChildren", runIDsJSON)
	return h.ret
}
func (h *mockHostHandler) PollChild(ctx context.Context, m api.Module, runID string, resultPtr, resultMaxLen uint32) int64 {
	h.fillResponse(ctx, m, resultPtr, resultMaxLen)
	h.record("PollChild", runID)
	return h.ret
}
func (h *mockHostHandler) AwaitAnyChild(ctx context.Context, m api.Module, runIDsJSON string, resultPtr, resultMaxLen uint32) int64 {
	h.fillResponse(ctx, m, resultPtr, resultMaxLen)
	h.record("AwaitAnyChild", runIDsJSON)
	return h.ret
}
func (h *mockHostHandler) DurableCallWithRetry(ctx context.Context, m api.Module, service, operation, requestJSON string, maxAttempts, initialIntervalMs, backoffCoefficient100x, maxIntervalMs int64, nonRetryableErrorsJSON string, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("DurableCallWithRetry", service, operation, requestJSON, nonRetryableErrorsJSON)
	return h.ret
}
func (h *mockHostHandler) DurableCallWithHeartbeat(ctx context.Context, m api.Module, service, operation, requestJSON string, heartbeatIntervalMs int64, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("DurableCallWithHeartbeat", service, operation, requestJSON)
	return h.ret
}
func (h *mockHostHandler) Version(ctx context.Context) int64 {
	h.record("Version")
	return h.ret
}
func (h *mockHostHandler) MinVersion(ctx context.Context) int64 {
	h.record("MinVersion")
	return h.ret
}
func (h *mockHostHandler) SetQueryState(ctx context.Context, m api.Module, key, value string) int64 {
	h.record("SetQueryState", key, value)
	return h.ret
}
func (h *mockHostHandler) Now(ctx context.Context) int64 {
	h.record("Now")
	return h.ret
}
func (h *mockHostHandler) Random(ctx context.Context) int64 {
	h.record("Random")
	return h.ret
}

// ServeWasiSleep records the call and returns 0 so a test using this mock never
// blocks. The zero is a choice, not a convenient stub value: a mock that really
// slept would make every test using it as slow as whatever a guest asks for.
// The call is recorded so a test that IS about sleeping can assert it happened.
func (h *mockHostHandler) ServeWasiSleep(ctx context.Context, durationMs int64) time.Duration {
	h.record("ServeWasiSleep", strconv.FormatInt(durationMs, 10))
	return 0
}
func (h *mockHostHandler) CreatePromise(ctx context.Context, m api.Module, name string, promiseIDPtr, promiseIDMaxLen uint32) int64 {
	h.fillResponse(ctx, m, promiseIDPtr, promiseIDMaxLen)
	h.record("CreatePromise", name)
	return h.ret
}
func (h *mockHostHandler) AwaitPromise(ctx context.Context, m api.Module, promiseID string, timeoutMs int64, resultPtr, resultMaxLen uint32) int64 {
	h.fillResponse(ctx, m, resultPtr, resultMaxLen)
	h.record("AwaitPromise", promiseID)
	return h.ret
}
func (h *mockHostHandler) PluginCall(ctx context.Context, m api.Module, pluginName, functionName, inputJSON string, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("PluginCall", pluginName, functionName, inputJSON)
	return h.ret
}
func (h *mockHostHandler) PluginCallStreaming(ctx context.Context, m api.Module, pluginName, functionName, inputJSON string, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("PluginCallStreaming", pluginName, functionName, inputJSON)
	return h.ret
}
func (h *mockHostHandler) RegisterUpdateHandler(ctx context.Context, m api.Module, name string) int64 {
	h.record("RegisterUpdateHandler", name)
	return h.ret
}

func (h *mockHostHandler) DurablePollUpdate(ctx context.Context, m api.Module, outPtr, outMaxLen uint32) int64 {
	h.fillResponse(ctx, m, outPtr, outMaxLen)
	return h.ret
}

func (h *mockHostHandler) DurableCompleteUpdate(ctx context.Context, m api.Module, requestID, result, errMsg string) int64 {
	h.record("DurableCompleteUpdate", requestID, result, errMsg)
	return 0
}
func (h *mockHostHandler) SendSignalAndWait(ctx context.Context, m api.Module, targetRunID, signalName, payload string, timeoutMs int64, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("SendSignalAndWait", targetRunID, signalName, payload)
	return h.ret
}
func (h *mockHostHandler) ReplyToSignal(ctx context.Context, m api.Module, correlationID, response string) int64 {
	h.record("ReplyToSignal", correlationID, response)
	return h.ret
}
func (h *mockHostHandler) SignalWorkflow(ctx context.Context, m api.Module, targetRunID, signalName, payload string) int64 {
	h.record("SignalWorkflow", targetRunID, signalName, payload)
	return h.ret
}
func (h *mockHostHandler) SetScope(ctx context.Context, m api.Module, objectType, instanceKey string, prevScopePtr, prevScopeMaxLen uint32) int64 {
	h.fillResponse(ctx, m, prevScopePtr, prevScopeMaxLen)
	h.record("SetScope", objectType, instanceKey)
	return h.ret
}
func (h *mockHostHandler) GetScope(ctx context.Context, m api.Module, objTypePtr, objTypeMaxLen, instKeyPtr, instKeyMaxLen uint32) int64 {
	h.fillResponse(ctx, m, instKeyPtr, instKeyMaxLen)
	h.record("GetScope")
	return h.ret
}
func (h *mockHostHandler) UUID(ctx context.Context, m api.Module, seed string, uuidPtr, uuidMaxLen uint32) int64 {
	h.fillResponse(ctx, m, uuidPtr, uuidMaxLen)
	h.record("UUID", seed)
	return h.ret
}
func (h *mockHostHandler) AcquireLock(ctx context.Context, m api.Module, key string, ttlMs int64) int64 {
	h.record("AcquireLock", key)
	return h.ret
}
func (h *mockHostHandler) ReleaseLock(ctx context.Context, m api.Module, key string) int64 {
	h.record("ReleaseLock", key)
	return h.ret
}
func (h *mockHostHandler) SideEffect(ctx context.Context, m api.Module, computedResult string, respPtr, respMaxLen uint32) int64 {
	h.fillResponse(ctx, m, respPtr, respMaxLen)
	h.record("SideEffect", computedResult)
	return h.ret
}
func (h *mockHostHandler) SideEffectRecorded(ctx context.Context, m api.Module, respPtr, respMaxLen uint32) int64 {
	h.fillResponse(ctx, m, respPtr, respMaxLen)
	h.record("SideEffectRecorded")
	return h.ret
}
func (h *mockHostHandler) WorkflowID(ctx context.Context, m api.Module, idPtr, idMaxLen uint32) int64 {
	h.fillResponse(ctx, m, idPtr, idMaxLen)
	h.record("WorkflowID")
	return h.ret
}
func (h *mockHostHandler) RunID(ctx context.Context, m api.Module, idPtr, idMaxLen uint32) int64 {
	h.fillResponse(ctx, m, idPtr, idMaxLen)
	h.record("RunID")
	return h.ret
}
func (h *mockHostHandler) ResolvePromise(ctx context.Context, m api.Module, promiseID, value string) int64 {
	h.record("ResolvePromise", promiseID, value)
	return h.ret
}
func (h *mockHostHandler) RejectPromise(ctx context.Context, m api.Module, promiseID, errMsg string) int64 {
	h.record("RejectPromise", promiseID, errMsg)
	return h.ret
}
func (h *mockHostHandler) DurableSend(ctx context.Context, m api.Module, service, operation, requestJSON string) int64 {
	h.record("DurableSend", service, operation, requestJSON)
	return h.ret
}
func (h *mockHostHandler) DurableScheduleInvoke(ctx context.Context, m api.Module, service, operation, requestJSON string, delayMs int64) int64 {
	h.record("DurableScheduleInvoke", service, operation, requestJSON)
	return h.ret
}
func (h *mockHostHandler) RegisterQueryHandler(ctx context.Context, m api.Module, name string) int64 {
	h.record("RegisterQueryHandler", name)
	return h.ret
}
func (h *mockHostHandler) SetState(ctx context.Context, m api.Module, key, value string) int64 {
	h.record("SetState", key, value)
	return h.ret
}
func (h *mockHostHandler) GetState(ctx context.Context, m api.Module, key string, valuePtr, valueMaxLen uint32) int64 {
	h.fillResponse(ctx, m, valuePtr, valueMaxLen)
	h.record("GetState", key)
	return h.ret
}
func (h *mockHostHandler) DeleteState(ctx context.Context, m api.Module, key string) int64 {
	h.record("DeleteState", key)
	return h.ret
}
func (h *mockHostHandler) IncrState(ctx context.Context, m api.Module, key string, delta int64) int64 {
	h.record("IncrState", key)
	return h.ret
}
func (h *mockHostHandler) HasState(ctx context.Context, m api.Module, key string) int64 {
	h.record("HasState", key)
	return h.ret
}
func (h *mockHostHandler) ListState(ctx context.Context, m api.Module, prefix string, keysPtr, keysMaxLen uint32) int64 {
	h.fillResponse(ctx, m, keysPtr, keysMaxLen)
	h.record("ListState", prefix)
	return h.ret
}
func (h *mockHostHandler) RunDetached(ctx context.Context, m api.Module, name, inputJSON string) int64 {
	h.record("RunDetached", name, inputJSON)
	return h.ret
}
func (h *mockHostHandler) StartDetached(ctx context.Context, m api.Module, name, inputJSON string, runIDPtr, runIDMaxLen uint32) int64 {
	h.fillResponse(ctx, m, runIDPtr, runIDMaxLen)
	h.record("StartDetached", name, inputJSON)
	return h.ret
}
func (h *mockHostHandler) Fetch(ctx context.Context, m api.Module, method, url, headersJSON, body string, responsePtr, responseMaxLen uint32) int64 {
	h.fillResponse(ctx, m, responsePtr, responseMaxLen)
	h.record("Fetch", method, url, headersJSON, body)
	return h.ret
}
func (h *mockHostHandler) ScheduleCron(ctx context.Context, m api.Module, workflowName, cronExpr, timezone, inputJSON string, idPtr, idMaxLen uint32) int64 {
	h.fillResponse(ctx, m, idPtr, idMaxLen)
	h.record("ScheduleCron", workflowName, cronExpr, timezone, inputJSON)
	return h.ret
}
func (h *mockHostHandler) DeleteCron(ctx context.Context, m api.Module, scheduleID string) int64 {
	h.record("DeleteCron", scheduleID)
	return h.ret
}
func (h *mockHostHandler) ListCrons(ctx context.Context, m api.Module, outPtr, outMaxLen uint32) int64 {
	h.fillResponse(ctx, m, outPtr, outMaxLen)
	h.record("ListCrons")
	return h.ret
}
func (h *mockHostHandler) JsonParse(ctx context.Context, m api.Module, input string, outPtr, outMaxLen uint32) int64 {
	h.fillResponse(ctx, m, outPtr, outMaxLen)
	h.record("JsonParse", input)
	return h.ret
}
func (h *mockHostHandler) JsonStringify(ctx context.Context, m api.Module, input string, outPtr, outMaxLen uint32) int64 {
	h.fillResponse(ctx, m, outPtr, outMaxLen)
	h.record("JsonStringify", input)
	return h.ret
}

// SetDeferPhase satisfies HostHandler. The flag it would set is only read when
// events are recorded, which these mocks do not do.
func (h *mockHostHandler) SetDeferPhase(_ context.Context, _ bool) int64 { return 0 }

// fillResponse writes h.fill bytes at ptr, the way a real handler writes its response.
func (h *mockHostHandler) fillResponse(ctx context.Context, m api.Module, ptr, maxLen uint32) {
	if h.fill > 0 {
		_, _ = new(execSession).writeResult(ctx, m, ptr, strings.Repeat("x", h.fill), maxLen)
	}
}

// fillText writes h.waitEventText when it is set, and otherwise behaves as
// fillResponse. writeResult grows the dispatcher's responseBuf to ptr+len(data)
// (engine/flush.go), which is how a component call with m == nil and ptr == 0
// writes back.
func (h *mockHostHandler) fillText(ctx context.Context, m api.Module, ptr, maxLen uint32) {
	if h.waitEventText != "" {
		_, _ = new(execSession).writeResult(ctx, m, ptr, h.waitEventText, maxLen)
		return
	}
	h.fillResponse(ctx, m, ptr, maxLen)
}

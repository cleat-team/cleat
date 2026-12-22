//go:build cgo

// Tests for the native wasmtime Component Model C API path; see the comment at
// the top of component_cgo.go. These used to build only under the opt-in
// wasmtime_component_cgo tag, which meant they ran nowhere: no CI job set it.

package engine

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/tetratelabs/wazero/api"
)

func TestExtractStringFromPacked(t *testing.T) {
	buf := []byte("hello world!! more data here")
	tests := []struct {
		name   string
		packed int64
		buf    []byte
		want   string
	}{
		{"valid length within buffer", int64(5) << 40, buf, "hello"},
		{"zero length", 0, buf, ""},
		{"length exceeds buffer - clamped", int64(100) << 40, buf, string(buf)},
		{"empty buffer", int64(5) << 40, []byte{}, ""},
		{"negative packed value", -1, buf, string(buf)},
		{"full buffer", int64(len(buf)) << 40, buf, string(buf)},
		{"nil buffer", int64(5) << 40, nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractStringFromPacked(tt.packed, tt.buf)
			if got != tt.want {
				t.Errorf("extractStringFromPacked(%d, %q) = %q, want %q", tt.packed, tt.buf, got, tt.want)
			}
		})
	}
}

func TestRegisterCBLookupCB(t *testing.T) {
	cbRegistry.Lock()
	cbRegistry.entries = make(map[uintptr]cbEntry)
	cbRegistry.next = 0
	cbRegistry.Unlock()
	b1 := &wasmtimeBackend{}
	b2 := &wasmtimeBackend{}

	t.Run("sequential IDs", func(t *testing.T) {
		id1 := registerCB(b1, cbTypeDurableSleep)
		id2 := registerCB(b2, cbTypeNow)
		if id1 != 1 || id2 != 2 {
			t.Errorf("registerCB ids = %d, %d; want 1, 2", id1, id2)
		}
	})
	t.Run("lookup returns correct entry", func(t *testing.T) {
		id := registerCB(b1, cbTypeDurableLog)
		entry := lookupCB(id)
		if entry.backend != b1 || entry.typ != cbTypeDurableLog {
			t.Errorf("lookupCB = {%v, %v}, want {%v, %v}", entry.backend, entry.typ, b1, cbTypeDurableLog)
		}
	})
	t.Run("lookup unregistered returns zero", func(t *testing.T) {
		entry := lookupCB(99999)
		if entry.backend != nil || entry.typ != cbTypeDefault {
			t.Errorf("unregistered lookup = {%v, %v}, want nil, cbTypeDefault", entry.backend, entry.typ)
		}
	})
}

func TestRegisterCBConcurrent(t *testing.T) {
	cbRegistry.Lock()
	cbRegistry.entries = make(map[uintptr]cbEntry)
	cbRegistry.next = 0
	cbRegistry.Unlock()
	b := &wasmtimeBackend{}
	var wg sync.WaitGroup
	n := 100
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); registerCB(b, cbTypeDurableSleep) }()
	}
	wg.Wait()
	cbRegistry.Lock()
	count := len(cbRegistry.entries)
	cbRegistry.Unlock()
	if count != n {
		t.Errorf("after %d concurrent registrations, got %d entries", n, count)
	}
}

func TestCbTypeConstants(t *testing.T) {
	if cbTypeDefault != 0 {
		t.Errorf("cbTypeDefault = %d, want 0", cbTypeDefault)
	}
	seen := make(map[cbType]bool)
	allTypes := []cbType{
		cbTypeDurableCallString, cbTypeDurableCallRetry, cbTypeDurableCallHeartbeat,
		cbTypeDurableSleep, cbTypeNow, cbTypeRandom, cbTypeDurableLog,
		cbTypeVersion, cbTypeMinVersion, cbTypeDurableDefer, cbTypeContinueAsNew, cbTypePollCancellation,
		cbTypeAwaitSignals, cbTypePollSignal, cbTypeSignalWorkflow,
		cbTypeChildWorkflow, cbTypeAwaitChild, cbTypeAwaitAllChildren,
		cbTypePollChild, cbTypeAwaitAnyChild, cbTypeRunDetached, cbTypeDeferPhase,
		cbTypeChildWorkflowWithOptions,
		cbTypeCreatePromise, cbTypeAwaitPromise, cbTypeResolvePromise, cbTypeRejectPromise,
		cbTypeWaitForEvent, cbTypeWaitForEventResumable,
		cbTypeSetQueryState, cbTypeRegisterUpdateHandler, cbTypeRegisterQueryHandler,
		cbTypeDurableSend, cbTypeScheduleInvoke, cbTypeWorkflowID, cbTypeRunID,
		cbTypePluginCall, cbTypePluginCallStreaming, cbTypeAcquireLock, cbTypeReleaseLock,
		cbTypeSetScope, cbTypeGetScope, cbTypeUUID,
		cbTypeContinueAsNewVersioned, cbTypeSideEffect, cbTypeFetch,
	}
	for _, typ := range allTypes {
		if seen[typ] {
			t.Errorf("duplicate cbType value: %d", typ)
		}
		seen[typ] = true
	}
}

func TestWitTypeMapNoDefaults(t *testing.T) {
	for module, funcs := range witTypeMap {
		for fn, typ := range funcs {
			if typ == cbTypeDefault {
				t.Errorf("witTypeMap[%s][%s] = cbTypeDefault (deprecated)", module, fn)
			}
		}
	}
}

func packStrLen(n int64) int64 { return n << 40 }

// packSimpleStrLen is packStrLen for the OTHER layout. packSimpleResult puts
// the written length at bits 32-63, packDurableCallResult at bits 40-63, and
// the dispatchers are split between them -- child-workflow and fetch decode
// the simple one. The tests below used to assert only "the result is non-nil",
// which both layouts satisfy from either packer, so the mismatch was invisible.
func packSimpleStrLen(n int64) int64 { return n << 32 }

// wantCallOutcome asserts the shape of a result<string, call-failure>.
//
// The old assertion was `cgotestHasResultString(resultPtr)`. It could not fail
// for any reason worth catching: a dispatcher that dropped an error and
// returned it as a success passes it, a dispatcher that returned the wrong
// length passes it, and after IMPROVEMENT-PLAN 3.110 a dispatcher that had not
// been converted at all would pass it too -- a bare string IS a non-nil
// string. It is the assertion this whole item is about, in miniature.
func wantCallOutcome(t *testing.T, resultPtr unsafe.Pointer, wantKind string, wantLen int, wantCode uint32) {
	t.Helper()
	kind, payload, code := cgotestReadCallOutcome(resultPtr)
	if kind != wantKind {
		t.Fatalf("result is %q, want %q.\n\n"+
			"An empty kind means the dispatcher wrote something that is not a "+
			"result<string, call-failure> at all -- most likely still "+
			"setResultString. The guest lifts by the WIT type, so that is a "+
			"value of the wrong shape at the ABI boundary.", kindOrNotAResult(kind), wantKind)
	}
	if len(payload) != wantLen {
		t.Errorf("payload is %d bytes, want %d -- the wrong length decoder for this layout?",
			len(payload), wantLen)
	}
	if code != wantCode {
		t.Errorf("call-error code = %d, want %d", code, wantCode)
	}
}

func kindOrNotAResult(kind string) string {
	if kind == "" {
		return "not a result"
	}
	return kind
}

// =============================================================================
// Comprehensive dispatch guard tests — nil handler
// =============================================================================

func TestDispatchGuardsNilHandler(t *testing.T) {
	b := &wasmtimeBackend{}
	strPtr, _, freeStr := cgotestMakeStrArgs("a")
	defer freeStr()
	u64Ptr, _, freeU64 := cgotestMakeU64Args(1)
	defer freeU64()
	resultPtr := cgotestAllocResult()

	tests := []struct {
		name   string
		isStr  bool
		method int
		ptr    unsafe.Pointer
		nargs  int
	}{
		{"DurableCallString", true, 0, strPtr, 3},
		{"DurableCallRetry", true, 1, strPtr, 8},
		{"DurableCallHeartbeat", true, 2, strPtr, 4},
		{"DurableDefer", true, 3, strPtr, 1},
		{"ChildWorkflow", true, 4, strPtr, 2},
		{"CreatePromise", true, 5, strPtr, 1},
		{"PluginCall", true, 6, strPtr, 3},
		{"SetScope", true, 7, strPtr, 2},
		{"PollCancellation", true, 10, nil, 0},
		{"WorkflowID", true, 11, nil, 0},
		{"RunID", true, 12, nil, 0},
		{"UUID", true, 13, strPtr, 1},
		{"SideEffect", true, 14, strPtr, 1},
		{"Fetch", true, 15, strPtr, 4},
		{"AwaitChild", true, 17, strPtr, 1},
		{"AwaitAllChildren", true, 18, strPtr, 1},
		{"PollChild", true, 26, strPtr, 1},
		{"AwaitAnyChild", true, 27, strPtr, 1},
		{"RunDetached", false, 26, strPtr, 2},
		{"DeferPhase", false, 27, nil, 0},
		{"PluginCallStreaming", true, 19, strPtr, 3},
		{"ChildWorkflowWithOptions", true, 20, strPtr, 5},
		{"AwaitPromise", true, 22, strPtr, 2},
		{"PollSignal", true, 23, strPtr, 1},
		{"DurableSleep", false, 0, u64Ptr, 1},
		{"Now", false, 1, nil, 0},
		{"Random", false, 2, nil, 0},
		{"Version", false, 3, nil, 0},
		{"MinVersion", false, 4, nil, 0},
		{"DurableLog", false, 5, strPtr, 1},
		{"ContinueAsNew", false, 6, strPtr, 1},
		{"ResolvePromise", false, 7, strPtr, 2},
		{"RejectPromise", false, 8, strPtr, 2},
		{"SetQueryState", false, 9, strPtr, 2},
		{"DurableSend", false, 10, strPtr, 3},
		{"AcquireLock", false, 15, strPtr, 2},
		{"ReleaseLock", false, 16, strPtr, 1},
		{"SignalWorkflow", false, 17, strPtr, 3},
		{"ScheduleInvoke", false, 19, strPtr, 4},
		{"RegisterUpdateHandler", false, 20, strPtr, 1},
		{"RegisterQueryHandler", false, 21, strPtr, 1},
		{"ContinueAsNewVersioned", false, 22, strPtr, 2},
		{"GetScope", true, 29, nil, 0},
		{"AwaitSignals", true, 28, strPtr, 2},
		{"ComponentDefault", false, 25, nil, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.isStr {
				err = b.cgotestDispatchStr(tt.method, tt.ptr, tt.nargs, resultPtr)
			} else {
				err = b.cgotestDispatchU64(tt.method, tt.ptr, tt.nargs, resultPtr)
			}
			if err != nil {
				t.Errorf("got error, want nil (nil handler should be safe)")
			}
		})
	}
}

// =============================================================================
// Comprehensive guard tests — insufficient args
// =============================================================================

func TestDispatchGuardsInsufficientArgs(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 0}}
	resultPtr := cgotestAllocResult()

	tests := []struct {
		name   string
		isStr  bool
		method int
	}{
		{"DurableCallString(0<3)", true, 0},
		{"DurableCallRetry(0<8)", true, 1},
		{"DurableCallHeartbeat(0<4)", true, 2},
		{"DurableDefer(0<1)", true, 3},
		{"ChildWorkflow(0<2)", true, 4},
		{"CreatePromise(0<1)", true, 5},
		{"PluginCall(0<3)", true, 6},
		{"SetScope(0<2)", true, 7},
		{"AwaitChild(0<1)", true, 17},
		{"AwaitAllChildren(0<1)", true, 18},
		{"PollChild(0<1)", true, 26},
		{"AwaitAnyChild(0<1)", true, 27},
		{"PluginCallStreaming(0<3)", true, 19},
		{"ChildWorkflowWithOptions(0<5)", true, 20},
		{"AwaitPromise(0<2)", true, 22},
		{"PollSignal(0<1)", true, 23},
		{"UUID(0<1)", true, 13},
		{"SideEffect(0<1)", true, 14},
		{"Fetch(0<4)", true, 15},
		{"DurableSleep(0<1)", false, 0},
		{"DurableLog(0<1)", false, 5},
		{"ContinueAsNew(0<1)", false, 6},
		{"ResolvePromise(0<2)", false, 7},
		{"RejectPromise(0<2)", false, 8},
		{"SetQueryState(0<2)", false, 9},
		{"DurableSend(0<3)", false, 10},
		{"AcquireLock(0<2)", false, 15},
		{"ReleaseLock(0<1)", false, 16},
		{"SignalWorkflow(0<3)", false, 17},
		{"ScheduleInvoke(0<4)", false, 19},
		{"RegisterUpdateHandler(0<1)", false, 20},
		{"RegisterQueryHandler(0<1)", false, 21},
		{"ContinueAsNewVersioned(0<2)", false, 22},
		{"AwaitSignals(0<2)", true, 28},
		{"RunDetached(0<2)", false, 26},
		{"DeferPhase(0<1)", false, 27},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			if tt.isStr {
				err = b.cgotestDispatchStr(tt.method, nil, 0, resultPtr)
			} else {
				err = b.cgotestDispatchU64(tt.method, nil, 0, resultPtr)
			}
			if err != nil {
				t.Errorf("got error, want nil (insufficient args should be safe)")
			}
		})
	}
}

// =============================================================================
// U64 dispatch tests
// =============================================================================

func TestDispatchDurableSleep(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 42}}
	argsPtr, _, freeArgs := cgotestMakeU64Args(1000)
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(0, argsPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 42 {
		t.Errorf("result = %d, want 42", got)
	}
}

func TestDispatchNow(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 99}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(1, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 99 {
		t.Errorf("result = %d, want 99", got)
	}
}

func TestDispatchRandom(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 7}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(2, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 7 {
		t.Errorf("result = %d, want 7", got)
	}
}

func TestDispatchVersion(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 3}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(3, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 3 {
		t.Errorf("result = %d, want 3", got)
	}
}

func TestDispatchMinVersion(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 2}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(4, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 2 {
		t.Errorf("result = %d, want 2", got)
	}
}

func TestDispatchDurableLog(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("log msg")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(5, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchContinueAsNew(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("new input")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(6, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchResolvePromise(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("promise-id", "value")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(7, strPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchRejectPromise(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 2}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("promise-id", "error msg")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(8, strPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 2 {
		t.Errorf("result = %d, want 2", got)
	}
}

func TestDispatchSetQueryState(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("key", "value")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(9, strPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchDurableSend(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("svc", "op", "req")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(10, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchAcquireLock(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("lock-key", uint64(5000))
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(15, argsPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchReleaseLock(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("lock-key")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(16, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchSignalWorkflow(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("target", "signal", "payload")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(17, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchScheduleInvoke(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("svc", "op", "req", uint64(5000))
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(19, argsPtr, 4, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchRegisterUpdateHandler(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("handler-name")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(20, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchRegisterQueryHandler(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("handler-name")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(21, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

func TestDispatchContinueAsNewVersioned(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 1}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("new-input", uint32(2))
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(22, argsPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 1 {
		t.Errorf("result = %d, want 1", got)
	}
}

// signalWritingHandler is a mockHostHandler that does what *execSession does on
// a delivered signal: write the name and payload through the output pointers it
// was given, into the buffer the dispatcher made, and return the packed word of
// LENGTHS. The dispatcher used to drop that buffer; the old test used a handler
// that wrote nothing and asserted only that the u64 came back unchanged, so it
// could not tell (cleat#3786).
type signalWritingHandler struct {
	*mockHostHandler
	name, payload string
}

func (h signalWritingHandler) DurableAwaitSignals(ctx context.Context, _ api.Module, _ string, _ int64,
	namePtr, nameMax, payloadPtr, payloadMax uint32) int64 {
	buf := ctx.Value(wasmMemBufKey{}).([]byte)
	n := copy(buf[namePtr:namePtr+nameMax], h.name)
	p := copy(buf[payloadPtr:payloadPtr+payloadMax], h.payload)
	return packAwaitSignalsResult(uint32(n), uint32(p), false, 0)
}

// scopeWritingHandler is the same for get-scope.
type scopeWritingHandler struct {
	*mockHostHandler
	objectType, instanceKey string
}

func (h scopeWritingHandler) GetScope(ctx context.Context, _ api.Module, otPtr, otMax, ikPtr, ikMax uint32) int64 {
	buf := ctx.Value(wasmMemBufKey{}).([]byte)
	ot := copy(buf[otPtr:otPtr+otMax], h.objectType)
	ik := copy(buf[ikPtr:ikPtr+ikMax], h.instanceKey)
	return int64(uint64(ot)<<32 | uint64(ik))
}

// cleat#3786: durable-await-signals returns result<signal-outcome, call-failure>,
// and every word the host can answer with lands in its own case -- with the name
// and payload the handler WROTE, which is the part the old shape discarded.
func TestDispatchAwaitSignalsMapsEachOutcomeToItsOwnCase(t *testing.T) {
	big := strings.Repeat("p", 60000)
	for _, c := range []struct {
		name                  string
		handler               HostHandler
		wantKind              string
		wantName, wantPayload string
		wantMessageContains   string
	}{
		{"received", signalWritingHandler{&mockHostHandler{}, "go", `{"approved":true}`}, "received", "go", `{"approved":true}`, ""},
		{"received with an empty payload", signalWritingHandler{&mockHostHandler{}, "ping", ""}, "received", "ping", "", ""},
		{"received, multibyte", signalWritingHandler{&mockHostHandler{}, "v\u00e9rtigo", "\u65e5\u672c\u8a9e \U0001F680"}, "received", "v\u00e9rtigo", "\u65e5\u672c\u8a9e \U0001F680", ""},
		{"received, large", signalWritingHandler{&mockHostHandler{}, "bulk", big}, "received", "bulk", big, ""},
		{"timed out", &mockHostHandler{ret: packAwaitSignalsResult(0, 0, true, 0)}, "timed-out", "", "", ""},
		// The stop sentinel is bit 31, which lands inside this layout's timed-out
		// field. Reading the fields first takes it for a timeout.
		{"stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", "", "", ""},
		{"host error", &mockHostHandler{ret: packAwaitSignalsResult(0, 0, false, 5)}, "failed", "", "", "larger than the 65535 bytes"},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		argsPtr, _, freeArgs := cgotestMakeMixedArgs("sig1,sig2", uint64(1000))
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(28, argsPtr, 2, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		freeArgs()
		kind, name, payload, _ := cgotestReadSignalOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<signal-outcome, call-failure>)",
				c.name, kind, c.wantKind)
			continue
		}
		if kind == "failed" {
			if !strings.Contains(name, c.wantMessageContains) {
				t.Errorf("%s: message = %q, want it to contain %q", c.name, name, c.wantMessageContains)
			}
			continue
		}
		if name != c.wantName || payload != c.wantPayload {
			t.Errorf("%s: name/payload = %q/%d bytes, want %q/%d bytes", c.name, name, len(payload), c.wantName, len(c.wantPayload))
		}
	}
}

// cleat#3786: get-scope returns a scope record and the scope the handler wrote is
// the scope the guest receives.
func TestDispatchGetScopeReturnsTheScopeTheHandlerWrote(t *testing.T) {
	for _, c := range []struct{ name, objectType, instanceKey string }{
		{"set", "order", "o-1"},
		{"unset", "", ""},
		{"multibyte", "t\u00e9", "\u65e5\u672c\u8a9e"},
	} {
		b := &wasmtimeBackend{handler: scopeWritingHandler{&mockHostHandler{}, c.objectType, c.instanceKey}}
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(29, nil, 0, resultPtr); err != nil {
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		ok, ot, ik := cgotestReadScope(resultPtr)
		if !ok || ot != c.objectType || ik != c.instanceKey {
			t.Errorf("%s: got ok=%v %q/%q, want %q/%q (ok=false means the dispatcher wrote something that is not a scope record)",
				c.name, ok, ot, ik, c.objectType, c.instanceKey)
		}
	}
}

// =============================================================================
// String dispatch tests
// =============================================================================

func TestDispatchDurableCallString(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 5, ret: packStrLen(5)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("svc", "op", "req")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(0, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 5, 0)
}

func TestDispatchDurableCallRetry(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 5, ret: packStrLen(5)}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("svc", "op", "req", uint64(0), uint64(0), uint64(0), uint64(0), "none")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(1, argsPtr, 8, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 5, 0)
}

func TestDispatchDurableCallHeartbeat(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 5, ret: packStrLen(5)}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("svc", "op", "req", uint64(5000))
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(2, argsPtr, 4, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 5, 0)
}

// TestDispatchDurableCallStopIsNotAResponse is the case the eight tests above
// could not express before IMPROVEMENT-PLAN 3.110, because there was nothing to
// express it with.
//
// The host refuses a body call past the frontier of a defer segment by
// returning callSuspendSentinel (engine/durablecalls.go). The old dispatcher
// ran that word through extractStringFromPacked, which read responseLen=0 out
// of it and handed the guest "" -- an ordinary EMPTY SUCCESSFUL RESPONSE. The
// Python SDK had no way to tell that from a service that returned nothing, so
// a stopped workflow carried on and reported itself complete (3.83's defect,
// measured on a real component in 3.110).
//
// Asserting "suspended" rather than "not ok" is deliberate: `err(failed{...})`
// would also be not-ok, and it is the wrong answer -- a stop is not a failure,
// and an SDK that raised its error class for one would report a terminated
// workflow as FAILED and never drain its defer table.
func TestDispatchDurableCallStopIsNotAResponse(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: callSuspendSentinel}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("svc", "op", "req")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(0, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "suspended", 0, 0)
}

// TestDispatchDurableCallFailureIsNotAResponse is the other half, and the one
// that had been broken for longer.
//
// cleat.wit documented a failure as a response string prefixed with
// "__CLEAT_ERROR__:" and the Python SDK checked for that prefix in six places.
// Nothing in the host has ever written it -- so a failed call arrived as an
// ordinary successful response holding the error text, and its callErrorCode,
// which decides retryable from permanent, was discarded on the way.
//
// The code is asserted, not just the kind. Dropping it is exactly what the old
// dispatcher did, and a test that only checked "this is an err" would pass a
// dispatcher that reported every failure as unclassified.
func TestDispatchDurableCallFailureIsNotAResponse(t *testing.T) {
	// responseLen=7 ("timeout" would be in the buffer), callErrorCode=1
	// (CallErrorTimeout), errCode=1.
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 7, ret: packDurableCallResult(7, 1, 1)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("svc", "op", "req")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(0, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "failed", 7, 1)
}

// TestDispatchDurableDefer: durable-defer is result<string, call-failure> since cleat#4079, and DurableDefer answers in the
// packSimpleResult layout (length at bits 32-63), the same as the child-workflow starts.
func TestDispatchDurableDefer(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 10, ret: packSimpleStrLen(10)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("desc")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(3, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 10, 0)
}

// TestDispatchDurableDeferStopIsNotAnId is the reason the signature changed. A bare string has no bits to carry a stop, so
// the host could not say "stop at this registration"; a stop must arrive as err(suspended), never as an id.
func TestDispatchDurableDeferStopIsNotAnId(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: callSuspendSentinel}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("desc")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(3, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "suspended", 0, 0)
}

func TestDispatchChildWorkflow(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 20, ret: packSimpleStrLen(20)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("wf-name", "input")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(4, strPtr, 2, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 20, 0)
}

// TestDispatchCreatePromise: durable-create-promise is result<string, call-failure> since cleat#5170, and CreatePromise
// answers in the packSimpleResult layout (length at bits 32-63), like its await sibling and the child-workflow starts. The
// packer matters: packStrLen here would claim a length the dispatcher does not read, and the old assertion ("the result is a
// non-nil string") passed either way.
func TestDispatchCreatePromise(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 8, ret: packSimpleStrLen(8)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("promise")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(5, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 8, 0)
}

// TestDispatchCreatePromiseMapsEachPackedWordToItsOwnCase is cleat#5170's whole point, and the twin of
// TestDispatchAwaitPromiseMapsEachPackedWordToItsOwnCase.
//
// Before it, extractStringFromSimplePacked read the length field and nothing else: a defer-segment refusal (the sentinel)
// arrived as an EMPTY promise id -- an ordinary successful response the guest could not tell from a create that minted
// nothing -- and a replay divergence (errCode 1 + its message) arrived as the divergence message used AS the id.
//
// The code is asserted on the failure row, not just the kind. For this layout a failure is unclassified (simpleLayout
// returns 0), and an SDK maps code 1 to its TIMEOUT class: reporting the packed errCode would tell a Python guest its bad
// name was a timeout.
func TestDispatchCreatePromiseMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name        string
		handler     HostHandler
		wantKind    string
		wantPayload int
	}{
		{"fresh create", &mockHostHandler{fill: 8, ret: packSimpleResult(0, 8)}, "ok", 8},
		{"a created promise with no id", &mockHostHandler{ret: packSimpleResult(0, 0)}, "ok", 0},
		{"store refusal", &mockHostHandler{fill: 7, ret: packSimpleResult(1, 7)}, "failed", 7},
		// A replay divergence is the same word with a longer message: the guest must see the message as err(failed), never as an id.
		{"replay divergence", &mockHostHandler{fill: 30, ret: packSimpleResult(1, 30)}, "failed", 30},
		{"defer-segment stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", 0},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		strPtr, _, freeArgs := cgotestMakeStrArgs("promise")
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(5, strPtr, 1, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadCallOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<string, call-failure>)",
				c.name, kindOrNotAResult(kind), c.wantKind)
		}
		if len(payload) != c.wantPayload {
			t.Errorf("%s: payload is %d bytes, want %d", c.name, len(payload), c.wantPayload)
		}
		if code != 0 {
			t.Errorf("%s: call-error code = %d, want 0 (this layout carries no classification; a nonzero code reaches Python as a timeout)", c.name, code)
		}
	}
}

// TestDispatchCreatePromiseRefusesAnInvalidNameAsACallFailure: the name refusal used to TRAP (a bare string has no err
// case), which loses a defer segment's remaining cleanup. It is now err(failed) with code 4, so the guest raises a
// permanent error and the drain continues.
func TestDispatchCreatePromiseRefusesAnInvalidNameAsACallFailure(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("bad name!")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(5, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("an invalid name trapped (%v); a result-returning import must reach the guest as err(failed)", err)
	}
	kind, payload, code := cgotestReadCallOutcome(resultPtr)
	if kind != "failed" || code != 4 {
		t.Fatalf("result is %q with code %d, want failed with code 4 (invalid request)", kindOrNotAResult(kind), code)
	}
	if !strings.Contains(payload, "is not a valid name") {
		t.Errorf("payload %q does not carry the name refusal", payload)
	}
}

func TestDispatchPluginCall(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 15, ret: packStrLen(15)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("plugin", "func", "input")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(6, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 15, 0)
}

// TestDispatchSetScopeMapsEachPackedWordToItsOwnCase is cleat#5145's set-scope half, the twin of
// TestDispatchCreatePromiseMapsEachPackedWordToItsOwnCase. set-scope was `-> string`, decoded with
// extractStringFromSimplePacked, which reads the length and nothing else: a defer-segment refusal arrived as "" (also the
// previous scope of a run's FIRST set-scope), a store failure (errCode 1, length 0) as "", and a replay divergence as the
// divergence message used AS the previous scope.
func TestDispatchSetScopeMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name        string
		handler     HostHandler
		wantKind    string
		wantPayload int
	}{
		{"a previous scope", &mockHostHandler{fill: 12, ret: packSimpleResult(0, 12)}, "ok", 12},
		{"no previous scope", &mockHostHandler{ret: packSimpleResult(0, 0)}, "ok", 0},
		// The store-failure word: errCode 1 and no message. It is the case that was indistinguishable from "".
		{"store failure", &mockHostHandler{ret: packSimpleResult(1, 0)}, "failed", 0},
		// A replay divergence is the same errCode with a message: the guest must see it as err(failed), never as a scope.
		{"replay divergence", &mockHostHandler{fill: 30, ret: packSimpleResult(1, 30)}, "failed", 30},
		{"defer-segment stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", 0},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		strPtr, _, freeArgs := cgotestMakeStrArgs("type", "key")
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(7, strPtr, 2, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadCallOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<string, call-failure>)",
				c.name, kindOrNotAResult(kind), c.wantKind)
		}
		if len(payload) != c.wantPayload {
			t.Errorf("%s: payload is %d bytes, want %d", c.name, len(payload), c.wantPayload)
		}
		if code != 0 {
			t.Errorf("%s: call-error code = %d, want 0 (this layout carries no classification)", c.name, code)
		}
	}
}

// TestDispatchSetScopeRefusesAnInvalidNameAsACallFailure: the name refusals used to TRAP (a bare string has no err case),
// which loses a defer segment's remaining cleanup. Each is now err(failed) with code 4, and the handler is not called, so
// no scope is taken and no event recorded. Both arguments are tried, because each has its own refusal site.
func TestDispatchSetScopeRefusesAnInvalidNameAsACallFailure(t *testing.T) {
	for _, c := range []struct {
		name      string
		args      []string
		wantParam string
	}{
		{"object type", []string{"bad type!", "key"}, "objType"},
		{"instance key", []string{"type", "bad key!"}, "instKey"},
	} {
		h := &mockHostHandler{}
		b := &wasmtimeBackend{handler: h}
		strPtr, _, freeArgs := cgotestMakeStrArgs(c.args...)
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(7, strPtr, 2, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: an invalid name trapped (%v); a result-returning import must reach the guest as err(failed)", c.name, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadCallOutcome(resultPtr)
		if kind != "failed" || code != 4 {
			t.Fatalf("%s: result is %q with code %d, want failed with code 4 (invalid request)", c.name, kindOrNotAResult(kind), code)
		}
		if !strings.Contains(payload, "is not a valid name") || !strings.Contains(payload, c.wantParam) {
			t.Errorf("%s: payload %q does not carry the refusal naming %s", c.name, payload, c.wantParam)
		}
		if len(h.calls) != 0 {
			t.Errorf("%s: the handler ran (%v) after a refused name", c.name, h.calls)
		}
	}
}

// TestDispatchPollUpdateMapsEachPackedWordToItsOwnCase is cleat#5145's poll-update half. The delivery word is
// updateFoundFlag | n<<32, whose low BYTE is zero, so it must read as ok(envelope) and not as a failure; "nothing pending" is the
// word 0 and is ok(""). The errCode row is not a word the host produces (pollUpdateStep answers 0, a delivery or the sentinel), so
// it is covered here with a stub handler and nowhere end to end.
func TestDispatchPollUpdateMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name        string
		handler     HostHandler
		wantKind    string
		wantPayload int
	}{
		{"nothing pending", &mockHostHandler{ret: 0}, "ok", 0},
		{"a delivery", &mockHostHandler{fill: 9, ret: int64(uint64(9)<<32 | uint64(updateFoundFlag))}, "ok", 9},
		{"a host refusal", &mockHostHandler{fill: 6, ret: packSimpleResult(1, 6)}, "failed", 6},
		{"defer-segment stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", 0},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(31, nil, 0, resultPtr); err != nil {
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		kind, payload, code := cgotestReadCallOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<string, call-failure>)",
				c.name, kindOrNotAResult(kind), c.wantKind)
		}
		if len(payload) != c.wantPayload {
			t.Errorf("%s: payload is %d bytes, want %d", c.name, len(payload), c.wantPayload)
		}
		if code != 0 {
			t.Errorf("%s: call-error code = %d, want 0 (this layout carries no classification)", c.name, code)
		}
	}
}

func TestDispatchPollCancellation(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 5, ret: packStrLen(5)}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(10, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchWorkflowID(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 20, ret: packStrLen(20)}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(11, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchRunID(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 20, ret: packStrLen(20)}}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(12, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchUUID(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 36, ret: packStrLen(36)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("seed")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(13, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchSideEffect(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 8, ret: packSimpleStrLen(8)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("result")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(14, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// result<string, call-failure> since IMPROVEMENT-PLAN 3.300, not a bare
	// string: side-effect is a stop site, and setResultString had nowhere to put
	// the refusal.
	wantCallOutcome(t, resultPtr, "ok", 8, 0)
}

// cleat#4113: side-effect-recorded returns result<side-effect-lookup, call-failure>. Each status the handler can answer must reach the guest as
// its own case, and a handler answer must never be read as another's: "recorded" and "not recorded" differ only in the low byte.
func TestDispatchSideEffectRecorded(t *testing.T) {
	cases := []struct {
		name     string
		ret      int64
		wantKind string
	}{
		{"a recorded value", packSimpleResult(0, 5), "recorded"},
		{"nothing recorded", packSimpleResult(sideEffectNotRecorded), "not-recorded"},
		{"a divergence", packSimpleResult(1, 5), "failed"},
		{"a stop", callSuspendSentinel, "suspended"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &wasmtimeBackend{handler: &mockHostHandler{ret: tc.ret}}
			resultPtr := cgotestAllocResult()
			if err := b.cgotestDispatchStr(30, nil, 0, resultPtr); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if kind, _, _ := cgotestReadSideEffectLookup(resultPtr); kind != tc.wantKind {
				t.Errorf("kind = %q, want %q", kind, tc.wantKind)
			}
		})
	}
}

func TestDispatchFetch(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 10, ret: packSimpleStrLen(10)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("GET", "http://x", "{}", "")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(15, strPtr, 4, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 10, 0)
}

func TestDispatchAwaitChild(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 8, ret: packStrLen(8)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("run-id")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(17, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchAwaitAllChildren(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 10, ret: packStrLen(10)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs(`["id1","id2"]`)
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(18, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

func TestDispatchPluginCallStreaming(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 15, ret: packStrLen(15)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("plugin", "func", "input")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(19, strPtr, 3, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 15, 0)
}

func TestDispatchChildWorkflowWithOptions(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 20, ret: packSimpleStrLen(20)}}
	argsPtr, _, freeArgs := cgotestMakeMixedArgs("wf-name", "input", uint64(0), uint64(0), "policy")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(20, argsPtr, 5, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	wantCallOutcome(t, resultPtr, "ok", 20, 0)
}

// rejectingHandler is a mockHostHandler that reports its last AwaitPromise as a
// rejection, the way *execSession does through awaitRejectionReporter.
type rejectingHandler struct{ *mockHostHandler }

func (rejectingHandler) lastAwaitPromiseRejected() bool { return true }

// cleat#3425: durable-await-promise returns result<await-outcome, call-failure>,
// and each packed word the host can answer with lands in its own case. Before,
// every one of them was flattened to a string by extractStringFromSimplePacked.
func TestDispatchAwaitPromiseMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name        string
		handler     HostHandler
		wantKind    string
		wantPayload int
	}{
		{"resolved", &mockHostHandler{fill: 5, ret: packAwaitPromiseResult(5, false, 0)}, "resolved", 5},
		{"resolved with an empty value", &mockHostHandler{ret: packAwaitPromiseResult(0, false, 0)}, "resolved", 0},
		{"timeout", &mockHostHandler{ret: packAwaitPromiseResult(0, true, 0)}, "timed-out", 0},
		{"timeout inside a host defer drain", &mockHostHandler{ret: packAwaitSignalsResult(0, 0, true, 0)}, "timed-out", 0},
		{"host error", &mockHostHandler{fill: 7, ret: packAwaitPromiseResult(7, false, 1)}, "failed", 7},
		{"rejection", rejectingHandler{&mockHostHandler{fill: 6, ret: packAwaitPromiseResult(6, false, 1)}}, "rejected", 6},
		// The stop sentinel is bit 31, which lands inside this layout's timed-out
		// byte. Reading the fields first takes it for a timeout.
		{"stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", 0},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		argsPtr, _, freeArgs := cgotestMakeMixedArgs("promise-id", uint64(1000))
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(22, argsPtr, 2, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadAwaitOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<await-outcome, call-failure>)",
				c.name, kind, c.wantKind)
		}
		if len(payload) != c.wantPayload {
			t.Errorf("%s: payload is %d bytes, want %d", c.name, len(payload), c.wantPayload)
		}
		if code != 0 {
			t.Errorf("%s: call-error code = %d, want 0 (the packed errCode here is this call's own, not the call-error taxonomy)", c.name, code)
		}
	}
}

func TestDispatchPollSignal(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{fill: 6, ret: packStrLen(6)}}
	strPtr, _, freeArgs := cgotestMakeStrArgs("signal")
	defer freeArgs()
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchStr(23, strPtr, 1, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !cgotestHasResultString(resultPtr) {
		t.Error("expected non-nil string result")
	}
}

// =============================================================================
// dispatchComponentDefault
// =============================================================================

func TestDispatchComponentDefault(t *testing.T) {
	b := &wasmtimeBackend{}
	resultPtr := cgotestAllocResult()
	if err := b.cgotestDispatchU64(25, nil, 0, resultPtr); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := cgotestReadResultU64(resultPtr); got != 0 {
		t.Errorf("result = %d, want 0", got)
	}
}

// TestCgotestMakeU32Arg was moved here from backend_wasmtime_test.go: it
// exercises cgotestMakeU32Arg from cgo_test_helpers.go, which is only
// defined under the wasmtime_component_cgo build tag.
func TestCgotestMakeU32Arg(t *testing.T) {
	p := cgotestMakeU32Arg(42)
	if p == nil {
		t.Fatal("expected non-nil pointer")
	}
}

// =============================================================================
// goComponentCallback
// =============================================================================

func TestGoComponentCallbackNilHandler(t *testing.T) {
	b := &wasmtimeBackend{}
	id := registerCB(b, cbTypeNow)
	err := cgotestGoComponentCallback(id, nil, 0, nil)
	if err != nil {
		t.Errorf("goComponentCallback with nil handler returned error")
	}
}

// The id is asserted as "callback id N has", not as a bare N: a one-digit id is a substring of the issue number in the message.
// A registered entry with a nil backend cannot be told from a missing one at the guard, so it traps (cleat#4259); it used to succeed silently.
func TestGoComponentCallbackNilBackendTraps(t *testing.T) {
	var sc cbScope
	t.Cleanup(sc.release)
	id := sc.register(nil, cbTypeDurableSleep)
	got := cgotestGoComponentCallbackOutcome(id, nil)
	if got == "" {
		t.Fatalf("goComponentCallback with a nil backend returned success; want a trap naming id %d", id)
	}
	if want := "callback id " + strconv.FormatUint(uint64(id), 10) + " has"; !strings.Contains(got, want) {
		t.Errorf("trap %q does not say %q", got, want)
	}
}

func TestGoComponentCallbackDispatchDefault(t *testing.T) {
	b := &wasmtimeBackend{handler: &mockHostHandler{ret: 0}}
	id := registerCB(b, cbTypeDefault)
	resultPtr := cgotestAllocResult()
	err := cgotestGoComponentCallback(id, nil, 0, resultPtr)
	if err != nil {
		t.Errorf("goComponentCallback with default type returned error")
	}
	if got := cgotestReadResultU64(resultPtr); got != 0 {
		t.Errorf("result = %d, want 0", got)
	}
}

func TestGoComponentCallbackMissingFromRegistryTrapsNamingTheID(t *testing.T) {
	// Released: the post-#4258 path. Never registered: an id past the counter.
	var sc cbScope
	released := sc.register(&wasmtimeBackend{}, cbTypeNow)
	sc.release()
	cbRegistry.Lock()
	never := cbRegistry.next + 1_000_000
	cbRegistry.Unlock()
	for name, id := range map[string]uintptr{"released": released, "never registered": never} {
		got := cgotestGoComponentCallbackOutcome(id, nil)
		if want := "callback id " + strconv.FormatUint(uint64(id), 10) + " has"; !strings.HasPrefix(got, "cleat:") || !strings.Contains(got, want) {
			t.Errorf("%s: trap %q must start with cleat: and contain %q", name, got, want)
		}
	}
}

// TestAMissingCallbackEntryTrapsAndANilHandlerDoesNot pins both halves side by side so neither can drift alone (cleat#4259).
// The nil-handler row uses wasi:clocks/wall-clock resolution, whose dispatcher writes its result WITHOUT checking the handler, so only the
// guard's handler-nil return keeps the slot untouched (dispatchNow would hold it a second time and hide a deleted guard).
func TestAMissingCallbackEntryTrapsAndANilHandlerDoesNot(t *testing.T) {
	const sentinel = uint64(0xC1EA74259)
	var sc cbScope
	t.Cleanup(sc.release)

	missing := sc.register(&wasmtimeBackend{}, cbTypeWasiWallClockResolution)
	sc.release()
	slot := cgotestResultSlotU64(sentinel)
	got := cgotestGoComponentCallbackOutcome(missing, slot)
	if want := "callback id " + strconv.FormatUint(uint64(missing), 10) + " has"; !strings.Contains(got, want) {
		t.Errorf("missing entry: trap %q does not contain %q", got, want)
	}
	if v := cgotestReadResultU64(slot); v != sentinel {
		t.Errorf("missing entry: result slot was written (%#x)", v)
	}

	nilHandler := sc.register(&wasmtimeBackend{}, cbTypeWasiWallClockResolution)
	slot = cgotestResultSlotU64(sentinel)
	if got := cgotestGoComponentCallbackOutcome(nilHandler, slot); got != "" {
		t.Errorf("nil handler: want silent success, got trap %q", got)
	}
	if v := cgotestReadResultU64(slot); v != sentinel {
		t.Errorf("nil handler: result slot was written (%#x); the deliberate half writes nothing", v)
	}
}

// =============================================================================
// Benchmarks
// =============================================================================

func BenchmarkExtractStringFromPacked(b *testing.B) {
	buf := make([]byte, 65536)
	for i := range buf {
		buf[i] = 'x'
	}
	packed := int64(100) << 40
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		extractStringFromPacked(packed, buf)
	}
}

func BenchmarkRegisterCB(b *testing.B) {
	cbRegistry.Lock()
	cbRegistry.entries = make(map[uintptr]cbEntry)
	cbRegistry.next = 0
	cbRegistry.Unlock()
	backend := &wasmtimeBackend{}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		registerCB(backend, cbTypeDurableSleep)
	}
}

func BenchmarkLookupCB(b *testing.B) {
	cbRegistry.Lock()
	cbRegistry.entries = make(map[uintptr]cbEntry)
	cbRegistry.next = 0
	cbRegistry.Unlock()
	backend := &wasmtimeBackend{}
	id := registerCB(backend, cbTypeDurableSleep)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		lookupCB(id)
	}
}

// cleat#4107: a simple-packed word (extra<<32 | errCode) carries no failure classification. Its bits 8-39 are 24 zero bits and the LOW BYTE
// OF THE MESSAGE LENGTH, so reading them as the code (right for packDurableCallResult) gave the guest (len(message) & 0xFF) << 24: a cron
// refusal with a 48-character message arrived as code 0x30000000. The code is now 0 for every simple word.
func TestDecodeCallOutcomeAFailedSimpleWordHasNoCodeWhateverTheMessageLength(t *testing.T) {
	buf := make([]byte, 65536)
	for _, n := range []uint32{1, 48, 85, 110, 255, 256, 257, 300, 513} {
		got := decodeCallOutcome(packSimpleResult(1, n), buf, simpleLayout)
		if !got.failed || got.code != 0 || len(got.payload) != int(n) {
			t.Errorf("simple word, message length %d: %+v, want failed with code 0 and a %d-byte message", n, got, n)
		}
	}
}

// The control: the durable layout's code IS a classification and is still read, and the stop is still tested first in both layouts.
func TestDecodeCallOutcomeTheDurableLayoutKeepsItsClassification(t *testing.T) {
	buf := make([]byte, 65536)
	got := decodeCallOutcome(packDurableCallResult(110, 3, 1), buf, durableCallLayout)
	if !got.failed || got.code != 3 || len(got.payload) != 110 {
		t.Errorf("durable word: %+v, want failed with code 3 and a 110-byte message", got)
	}
	for _, l := range []hostWordLayout{durableCallLayout, simpleLayout} {
		if got := decodeCallOutcome(callSuspendSentinel, buf, l); !got.suspended || got.failed {
			t.Errorf("layout %d: the stop sentinel decoded as %+v, want suspended", l, got)
		}
	}
}

// Through the real dispatchers, so the pairing at each call site is what is tested and not only the function: child-workflow and side-effect
// answer in the simple layout, durable-call in the durable one.
func TestDispatchersReadTheFailureCodeOfTheirOwnLayout(t *testing.T) {
	cases := []struct {
		name     string
		method   int
		nargs    int
		args     []string
		ret      int64
		wantCode uint32
	}{
		{"child-workflow (simple)", 4, 2, []string{"child", "{}"}, packSimpleResult(1, 110), 0},
		{"side-effect (simple)", 14, 1, []string{"x"}, packSimpleResult(1, 48), 0},
		// Added with cleat#4079 part 3, which made durable-defer a result<string, call-failure> and brought a SIXTH simple-layout caller.
		{"durable-defer (simple)", 3, 1, []string{"d"}, packSimpleResult(1, 110), 0},
		{"durable-call (durable)", 0, 3, []string{"svc", "op", "{}"}, packDurableCallResult(110, 3, 1), 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &wasmtimeBackend{handler: &mockHostHandler{ret: tc.ret}}
			strPtr, _, free := cgotestMakeStrArgs(tc.args...)
			defer free()
			resultPtr := cgotestAllocResult()
			if err := b.cgotestDispatchStr(tc.method, strPtr, tc.nargs, resultPtr); err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			kind, _, code := cgotestReadCallOutcome(resultPtr)
			if kind != "failed" || code != tc.wantCode {
				t.Errorf("kind=%q code=%d, want failed with code %d", kind, code, tc.wantCode)
			}
		})
	}
}

// TestDispatchDeleteCronMapsEachPackedWordToItsOwnCase is cleat#5176. durable-delete-cron was `(string) -> void`, so the dispatcher
// had no result slot to write and DeleteCron's errCode and the stop word reached no guest. It is `result<_, call-failure>` now: the
// ok carries nothing (NULL val), a store failure is err(failed) with no message, and the sentinel is err(suspended).
func TestDispatchDeleteCronMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name     string
		handler  HostHandler
		wantKind string
	}{
		{"deleted", &mockHostHandler{ret: packSimpleResult(0)}, "ok"},
		// The store-failure word: errCode 1 and no message. It was indistinguishable from success to a guest.
		{"store failure", &mockHostHandler{ret: packSimpleResult(1)}, "failed"},
		{"defer-segment stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended"},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		strPtr, _, freeArgs := cgotestMakeStrArgs("cron-1")
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(32, strPtr, 1, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadUnitOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<_, call-failure>)",
				c.name, kindOrNotAResult(kind), c.wantKind)
		}
		if payload != "" || code != 0 {
			t.Errorf("%s: payload %q and code %d, want none: DeleteCron writes no message and this layout carries no classification", c.name, payload, code)
		}
	}
}

// TestDispatchDeleteCronRefusesAnInvalidIDAsACallFailure: the refusal used to TRAP, because a void import has no err case. It is
// err(failed) code 4 now, and the handler is not called, so no schedule is deleted and no event recorded.
func TestDispatchDeleteCronRefusesAnInvalidIDAsACallFailure(t *testing.T) {
	for _, id := range []string{"", "bad name!"} {
		h := &mockHostHandler{}
		b := &wasmtimeBackend{handler: h}
		strPtr, _, freeArgs := cgotestMakeStrArgs(id)
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(32, strPtr, 1, resultPtr); err != nil {
			freeArgs()
			t.Fatalf("id %q: an invalid id trapped (%v); a result-returning import must reach the guest as err(failed)", id, err)
		}
		freeArgs()
		kind, payload, code := cgotestReadUnitOutcome(resultPtr)
		if kind != "failed" || code != 4 {
			t.Fatalf("id %q: result is %q with code %d, want failed with code 4 (invalid request)", id, kindOrNotAResult(kind), code)
		}
		if !strings.Contains(payload, "is not a valid name") || !strings.Contains(payload, "scheduleID") {
			t.Errorf("id %q: payload %q does not carry the refusal naming scheduleID", id, payload)
		}
		if len(h.calls) != 0 {
			t.Errorf("id %q: the handler ran (%v) after a refused id", id, h.calls)
		}
	}
}

// TestDispatchListCronsMapsEachPackedWordToItsOwnCase is cleat#5177. durable-list-crons was `-> string`, decoded with
// extractStringFromSimplePacked, which reads the length and drops the errCode: a store failure (errCode 1 with the message) reached the
// guest as a SUCCESSFUL string holding the message.
func TestDispatchListCronsMapsEachPackedWordToItsOwnCase(t *testing.T) {
	for _, c := range []struct {
		name        string
		handler     HostHandler
		wantKind    string
		wantPayload int
	}{
		{"a list", &mockHostHandler{fill: 40, ret: packSimpleResult(0, 40)}, "ok", 40},
		{"no schedules", &mockHostHandler{ret: packSimpleResult(0, 0)}, "ok", 0},
		// The case #5177 is about: an errCode with a message is err(failed), never a list.
		{"store failure", &mockHostHandler{fill: 30, ret: packSimpleResult(1, 30)}, "failed", 30},
		{"stop", &mockHostHandler{ret: callSuspendSentinel}, "suspended", 0},
	} {
		b := &wasmtimeBackend{handler: c.handler}
		resultPtr := cgotestAllocResult()
		if err := b.cgotestDispatchStr(33, nil, 0, resultPtr); err != nil {
			t.Fatalf("%s: unexpected error: %v", c.name, err)
		}
		kind, payload, code := cgotestReadCallOutcome(resultPtr)
		if kind != c.wantKind {
			t.Errorf("%s: case = %q, want %q (an empty case means the dispatcher wrote something that is not a result<string, call-failure>)",
				c.name, kindOrNotAResult(kind), c.wantKind)
		}
		if len(payload) != c.wantPayload {
			t.Errorf("%s: payload is %d bytes, want %d", c.name, len(payload), c.wantPayload)
		}
		if code != 0 {
			t.Errorf("%s: call-error code = %d, want 0 (this layout carries no classification)", c.name, code)
		}
	}
}

// TestAUnitOkRecordsNoAnswerAndAnEmptyStringOkStill does: the trace answer is gated on the callOutcome's unit field and not on the
// payload being empty. poll-update with nothing pending is ok("") and records answer "" (the conformance cases read it); a delete's ok
// has no value and records none. Both run through the real dispatchers and a real session.
func TestAUnitOkRecordsNoAnswerAndAnEmptyStringOkStill(t *testing.T) {
	st := &g1cStore{}
	st.schedules = []Schedule{{Name: "cron-1", DefName: "nightly-report", CronExpression: "0 3 * * *"}}
	b, events := wordCodeBackend(t, WithWorkflowStore(st), WithUpdateStore(&fakeUpdateStore{}))

	scope := &cbScope{}
	defer scope.release()
	strPtr, _, freeArgs := cgotestMakeStrArgs("cron-1")
	defer freeArgs()
	result := cgotestAllocResult()
	cb := scope.register(b, cbTypeDeleteCron, "durable-delete-cron")
	if err := cgotestGoComponentCallback(cb, strPtr, 1, result); err != nil {
		t.Fatalf("durable-delete-cron trapped: %s", componentErrorMessage(err))
	}
	if kind, _, _ := cgotestReadUnitOutcome(result); kind != "ok" {
		t.Fatalf("delete answered %q, want a unit ok", kindOrNotAResult(kind))
	}
	if e := traceEvent(t, *events, "wit:durable-delete-cron"); e.Answer != nil {
		t.Errorf("a unit ok recorded answer %q; it carries no value to record", *e.Answer)
	}

	dispatchWordCode(t, b, cbTypePollUpdate, "durable-poll-update")
	e := traceEvent(t, *events, "wit:durable-poll-update")
	if e.Answer == nil || *e.Answer != "" {
		t.Errorf("an ok(\"\") recorded answer %v, want the empty string: a payload of length 0 is not a unit ok", e.Answer)
	}
}

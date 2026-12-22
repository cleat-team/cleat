//go:build cgo

// See the comment at the top of component_cgo.go: this file is part of the
// native wasmtime Component Model C API path. The `-I` to wasmtime's C
// headers it needs is declared once for the package there, pointing at the
// vendored engine/wasmtimeinc tree; cgo combines #cgo directives across every
// file in a package, so it does not need repeating here.

package engine

// #include <wasmtime.h>
// #include <wasmtime/component/component.h>
// #include <wasmtime/component/linker.h>
// #include <wasmtime/component/instance.h>
// #include <wasmtime/component/func.h>
// #include <wasmtime/component/val.h>
// #include <stdlib.h>
// #include <string.h>
//
// static void get_error_message(wasmtime_error_t *err, wasm_byte_vec_t *msg) {
//     wasmtime_error_message(err, msg);
// }
//
//
// extern wasmtime_error_t *goComponentCallback(
//     void *env, wasmtime_context_t *ctx,
//     wasmtime_component_func_type_t *ty,
//     wasmtime_component_val_t *args, size_t nargs,
//     wasmtime_component_val_t *results, size_t nresults);
//
// // add_func_with_id registers goComponentCallback on a linker instance with a callback-registry id as the host data wasmtime hands back to it,
// // which goComponentCallback converts straight back with lookupCB.
// //
// // The id is a small counter, a token and not an address, and C is the only place a token may be spelled as a pointer. It must not even be
// // RETURNED from C to Go as one: a `void *` result arrives in Go as an unsafe.Pointer temporary, and while it is live, in a pointer-typed stack
// // slot holding a value below the smallest legal address, any stack copy aborts the whole process -- "fatal error: invalid pointer found on
// // stack" -- which is rare, unrecoverable, and takes every run on the worker with it (cleat#4417). So the cast and the call that consumes it
// // both stay in this function and Go passes the id as the integer it is.
// static wasmtime_error_t *add_func_with_id(
//     wasmtime_component_linker_instance_t *inst, const char *name, size_t name_len, uintptr_t id) {
//     return wasmtime_component_linker_instance_add_func(
//         inst, name, name_len, (wasmtime_component_func_callback_t)goComponentCallback, (void *)id, NULL);
// }
import "C"
import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"unsafe"

	"github.com/cleat-team/cleat/wasm"
)

func (b *wasmtimeBackend) dispatchDurableCallString(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	svc, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call", "svc")
	}
	op, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call", "op")
	}
	req, reqOK := readPayloadArg(args, 2, nargs)
	if !reqOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-call", "req", len(req))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.DurableCall(respCtx, nil, svc, op, req, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// dispatchDurableCallRetry handles (string,string,string,u64,u64,u64,u64,string) -> string.
func (b *wasmtimeBackend) dispatchDurableCallRetry(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 8 || b.handler == nil {
		return nil
	}
	svc, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call-retry", "svc")
	}
	op, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call-retry", "op")
	}
	req, reqOK := readPayloadArg(args, 2, nargs)
	if !reqOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-call-retry", "req", len(req))
	}
	maxAttempts := int64(readU64Arg(args, 3, nargs))
	initialInterval := int64(readU64Arg(args, 4, nargs))
	backoffCoeff := int64(readU64Arg(args, 5, nargs))
	maxInterval := int64(readU64Arg(args, 6, nargs))
	nonRetryable, nonRetryableOK := readPayloadArg(args, 7, nargs)
	if !nonRetryableOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-call-retry", "nonRetryable", len(nonRetryable))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.DurableCallWithRetry(respCtx, nil,
		svc, op, req, maxAttempts, initialInterval, backoffCoeff, maxInterval, nonRetryable, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// dispatchDurableCallHeartbeat handles (string,string,string,u64) -> string.
func (b *wasmtimeBackend) dispatchDurableCallHeartbeat(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 4 || b.handler == nil {
		return nil
	}
	svc, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call-heartbeat", "svc")
	}
	op, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-call-heartbeat", "op")
	}
	req, reqOK := readPayloadArg(args, 2, nargs)
	if !reqOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-call-heartbeat", "req", len(req))
	}
	heartbeatInterval := int64(readU64Arg(args, 3, nargs))

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.DurableCallWithHeartbeat(respCtx, nil,
		svc, op, req, heartbeatInterval, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-sleep interface
// ---------------------------------------------------------------------------

// dispatchDurableSleep handles (u64) -> u64.
func (b *wasmtimeBackend) dispatchDurableSleep(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	durationMs := int64(readU64Arg(args, 0, nargs))
	r := b.handler.DurableSleep(context.Background(), nil, durationMs)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchNow handles () -> u64.
func (b *wasmtimeBackend) dispatchNow(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	r := b.handler.Now(context.Background())
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchRandom handles () -> u64.
func (b *wasmtimeBackend) dispatchRandom(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	r := b.handler.Random(context.Background())
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchDurableLog handles (string) -> u64.
func (b *wasmtimeBackend) dispatchDurableLog(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	msg, msgOK := readPayloadArg(args, 0, nargs)
	if !msgOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.DurableLog(context.Background(), nil, msg)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-version interface
// ---------------------------------------------------------------------------

// dispatchVersion handles () -> u64.
func (b *wasmtimeBackend) dispatchVersion(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	r := b.handler.Version(context.Background())
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchMinVersion handles () -> u64.
func (b *wasmtimeBackend) dispatchMinVersion(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	r := b.handler.MinVersion(context.Background())
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-lifecycle interface
// ---------------------------------------------------------------------------

// dispatchDurableDefer handles (string) -> result<string, call-failure>.
//
// This was (string) -> string, and a lifted string has no bits to carry a stop,
// so a defer registration could never say "the engine stopped this workflow
// here". The result type gives it somewhere to (cleat#4079): ok carries the
// defer id, err(suspended) is the stop, and err(failed) is a host failure.
// DurableDefer returns the stop (cleat#4079): in a defer segment armed to stop at the last
// stoppable event, the registration that is that event is answered err(suspended) after the
// host has recorded it, and the adapter wraps it with withSuspendCheck. A guest has to put its
// body on its table BEFORE this call for the cleanup the registration exists to run to survive
// the unwind (python-sdk/cleat_sdk/defer.py, packages/cleat-csharp DeferTable.Register).
func (b *wasmtimeBackend) dispatchDurableDefer(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	desc, descOK := readPayloadArg(args, 0, nargs)
	if !descOK {
		return b.refuseOversizeWithoutAResult("durable-defer", "desc", len(desc), results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.DurableDefer(respCtx, nil, desc, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// dispatchContinueAsNew handles (string) -> u64.
func (b *wasmtimeBackend) dispatchContinueAsNew(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	input, inputOK := readPayloadArg(args, 0, nargs)
	if !inputOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.ContinueAsNew(context.Background(), nil, input)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchPollCancellation handles () -> string.
func (b *wasmtimeBackend) dispatchPollCancellation(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.PollCancellation(respCtx, nil, 0, hostCallResponseLimit())
	response := extractStringFromSimplePacked(packed, resp.bytes())

	trace := b.traceDispatch()
	trace.recordWordCode(uint64(packed))
	setResultString(results, nresults, response, trace)
	return nil
}

// ---------------------------------------------------------------------------
// durable-signals interface
// ---------------------------------------------------------------------------

// signalHandOverMax is the most bytes of signal name, and of payload, that
// durable-await-signals can hand a component guest. It is not a choice of this
// dispatcher's: the word DurableAwaitSignals returns carries each length in 16
// bits (packAwaitSignalsResult), so 65,535 is the largest it can describe, and a
// buffer of 65,536 would let a payload of exactly that size corrupt the word
// (see the comment on packAwaitSignalsResult). Offering 65,535 makes anything
// larger a truncation the host reports, instead of a length it misreports.
const signalHandOverMax = 65535

// dispatchAwaitSignals handles (string,u64) -> result<signal-outcome, call-failure>.
//
// This was (string,u64,u32,u32,u32,u32) -> u64: four output pointers into the
// guest's linear memory, which a component host cannot dereference. The
// handler wrote the name and payload into a buffer made here and this function
// returned the word of LENGTHS and dropped the buffer, so a Python guest read
// the right number of bytes from its own, untouched memory and received NULs
// (cleat#3786, measured on a real worker). The buffer is now read back and
// lifted into the return value.
func (b *wasmtimeBackend) dispatchAwaitSignals(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	names, namesOK := readPayloadArg(args, 0, nargs)
	if !namesOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-await-signals", "names", len(names))
	}
	timeoutMs := int64(readU64Arg(args, 1, nargs))

	// The name at offset 0, the payload straight after it.
	buf := make([]byte, 2*signalHandOverMax)
	r := b.handler.DurableAwaitSignals(ctxWithMem(context.Background(), buf), nil,
		names, timeoutMs, 0, signalHandOverMax, signalHandOverMax, signalHandOverMax)

	// The stop is tested FIRST and by mask: callSuspendSentinel is bit 31, which
	// lands inside this layout's timed-out field, so a word decoded first reads
	// a stop as an ordinary timeout and the workflow runs on past it (§3.202).
	if uint64(r)&uint64(callSuspendSentinel) != 0 {
		setResultCallOutcome(results, nresults, callOutcome{suspended: true}, b.traceDispatch())
		return nil
	}

	u := uint64(r)
	if errCode := u & 0xFFFF; errCode != 0 {
		// The delivery was consumed and recorded before the write that failed
		// (DurableAwaitSignals), exactly as on the core path; what the guest is
		// told is that it cannot be handed over.
		setResultCallOutcome(results, nresults, callOutcome{failed: true, payload: fmt.Sprintf(
			"cleat: durable-await-signals: the delivered signal's name or payload is larger than the %d bytes "+
				"the host can hand over (error code %d)", signalHandOverMax, errCode)}, b.traceDispatch())
		return nil
	}
	if (u>>16)&0xFFFF != 0 {
		setResultSignalTimedOut(results, nresults)
		return nil
	}
	nameLen := (u >> 48) & 0xFFFF
	payloadLen := (u >> 32) & 0xFFFF
	setResultSignalReceived(results, nresults,
		string(buf[:nameLen]), string(buf[signalHandOverMax:signalHandOverMax+payloadLen]))
	return nil
}

// dispatchPollSignal handles (string) -> string.
func (b *wasmtimeBackend) dispatchPollSignal(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithoutAResult("durable-poll-signal", "name", results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.PollSignal(respCtx, nil, name, 0, hostCallResponseLimit())
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// dispatchSignalWorkflow handles (string,string,string) -> u64.
func (b *wasmtimeBackend) dispatchSignalWorkflow(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	target, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	sigName, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	payload, payloadOK := readPayloadArg(args, 2, nargs)
	if !payloadOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.SignalWorkflow(context.Background(), nil, target, sigName, payload)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-children interface
// ---------------------------------------------------------------------------

// dispatchChildWorkflow handles (string,string) -> string.
func (b *wasmtimeBackend) dispatchChildWorkflow(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-child-workflow", "name")
	}
	input, inputOK := readPayloadArg(args, 1, nargs)
	if !inputOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-child-workflow", "input", len(input))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.ChildWorkflow(respCtx, nil, name, input, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// dispatchAwaitChild handles (string) -> string.
func (b *wasmtimeBackend) dispatchAwaitChild(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	runID, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithoutAResult("durable-await-child", "runID", results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.AwaitChild(respCtx, nil, runID, 0, hostCallResponseLimit())
	if packed == packAwaitChildResultSuspend() {
		return b.stopAtPendingChildAwait("await_child", results, nresults)
	}
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// stopAtPendingChildAwait is what the three child awaits do when the host
// answered "that child has not finished": it has recorded the wait and set
// suspendErr, and the guest has to STOP, not run on.
//
// WIT types these calls `-> string`, so the suspend word cannot carry a stop.
// Before cleat#3429 it was flattened to 65536 zero bytes (extractStringFromSimplePacked
// reads the word's length field as 1<<30 and clamps it to the buffer) and the
// guest ran on: past a pending await_child it made the next side effect, and
// finished and drained its own defers, so a cleanup fired while the run was
// only suspended. await_all_children looked safe only because json.loads raised
// on the zeros.
//
// RETURNING "" IS NOT THE ANSWER outside the cases below, and was the issue's
// first suggestion: the Python SDK reads an empty await_all_children answer as
// [] (no children), so the guest would run on to its next side effect, and an
// empty string is a plausible child result besides.
//
// So the guest is stopped by TRAPPING: returning an error from the callback
// unwinds the guest at the call, the executor already lets a suspension win
// over a call error when suspendErr is set (executor.go), and no WIT or ABI
// changes, so components built against the old signatures keep linking.
//
// A trap kills the instance, and the host cannot then run `run-deferred`.
// That is harmless for an ordinary suspension, which deliberately drains
// nothing, and fatal in two places, where this answers "" instead:
//
//   - a DEFER SEGMENT (b.deferPhase): the workflow was terminated while it
//     waited on a child and the host replays it to run its defers. Measured:
//     the plain trap lost the cleanup (ops=[]) where today's code ran it.
//   - the guest's OWN drain (the session's inDeferPhase, which the guest sets
//     through durable-defer-phase, cleat#3428): a defer body that itself waits
//     on a pending child. A trap there ends every defer queued after it.
//
// What a defer body that awaits a pending child therefore sees: await_child
// returns "", await_all_children returns [] (Python's reading of ""), and
// await_any_child raises (Python's reading of ""). TestPythonGuestsDeferBodyAwaitingPendingChildren
// pins it. The run is still suspended: suspendErr was set by the host.
func (b *wasmtimeBackend) stopAtPendingChildAwait(
	call string, results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if !b.deferPhase && !b.guestIsDrainingDefers() {
		msg := C.CString("cleat: workflow suspended awaiting a child (" + call + ")")
		defer C.free(unsafe.Pointer(msg))
		return C.wasmtime_error_new(msg)
	}
	setResultString(results, nresults, "", b.traceDispatch())
	return nil
}

// guestIsDrainingDefers reports whether the handler's session says the guest is
// running its own defer bodies. A handler with no session (a mock) says no.
func (b *wasmtimeBackend) guestIsDrainingDefers() bool {
	d, ok := b.handler.(interface{ guestIsDrainingDefers() bool })
	return ok && d.guestIsDrainingDefers()
}

// extractChildAnswer is extractStringFromSimplePacked for the two child calls
// that answer with a JSON document, PollChild and AwaitAnyChild.
//
// It exists for one packed word. AwaitAnyChild answers "no child has finished,
// the run is suspending" with packAwaitChildResultSuspend (1<<62), whose length
// field (bits 32-63) reads as 1<<30. extractStringFromSimplePacked clamps that
// to the buffer and returns 64 KiB of zero bytes, which a guest would hand to a
// JSON parser as if it were the winner's document. The empty string is what
// the Python SDK already treats as "nothing came back".
//
// WIT declares both functions `-> string`, so neither a suspend nor a host
// error (errCode in the low bits, the message in the buffer) can reach the
// guest as anything but text. An error therefore arrives as the host's message
// and fails the guest's JSON parse loudly, which is the most this signature
// can do; carrying them as a case of the type is what cleat#3425 did for
// durable-await-promise, and these two calls have not had it done.
func extractChildAnswer(packed int64, buf []byte) string {
	if packed == packAwaitChildResultSuspend() {
		return ""
	}
	return extractStringFromSimplePacked(packed, buf)
}

// dispatchPollChild handles (string) -> string.
func (b *wasmtimeBackend) dispatchPollChild(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	runID, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithoutAResult("durable-poll-child", "runID", results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.PollChild(respCtx, nil, runID, 0, hostCallResponseLimit())

	setResultString(results, nresults, extractChildAnswer(packed, resp.bytes()), b.traceDispatch())
	return nil
}

// dispatchAwaitAnyChild handles (string) -> string.
func (b *wasmtimeBackend) dispatchAwaitAnyChild(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	runIDsJSON, runIDsJSONOK := readPayloadArg(args, 0, nargs)
	if !runIDsJSONOK {
		return b.refuseOversizeWithoutAResult("durable-await-any-child", "runIDsJSON", len(runIDsJSON), results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.AwaitAnyChild(respCtx, nil, runIDsJSON, 0, hostCallResponseLimit())
	if packed == packAwaitChildResultSuspend() {
		return b.stopAtPendingChildAwait("await_any_child", results, nresults)
	}

	setResultString(results, nresults, extractChildAnswer(packed, resp.bytes()), b.traceDispatch())
	return nil
}

// dispatchAwaitAllChildren handles (string) -> string.
func (b *wasmtimeBackend) dispatchAwaitAllChildren(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	runIDsJSON, runIDsJSONOK := readPayloadArg(args, 0, nargs)
	if !runIDsJSONOK {
		return b.refuseOversizeWithoutAResult("durable-await-all-children", "runIDsJSON", len(runIDsJSON), results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.AwaitAllChildren(respCtx, nil, runIDsJSON, 0, hostCallResponseLimit())
	if packed == packAwaitChildResultSuspend() {
		return b.stopAtPendingChildAwait("await_all_children", results, nresults)
	}
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// dispatchChildWorkflowWithOptions handles (string,string,u64,u64,string) -> string.
func (b *wasmtimeBackend) dispatchChildWorkflowWithOptions(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 5 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-child-workflow-with-options", "name")
	}
	input, inputOK := readPayloadArg(args, 1, nargs)
	if !inputOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-child-workflow-with-options", "input", len(input))
	}
	version := int64(readU64Arg(args, 2, nargs))
	priority := int64(readU64Arg(args, 3, nargs))
	policy, ok := readOptionalNameArg(args, 4, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-child-workflow-with-options", "policy")
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.ChildWorkflowWithOptions(respCtx, nil,
		name, input, version, priority, policy, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-promises interface
// ---------------------------------------------------------------------------

// dispatchCreatePromise handles (string,u64) -> result<string, call-failure>.
//
// This was `-> string`, decoded with extractStringFromSimplePacked, which reads
// the length field and nothing else (cleat#5170, measured on a real Python
// guest): a defer-segment refusal arrived as an EMPTY promise id and the guest
// ran on, and a replay divergence arrived as the divergence message used as the
// id. It now finishes through setResultCallOutcome, as its await sibling and
// dispatchChildWorkflowWithOptions do: simpleLayout gives the sentinel for
// suspended, failed{code: 0} for a nonzero errCode, and ok(id) otherwise. The
// packed word and the core/Go ABI are unchanged (ABI.md 2.34).
//
// The WIT declares a second arg (ttl-ms: u64) which the handler does not accept.
func (b *wasmtimeBackend) dispatchCreatePromise(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-create-promise", "name")
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.CreatePromise(respCtx, nil, name, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// awaitRejectionReporter is implemented by the host handler that can say whether
// the AwaitPromise call it just answered ended in a REJECTION.
//
// The packed word cannot: a rejected promise and a host error (no promise
// store) both carry errCode 1 and a message, and five SDKs decode that word, so
// it is not changed to add a case. The component path needs the distinction
// because its WIT type has a case for each (cleat#3425). A handler that does
// not implement this -- the test mocks -- reports every errCode as a host error.
type awaitRejectionReporter interface {
	lastAwaitPromiseRejected() bool
}

// dispatchAwaitPromise handles (string,u64) -> result<await-outcome, call-failure>.
//
// This was `-> string`, decoded with extractStringFromSimplePacked, which reads
// the length field and nothing else (cleat#3425, measured on a real Python
// guest): a rejection arrived as its reason with rejected=False, a host error as
// its message, a genuine timeout as "" -- indistinguishable from a promise
// resolved with an empty value -- and a stop as "" too.
func (b *wasmtimeBackend) dispatchAwaitPromise(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	id, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-await-promise", "id")
	}
	timeoutMs := int64(readU64Arg(args, 1, nargs))

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.AwaitPromise(respCtx, nil, id, timeoutMs, 0, hostCallResponseLimit())

	// The stop is tested FIRST and by mask, for the reason decodeCallOutcome
	// gives. In this layout bit 31 sits in the byte at bits 24-31 (the
	// "rejected" flag the Python decoder documents) and the length field starts
	// at bit 32, so a stop reads as an ordinary result of length 0: measured
	// with the check removed, TestDispatchAwaitPromiseMapsEachPackedWordToItsOwnCase
	// reports the stop as "resolved" -- the same silent empty success this
	// import produced before it could carry a stop at all.
	if uint64(packed)&uint64(callSuspendSentinel) != 0 {
		setResultCallOutcome(results, nresults, callOutcome{suspended: true}, b.traceDispatch())
		return nil
	}

	u := uint64(packed)
	payload := extractStringFromSimplePacked(packed, resp.bytes())
	if errCode := uint16(u & 0xFFFF); errCode != 0 {
		if r, ok := b.handler.(awaitRejectionReporter); ok && r.lastAwaitPromiseRejected() {
			setResultAwaitOutcome(results, nresults, awaitRejected, payload, b.traceDispatch())
			return nil
		}
		// code 0: the packed errCode here is this call's own ("1"), not the
		// call-error taxonomy the guest maps to retryable/permanent classes.
		setResultCallOutcome(results, nresults, callOutcome{failed: true, payload: payload}, b.traceDispatch())
		return nil
	}
	if byte(u>>16) != 0 {
		setResultAwaitOutcome(results, nresults, awaitTimedOut, "", b.traceDispatch())
		return nil
	}
	setResultAwaitOutcome(results, nresults, awaitResolved, payload, b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-wait interface (cleat#4539, the Python half)
// ---------------------------------------------------------------------------

// dispatchWaitForEvent handles (string,string,string,string,u64) ->
// result<string, call-failure>: the old, non-resumable wait.
//
// The host never packs callErrorUpdatePending for this import: the export runs
// waitForEventLoop with resumable=false (engine/wait_for_event.go), so there is
// no interrupted outcome to read. What is left is the ordinary decoding every
// durable-call-shaped import uses, plus the stop test the layout requires.
func (b *wasmtimeBackend) dispatchWaitForEvent(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 5 || b.handler == nil {
		return nil
	}
	plugin, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-wait-for-event", "plugin")
	}
	function, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-wait-for-event", "function")
	}
	input, ok := readPayloadArg(args, 2, nargs)
	if !ok {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-wait-for-event", "input", len(input))
	}
	names, ok := readPayloadArg(args, 3, nargs)
	if !ok {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-wait-for-event", "names", len(names))
	}
	timeoutMs := int64(readU64Arg(args, 4, nargs))

	// HostHandler has no WaitForEvent; both core registrations assert eventWaiter
	// for the same reason (engine/wasmtime_hostfuncs_workflow.go:351-354).
	w, ok := b.handler.(eventWaiter)
	if !ok {
		setResultCallOutcome(results, nresults, callOutcome{
			failed:  true,
			code:    uint32(callErrorInvalidRequest),
			payload: "cleat: durable-wait-for-event: this host does not implement wait_for_event",
		}, b.traceDispatch())
		return nil
	}
	resp, respCtx := newResponseBuf(context.Background())
	packed := w.WaitForEvent(respCtx, nil, plugin, function, input, names,
		timeoutMs, 0, hostCallResponseLimit())

	// The stop is tested FIRST and by mask, as every dispatcher here does (and
	// as decodeCallOutcome itself does): a stop must never be decoded as a
	// length-0 success.
	if uint64(packed)&uint64(callSuspendSentinel) != 0 {
		setResultCallOutcome(results, nresults, callOutcome{suspended: true}, b.traceDispatch())
		return nil
	}
	setResultCallOutcome(results, nresults, decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// dispatchWaitForEventResumable handles (string,string,string,string,u64,u64,u64) ->
// result<string, call-failure>.
//
// THE INTERRUPTED OUTCOME IS NOT A SUCCESS, AND decodeCallOutcome ALONE SAYS IT IS.
// decodeCallOutcome (component_cgo.go) decides "failure" from the errCode byte
// (bits 0-7). call-error 9 -- "an update is pending", ABI.md 2.61 -- is packed by
// packWaitInterrupt as packDurableCallResult(written, callErrorUpdatePending, 0):
// errCode ZERO. Decoded, it is ok("D,K"), and the guest would take "D,K" for the
// claimed event and run the workflow on. So the call-error code is read HERE, before
// that decoder, and code 9 with errCode 0 is built as
// err(failed(call-error{code: 9, message: "D,K"})) -- the same word Rust and Java
// branch on (crates/cleat-sdk/src/host_calls.rs wait_for_event_resumable_ms).
func (b *wasmtimeBackend) dispatchWaitForEventResumable(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 7 || b.handler == nil {
		return nil
	}
	// refuseNameWithCallFailure, NOT refuseNameWithBadParam: the latter writes a
	// u64 (setResultU64) and this import's result is a result<string, call-failure>.
	// It is also the classification the core path gives the same refusal
	// (badParamDurableCall). dispatchAwaitPromise (above) does the same.
	plugin, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-wait-for-event-resumable", "plugin")
	}
	function, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-wait-for-event-resumable", "function")
	}
	input, ok := readPayloadArg(args, 2, nargs)
	if !ok {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-wait-for-event-resumable", "input", len(input))
	}
	names, ok := readPayloadArg(args, 3, nargs)
	if !ok {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-wait-for-event-resumable", "names", len(names))
	}
	timeoutMs := int64(readU64Arg(args, 4, nargs))
	deadlineMs := int64(readU64Arg(args, 5, nargs))
	startAttempt := int64(readU64Arg(args, 6, nargs))

	// HostHandler has no WaitForEvent; both core registrations assert eventWaiter
	// for the same reason (engine/wasmtime_hostfuncs_workflow.go:351-354).
	w, ok := b.handler.(eventWaiter)
	if !ok {
		setResultCallOutcome(results, nresults, callOutcome{
			failed:  true,
			code:    uint32(callErrorInvalidRequest),
			payload: "cleat: durable-wait-for-event-resumable: this host does not implement wait_for_event",
		}, b.traceDispatch())
		return nil
	}
	resp, respCtx := newResponseBuf(context.Background())
	packed := w.WaitForEventResumable(respCtx, nil, plugin, function, input, names,
		timeoutMs, deadlineMs, startAttempt, 0, hostCallResponseLimit())

	// ---- THE STOP BRANCH BELOW IS REDUNDANT WITH decodeCallOutcome, ON PURPOSE ----
	// decodeCallOutcome tests the same bit by mask FIRST (component_cgo.go), so
	// deleting this branch changes no outcome for a stop word: the test that pins the
	// stop would still pass. It is kept because every dispatcher in this file tests
	// the stop before reading any field (dispatchAwaitPromise, dispatchAwaitSignals,
	// ...), and because it means a stopped call is never decoded at all. Do not cite
	// it as the only thing keeping a stop out of the guest's hands, and do not give
	// its test a mutant that merely moves or removes it -- the engine test gives it a
	// mutant that changes the OUTCOME instead, because a mutant that cannot redden
	// its test is not a falsification.
	if uint64(packed)&uint64(callSuspendSentinel) != 0 {
		setResultCallOutcome(results, nresults, callOutcome{suspended: true}, b.traceDispatch())
		return nil
	}
	u := uint64(packed)
	if byte(u>>8) == callErrorUpdatePending && byte(u) == 0 {
		// extractStringFromPacked reads the length from bits 40-63 and CLAMPS it to
		// the buffer (component_cgo.go), so a host that misreports its length cannot
		// panic the worker. Slicing on the raw length can.
		setResultCallOutcome(results, nresults, callOutcome{
			failed:  true,
			code:    uint32(callErrorUpdatePending),
			payload: extractStringFromPacked(packed, resp.bytes()),
		}, b.traceDispatch())
		return nil
	}
	setResultCallOutcome(results, nresults, decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// dispatchResolvePromise handles (string,string) -> u64.
func (b *wasmtimeBackend) dispatchResolvePromise(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	id, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	val, valOK := readPayloadArg(args, 1, nargs)
	if !valOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.ResolvePromise(context.Background(), nil, id, val)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchRejectPromise handles (string,string) -> u64.
func (b *wasmtimeBackend) dispatchRejectPromise(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	id, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	errMsg, errMsgOK := readPayloadArg(args, 1, nargs)
	if !errMsgOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.RejectPromise(context.Background(), nil, id, errMsg)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-state interface
// ---------------------------------------------------------------------------

// dispatchSetQueryState handles (string,string) -> u64.
func (b *wasmtimeBackend) dispatchSetQueryState(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	key, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	val, valOK := readPayloadArg(args, 1, nargs)
	if !valOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.SetQueryState(context.Background(), nil, key, val)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-handlers interface
// ---------------------------------------------------------------------------

// dispatchRegisterUpdateHandler handles (string) -> u64.
func (b *wasmtimeBackend) dispatchRegisterUpdateHandler(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.RegisterUpdateHandler(context.Background(), nil, name)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchRegisterQueryHandler handles (string) -> u64.
func (b *wasmtimeBackend) dispatchRegisterQueryHandler(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.RegisterQueryHandler(context.Background(), nil, name)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-messaging interface
// ---------------------------------------------------------------------------

// dispatchPollUpdate handles () -> result<string, call-failure>.
//
// This was `-> string`, decoded with extractStringFromSimplePacked, which reads
// the length field and nothing else (cleat#5145, measured on a real Python
// guest): a poll refused in a defer segment (pollUpdateStep's sentinel) arrived
// as the empty string, which the SDK reads as "nothing pending", so the guest ran
// on instead of unwinding. It now finishes through setResultCallOutcome, as
// dispatchCreatePromise does: simpleLayout gives the sentinel for suspended,
// failed{code: 0} for a nonzero errCode, and ok(envelope) otherwise, where the
// empty string still means nothing is pending. found=false packs as 0 and a
// delivery as updateFoundFlag|len<<32, so neither reads as a failure. The packed
// word and the core/Go ABI (ABI.md 2.26c) are unchanged.
func (b *wasmtimeBackend) dispatchPollUpdate(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.DurablePollUpdate(respCtx, nil, 0, hostCallResponseLimit())
	trace := b.traceDispatch()
	out := decodeCallOutcome(packed, resp.bytes(), simpleLayout)
	setResultCallOutcome(results, nresults, out, trace)
	// Success only: abi_code is the returned call-failure's code on a refusal and the status word's code on success (a failed
	// word's low byte is an errCode, not a call-error code); a stop records `stop` and no code (cleat#5145 review).
	trace.recordWordCodeOnOK(out, uint64(packed))
	return nil
}

// dispatchCompleteUpdate handles (string,string,string) -> u64.
func (b *wasmtimeBackend) dispatchCompleteUpdate(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	requestID, requestIDOK := readPayloadArg(args, 0, nargs)
	if !requestIDOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	result, resultOK := readPayloadArg(args, 1, nargs)
	if !resultOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	errMsg, errMsgOK := readPayloadArg(args, 2, nargs)
	if !errMsgOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.DurableCompleteUpdate(context.Background(), nil, requestID, result, errMsg)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchDurableSend handles (string,string,string) -> u64.
func (b *wasmtimeBackend) dispatchDurableSend(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	svc, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	op, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	req, reqOK := readPayloadArg(args, 2, nargs)
	if !reqOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.DurableSend(context.Background(), nil, svc, op, req)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchScheduleInvoke handles (string,string,string,u64) -> u64.
func (b *wasmtimeBackend) dispatchScheduleInvoke(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 4 || b.handler == nil {
		return nil
	}
	svc, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	op, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	req, reqOK := readPayloadArg(args, 2, nargs)
	if !reqOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	delayMs := int64(readU64Arg(args, 3, nargs))
	r := b.handler.DurableScheduleInvoke(context.Background(), nil, svc, op, req, delayMs)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-identity interface
// ---------------------------------------------------------------------------

// dispatchWorkflowID handles () -> string.
func (b *wasmtimeBackend) dispatchWorkflowID(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.WorkflowID(respCtx, nil, 0, hostCallResponseLimit())
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// dispatchRunID handles () -> string.
func (b *wasmtimeBackend) dispatchRunID(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.RunID(respCtx, nil, 0, hostCallResponseLimit())
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// plugin interface
// ---------------------------------------------------------------------------

// dispatchPluginCall handles (string,string,string) -> string.
func (b *wasmtimeBackend) dispatchPluginCall(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	pluginName, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "plugin-call", "pluginName")
	}
	funcName, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "plugin-call", "funcName")
	}
	input, inputOK := readPayloadArg(args, 2, nargs)
	if !inputOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "plugin-call", "input", len(input))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.PluginCall(respCtx, nil, pluginName, funcName, input, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// dispatchPluginCallStreaming handles (string,string,string) -> string.
func (b *wasmtimeBackend) dispatchPluginCallStreaming(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 3 || b.handler == nil {
		return nil
	}
	pluginName, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "plugin-call-streaming", "pluginName")
	}
	funcName, ok := readNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "plugin-call-streaming", "funcName")
	}
	input, inputOK := readPayloadArg(args, 2, nargs)
	if !inputOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "plugin-call-streaming", "input", len(input))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.PluginCallStreaming(respCtx, nil, pluginName, funcName, input, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), durableCallLayout), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-lock interface
// ---------------------------------------------------------------------------

// dispatchAcquireLock handles (string,s64) -> s64.
func (b *wasmtimeBackend) dispatchAcquireLock(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	key, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	ttlMs := int64(readU64Arg(args, 1, nargs))
	r := b.handler.AcquireLock(context.Background(), nil, key, ttlMs)
	setResultS64(results, nresults, r, b.traceDispatch())
	return nil
}

// dispatchReleaseLock handles (string) -> s64.
func (b *wasmtimeBackend) dispatchReleaseLock(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	key, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.ReleaseLock(context.Background(), nil, key)
	setResultS64(results, nresults, r, b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-scope interface
// ---------------------------------------------------------------------------

// dispatchSetScope handles (string,string) -> result<string, call-failure>.
//
// This was `-> string`, decoded with extractStringFromSimplePacked, which reads the length field and nothing else
// (cleat#5145; read from the code, the same defect as poll-update's, which was measured): a set-scope refused in a
// defer segment arrived as the empty string,
// which is also what the first set-scope of a run returns, so the guest ran on
// with a scope it never held. A concurrency-key store failure and a replay
// divergence (both errCode 1) arrived as "" and as the divergence message used
// as the previous scope. It now finishes through setResultCallOutcome, as
// dispatchCreatePromise does, and a bad name is err(failed) code 4 rather than a
// trap. The packed word and the core/Go ABI are unchanged. Its success word has a
// zero low byte and no code to record, so no recordWordCode.
func (b *wasmtimeBackend) dispatchSetScope(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	objType, ok := readOptionalNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "set-scope", "objType")
	}
	instKey, ok := readOptionalNameArg(args, 1, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "set-scope", "instKey")
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.SetScope(respCtx, nil, objType, instKey, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// dispatchGetScope handles () -> scope.
//
// This was (u32,u32,u32,u32) -> u64, the out-pointer shape dispatchAwaitSignals
// replaced for the same reason (cleat#3786). The scope was written into a buffer
// made here and dropped; the guest got the packed word objTypeLen<<32|instKeyLen,
// and the SDK's decoder read bits 0-7 of it as an error code, so a workflow that
// had set a scope and read it back raised a CallError numbered with the length of
// its own instance key.
//
// It returns a bare record rather than a result: reading the scope cannot fail
// and is not a stop site, and a call-failure in the signature would promise a
// refusal the host never produces (TestTheThreeStopSurfacesAgree).
func (b *wasmtimeBackend) dispatchGetScope(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}

	// The object type at offset 0, the instance key straight after it.
	const half = 65536
	buf := make([]byte, 2*half)
	r := uint64(b.handler.GetScope(ctxWithMem(context.Background(), buf), nil, 0, half, half, half))
	objTypeLen := (r >> 32) & 0xFFFFFFFF
	instKeyLen := r & 0xFFFFFFFF
	if objTypeLen > half || instKeyLen > half {
		// Cannot happen: writeResult truncates to the maximum it was offered.
		// Said rather than sliced, so a handler that breaks that fails loudly
		// here instead of panicking on the slice below.
		msg := C.CString(fmt.Sprintf("cleat: get-scope: the host reported a scope of %d + %d bytes in a %d-byte buffer",
			objTypeLen, instKeyLen, half))
		defer C.free(unsafe.Pointer(msg))
		return C.wasmtime_error_new(msg)
	}
	setResultScope(results, nresults, string(buf[:objTypeLen]), string(buf[half:half+instKeyLen]))
	return nil
}

// dispatchUUID handles (string) -> string.
func (b *wasmtimeBackend) dispatchUUID(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	seed, seedOK := readPayloadArg(args, 0, nargs)
	if !seedOK {
		return b.refuseOversizeWithoutAResult("uuid", "seed", len(seed), results, nresults)
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.UUID(respCtx, nil, seed, 0, hostCallResponseLimit())
	response := extractStringFromSimplePacked(packed, resp.bytes())

	setResultString(results, nresults, response, b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-stream-state interface
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// durable-extended-lifecycle interface
// ---------------------------------------------------------------------------

// dispatchRunDetached handles (string,string) -> u64.
//
// The WIT result is a u64, and the deprecated fallback also writes a u64, so
// until cleat#3428 this call type-checked while starting nothing: no trap and no
// error, a zero that reads as success. The word is returned untouched, so a stop
// sentinel (bit 31) reaches the Python SDK's _raise_if_stopped the way it does
// for durable-signal-workflow.
func (b *wasmtimeBackend) dispatchRunDetached(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	name, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithBadParam(results, nresults)
	}
	input, inputOK := readPayloadArg(args, 1, nargs)
	if !inputOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	r := b.handler.RunDetached(context.Background(), nil, name, input)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchDeferPhase handles (bool) -> ().
//
// It reports that the guest has started (true) or finished (false) draining its
// defer table, so the host can mark the events recorded in between. It records no
// event and returns nothing, which is why the fallback was harmless in shape and
// wrong in effect: nothing to type-check, and the mark never reached the host
// (cleat#1155, cleat#1237, cleat#3428).
func (b *wasmtimeBackend) dispatchDeferPhase(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	b.handler.SetDeferPhase(context.Background(), readBoolArg(args, 0, nargs))
	return nil
}

// dispatchContinueAsNewVersioned handles (string,u32) -> u64.
func (b *wasmtimeBackend) dispatchContinueAsNewVersioned(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 2 || b.handler == nil {
		return nil
	}
	input, inputOK := readPayloadArg(args, 0, nargs)
	if !inputOK {
		return b.refuseNameWithBadParam(results, nresults)
	}
	newVersion := int(readU32Arg(args, 1, nargs))
	r := b.handler.ContinueAsNewWithVersion(context.Background(), nil, input, newVersion)
	setResultU64(results, nresults, uint64(r), b.traceDispatch())
	return nil
}

// dispatchSideEffect handles (string) -> string.
func (b *wasmtimeBackend) dispatchSideEffect(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	result, resultOK := readPayloadArg(args, 0, nargs)
	if !resultOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-side-effect", "result", len(result))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.SideEffect(respCtx, nil, result, 0, hostCallResponseLimit())
	// result<string, call-failure>, not a bare string: decodeCallOutcome tests
	// the stop sentinel by mask BEFORE reading any field, so a refusal reaches
	// the component guest as the `suspended` case rather than as a response the
	// service could also have produced. setResultString discarded those bits.
	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// dispatchSideEffectRecorded handles () -> result<side-effect-lookup, call-failure> (cleat#4113).
//
// The status is the low byte of a simple-pack word: 0 a recorded value, 1 an error with its message, sideEffectNotRecorded nothing recorded.
// The stop sentinel is read FIRST like everywhere else. A FRESH lookup in a stopped workflow returns it (stopBeforeNewWork: the value would
// be new work), and so does a debugger's ReplayQuit; a lookup that finds a recorded value, or past the end of a replay, never does.
func (b *wasmtimeBackend) dispatchSideEffectRecorded(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.SideEffectRecorded(respCtx, nil, 0, hostCallResponseLimit())
	trace := b.traceDispatch()
	if uint64(packed)&uint64(callSuspendSentinel) != 0 {
		setResultCallOutcome(results, nresults, callOutcome{suspended: true}, trace)
		return nil
	}
	switch status := byte(uint64(packed) & 0xFF); status {
	case 0:
		setResultSideEffectLookup(results, nresults, true, extractStringFromSimplePacked(packed, resp.bytes()))
	case sideEffectNotRecorded:
		setResultSideEffectLookup(results, nresults, false, "")
	default:
		setResultCallOutcome(results, nresults, callOutcome{failed: true, code: 0, payload: extractStringFromSimplePacked(packed, resp.bytes())}, trace)
	}
	// The status byte is this callback's code, and the two successful variants above unpack the word and dropped it, so the
	// component leg used to see a bare token where the core leg saw `code=2` (cleat#5145). Recorded AFTER the result is
	// written, because the failure branch above sets its own code (0, unclassified) through setResultCallOutcome and
	// would otherwise overwrite this one; the core leg reports the status byte on that branch too, so this restores the
	// parity the comment used to claim.
	trace.recordWordCode(uint64(packed))
	return nil
}

// ---------------------------------------------------------------------------
// durable-fetch interface
// ---------------------------------------------------------------------------

// dispatchFetch handles (string,string,string,string) -> string.
func (b *wasmtimeBackend) dispatchFetch(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 4 || b.handler == nil {
		return nil
	}
	method, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "fetch", "method")
	}
	url, urlOK := readPayloadArg(args, 1, nargs)
	if !urlOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-fetch", "url", len(url))
	}
	headers, headersOK := readPayloadArg(args, 2, nargs)
	if !headersOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-fetch", "headers", len(headers))
	}
	body, bodyOK := readPayloadArg(args, 3, nargs)
	if !bodyOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-fetch", "body", len(body))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.Fetch(respCtx, nil, method, url, headers, body, 0, hostCallResponseLimit())

	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// durable-cron interface
// ---------------------------------------------------------------------------

// extractStringFromSimplePacked decodes the output string from a handler
// result packed by packSimpleResult (memory.go):
//
//	bits 32-63 = written length
//	bits 8-31  = unused
//	bits 0-7   = errCode
//
// This is a different layout from extractStringFromPacked, which decodes
// packDurableCallResult's bits-40-63-for-length layout. ScheduleCron and
// ListCrons (engine/schedules.go) both return packSimpleResult, like most
// string-returning host calls other than the durable-call/plugin-call family
// -- reusing extractStringFromPacked here would right-shift the written
// length by an extra 8 bits and silently return "" for any response under
// 256 bytes. Confirmed against packSimpleResult's actual bit layout; this
// helper is scoped to the two cron dispatchers below rather than changed
// package-wide.
func extractStringFromSimplePacked(packed int64, buf []byte) string {
	r := uint64(packed)
	actualLen := uint32(r >> 32)
	if actualLen > uint32(len(buf)) {
		actualLen = uint32(len(buf))
	}
	return string(buf[:actualLen])
}

// dispatchScheduleCron handles (string,string,string,string) -> string.
func (b *wasmtimeBackend) dispatchScheduleCron(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 4 || b.handler == nil {
		return nil
	}
	workflowName, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-schedule-cron", "workflowName")
	}
	cronExpr, cronExprOK := readPayloadArg(args, 1, nargs)
	if !cronExprOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-schedule-cron", "cronExpr", len(cronExpr))
	}
	timezone, timezoneOK := readPayloadArg(args, 2, nargs)
	if !timezoneOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-schedule-cron", "timezone", len(timezone))
	}
	input, inputOK := readPayloadArg(args, 3, nargs)
	if !inputOK {
		return b.refuseOversizeWithCallFailure(results, nresults, "durable-schedule-cron", "input", len(input))
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.ScheduleCron(respCtx, nil,
		workflowName, cronExpr, timezone, input, 0, hostCallResponseLimit())
	// result<string, call-failure>, not a bare string: decodeCallOutcome tests
	// the stop sentinel by mask BEFORE reading any field, so a refusal reaches
	// the component guest as the `suspended` case rather than as a response the
	// service could also have produced. setResultString discarded those bits.
	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// dispatchDeleteCron handles (string) -> result<_, call-failure>. It was
// (string) -> void until 0.8.0, and a void import has no result slot: DeleteCron's
// errCode and the dispatcher's own refusal word reached no guest (cleat#5176).
// DeleteCron (engine/schedules.go) writes no output buffer, only an errCode via
// packSimpleResult, so a failure carries no text and the ok carries no value --
// hence out.unit. A bad id is err(failed) code 4 rather than a trap, as
// set-scope's bad names became in cleat#5145.
func (b *wasmtimeBackend) dispatchDeleteCron(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if int(nargs) < 1 || b.handler == nil {
		return nil
	}
	scheduleID, ok := readNameArg(args, 0, nargs)
	if !ok {
		return b.refuseNameWithCallFailure(results, nresults, "durable-delete-cron", "scheduleID")
	}
	packed := b.handler.DeleteCron(context.Background(), nil, scheduleID)
	out := decodeCallOutcome(packed, nil, simpleLayout)
	out.unit = true
	setResultCallOutcome(results, nresults, out, b.traceDispatch())
	return nil
}

// dispatchListCrons handles () -> result<string, call-failure>. It was
// `-> string` until 0.8.0 and read the packed word with
// extractStringFromSimplePacked, which drops the errCode ListCrons packs: a
// store failure reached the guest as a successful string holding the refusal
// message (cleat#5177).
func (b *wasmtimeBackend) dispatchListCrons(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}

	resp, respCtx := newResponseBuf(context.Background())
	packed := b.handler.ListCrons(respCtx, nil, 0, hostCallResponseLimit())
	setResultCallOutcome(results, nresults,
		decodeCallOutcome(packed, resp.bytes(), simpleLayout), b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// deprecated fallback
// ---------------------------------------------------------------------------

// dispatchComponentDefault is the deprecated fallback for unregistered functions.
// It returns 0 for all results.
func (b *wasmtimeBackend) dispatchComponentDefault(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	setResultU64(results, nresults, 0, b.traceDispatch())
	return nil
}

// ---------------------------------------------------------------------------
// wasi:clocks/wall-clock and wasi:random/random  (cleat#1410)
// ---------------------------------------------------------------------------

// dispatchWasiWallClockNow handles wasi:clocks/wall-clock#now() -> datetime.
//
// Backed by the same durable clock cleat's own `durable-now` returns, so a
// Python guest's time.time() and its h.now() agree and a replay reproduces
// both. Before this a guest read the HOST's clock: measured, two executions of
// one workflow id with the durable clock pinned returned 1.7895622924e9 and
// 1.7895622951e9 seconds while h.now() returned the pinned value both times.
func (b *wasmtimeBackend) dispatchWasiWallClockNow(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	setResultDatetime(results, nresults, b.handler.Now(context.Background()))
	return nil
}

// dispatchWasiWallClockResolution handles
// wasi:clocks/wall-clock#resolution() -> datetime.
//
// One millisecond, because that is the durable clock's unit. Shadowed rather
// than left to wasmtime for the same reason as now(): the real one reports the
// HOST's resolution, which is a property of the machine a workflow happens to
// be replayed on. A guest that scales a measurement by the reported resolution
// would then compute different numbers on two workers.
func (b *wasmtimeBackend) dispatchWasiWallClockResolution(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	setResultDatetime(results, nresults, 1)
	return nil
}

// dispatchWasiInsecureSeed handles wasi:random/insecure-seed#insecure-seed() -> tuple<u64, u64>: two draws of the workflow's seeded source, so a
// guest that seeds a hash table or a PRNG from it gets the same pair on every replay of the workflow (cleat#4396).
func (b *wasmtimeBackend) dispatchWasiInsecureSeed(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	setResultU64Pair(results, nresults, uint64(b.handler.Random(context.Background())), uint64(b.handler.Random(context.Background())))
	return nil
}

// dispatchWasiRandomU64 handles wasi:random/random#get-random-u64() -> u64.
func (b *wasmtimeBackend) dispatchWasiRandomU64(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	setResultU64(results, nresults, uint64(b.handler.Random(context.Background())), b.traceDispatch())
	return nil
}

// maxWasiRandomBytes bounds get-random-bytes.
//
// A component list is a vec of wasmtime_component_val_t -- one 16-byte val per
// byte returned, not a byte buffer -- so a guest asking for 1 GiB would ask the
// host for 16. The guest supplies the length, so this is a host-side bound on a
// guest-controlled allocation rather than a policy about entropy.
//
// 1 MiB is far above any real use: CPython seeds its Mersenne Twister from
// 2500 bytes and os.urandom callers ask for tens.
const maxWasiRandomBytes = 1 << 20

// dispatchWasiRandomBytes handles
// wasi:random/random#get-random-bytes(len: u64) -> list<u8>.
//
// THIS IS THE ONE THAT MATTERS AND IT IS NOT THE OBVIOUS ONE. CPython seeds
// random.random()'s Mersenne Twister from os.urandom at import, so a guest
// whose get-random-bytes is still live has a non-deterministic
// random.random() -- while get-random-u64, the function that looks like the
// RNG, is shadowed and every check of it passes. Shadowing the scalar alone is
// a slice that compiles, registers, and achieves nothing observable.
//
// The bytes come from the same seeded source as cleat's durable-random, drawn
// eight at a time, so they reproduce on replay for the same reason it does.
func (b *wasmtimeBackend) dispatchWasiRandomBytes(
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if b.handler == nil {
		return nil
	}
	if int(nargs) < 1 {
		return nil
	}
	requested := readU64Arg(args, 0, nargs)
	n := int(requested)
	// `int` is 64-bit here, so a length above 2^63 arrives NEGATIVE rather
	// than large. Both bounds are needed and the negative one is the easy
	// mistake -- `n > max` alone lets 2^63 through as a negative length.
	if n < 0 || n > maxWasiRandomBytes {
		n = maxWasiRandomBytes
		// TRUNCATION IS NEVER SILENT. A short read of an entropy buffer is the
		// kind of thing that behaves for years and then does not, so it is
		// logged even though no real guest reaches it: CPython seeds from 2500
		// bytes and os.urandom callers ask for tens.
		//
		// TRAPPING WOULD BE MORE HONEST AND IS NOT DONE HERE. A callback
		// reports failure by returning a wasmtime_error_t, and no dispatcher
		// in this package has ever returned one -- so it would be the first
		// use of wasmtime_error_new in the tree, with ownership semantics
		// nothing here establishes and no way to exercise it from a real
		// guest. Recorded rather than silently preferred; if a guest is ever
		// found asking for more than this, trap instead of raising the bound.
		slog.Warn("wasi get-random-bytes truncated",
			"requested", requested, "returned", n)
	}
	out := make([]byte, n)
	ctx := context.Background()
	for i := 0; i < n; i += 8 {
		var word [8]byte
		binary.BigEndian.PutUint64(word[:], uint64(b.handler.Random(ctx)))
		copy(out[i:], word[:])
	}
	setResultListU8(results, nresults, out)
	return nil
}

// -- WIT module/function -> cbType map ---------------------------------------

// witTypeMap maps WIT module-name / function-name pairs to their cbType,
// used by registerCleatComponentImports to register each import correctly.
var witTypeMap = map[string]map[string]cbType{
	"cleat:host-calls/durable-call": {
		"durable-call":           cbTypeDurableCallString,
		"durable-call-retry":     cbTypeDurableCallRetry,
		"durable-call-heartbeat": cbTypeDurableCallHeartbeat,
	},
	"cleat:host-calls/durable-sleep": {
		"durable-sleep":  cbTypeDurableSleep,
		"durable-now":    cbTypeNow,
		"durable-random": cbTypeRandom,
		"durable-log":    cbTypeDurableLog,
	},
	"cleat:host-calls/durable-version": {
		"durable-version":     cbTypeVersion,
		"durable-min-version": cbTypeMinVersion,
	},
	"cleat:host-calls/durable-lifecycle": {
		"durable-defer":             cbTypeDurableDefer,
		"durable-continue-as-new":   cbTypeContinueAsNew,
		"durable-poll-cancellation": cbTypePollCancellation,
		"durable-defer-phase":       cbTypeDeferPhase,
	},
	"cleat:host-calls/durable-signals": {
		"durable-await-signals":   cbTypeAwaitSignals,
		"durable-poll-signal":     cbTypePollSignal,
		"durable-signal-workflow": cbTypeSignalWorkflow,
	},
	"cleat:host-calls/durable-children": {
		"durable-child-workflow":              cbTypeChildWorkflow,
		"durable-await-child":                 cbTypeAwaitChild,
		"durable-await-all-children":          cbTypeAwaitAllChildren,
		"durable-poll-child":                  cbTypePollChild,
		"durable-await-any-child":             cbTypeAwaitAnyChild,
		"durable-child-workflow-with-options": cbTypeChildWorkflowWithOptions,
	},
	"cleat:host-calls/durable-promises": {
		"durable-create-promise":  cbTypeCreatePromise,
		"durable-await-promise":   cbTypeAwaitPromise,
		"durable-resolve-promise": cbTypeResolvePromise,
		"durable-reject-promise":  cbTypeRejectPromise,
	},
	"cleat:host-calls/durable-state": {
		"set-query-state": cbTypeSetQueryState,
	},
	"cleat:host-calls/durable-handlers": {
		"durable-register-update-handler": cbTypeRegisterUpdateHandler,
		"durable-poll-update":             cbTypePollUpdate,
		"durable-complete-update":         cbTypeCompleteUpdate,
		"durable-register-query-handler":  cbTypeRegisterQueryHandler,
	},
	"cleat:host-calls/durable-messaging": {
		"durable-send":            cbTypeDurableSend,
		"durable-schedule-invoke": cbTypeScheduleInvoke,
	},
	"cleat:host-calls/durable-identity": {
		"durable-workflow-id": cbTypeWorkflowID,
		"durable-run-id":      cbTypeRunID,
	},
	"cleat:host-calls/plugin": {
		"plugin-call":           cbTypePluginCall,
		"plugin-call-streaming": cbTypePluginCallStreaming,
	},
	"cleat:host-calls/durable-lock": {
		"durable-acquire-lock": cbTypeAcquireLock,
		"durable-release-lock": cbTypeReleaseLock,
	},
	"cleat:host-calls/durable-scope": {
		"set-scope": cbTypeSetScope,
		"get-scope": cbTypeGetScope,
		"uuid":      cbTypeUUID,
	},
	"cleat:host-calls/durable-extended-lifecycle": {
		"continue-as-new-versioned": cbTypeContinueAsNewVersioned,
		"side-effect":               cbTypeSideEffect,
		"side-effect-recorded":      cbTypeSideEffectRecorded,
		"durable-run-detached":      cbTypeRunDetached,
	},
	"cleat:host-calls/durable-fetch": {
		"fetch": cbTypeFetch,
	},
	"cleat:host-calls/durable-cron": {
		"durable-schedule-cron": cbTypeScheduleCron,
		"durable-delete-cron":   cbTypeDeleteCron,
		"durable-list-crons":    cbTypeListCrons,
	},
	"cleat:host-calls/durable-wait": {
		"durable-wait-for-event":           cbTypeWaitForEvent,
		"durable-wait-for-event-resumable": cbTypeWaitForEventResumable,
	},
}

// -- register cleat WIT functions in component linker -------------------------

// wasiDeterminismVersion is the WASI Preview 2 version componentize-py's
// guests import.
//
// IT IS PART OF THE NAME, AND A WRONG ONE FAILS SILENTLY. The linker matches
// the import name EXACTLY, so registering `wasi:clocks/wall-clock@0.2.0`
// against a guest importing `@0.2.9` shadows nothing, returns no error, and
// leaves the guest on the host's real clock -- with every "registration
// succeeded" check passing. That is the empty green cleat#1410 is named after.
//
// It is also a property of the componentize-py BUILD rather than of cleat, so
// a toolchain bump un-shadows a working implementation with nothing failing.
// TestAPythonGuestsWasiImportsAreAllShadowed is what makes that loud: it walks
// a freshly compiled guest's import section and fails if it imports a
// wall-clock or random interface this list does not name.
//
// THE VERSION IS NO LONGER ONLY THIS ONE. It is the default, always registered, but registerWasiDeterminismImports
// now also registers every version the component itself imports (wasiDeterminismVersionsOf), because the pin was a
// property of the componentize-py build and a C# component built with componentize-dotnet imports @0.2.6: its
// DateTime.UtcNow, Random and Guid read the host's real clock and entropy and differed on every replay, with no
// error anywhere. Measured, cleat#4078.
const wasiDeterminismVersion = "@0.2.9"

// wasiDeterminismInterfaces are the WASI interfaces cleat shadows so a
// component guest's clock and entropy are the workflow's rather than the
// host's.
//
// NOT monotonic-clock, deliberately. cleat#1386 measured why: realtime is the
// workflow's and may jump, monotonic is the runtime's and must advance
// smoothly, and a durable-sourced monotonic clock ran 3 GC cycles instead of
// 17 and reached a 256 MB heap against a 32 MB limit. It is also the interface
// whose functions return resource-typed pollables, so leaving it alone is both
// correct and the cheap option -- which is a coincidence worth stating, since
// the cheap reason would otherwise look like the whole reason.
//
// The two `insecure` interfaces are included because CPython does not promise
// which it uses and "insecure" is a statement about entropy quality, not about
// determinism. A guest reaching randomness through either must replay.
var wasiDeterminismInterfaces = map[string]map[string]cbType{
	"wasi:clocks/wall-clock": {
		"now":        cbTypeWasiWallClockNow,
		"resolution": cbTypeWasiWallClockResolution,
	},
	"wasi:random/random": {
		"get-random-bytes": cbTypeWasiRandomBytes,
		"get-random-u64":   cbTypeWasiRandomU64,
	},
	"wasi:random/insecure": {
		"get-insecure-random-bytes": cbTypeWasiRandomBytes,
		"get-insecure-random-u64":   cbTypeWasiRandomU64,
	},
	"wasi:random/insecure-seed": {
		// A tuple<u64, u64>, NOT a u64: registered as cbTypeWasiRandomU64 this trapped every guest that called it with "type mismatch:
		// expected tuple, found u64" (cleat#4396, measured by the probe-insecure fixtures). It was in this table, so it read as shadowed.
		"insecure-seed": cbTypeWasiRandomSeed,
	},
}

// wasiDeterminismImportRE matches an import of one of the shadowed interfaces and captures its version. 0.2.x only: a later
// WASI generation is a different set of function shapes, and shadowing it with 0.2 callbacks would be wrong, not safe.
var wasiDeterminismImportRE = regexp.MustCompile(
	`wasi:(?:clocks/wall-clock|random/random|random/insecure-seed|random/insecure)@(0\.2\.\d+)`)

// wasiDeterminismVersionsOf returns every "@x.y.z" the shadows must be registered under for this component: the
// default, plus each version the component imports one of the shadowed interfaces at. Sorted and distinct.
//
// It reads only the component's own top-level IMPORT sections (id 10). A componentize-py build is ~19 MB nearly all of
// it core modules, and a regexp over that on every execution would cost more than the call it guards, so the section
// table is walked and everything but section 10 is skipped by its length. Registering a version the guest does not
// import is harmless (nothing resolves to it), so this only has to find a superset, never to be exact; bytes that are
// not a component, or a table that does not parse, give the default alone, which is what the engine did before.
func wasiDeterminismVersionsOf(wasmBytes []byte) []string {
	versions := map[string]bool{wasiDeterminismVersion: true}
	// A component is an 8-byte header ("\0asm", version, layer 0x01) and then (id, LEB size, contents) sections.
	if len(wasmBytes) > 8 && string(wasmBytes[:4]) == "\x00asm" && wasmBytes[6] == 0x01 && wasmBytes[7] == 0x00 {
		const componentImportSection = 10
		for pos := 8; pos < len(wasmBytes); {
			id := wasmBytes[pos]
			pos++
			size, n := uleb128(wasmBytes[pos:])
			if n == 0 || size > uint64(len(wasmBytes)-pos-n) {
				break
			}
			pos += n
			if id == componentImportSection {
				for _, m := range wasiDeterminismImportRE.FindAllSubmatch(wasmBytes[pos:pos+int(size)], -1) {
					versions["@"+string(m[1])] = true
				}
			}
			pos += int(size)
		}
	}
	out := make([]string, 0, len(versions))
	for v := range versions {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// uleb128 decodes an unsigned LEB128 and returns the value and the bytes it took (0 if it does not terminate).
func uleb128(b []byte) (uint64, int) {
	var v uint64
	for i := 0; i < len(b) && i < 10; i++ {
		v |= uint64(b[i]&0x7f) << (7 * uint(i))
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

// registerWasiDeterminismImports shadows the WASI interfaces a guest would
// otherwise satisfy from the host's real clock and entropy.
//
// MUST RUN AFTER add_wasip2 AND INSIDE THE allow_shadowing BRACKET. Both are
// already true at the one call site; this comment exists because the ordering
// is invisible at a glance and reversing it produces no error, only a guest
// that keeps the real clock.
func (b *wasmtimeBackend) registerWasiDeterminismImports(linker *C.wasmtime_component_linker_t, versions []string, scope *cbScope) error {
	root := C.wasmtime_component_linker_root(linker)
	if root == nil {
		return fmt.Errorf("component linker root is nil")
	}
	for _, version := range versions {
		for ifaceBase, funcs := range wasiDeterminismInterfaces {
			iface := ifaceBase + version
			nameBytes := []byte(iface)
			var sub *C.wasmtime_component_linker_instance_t
			if err := C.wasmtime_component_linker_instance_add_instance(
				root, (*C.char)(unsafe.Pointer(&nameBytes[0])), C.size_t(len(iface)), &sub); err != nil {
				return fmt.Errorf("shadow %s: %s", iface, componentErrorMessage(err))
			}
			for fnName, fnType := range funcs {
				fnBytes := []byte(fnName)
				// No trace name: these WASI determinism shadows are not host-call
				// identities (cross-sdk-conformance.md §5.4); only
				// registerCleatComponentImports passes a function name.
				cbID := scope.register(b, fnType)
				if err := C.add_func_with_id(
					sub, (*C.char)(unsafe.Pointer(&fnBytes[0])), C.size_t(len(fnName)), C.uintptr_t(cbID)); err != nil {
					return fmt.Errorf("shadow %s.%s: %s", iface, fnName, componentErrorMessage(err))
				}
			}
		}
	}
	return nil
}

// wasiPolicyVersionsOf returns every "@x.y.z" the policy traps must be registered under: the default, plus each version the component imports a
// trapped interface at. A trap registered under a version the guest does not import shadows nothing, so the default alone would leave a guest
// importing @0.2.6 on the real function.
func wasiPolicyVersionsOf(importNames []string) []string {
	versions := map[string]bool{wasiDeterminismVersion: true}
	for _, n := range importNames {
		if i := strings.LastIndex(n, "@"); i >= 0 {
			_, trapped := wasiP2TrapFuncs[n[:i]]
			_, emptied := wasiP2EmptyResults[n[:i]]
			if (trapped || emptied) && wasiP2VersionRE.MatchString(n[i+1:]) {
				versions[n[i:]] = true
			}
		}
	}
	out := make([]string, 0, len(versions))
	for v := range versions {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// registerWasiPolicyTraps is LAYER B of the WASI preview 2 policy: it shadows each wasiP2Fatal interface with an instance whose every function
// traps. The interface names and function lists come from wasi_policy.go (wasiP2TrapFuncs) and no name is spelled here. Same ordering rule as
// registerWasiDeterminismImports: after add_wasip2, inside the allow_shadowing bracket.
func (b *wasmtimeBackend) registerWasiPolicyTraps(linker *C.wasmtime_component_linker_t, versions []string, scope *cbScope) error {
	root := C.wasmtime_component_linker_root(linker)
	if root == nil {
		return fmt.Errorf("component linker root is nil")
	}
	for _, version := range versions {
		for ifaceBase, funcs := range wasiP2EmptyResults {
			iface := ifaceBase + version
			nameBytes := []byte(iface)
			var sub *C.wasmtime_component_linker_instance_t
			if err := C.wasmtime_component_linker_instance_add_instance(
				root, (*C.char)(unsafe.Pointer(&nameBytes[0])), C.size_t(len(iface)), &sub); err != nil {
				return fmt.Errorf("empty %s: %s", iface, componentErrorMessage(err))
			}
			for _, fnName := range funcs {
				fnBytes := []byte(fnName)
				cbID := scope.registerEmptyList(b)
				if err := C.add_func_with_id(
					sub, (*C.char)(unsafe.Pointer(&fnBytes[0])), C.size_t(len(fnName)), C.uintptr_t(cbID)); err != nil {
					return fmt.Errorf("empty %s.%s: %s", iface, fnName, componentErrorMessage(err))
				}
			}
		}
		for ifaceBase, funcs := range wasiP2TrapFuncs {
			iface := ifaceBase + version
			nameBytes := []byte(iface)
			var sub *C.wasmtime_component_linker_instance_t
			if err := C.wasmtime_component_linker_instance_add_instance(
				root, (*C.char)(unsafe.Pointer(&nameBytes[0])), C.size_t(len(iface)), &sub); err != nil {
				return fmt.Errorf("trap %s: %s", iface, componentErrorMessage(err))
			}
			for _, fnName := range funcs {
				fnBytes := []byte(fnName)
				cbID := scope.registerRefusal(b, wasiP2RefusalMessage(ifaceBase, fnName))
				if err := C.add_func_with_id(
					sub, (*C.char)(unsafe.Pointer(&fnBytes[0])), C.size_t(len(fnName)), C.uintptr_t(cbID)); err != nil {
					return fmt.Errorf("trap %s.%s: %s", iface, fnName, componentErrorMessage(err))
				}
			}
		}
	}
	return nil
}

// componentErrorMessage extracts and frees a wasmtime error's message.
func componentErrorMessage(err *C.wasmtime_error_t) string {
	var msg C.wasm_byte_vec_t
	C.get_error_message(err, &msg)
	s := C.GoStringN(msg.data, C.int(msg.size))
	C.wasm_byte_vec_delete(&msg)
	C.wasmtime_error_delete(err)
	return s
}

func (b *wasmtimeBackend) registerCleatComponentImports(linker *C.wasmtime_component_linker_t, scope *cbScope) error {
	root := C.wasmtime_component_linker_root(linker)
	if root == nil {
		return fmt.Errorf("component linker root is nil")
	}
	for witModule, funcs := range wasm.WitToEnvImport {
		nameBytes := []byte(witModule)
		var namePtr *C.char
		if len(nameBytes) > 0 {
			namePtr = (*C.char)(unsafe.Pointer(&nameBytes[0]))
		}
		var sub *C.wasmtime_component_linker_instance_t
		err := C.wasmtime_component_linker_instance_add_instance(root, namePtr, C.size_t(len(witModule)), &sub)
		if err != nil {
			var msg C.wasm_byte_vec_t
			C.get_error_message(err, &msg)
			s := C.GoStringN(msg.data, C.int(msg.size))
			C.wasm_byte_vec_delete(&msg)
			C.wasmtime_error_delete(err)
			return fmt.Errorf("register %s: %s", witModule, s)
		}
		for witFuncName := range funcs {
			// Look up the cbType from witTypeMap, falling back to cbTypeDefault.
			fnType := cbTypeDefault
			if moduleTypes, ok := witTypeMap[witModule]; ok {
				if t, ok := moduleTypes[witFuncName]; ok {
					fnType = t
				}
			}
			fnBytes := []byte(witFuncName)
			var fnPtr *C.char
			if len(fnBytes) > 0 {
				fnPtr = (*C.char)(unsafe.Pointer(&fnBytes[0]))
			}
			cbID := scope.register(b, fnType, witFuncName)
			err := C.add_func_with_id(sub, fnPtr, C.size_t(len(witFuncName)), C.uintptr_t(cbID))
			if err != nil {
				var msg C.wasm_byte_vec_t
				C.get_error_message(err, &msg)
				s := C.GoStringN(msg.data, C.int(msg.size))
				C.wasm_byte_vec_delete(&msg)
				C.wasmtime_error_delete(err)
				return fmt.Errorf("register %s.%s: %s", witModule, witFuncName, s)
			}
		}
	}
	return nil
}

// -- ExecuteComponentCGo ------------------------------------------------------

//go:build cgo

// Every symbol this file defines is only ever called from other _test.go
// files (component_cgo_test.go), so in spirit this is test-only code. It is
// deliberately NOT named *_test.go, though: Go (as of at least 1.26) rejects
// `import "C"` in any _test.go file outright ("use of cgo in test ... not
// supported"), for both `go build` and `go test`. So this file has to be an
// ordinary .go file to be usable at all.
//
// It used to carry the wasmtime_component_cgo tag to stay out of default
// builds. That tag is gone (see component_cgo.go), so these helpers now
// compile into ordinary builds. scripts/check-test-only-code.sh does not
// report them -- staticcheck's U1000 does not see through cgo -- which is
// worth knowing rather than relying on: the detector is blind here, so if
// these helpers ever grow a production caller by accident, nothing will say
// so.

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
// extern wasmtime_error_t *goComponentCallback(
//     void *env, wasmtime_context_t *ctx,
//     wasmtime_component_func_type_t *ty,
//     wasmtime_component_val_t *args, size_t nargs,
//     wasmtime_component_val_t *results, size_t nresults);
//
// // Calls goComponentCallback the way wasmtime does, with a callback-registry id as its host data. The id crosses into C as the integer it is and
// // is cast to the `void *` here: returning it to Go as a pointer is the hazard of cleat#4417, see add_func_with_id in component_callbacks.go. A
// // separate copy because cgo compiles each file's preamble into its own translation unit, so a static function in one is not visible from another.
// static wasmtime_error_t *cgotest_call_component_callback(
//     uintptr_t id, wasmtime_component_val_t *args, size_t nargs, wasmtime_component_val_t *results, size_t nresults) {
//     return goComponentCallback((void *)id, NULL, NULL, args, nargs, results, nresults);
// }
//
// static wasmtime_component_val_t cgotest_make_u64(uint64_t v) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_U64;
//     val.of.u64 = v;
//     return val;
// }
//
// static wasmtime_component_val_t cgotest_make_bool(bool v) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_BOOL;
//     val.of.boolean = v;
//     return val;
// }
//
// static wasmtime_component_val_t cgotest_make_u32(uint32_t v) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_U32;
//     val.of.u32 = v;
//     return val;
// }
//
// static wasmtime_component_val_t cgotest_make_string(const char *s, size_t len) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_STRING;
//     val.of.string.data = (char *)s;
//     val.of.string.size = len;
//     return val;
// }
//
// static uint64_t cgotest_val_get_u64(const wasmtime_component_val_t *v) {
//     if (v->kind == WASMTIME_COMPONENT_U64) { return v->of.u64; }
//     if (v->kind == WASMTIME_COMPONENT_S64) { return (uint64_t)v->of.s64; }
//     return 0;
// }
//
// static const char *cgotest_val_get_string(const wasmtime_component_val_t *v, size_t *len) {
//     if (v->kind == WASMTIME_COMPONENT_STRING) {
//         *len = v->of.string.size;
//         return v->of.string.data;
//     }
//     *len = 0;
//     return NULL;
// }
//
// // Decode a `result<string, call-failure>` the dispatchers write.
// //
// // Returns 0 ok / 1 err(suspended) / 2 err(failed) / -1 for anything that is
// // not one, and fills in whichever payload the case carries. Reading the
// // shape rather than "is it non-nil" is the point: a dispatcher that wrote a
// // bare string, or an `ok` where an `err` belongs, both satisfy non-nil.
// static int cgotest_val_get_call_outcome(const wasmtime_component_val_t *v,
//                                         const char **msg, size_t *msglen,
//                                         uint32_t *code) {
//     *msg = NULL;
//     *msglen = 0;
//     *code = 0;
//     if (v->kind != WASMTIME_COMPONENT_RESULT) { return -1; }
//     const wasmtime_component_val_t *inner = v->of.result.val;
//     if (inner == NULL) { return -1; }
//     if (v->of.result.is_ok) {
//         if (inner->kind != WASMTIME_COMPONENT_STRING) { return -1; }
//         *msg = inner->of.string.data;
//         *msglen = inner->of.string.size;
//         return 0;
//     }
//     if (inner->kind != WASMTIME_COMPONENT_VARIANT) { return -1; }
//     const char *d = inner->of.variant.discriminant.data;
//     size_t dlen = inner->of.variant.discriminant.size;
//     if (dlen == 9 && memcmp(d, "suspended", 9) == 0) { return 1; }
//     if (dlen != 6 || memcmp(d, "failed", 6) != 0) { return -1; }
//     const wasmtime_component_val_t *rec = inner->of.variant.val;
//     if (rec == NULL || rec->kind != WASMTIME_COMPONENT_RECORD) { return -1; }
//     for (size_t i = 0; i < rec->of.record.size; i++) {
//         wasmtime_component_valrecord_entry_t *f = &rec->of.record.data[i];
//         if (f->name.size == 4 && memcmp(f->name.data, "code", 4) == 0) {
//             *code = f->val.of.u32;
//         } else if (f->name.size == 7 && memcmp(f->name.data, "message", 7) == 0) {
//             *msg = f->val.of.string.data;
//             *msglen = f->val.of.string.size;
//         }
//     }
//     return 2;
// }
//
// // Reads a result<_, call-failure> (cleat#5176): 3 = ok with no payload (val is NULL), 1 = err(suspended), 2 = err(failed), -1 for anything
// // else, an ok that carries a value included -- cgotest_val_get_call_outcome rejects a NULL inner for every case, so the unit ok needs its own reader.
// static int cgotest_val_get_unit_outcome(const wasmtime_component_val_t *v,
//                                         const char **msg, size_t *msglen,
//                                         uint32_t *code) {
//     *msg = NULL;
//     *msglen = 0;
//     *code = 0;
//     if (v->kind != WASMTIME_COMPONENT_RESULT) { return -1; }
//     if (v->of.result.is_ok) { return v->of.result.val == NULL ? 3 : -1; }
//     return cgotest_val_get_call_outcome(v, msg, msglen, code);
// }
//
// // Returns 0 ok(resolved) / 1 ok(rejected) / 2 ok(timed-out) / 11 err(suspended)
// // / 12 err(failed) / -1 for anything else. The ok case of
// // result<await-outcome, call-failure> is a VARIANT, not a string, which
// // cgotest_val_get_call_outcome rejects; the err cases are the same shape and go
// // through it.
// static int cgotest_val_get_await_outcome(const wasmtime_component_val_t *v,
//                                          const char **msg, size_t *msglen,
//                                          uint32_t *code) {
//     *msg = NULL;
//     *msglen = 0;
//     *code = 0;
//     if (v->kind != WASMTIME_COMPONENT_RESULT) { return -1; }
//     const wasmtime_component_val_t *inner = v->of.result.val;
//     if (inner == NULL) { return -1; }
//     if (!v->of.result.is_ok) {
//         int r = cgotest_val_get_call_outcome(v, msg, msglen, code);
//         return r == 1 ? 11 : (r == 2 ? 12 : -1);
//     }
//     if (inner->kind != WASMTIME_COMPONENT_VARIANT) { return -1; }
//     const char *d = inner->of.variant.discriminant.data;
//     size_t dlen = inner->of.variant.discriminant.size;
//     const wasmtime_component_val_t *payload = inner->of.variant.val;
//     if (dlen == 9 && memcmp(d, "timed-out", 9) == 0) { return payload == NULL ? 2 : -1; }
//     int kind;
//     if (dlen == 8 && memcmp(d, "resolved", 8) == 0) { kind = 0; }
//     else if (dlen == 8 && memcmp(d, "rejected", 8) == 0) { kind = 1; }
//     else { return -1; }
//     if (payload == NULL || payload->kind != WASMTIME_COMPONENT_STRING) { return -1; }
//     *msg = payload->of.string.data;
//     *msglen = payload->of.string.size;
//     return kind;
// }
//
// // Reads a result<side-effect-lookup, call-failure> (cleat#4113): 0 = recorded(msg),
// // 2 = not-recorded, 11 = err(suspended), 12 = err(failed), -1 = anything else.
// static int cgotest_val_get_side_effect_lookup(const wasmtime_component_val_t *v,
//                                               const char **msg, size_t *msglen,
//                                               uint32_t *code) {
//     *msg = NULL;
//     *msglen = 0;
//     *code = 0;
//     if (v->kind != WASMTIME_COMPONENT_RESULT) { return -1; }
//     const wasmtime_component_val_t *inner = v->of.result.val;
//     if (inner == NULL) { return -1; }
//     if (!v->of.result.is_ok) {
//         int r = cgotest_val_get_call_outcome(v, msg, msglen, code);
//         return r == 1 ? 11 : (r == 2 ? 12 : -1);
//     }
//     if (inner->kind != WASMTIME_COMPONENT_VARIANT) { return -1; }
//     const char *d = inner->of.variant.discriminant.data;
//     size_t dlen = inner->of.variant.discriminant.size;
//     const wasmtime_component_val_t *payload = inner->of.variant.val;
//     if (dlen == 12 && memcmp(d, "not-recorded", 12) == 0) { return payload == NULL ? 2 : -1; }
//     if (dlen == 8 && memcmp(d, "recorded", 8) == 0) {
//         if (payload == NULL || payload->kind != WASMTIME_COMPONENT_STRING) { return -1; }
//         *msg = payload->of.string.data;
//         *msglen = payload->of.string.size;
//         return 0;
//     }
//     return -1;
// }
//
// // Reads two string fields out of a `record{string, string}` (the shape of
// // `scope`, and of the payload inside `signal-outcome.received`). Returns 0 and
// // fills both, or -1 for anything else -- including a bare u64, which is what a
// // dispatcher still returning its packed word writes.
// static int cgotest_record_get_string_pair(const wasmtime_component_val_t *rec,
//                                           const char **s0, size_t *l0,
//                                           const char **s1, size_t *l1) {
//     if (rec == NULL || rec->kind != WASMTIME_COMPONENT_RECORD || rec->of.record.size != 2) { return -1; }
//     const wasmtime_component_valrecord_entry_t *f = rec->of.record.data;
//     if (f[0].val.kind != WASMTIME_COMPONENT_STRING || f[1].val.kind != WASMTIME_COMPONENT_STRING) { return -1; }
//     *s0 = f[0].val.of.string.data;
//     *l0 = f[0].val.of.string.size;
//     *s1 = f[1].val.of.string.data;
//     *l1 = f[1].val.of.string.size;
//     return 0;
// }
//
// // signal-outcome: 0 received (both strings set), 2 timed-out, 11 suspended,
// // 12 failed (s0 = message, code set), -1 anything else.
// static int cgotest_val_get_signal_outcome(const wasmtime_component_val_t *v,
//                                           const char **s0, size_t *l0,
//                                           const char **s1, size_t *l1,
//                                           uint32_t *code) {
//     *s0 = NULL; *l0 = 0; *s1 = NULL; *l1 = 0; *code = 0;
//     if (v->kind != WASMTIME_COMPONENT_RESULT) { return -1; }
//     if (v->of.result.val == NULL) { return -1; }
//     if (!v->of.result.is_ok) {
//         int r = cgotest_val_get_call_outcome(v, s0, l0, code);
//         return r == 1 ? 11 : (r == 2 ? 12 : -1);
//     }
//     const wasmtime_component_val_t *inner = v->of.result.val;
//     if (inner->kind != WASMTIME_COMPONENT_VARIANT) { return -1; }
//     const char *d = inner->of.variant.discriminant.data;
//     size_t dlen = inner->of.variant.discriminant.size;
//     const wasmtime_component_val_t *payload = inner->of.variant.val;
//     if (dlen == 9 && memcmp(d, "timed-out", 9) == 0) { return payload == NULL ? 2 : -1; }
//     if (dlen == 8 && memcmp(d, "received", 8) == 0) {
//         return cgotest_record_get_string_pair(payload, s0, l0, s1, l1) == 0 ? 0 : -1;
//     }
//     return -1;
// }
//
// // scope: a bare record. 0 ok (both strings set), -1 anything else -- including a
// // result wrapper or a u64, which is what a dispatcher in an older shape writes.
// static int cgotest_val_get_scope(const wasmtime_component_val_t *v,
//                                  const char **s0, size_t *l0,
//                                  const char **s1, size_t *l1) {
//     *s0 = NULL; *l0 = 0; *s1 = NULL; *l1 = 0;
//     return cgotest_record_get_string_pair(v, s0, l0, s1, l1) == 0 ? 0 : -1;
// }
import "C"
import (
	"fmt"
	"unsafe"
)

func cgotestMakeStrArgs(strs ...string) (ptr unsafe.Pointer, count int, free func()) {
	vals := make([]C.wasmtime_component_val_t, len(strs))
	frees := make([]unsafe.Pointer, 0, len(strs))
	for i, s := range strs {
		cStr := C.CString(s)
		frees = append(frees, unsafe.Pointer(cStr))
		vals[i] = C.cgotest_make_string(cStr, C.size_t(len(s)))
	}
	if len(vals) == 0 {
		return nil, 0, func() {}
	}
	return unsafe.Pointer(&vals[0]), len(strs), func() {
		for _, p := range frees {
			C.free(p)
		}
	}
}

func cgotestMakeU64Args(vals ...uint64) (ptr unsafe.Pointer, count int, free func()) {
	v := make([]C.wasmtime_component_val_t, len(vals))
	for i, val := range vals {
		v[i] = C.cgotest_make_u64(C.uint64_t(val))
	}
	if len(v) == 0 {
		return nil, 0, func() {}
	}
	return unsafe.Pointer(&v[0]), len(vals), func() {}
}

func cgotestMakeU32Arg(v uint32) unsafe.Pointer {
	p := new(C.wasmtime_component_val_t)
	*p = C.cgotest_make_u32(C.uint32_t(v))
	return unsafe.Pointer(p)
}

func cgotestMakeMixedArgs(args ...any) (ptr unsafe.Pointer, count int, free func()) {
	vals := make([]C.wasmtime_component_val_t, len(args))
	frees := make([]unsafe.Pointer, 0)
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			cStr := C.CString(v)
			frees = append(frees, unsafe.Pointer(cStr))
			vals[i] = C.cgotest_make_string(cStr, C.size_t(len(v)))
		case uint64:
			vals[i] = C.cgotest_make_u64(C.uint64_t(v))
		case uint32:
			vals[i] = C.cgotest_make_u32(C.uint32_t(v))
		case bool:
			vals[i] = C.cgotest_make_bool(C.bool(v))
		}
	}
	if len(vals) == 0 {
		return nil, 0, func() {}
	}
	return unsafe.Pointer(&vals[0]), len(args), func() {
		for _, p := range frees {
			C.free(p)
		}
	}
}

func cgotestAllocResult() unsafe.Pointer {
	return unsafe.Pointer(new(C.wasmtime_component_val_t))
}

// cgotestResultSlotU64 returns a result slot already holding the u64 v, so a test can tell a callback that wrote nothing (the slot still reads
// v) from one that wrote 0 (a zeroed slot cannot).
func cgotestResultSlotU64(v uint64) unsafe.Pointer {
	slot := new(C.wasmtime_component_val_t)
	*slot = C.cgotest_make_u64(C.uint64_t(v))
	return unsafe.Pointer(slot)
}

// cgotestGoComponentCallbackOutcome calls the callback as wasmtime does and returns its trap text, "" for a success. It frees the error.
func cgotestGoComponentCallbackOutcome(cbID uintptr, resultsPtr unsafe.Pointer) string {
	err := cgotestGoComponentCallback(cbID, nil, 0, resultsPtr)
	if err == nil {
		return ""
	}
	return componentErrorMessage(err)
}

func cgotestReadResultU64(r unsafe.Pointer) uint64 {
	return uint64(C.cgotest_val_get_u64((*C.wasmtime_component_val_t)(r)))
}

// cgotestReadResultString returns the string written into a result slot, and
// false when the slot holds no string at all.
func cgotestReadResultString(r unsafe.Pointer) (string, bool) {
	var slen C.size_t
	p := C.cgotest_val_get_string((*C.wasmtime_component_val_t)(r), &slen)
	if p == nil {
		return "", false
	}
	return C.GoStringN(p, C.int(slen)), true
}

func cgotestHasResultString(r unsafe.Pointer) bool {
	var slen C.size_t
	return C.cgotest_val_get_string((*C.wasmtime_component_val_t)(r), &slen) != nil
}

// cgotestReadCallOutcome decodes a result<string, call-failure> written into a
// result slot.
//
// kind is "ok", "suspended", "failed", or "" for a value that is not a result
// at all -- which is what a dispatcher still calling setResultString produces,
// and the reason this returns a kind rather than a bool.
func cgotestReadCallOutcome(r unsafe.Pointer) (kind, payload string, code uint32) {
	var msg *C.char
	var msgLen C.size_t
	var cCode C.uint32_t
	switch C.cgotest_val_get_call_outcome((*C.wasmtime_component_val_t)(r), &msg, &msgLen, &cCode) {
	case 0:
		return "ok", cgotestGoStr(msg, msgLen), 0
	case 1:
		return "suspended", "", 0
	case 2:
		return "failed", cgotestGoStr(msg, msgLen), uint32(cCode)
	}
	return "", "", 0
}

// cgotestReadUnitOutcome decodes a result<_, call-failure> written into a result slot: kind is "ok" (no payload), "suspended" or "failed",
// and "" for a value that is none of them -- an ok carrying a string included, which is what a dispatcher still calling the string writer
// for a unit result would leave.
func cgotestReadUnitOutcome(r unsafe.Pointer) (kind, payload string, code uint32) {
	var msg *C.char
	var msgLen C.size_t
	var cCode C.uint32_t
	switch C.cgotest_val_get_unit_outcome((*C.wasmtime_component_val_t)(r), &msg, &msgLen, &cCode) {
	case 3:
		return "ok", "", 0
	case 1:
		return "suspended", "", 0
	case 2:
		return "failed", cgotestGoStr(msg, msgLen), uint32(cCode)
	}
	return "", "", 0
}

// cgotestReadAwaitOutcome decodes a result<await-outcome, call-failure> written
// into a result slot: kind is "resolved", "rejected", "timed-out", "suspended"
// or "failed", and "" for a value that is not one of those (a dispatcher still
// calling setResultString writes a bare string, which is none of them).
func cgotestReadAwaitOutcome(r unsafe.Pointer) (kind, payload string, code uint32) {
	var msg *C.char
	var msgLen C.size_t
	var cCode C.uint32_t
	switch C.cgotest_val_get_await_outcome((*C.wasmtime_component_val_t)(r), &msg, &msgLen, &cCode) {
	case 0:
		return "resolved", cgotestGoStr(msg, msgLen), 0
	case 1:
		return "rejected", cgotestGoStr(msg, msgLen), 0
	case 2:
		return "timed-out", "", 0
	case 11:
		return "suspended", "", 0
	case 12:
		return "failed", cgotestGoStr(msg, msgLen), uint32(cCode)
	}
	return "", "", 0
}

// cgotestReadSideEffectLookup decodes a result<side-effect-lookup, call-failure>: kind is "recorded", "not-recorded", "suspended" or
// "failed", and "" for a value that is none of them (a dispatcher writing a bare string or a packed u64).
func cgotestReadSideEffectLookup(r unsafe.Pointer) (kind, payload string, code uint32) {
	var msg *C.char
	var msgLen C.size_t
	var cCode C.uint32_t
	switch C.cgotest_val_get_side_effect_lookup((*C.wasmtime_component_val_t)(r), &msg, &msgLen, &cCode) {
	case 0:
		return "recorded", cgotestGoStr(msg, msgLen), 0
	case 2:
		return "not-recorded", "", 0
	case 11:
		return "suspended", "", 0
	case 12:
		return "failed", cgotestGoStr(msg, msgLen), uint32(cCode)
	}
	return "", "", 0
}

// cgotestReadSignalOutcome reads a `result<signal-outcome, call-failure>` out of
// a result slot: kind is "received", "timed-out", "suspended" or "failed", and ""
// for a value that is none of them (a dispatcher still writing its packed u64).
func cgotestReadSignalOutcome(r unsafe.Pointer) (kind, name, payload string, code uint32) {
	var s0, s1 *C.char
	var l0, l1 C.size_t
	var cCode C.uint32_t
	switch C.cgotest_val_get_signal_outcome((*C.wasmtime_component_val_t)(r), &s0, &l0, &s1, &l1, &cCode) {
	case 0:
		return "received", cgotestGoStr(s0, l0), cgotestGoStr(s1, l1), 0
	case 2:
		return "timed-out", "", "", 0
	case 11:
		return "suspended", "", "", 0
	case 12:
		return "failed", cgotestGoStr(s0, l0), "", uint32(cCode)
	}
	return "", "", "", 0
}

// cgotestReadScope reads the `scope` record out of a result slot; ok is false for
// anything else.
func cgotestReadScope(r unsafe.Pointer) (ok bool, objectType, instanceKey string) {
	var s0, s1 *C.char
	var l0, l1 C.size_t
	if C.cgotest_val_get_scope((*C.wasmtime_component_val_t)(r), &s0, &l0, &s1, &l1) != 0 {
		return false, "", ""
	}
	return true, cgotestGoStr(s0, l0), cgotestGoStr(s1, l1)
}

func cgotestGoStr(p *C.char, n C.size_t) string {
	if p == nil {
		return ""
	}
	return C.GoStringN(p, C.int(n))
}

func (b *wasmtimeBackend) cgotestDispatchStr(method int, argsPtr unsafe.Pointer, nargs int, resultPtr unsafe.Pointer) error {
	dispatch := map[int]func(*C.wasmtime_component_val_t, C.size_t, *C.wasmtime_component_val_t, C.size_t) *C.wasmtime_error_t{
		0:  b.dispatchDurableCallString,
		1:  b.dispatchDurableCallRetry,
		2:  b.dispatchDurableCallHeartbeat,
		3:  b.dispatchDurableDefer,
		4:  b.dispatchChildWorkflow,
		5:  b.dispatchCreatePromise,
		6:  b.dispatchPluginCall,
		7:  b.dispatchSetScope,
		10: b.dispatchPollCancellation,
		11: b.dispatchWorkflowID,
		12: b.dispatchRunID,
		13: b.dispatchUUID,
		14: b.dispatchSideEffect,
		15: b.dispatchFetch,
		17: b.dispatchAwaitChild,
		18: b.dispatchAwaitAllChildren,
		26: b.dispatchPollChild,
		27: b.dispatchAwaitAnyChild,
		19: b.dispatchPluginCallStreaming,
		20: b.dispatchChildWorkflowWithOptions,
		22: b.dispatchAwaitPromise,
		23: b.dispatchPollSignal,
		28: b.dispatchAwaitSignals,
		29: b.dispatchGetScope,
		30: b.dispatchSideEffectRecorded,
		31: b.dispatchPollUpdate,
		32: b.dispatchDeleteCron,
		33: b.dispatchListCrons,
	}[method]
	// A missing key yields a nil func value, and calling it segfaults rather
	// than failing a test. The map has had gaps since the durable-state family
	// was removed (IMPROVEMENT-PLAN 3.216) and it will have more whenever a
	// dispatcher goes; an unknown method must be an error, not a crash.
	if dispatch == nil {
		return fmt.Errorf("cgotestDispatchStr: no dispatcher for method %d", method)
	}
	err := dispatch((*C.wasmtime_component_val_t)(argsPtr), C.size_t(nargs), (*C.wasmtime_component_val_t)(resultPtr), 1)
	if err != nil {
		var msg C.wasm_byte_vec_t
		C.wasmtime_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return fmt.Errorf("dispatch error: %s", s)
	}
	return nil
}

func (b *wasmtimeBackend) cgotestDispatchU64(method int, argsPtr unsafe.Pointer, nargs int, resultPtr unsafe.Pointer) error {
	dispatch := map[int]func(*C.wasmtime_component_val_t, C.size_t, *C.wasmtime_component_val_t, C.size_t) *C.wasmtime_error_t{
		0:  b.dispatchDurableSleep,
		1:  b.dispatchNow,
		2:  b.dispatchRandom,
		3:  b.dispatchVersion,
		4:  b.dispatchMinVersion,
		5:  b.dispatchDurableLog,
		6:  b.dispatchContinueAsNew,
		7:  b.dispatchResolvePromise,
		8:  b.dispatchRejectPromise,
		9:  b.dispatchSetQueryState,
		10: b.dispatchDurableSend,
		15: b.dispatchAcquireLock,
		16: b.dispatchReleaseLock,
		17: b.dispatchSignalWorkflow,
		19: b.dispatchScheduleInvoke,
		20: b.dispatchRegisterUpdateHandler,
		21: b.dispatchRegisterQueryHandler,
		22: b.dispatchContinueAsNewVersioned,
		25: b.dispatchComponentDefault,
		26: b.dispatchRunDetached,
		27: b.dispatchDeferPhase,
	}[method]
	// The same nil guard as cgotestDispatchStr, which this helper LACKED until
	// 2026-09-06 while the comment on the other one claimed the rule for both.
	// A gap in this map segfaulted instead of failing: removing
	// cleat_reply_to_signal (index 18) for IMPROVEMENT-PLAN 3.220 crashed the
	// test binary, which silently truncated the engine package to 676 of 2978
	// tests and read as "4 failures". A crash in a test helper does not fail
	// one test, it stops measuring.
	if dispatch == nil {
		return fmt.Errorf("cgotestDispatchU64: no dispatcher for method %d", method)
	}
	err := dispatch((*C.wasmtime_component_val_t)(argsPtr), C.size_t(nargs), (*C.wasmtime_component_val_t)(resultPtr), 1)
	if err != nil {
		var msg C.wasm_byte_vec_t
		C.wasmtime_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return fmt.Errorf("dispatch error: %s", s)
	}
	return nil
}

// cgotestGoComponentCallback invokes the callback exactly as wasmtime does,
// taking the registry id rather than a pointer.
//
// It takes a uintptr and casts in C for the same reason add_func_with_id does
// in component_callbacks.go: the id is a token, and spelling it as a Go
// unsafe.Pointer, or receiving it from C as one, is both a vet finding and an
// invalid Go pointer in a pointer-typed slot (cleat#4417). Callers used to
// write unsafe.Pointer(id) at each call site, which put four copies of that in
// the test file.
func cgotestGoComponentCallback(cbID uintptr, argsPtr unsafe.Pointer, nargs int, resultsPtr unsafe.Pointer) *C.wasmtime_error_t {
	return C.cgotest_call_component_callback(C.uintptr_t(cbID), (*C.wasmtime_component_val_t)(argsPtr), C.size_t(nargs), (*C.wasmtime_component_val_t)(resultsPtr), 1)
}

// payloadDispatchOutcome is what cgotestDispatchPayload saw: the trap text if the dispatcher trapped, else the result read as the kind the
// dispatcher answers in.
type payloadDispatchOutcome struct {
	Trap     string // non-empty when the dispatcher returned a wasmtime error (a refusal of an import with no result to carry it)
	CallKind string // "ok" | "suspended" | "failed" for a result<string, call-failure>
	Payload  string // the call-failure message, the ok payload, or a bare string result
	Code     uint32 // the call-failure classification
	U64      uint64 // the word a u64-returning dispatcher answered
}

// cgotestDispatchPayload runs one component dispatcher BY NAME with mixed arguments and reads its result as `answers`: "call" for
// result<string, call-failure>, "u64", or "string". It exists for cleat#4130's per-site bound, where the 28 dispatchers differ in argument layout
// and answer kind and the string-only harness above reaches fewer than half of them.
func (b *wasmtimeBackend) cgotestDispatchPayload(name, answers string, args ...any) (payloadDispatchOutcome, error) {
	table := map[string]func(*C.wasmtime_component_val_t, C.size_t, *C.wasmtime_component_val_t, C.size_t) *C.wasmtime_error_t{
		"dispatchDurableCallString":        b.dispatchDurableCallString,
		"dispatchDurableCallRetry":         b.dispatchDurableCallRetry,
		"dispatchDurableCallHeartbeat":     b.dispatchDurableCallHeartbeat,
		"dispatchDurableLog":               b.dispatchDurableLog,
		"dispatchDurableDefer":             b.dispatchDurableDefer,
		"dispatchContinueAsNew":            b.dispatchContinueAsNew,
		"dispatchAwaitSignals":             b.dispatchAwaitSignals,
		"dispatchSignalWorkflow":           b.dispatchSignalWorkflow,
		"dispatchChildWorkflow":            b.dispatchChildWorkflow,
		"dispatchAwaitAnyChild":            b.dispatchAwaitAnyChild,
		"dispatchAwaitAllChildren":         b.dispatchAwaitAllChildren,
		"dispatchChildWorkflowWithOptions": b.dispatchChildWorkflowWithOptions,
		"dispatchResolvePromise":           b.dispatchResolvePromise,
		"dispatchRejectPromise":            b.dispatchRejectPromise,
		"dispatchSetQueryState":            b.dispatchSetQueryState,
		"dispatchCompleteUpdate":           b.dispatchCompleteUpdate,
		"dispatchDurableSend":              b.dispatchDurableSend,
		"dispatchScheduleInvoke":           b.dispatchScheduleInvoke,
		"dispatchPluginCall":               b.dispatchPluginCall,
		"dispatchPluginCallStreaming":      b.dispatchPluginCallStreaming,
		"dispatchUUID":                     b.dispatchUUID,
		"dispatchRunDetached":              b.dispatchRunDetached,
		"dispatchContinueAsNewVersioned":   b.dispatchContinueAsNewVersioned,
		"dispatchSideEffect":               b.dispatchSideEffect,
		"dispatchFetch":                    b.dispatchFetch,
		"dispatchScheduleCron":             b.dispatchScheduleCron,
		"dispatchWaitForEvent":             b.dispatchWaitForEvent,
		"dispatchWaitForEventResumable":    b.dispatchWaitForEventResumable,
	}
	dispatch := table[name]
	if dispatch == nil {
		return payloadDispatchOutcome{}, fmt.Errorf("cgotestDispatchPayload: no dispatcher %q", name)
	}
	argsPtr, nargs, free := cgotestMakeMixedArgs(args...)
	defer free()
	resultPtr := cgotestAllocResult()
	var out payloadDispatchOutcome
	if err := dispatch((*C.wasmtime_component_val_t)(argsPtr), C.size_t(nargs), (*C.wasmtime_component_val_t)(resultPtr), 1); err != nil {
		var msg C.wasm_byte_vec_t
		C.wasmtime_error_message(err, &msg)
		out.Trap = C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return out, nil
	}
	switch answers {
	case "call":
		out.CallKind, out.Payload, out.Code = cgotestReadCallOutcome(resultPtr)
	case "u64":
		out.U64 = cgotestReadResultU64(resultPtr)
	case "string":
		out.Payload, _ = cgotestReadResultString(resultPtr)
	default:
		return out, fmt.Errorf("cgotestDispatchPayload: unknown answer kind %q", answers)
	}
	return out, nil
}

// cgotestReleaseComponent deletes the reference a test took with acquireComponent.
func cgotestReleaseComponent(c *C.wasmtime_component_t) { C.wasmtime_component_delete(c) }

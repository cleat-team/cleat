//go:build cgo

// This file (plus component_callbacks.go and cgo_test_helpers.go) calls the
// wasmtime Component Model C API directly via cgo, using types like
// wasmtime_component_val_t that github.com/bytecodealliance/wasmtime-go/v51
// does not expose through its Go bindings (the module's Component Model Go
// bindings cover types and the linker, not runtime component_val_t values;
// engine/wasmtimeinc/README.md records why the headers are still vendored).
//
// So these files need a `-I` to wasmtime's C headers, and cgo has no way to
// point one at another module: `${SRCDIR}` in a #cgo directive expands to
// *this* file's own directory, never to an imported module's, and the module
// cache path varies with GOMODCACHE. That is why the headers are vendored at
// engine/wasmtimeinc (see its README) -- vendoring is what makes the -I below
// expressible, and it is the whole reason this path can be a plain `cgo`
// build rather than an opt-in tag.
//
// It used to be an opt-in tag, wasmtime_component_cgo, and that was the
// defect: no build, CI job, Makefile or Dockerfile set it, so every build got
// the stub, and every Component Model guest -- which in practice means every
// Python workflow -- fell through to the hand-rolled decomposition path in
// backend_wasmtime.go, where componentize-py output stops at `undefined
// element: out of bounds table access` instantiating instance 52. The code
// here was correct the whole time; nothing compiled it. Same shape as §1.5,
// where a working execution fence reached no deployment for weeks because it
// sat behind a build tag the shipped image did not set. See IMPROVEMENT-PLAN
// §2.72 and §1.5/§2.28.
//
// No extra CGO_LDFLAGS is needed: wasmtime-go's own ffi.go already declares
// `#cgo LDFLAGS: -L${SRCDIR}/build/<platform> -lwasmtime ...`, and cgo LDFLAGS
// from every cgo-using package in the import graph are combined at final link
// time, so linking against libwasmtime "just works" once wasmtime-go itself is
// imported. That is also why wasmtime_headers_test.go exists: the headers here
// must describe the same library that link step pulls in, so they are diffed
// against the module on every test run rather than trusted to stay in step.

package engine

// #cgo CFLAGS: -I${SRCDIR}/wasmtimeinc
// #include <wasmtime.h>
// #include <wasmtime/component/component.h>
// #include <wasmtime/component/linker.h>
// #include <wasmtime/component/instance.h>
// #include <wasmtime/component/func.h>
// #include <wasmtime/component/val.h>
// #include <stdlib.h>
// #include <string.h>
//
// static wasmtime_component_val_t make_component_val_u32(uint32_t v) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_U32;
//     val.of.u32 = v;
//     return val;
// }
//
// static uint64_t component_val_get_u64(const wasmtime_component_val_t *v) {
//     if (v->kind == WASMTIME_COMPONENT_U64) { return v->of.u64; }
//     if (v->kind == WASMTIME_COMPONENT_S64) { return (uint64_t)v->of.s64; }
//     return 0;
// }
//
// static bool component_val_get_bool(const wasmtime_component_val_t *v) {
//     if (v->kind == WASMTIME_COMPONENT_BOOL) { return v->of.boolean; }
//     return false;
// }
//
// static uint32_t component_val_get_u32(const wasmtime_component_val_t *v) {
//     if (v->kind == WASMTIME_COMPONENT_U32) { return v->of.u32; }
//     if (v->kind == WASMTIME_COMPONENT_S32) { return (uint32_t)v->of.s32; }
//     return 0;
// }
//
// // Extract string data and length from a component val.
// // Returns pointer to string data (owned by wasmtime), sets *len.
// static const char *component_val_get_string(const wasmtime_component_val_t *v,
//     size_t *len) {
//     if (v->kind == WASMTIME_COMPONENT_STRING) {
//         *len = v->of.string.size;
//         return v->of.string.data;
//     }
//     *len = 0;
//     return NULL;
// }
//
// static void component_val_set_u64(wasmtime_component_val_t *v, uint64_t val) {
//     v->kind = WASMTIME_COMPONENT_U64;
//     v->of.u64 = val;
// }
//
// // The WIT's `s64` is a different component type from `u64`, and wasmtime
// // checks a callback's result against the declared type: a u64 where the
// // function says s64 traps with "type mismatch: expected s64, found u64".
// static void component_val_set_s64(wasmtime_component_val_t *v, int64_t val) {
//     v->kind = WASMTIME_COMPONENT_S64;
//     v->of.s64 = val;
// }
//
// static wasmtime_component_val_t make_component_val_string(const char *s, size_t len) {
//     wasmtime_component_val_t val;
//     val.kind = WASMTIME_COMPONENT_STRING;
//     val.of.string.data = (char *)s;
//     val.of.string.size = len;
//     return val;
// }
//
// // ---- result<string, call-failure> -------------------------------------
// //
// // Three constructors for the one WIT type that carries a host call's
// // outcome (python-sdk/wit/cleat.wit, interface `outcomes`). A stop and a
// // failure are cases here rather than values of the response string, which
// // is the whole point: no response a service can return produces one.
// //
// // Every name and every payload is heap-allocated with the C allocator, and
// // it is REQUIRED, not a preference. wasmtime FREES these -- so static
// // storage would be a free() of a string literal, which is a crash rather
// // than a saving.
// //
// // The header does not say so; wasmtime's source does. In
// // crates/c-api/src/component/linker.rs (v44.0.0, the version wasmtime-go v44
// // links) the callback's results are a Vec<wasmtime_component_val_t> that
// // wasmtime converts BY REFERENCE and then drops at end of scope:
// //
// //     for (rust_val, c_val) in std::iter::zip(rets, c_rets) {
// //         *rust_val = Val::from(&c_val);
// //     }
// //
// // wasmtime_component_val_t is a #[repr(C, u8)] enum whose String arm is a
// // wasm_name_t and whose Result/Variant arms hold Option<Box<Self>> -- a Rust
// // Box, not a raw pointer -- so that drop is RECURSIVE through of.result.val,
// // the discriminant and the record entries. wasmtime_component_val_delete is
// // literally ManuallyDrop::drop of the same value, which is why nothing in
// // engine/ needing to call it is not a leak.
// //
// // This comment previously said the opposite -- "a deliberate choice of the
// // leak over the crash" -- and that setResultString had leaked a C.CString
// // per call since it was written. Both were wrong. Measured from the outside
// // as well: a 4 MiB response body is not retained across 80 executions
// // (IMPROVEMENT-PLAN 3.110), and the fixed-size allocations are freed by the
// // same recursive drop in the same instant.
// // Aborts rather than returning NULL, and that is the point of it existing.
// // A NULL return reaches wasmtime as discriminant.data = NULL alongside
// // discriminant.size = 9, which is a nine-byte read from address zero inside
// // wasmtime's own lowering rather than a clean stop at the allocation. An
// // allocation failure here is unrecoverable either way -- the callback has no
// // way to report one, since its error channel is a wasmtime_error_t it would
// // also have to allocate -- so the only choice is where it becomes visible.
// static char *cleat_dup(const char *s, size_t len) {
//     char *out = (char *)malloc(len + 1);
//     if (out == NULL) { abort(); }
//     memcpy(out, s, len);
//     out[len] = 0;
//     return out;
// }
//
// // ---- wasi:clocks/wall-clock and wasi:random/random --------------------
// //
// // cleat#1410. These two shapes are why that issue was retitled: the seam on
// // the component linker already existed, and the values could not be built.
// //
// // OWNERSHIP, and it is the opposite of what "leak it, wasmtime reads it
// // later" would suggest -- see the long note below on
// // component_val_set_call_ok. wasmtime converts a callback's results BY
// // REFERENCE and then DROPS them, recursively, through the record entries
// // and the list elements. So every buffer here is C-allocator heap because
// // wasmtime frees it; static storage would be a free() of a literal.
//
// // datetime { seconds: u64, nanoseconds: u32 }
// //
// // The same construction as component_val_set_call_failed's {code, message}
// // record one nesting level down -- no variant and no result around it.
// static void component_val_set_datetime(wasmtime_component_val_t *v,
//                                        uint64_t seconds, uint32_t nanos) {
//     static const char seconds_name[] = "seconds";
//     static const char nanos_name[] = "nanoseconds";
//
//     wasmtime_component_valrecord_entry_t *fields =
//         (wasmtime_component_valrecord_entry_t *)malloc(2 * sizeof(*fields));
//     if (fields == NULL) { abort(); }   // dereferenced on the next line
//     fields[0].name.data = cleat_dup(seconds_name, sizeof(seconds_name) - 1);
//     fields[0].name.size = sizeof(seconds_name) - 1;
//     fields[0].val.kind = WASMTIME_COMPONENT_U64;
//     fields[0].val.of.u64 = seconds;
//     fields[1].name.data = cleat_dup(nanos_name, sizeof(nanos_name) - 1);
//     fields[1].name.size = sizeof(nanos_name) - 1;
//     fields[1].val.kind = WASMTIME_COMPONENT_U32;
//     fields[1].val.of.u32 = nanos;
//
//     v->kind = WASMTIME_COMPONENT_RECORD;
//     v->of.record.size = 2;
//     v->of.record.data = fields;
// }
//
// // tuple<u64, u64>
// //
// // wasi:random/insecure-seed returns one, and a u64 where the component expects a tuple traps with "type mismatch: expected tuple, found
// // u64" (cleat#4396). Same ownership as every other result here: wasmtime drops the tuple's elements and its vec recursively, so both are
// // C-allocator heap.
// static void component_val_set_u64_pair(wasmtime_component_val_t *v, uint64_t a, uint64_t b) {
//     wasmtime_component_val_t *items =
//         (wasmtime_component_val_t *)malloc(2 * sizeof(*items));
//     if (items == NULL) { abort(); }   // dereferenced on the next line
//     items[0].kind = WASMTIME_COMPONENT_U64;
//     items[0].of.u64 = a;
//     items[1].kind = WASMTIME_COMPONENT_U64;
//     items[1].of.u64 = b;
//
//     v->kind = WASMTIME_COMPONENT_TUPLE;
//     v->of.tuple.size = 2;
//     v->of.tuple.data = items;
// }
//
// // list<u8>
// //
// // A component list is a vec of wasmtime_component_val_t, not a byte buffer:
// // one full val per byte, each tagged WASMTIME_COMPONENT_U8. That is 16 bytes
// // of host memory per guest byte, which is why get-random-bytes is bounded by
// // its caller rather than trusting the guest's length.
// static void component_val_set_list_u8(wasmtime_component_val_t *v,
//                                       const uint8_t *bytes, size_t len) {
//     v->kind = WASMTIME_COMPONENT_LIST;
//     v->of.list.size = len;
//     if (len == 0) {
//         // A zero-length list still needs a non-NULL data pointer only if
//         // wasmtime dereferences it; it does not, and malloc(0) may return
//         // NULL legitimately. Set it explicitly rather than leaving whatever
//         // malloc returned.
//         v->of.list.data = NULL;
//         return;
//     }
//     wasmtime_component_val_t *elems =
//         (wasmtime_component_val_t *)malloc(len * sizeof(*elems));
//     if (elems == NULL) { abort(); }   // dereferenced in the loop
//     for (size_t i = 0; i < len; i++) {
//         elems[i].kind = WASMTIME_COMPONENT_U8;
//         elems[i].of.u8 = bytes[i];
//     }
//     v->of.list.data = elems;
// }
//
// // ok(response)
// //
// // PRECONDITION: `s` must be C-allocator storage, and ownership passes to
// // `v` -- this does NOT copy. The comment above says "every name and every
// // payload is heap-allocated with the C allocator"; the NAMES are, via
// // cleat_dup, but the payload half of that invariant is enforced by the Go
// // caller passing C.CString, not by anything here. A later caller handing
// // this a literal or a Go pointer breaks it with nothing in this file to
// // catch it.
// static void component_val_set_call_ok(wasmtime_component_val_t *v,
//                                       const char *s, size_t len) {
//     wasmtime_component_val_t inner;
//     inner.kind = WASMTIME_COMPONENT_STRING;
//     inner.of.string.data = (char *)s;
//     inner.of.string.size = len;
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = true;
//     v->of.result.val = wasmtime_component_val_new(&inner);
// }
//
// // ok(_): the success of a WIT `result<_, call-failure>`, which carries no
// // payload (cleat#5176). The NULL `val` is the shape component_val_set_await_outcome
// // gives `timed-out`, a variant case with no payload. Nothing is allocated.
// static void component_val_set_call_ok_unit(wasmtime_component_val_t *v) {
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = true;
//     v->of.result.val = NULL;
// }
//
// // 1 if the function's declared result is a WIT `result<...>`, 0 if it is
// // anything else, -1 if it has no result at all. The type is the GUEST'S: a
// // dynamically-typed host function is checked against the component that
// // imports it only when it returns, so this is the one place a host can see
// // which signature the component was built against (cleat#3425).
// static int component_func_result_is_result(const wasmtime_component_func_type_t *ty) {
//     wasmtime_component_valtype_t r;
//     if (!wasmtime_component_func_type_result(ty, &r)) { return -1; }
//     int is_result = (r.kind == WASMTIME_COMPONENT_VALTYPE_RESULT);
//     wasmtime_component_valtype_delete(&r);
//     return is_result;
// }
//
// // ok(await-outcome): the three ways a wait on a promise ends (cleat#3425).
// // `kind` 0 = resolved(s), 1 = rejected(s), 2 = timed-out (no payload).
// //
// // PRECONDITION on `s`: as component_val_set_call_ok's -- C-allocator storage,
// // ownership passes to `v`, not copied here. Ignored for kind 2.
// static void component_val_set_await_outcome(wasmtime_component_val_t *v,
//                                             int kind,
//                                             const char *s, size_t len) {
//     static const char resolved_name[] = "resolved";
//     static const char rejected_name[] = "rejected";
//     static const char timed_out_name[] = "timed-out";
//
//     wasmtime_component_val_t variant;
//     variant.kind = WASMTIME_COMPONENT_VARIANT;
//     if (kind == 2) {
//         variant.of.variant.discriminant.data =
//             cleat_dup(timed_out_name, sizeof(timed_out_name) - 1);
//         variant.of.variant.discriminant.size = sizeof(timed_out_name) - 1;
//         variant.of.variant.val = NULL;
//     } else {
//         const char *name = (kind == 1) ? rejected_name : resolved_name;
//         size_t name_len = (kind == 1) ? sizeof(rejected_name) - 1
//                                       : sizeof(resolved_name) - 1;
//         wasmtime_component_val_t payload;
//         payload.kind = WASMTIME_COMPONENT_STRING;
//         payload.of.string.data = (char *)s;
//         payload.of.string.size = len;
//         variant.of.variant.discriminant.data = cleat_dup(name, name_len);
//         variant.of.variant.discriminant.size = name_len;
//         variant.of.variant.val = wasmtime_component_val_new(&payload);
//     }
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = true;
//     v->of.result.val = wasmtime_component_val_new(&variant);
// }
//
// // ok(side-effect-lookup): whether the history holds the value of a side effect (cleat#4113).
// // `found` != 0 = recorded(s); otherwise not-recorded (no payload).
// //
// // PRECONDITION on `s`: as component_val_set_call_ok's -- C-allocator storage,
// // ownership passes to `v`, not copied here. Ignored when `found` is 0.
// static void component_val_set_side_effect_lookup(wasmtime_component_val_t *v,
//                                                  int found,
//                                                  const char *s, size_t len) {
//     static const char recorded_name[] = "recorded";
//     static const char not_recorded_name[] = "not-recorded";
//
//     wasmtime_component_val_t variant;
//     variant.kind = WASMTIME_COMPONENT_VARIANT;
//     if (!found) {
//         variant.of.variant.discriminant.data =
//             cleat_dup(not_recorded_name, sizeof(not_recorded_name) - 1);
//         variant.of.variant.discriminant.size = sizeof(not_recorded_name) - 1;
//         variant.of.variant.val = NULL;
//     } else {
//         wasmtime_component_val_t payload;
//         payload.kind = WASMTIME_COMPONENT_STRING;
//         payload.of.string.data = (char *)s;
//         payload.of.string.size = len;
//         variant.of.variant.discriminant.data =
//             cleat_dup(recorded_name, sizeof(recorded_name) - 1);
//         variant.of.variant.discriminant.size = sizeof(recorded_name) - 1;
//         variant.of.variant.val = wasmtime_component_val_new(&payload);
//     }
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = true;
//     v->of.result.val = wasmtime_component_val_new(&variant);
// }
//
// // A record of two string fields, as a value. The names are literals; the two
// // strings follow component_val_set_call_ok's precondition (C-allocator
// // storage, ownership passes to the record, not copied here).
// static wasmtime_component_val_t component_val_string_pair(
//     const char *name0, size_t name0_len, const char *s0, size_t s0_len,
//     const char *name1, size_t name1_len, const char *s1, size_t s1_len) {
//     wasmtime_component_valrecord_entry_t *fields =
//         (wasmtime_component_valrecord_entry_t *)malloc(2 * sizeof(*fields));
//     if (fields == NULL) { abort(); }   // dereferenced on the next line
//     fields[0].name.data = cleat_dup(name0, name0_len);
//     fields[0].name.size = name0_len;
//     fields[0].val.kind = WASMTIME_COMPONENT_STRING;
//     fields[0].val.of.string.data = (char *)s0;
//     fields[0].val.of.string.size = s0_len;
//     fields[1].name.data = cleat_dup(name1, name1_len);
//     fields[1].name.size = name1_len;
//     fields[1].val.kind = WASMTIME_COMPONENT_STRING;
//     fields[1].val.of.string.data = (char *)s1;
//     fields[1].val.of.string.size = s1_len;
//
//     wasmtime_component_val_t record;
//     record.kind = WASMTIME_COMPONENT_RECORD;
//     record.of.record.size = 2;
//     record.of.record.data = fields;
//     return record;
// }
//
// // 1 if the function's declared result is a record, 0 if it is anything else,
// // -1 if it has no result. See component_func_result_is_result.
// static int component_func_result_is_record(const wasmtime_component_func_type_t *ty) {
//     wasmtime_component_valtype_t r;
//     if (!wasmtime_component_func_type_result(ty, &r)) { return -1; }
//     int is_record = (r.kind == WASMTIME_COMPONENT_VALTYPE_RECORD);
//     wasmtime_component_valtype_delete(&r);
//     return is_record;
// }
//
// // ok(signal-outcome): how a wait for signals ended (cleat#3786).
// // `timed_out` != 0 is the payload-less case; otherwise received({name, payload}).
// //
// // PRECONDITION on `name` and `payload`: as component_val_set_call_ok's `s`.
// // Ignored when `timed_out` is set.
// static void component_val_set_signal_outcome(wasmtime_component_val_t *v,
//                                              int timed_out,
//                                              const char *name, size_t name_len,
//                                              const char *payload, size_t payload_len) {
//     static const char received_name[] = "received";
//     static const char timed_out_name[] = "timed-out";
//     static const char f_name[] = "name";
//     static const char f_payload[] = "payload";
//
//     wasmtime_component_val_t variant;
//     variant.kind = WASMTIME_COMPONENT_VARIANT;
//     if (timed_out) {
//         variant.of.variant.discriminant.data =
//             cleat_dup(timed_out_name, sizeof(timed_out_name) - 1);
//         variant.of.variant.discriminant.size = sizeof(timed_out_name) - 1;
//         variant.of.variant.val = NULL;
//     } else {
//         wasmtime_component_val_t record = component_val_string_pair(
//             f_name, sizeof(f_name) - 1, name, name_len,
//             f_payload, sizeof(f_payload) - 1, payload, payload_len);
//         variant.of.variant.discriminant.data =
//             cleat_dup(received_name, sizeof(received_name) - 1);
//         variant.of.variant.discriminant.size = sizeof(received_name) - 1;
//         variant.of.variant.val = wasmtime_component_val_new(&record);
//     }
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = true;
//     v->of.result.val = wasmtime_component_val_new(&variant);
// }
//
// // The virtual object scope as a `scope` record, `{object-type, instance-key}`
// // (cleat#3786). Not wrapped in a result: get-scope cannot fail or be stopped.
// //
// // PRECONDITION on `object_type` and `instance_key`: as component_val_set_call_ok's `s`.
// static void component_val_set_scope(wasmtime_component_val_t *v,
//                                     const char *object_type, size_t object_type_len,
//                                     const char *instance_key, size_t instance_key_len) {
//     static const char f_object_type[] = "object-type";
//     static const char f_instance_key[] = "instance-key";
//
//     *v = component_val_string_pair(
//         f_object_type, sizeof(f_object_type) - 1, object_type, object_type_len,
//         f_instance_key, sizeof(f_instance_key) - 1, instance_key, instance_key_len);
// }
//
// // err(call-failure.suspended) -- the defer-segment stop. No payload: there
// // is nothing to say beyond "do not do this, unwind".
// static void component_val_set_call_suspended(wasmtime_component_val_t *v) {
//     static const char name[] = "suspended";
//     wasmtime_component_val_t variant;
//     variant.kind = WASMTIME_COMPONENT_VARIANT;
//     variant.of.variant.discriminant.data = cleat_dup(name, sizeof(name) - 1);
//     variant.of.variant.discriminant.size = sizeof(name) - 1;
//     variant.of.variant.val = NULL;
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = false;
//     v->of.result.val = wasmtime_component_val_new(&variant);
// }
//
// // err(call-failure.failed({code, message}))
// //
// // PRECONDITION on `msg`: as component_val_set_call_ok's `s` -- C-allocator
// // storage, ownership passes to `v`, not copied here.
// static void component_val_set_call_failed(wasmtime_component_val_t *v,
//                                           uint32_t code,
//                                           const char *msg, size_t msglen) {
//     static const char variant_name[] = "failed";
//     static const char code_name[] = "code";
//     static const char message_name[] = "message";
//
//     wasmtime_component_valrecord_entry_t *fields =
//         (wasmtime_component_valrecord_entry_t *)malloc(2 * sizeof(*fields));
//     if (fields == NULL) { abort(); }   // dereferenced on the next line
//     fields[0].name.data = cleat_dup(code_name, sizeof(code_name) - 1);
//     fields[0].name.size = sizeof(code_name) - 1;
//     fields[0].val.kind = WASMTIME_COMPONENT_U32;
//     fields[0].val.of.u32 = code;
//     fields[1].name.data = cleat_dup(message_name, sizeof(message_name) - 1);
//     fields[1].name.size = sizeof(message_name) - 1;
//     fields[1].val.kind = WASMTIME_COMPONENT_STRING;
//     fields[1].val.of.string.data = (char *)msg;
//     fields[1].val.of.string.size = msglen;
//
//     wasmtime_component_val_t record;
//     record.kind = WASMTIME_COMPONENT_RECORD;
//     record.of.record.size = 2;
//     record.of.record.data = fields;
//
//     wasmtime_component_val_t variant;
//     variant.kind = WASMTIME_COMPONENT_VARIANT;
//     variant.of.variant.discriminant.data =
//         cleat_dup(variant_name, sizeof(variant_name) - 1);
//     variant.of.variant.discriminant.size = sizeof(variant_name) - 1;
//     variant.of.variant.val = wasmtime_component_val_new(&record);
//     v->kind = WASMTIME_COMPONENT_RESULT;
//     v->of.result.is_ok = false;
//     v->of.result.val = wasmtime_component_val_new(&variant);
// }
//
// // Read a `run-outcome` the guest returned from its `run` export.
// // Returns 0 completed / 1 suspended / 2 failed / -1 for anything else, and
// // sets *out to the payload when the case carries one.
// static int component_val_get_run_outcome(const wasmtime_component_val_t *v,
//                                          const char **out, size_t *outlen) {
//     *out = NULL;
//     *outlen = 0;
//     if (v->kind != WASMTIME_COMPONENT_VARIANT) { return -1; }
//     const char *d = v->of.variant.discriminant.data;
//     size_t dlen = v->of.variant.discriminant.size;
//     const wasmtime_component_val_t *payload = v->of.variant.val;
//     if (payload != NULL && payload->kind == WASMTIME_COMPONENT_STRING) {
//         *out = payload->of.string.data;
//         *outlen = payload->of.string.size;
//     }
//     if (dlen == 9 && memcmp(d, "completed", 9) == 0) { return 0; }
//     if (dlen == 9 && memcmp(d, "suspended", 9) == 0) { return 1; }
//     if (dlen == 6 && memcmp(d, "failed", 6) == 0) { return 2; }
//     return -1;
// }
//
// static void get_error_message(wasmtime_error_t *err, wasm_byte_vec_t *msg) {
//     wasmtime_error_message(err, msg);
// }
//
// static wasmtime_error_t *component_compile(
//     wasm_engine_t *engine, uint8_t *buf, size_t len,
//     wasmtime_component_t **out) {
//     return wasmtime_component_new(engine, buf, len, out);
// }
//
// static wasmtime_context_t *store_context(void *ctx_ptr) {
//     return (wasmtime_context_t *)ctx_ptr;
// }
//
//// // Trampoline for cleat host functions.
// extern wasmtime_error_t *goComponentCallback(
//     void *env, wasmtime_context_t *ctx,
//     wasmtime_component_func_type_t *ty,
//     wasmtime_component_val_t *args, size_t nargs,
//     wasmtime_component_val_t *results, size_t nresults);
import "C"
import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// -- engine ptr access -------------------------------------------------------
func getEnginePtr(engine *wasmtime.Engine) *C.wasm_engine_t {
	return (*C.wasm_engine_t)(*(*unsafe.Pointer)(unsafe.Pointer(engine)))
}

// -- component compilation ---------------------------------------------------
func componentCompile(engine *wasmtime.Engine, wasmBytes []byte) (*C.wasmtime_component_t, error) {
	var ptr *C.wasmtime_component_t
	var bufPtr *C.uint8_t
	if len(wasmBytes) > 0 {
		bufPtr = (*C.uint8_t)(unsafe.Pointer(&wasmBytes[0]))
	}
	err := C.component_compile(getEnginePtr(engine), bufPtr, C.size_t(len(wasmBytes)), &ptr)
	if err != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return nil, fmt.Errorf("component compile: %s", s)
	}
	return ptr, nil
}

// componentImportNames returns the top-level import names of a compiled component, read with wasmtime's own type API and not a byte scan: an
// import is whatever the runtime will try to link, which is the thing the WASI policy has to judge. Every extern the API hands out is deleted.
// wasmtime 51 changed the out-parameter of the *_nth calls from a wasmtime_component_item_t it filled in to a wasmtime_component_extern_t * it
// allocates, owned by the caller (wasmtime-go v51's own itemNth does the same); only the name is read here, so the extern is deleted unread.
func componentImportNames(engine *wasmtime.Engine, component *C.wasmtime_component_t) ([]string, error) {
	ty := C.wasmtime_component_type(component)
	if ty == nil {
		return nil, fmt.Errorf("component type is unavailable")
	}
	defer C.wasmtime_component_type_delete(ty)
	eng := getEnginePtr(engine)
	n := int(C.wasmtime_component_type_import_count(ty, eng))
	names := make([]string, 0, n)
	for i := 0; i < n; i++ {
		var namePtr *C.char
		var nameLen C.size_t
		var ext *C.wasmtime_component_extern_t
		if !C.wasmtime_component_type_import_nth(ty, eng, C.size_t(i), &namePtr, &nameLen, &ext) {
			return nil, fmt.Errorf("component import %d of %d could not be read", i, n)
		}
		names = append(names, C.GoStringN(namePtr, C.int(nameLen)))
		C.wasmtime_component_extern_delete(ext)
	}
	return names, nil
}

// checkWasiPreview2Policy is LAYER A of the WASI preview 2 policy (wasi_policy.go, cleat#1381): it refuses a component that imports a wasi:
// interface the table does not list, at instantiation and before anything is linked, naming the interface. It fails CLOSED when the imports
// cannot be read. It returns the import names so Layer B can register its traps at the versions this guest imports.
func checkWasiPreview2Policy(engine *wasmtime.Engine, component *C.wasmtime_component_t) ([]string, error) {
	names, err := componentImportNames(engine, component)
	if err != nil {
		return nil, NewPermanentError("wasi-policy", "", fmt.Errorf("cannot judge a component whose imports cannot be read: %w", err))
	}
	if err := wasiP2Refusal(names); err != nil {
		return nil, err
	}
	return names, nil
}

// -- component linker --------------------------------------------------------
func componentLinkerNew(engine *wasmtime.Engine) *C.wasmtime_component_linker_t {
	return C.wasmtime_component_linker_new(getEnginePtr(engine))
}

// -- component instantiation -------------------------------------------------
func componentInstantiate(
	linker *C.wasmtime_component_linker_t, store wasmtime.Storelike,
	component *C.wasmtime_component_t,
) (*C.wasmtime_component_instance_t, error) {
	var inst C.wasmtime_component_instance_t
	err := C.wasmtime_component_linker_instantiate(linker, C.store_context(unsafe.Pointer(store.Context())), component, &inst)
	if err != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return nil, fmt.Errorf("component instantiate: %s", s)
	}
	out := new(C.wasmtime_component_instance_t)
	*out = inst
	return out, nil
}

// -- component export lookup -------------------------------------------------
func componentGetFunc(
	instance *C.wasmtime_component_instance_t, store wasmtime.Storelike, name string,
) (*C.wasmtime_component_func_t, error) {
	ctxPtr := store.Context()
	nameBytes := []byte(name)
	var namePtr *C.char
	if len(nameBytes) > 0 {
		namePtr = (*C.char)(unsafe.Pointer(&nameBytes[0]))
	}
	exportIdx := C.wasmtime_component_instance_get_export_index(instance, C.store_context(unsafe.Pointer(ctxPtr)), nil, namePtr, C.size_t(len(name)))
	if exportIdx == nil {
		return nil, fmt.Errorf("component export %q not found", name)
	}
	defer C.wasmtime_component_export_index_delete(exportIdx)
	var fn C.wasmtime_component_func_t
	if !C.wasmtime_component_instance_get_func(instance, C.store_context(unsafe.Pointer(ctxPtr)), exportIdx, &fn) {
		return nil, fmt.Errorf("component export %q not a function", name)
	}
	out := new(C.wasmtime_component_func_t)
	*out = fn
	return out, nil
}

// -- component func call (string ABI) ----------------------------------------
func componentCall(
	fn *C.wasmtime_component_func_t, store wasmtime.Storelike,
	input string,
) (string, error) {
	ctx := C.store_context(unsafe.Pointer(store.Context()))
	cInput := C.CString(input)
	defer C.free(unsafe.Pointer(cInput))
	args := [1]C.wasmtime_component_val_t{
		C.make_component_val_string(cInput, C.size_t(len(input))),
	}
	var result C.wasmtime_component_val_t
	result.kind = C.WASMTIME_COMPONENT_STRING
	// Ours to release. `result` is embedder storage, which is exactly the case
	// wasmtime_component_val_delete documents itself for -- "should only be
	// used when the embedder owns the pointer `value` itself" (val.h). Nothing
	// released it before, so every call through here retained its result
	// string.
	//
	// Safe on the error path, and not by luck: Go zeroes `result` at
	// declaration, so a call that fails without writing leaves data=NULL and
	// size=0 and the delete frees nothing.
	defer C.wasmtime_component_val_delete(&result)
	err := C.wasmtime_component_func_call(fn, ctx, &args[0], 1, &result, 1)
	if err != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return "", fmt.Errorf("component call: %s", s)
	}
	var resultLen C.size_t
	resultData := C.component_val_get_string(&result, &resultLen)
	if resultData == nil {
		return "", nil
	}
	return C.GoStringN(resultData, C.int(resultLen)), nil
}

// runOutcomeKind is what the guest's `run` export said it did with the segment.
type runOutcomeKind int

const (
	runOutcomeCompleted runOutcomeKind = iota
	runOutcomeSuspended
	runOutcomeUnrecognised
	// runOutcomeFailed is the guest's workflow body having raised (cleat#3433).
	// Appended after runOutcomeUnrecognised rather than before it so no existing
	// value moves.
	runOutcomeFailed
)

// moduleNotFoundHint is appended to a component run's failure when the guest
// raised ModuleNotFoundError (cleat#4356). A componentize-py component carries
// only the modules that were imported when it was built, so a module a workflow
// imports for the first time inside a function body can be absent at run time.
// The guest's own text names the module but not that cause, and no reading of
// the workflow's source shows it. Moving the import to the top level makes the
// build see it, and a module that cannot be included then fails the build, which
// says so. The wording agrees with the Python SDK's vet warning
// (python-sdk/cleat_sdk/vet.py, WARN_FUNCTION_IMPORT).
const moduleNotFoundHint = " (hint: the module was not imported when the component was built, " +
	"so it may not be in the component; import it at the top level of the workflow module)"

// withModuleNotFoundHint returns guestText unchanged unless the guest raised
// ModuleNotFoundError, in which case it returns guestText followed by
// moduleNotFoundHint. The guest's text is always the verbatim prefix: the hint
// is an addition, never a replacement.
//
// "Raised" is read from the text's own shape: the Python entry wrapper writes a
// failure as "<type name>: <message>", or just "<type name>" when the message is
// empty (python-sdk/cleat_sdk/entry.py). Matching that prefix, rather than the
// name anywhere in the text, keeps the hint off a workflow that catches a
// ModuleNotFoundError and re-raises something else around it.
func withModuleNotFoundHint(guestText string) string {
	const kind = "ModuleNotFoundError"
	if guestText != kind && !strings.HasPrefix(guestText, kind+":") {
		return guestText
	}
	return guestText + moduleNotFoundHint
}

// componentCallRun calls the world's `run` export and decodes its `run-outcome`.
//
// The outcome used to be a string, with a suspension spelled as the literal
// "__CLEAT_SUSPEND__" and compared verbatim. That comparison is gone: a
// suspension is a case of the return type now, so no result a workflow can
// produce is one. See python-sdk/wit/cleat.wit.
func componentCallRun(
	fn *C.wasmtime_component_func_t, store wasmtime.Storelike, input string,
) (runOutcomeKind, string, error) {
	ctx := C.store_context(unsafe.Pointer(store.Context()))
	cInput := C.CString(input)
	defer C.free(unsafe.Pointer(cInput))
	args := [1]C.wasmtime_component_val_t{
		C.make_component_val_string(cInput, C.size_t(len(input))),
	}
	var result C.wasmtime_component_val_t
	// Ours to release, same contract as componentCall above, and it matters
	// more here: a `run-outcome` is a VARIANT, so the value owns its
	// discriminant buffer, its payload buffer, and the
	// wasmtime_component_val_new pointer behind of.variant.val -- three
	// allocations per execution where the bare string this replaced owned one.
	//
	// Ordering: every return below copies out with C.GoStringN before the
	// deferred delete runs, so no returned Go string points into freed memory.
	// Measured over 300 executions with a stability assertion on the result --
	// a use-after-free here shows up as a result that changes between
	// identical runs, not as a crash. See IMPROVEMENT-PLAN 3.110.
	defer C.wasmtime_component_val_delete(&result)
	if err := C.wasmtime_component_func_call(fn, ctx, &args[0], 1, &result, 1); err != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return runOutcomeUnrecognised, "", fmt.Errorf("component call: %s", s)
	}

	// `result` is not deleted, here or in componentRunDeferred, and that is the
	// same open ownership question the constructors above carry -- in the other
	// direction. This one is the highest-frequency instance: a completed
	// workflow's `run-outcome` carries a lifted string, once per execution.
	// Deliberate rather than overlooked; see IMPROVEMENT-PLAN 3.110.
	var payload *C.char
	var payloadLen C.size_t
	switch C.component_val_get_run_outcome(&result, &payload, &payloadLen) {
	case 0:
		if payload == nil {
			return runOutcomeCompleted, "", nil
		}
		return runOutcomeCompleted, C.GoStringN(payload, C.int(payloadLen)), nil
	case 1:
		return runOutcomeSuspended, "", nil
	case 2:
		if payload == nil {
			return runOutcomeFailed, "", nil
		}
		return runOutcomeFailed, C.GoStringN(payload, C.int(payloadLen)), nil
	}
	return runOutcomeUnrecognised, "", fmt.Errorf(
		"the guest's run export returned a value that is not a run-outcome variant")
}

// componentRunDeferred calls the world's `run-deferred` export and returns how
// many defer bodies ran.
//
// The Component Model counterpart of deferRunnerExport. The caller brackets it
// with setDeferDrain, exactly as runGuestDefersAfterSuspend does for a core
// module -- see componentRunGuestDefersAfterSuspend.
func componentRunDeferred(
	fn *C.wasmtime_component_func_t, store wasmtime.Storelike,
) (uint32, error) {
	ctx := C.store_context(unsafe.Pointer(store.Context()))
	var result C.wasmtime_component_val_t
	// A no-op today -- run-deferred returns u32 and a scalar owns nothing --
	// and here anyway so all three call sites carry the same discipline. The
	// day this export's return type grows a payload, the leak arrives without
	// anyone editing this function.
	defer C.wasmtime_component_val_delete(&result)
	if err := C.wasmtime_component_func_call(fn, ctx, nil, 0, &result, 1); err != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(err, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(err)
		return 0, fmt.Errorf("component run-deferred: %s", s)
	}
	return uint32(C.component_val_get_u32(&result)), nil
}

// -- callback registry -------------------------------------------------------

// cbType identifies what signature the callback should expect.
type cbType int

const (
	cbTypeDefault cbType = iota // deprecated fallback - returns 0

	// durable-call interface
	cbTypeDurableCallString    // (string,string,string) -> string
	cbTypeDurableCallRetry     // (string,string,string,u64,u64,u64,u64,string) -> string
	cbTypeDurableCallHeartbeat // (string,string,string,u64) -> string

	// durable-sleep interface
	cbTypeDurableSleep // (u64) -> u64
	cbTypeNow          // () -> u64
	cbTypeRandom       // () -> u64

	// wasi:clocks/wall-clock and wasi:random/random, shadowed so a Python
	// guest's time.time(), random.random() and os.urandom() come from the
	// durable clock and the seeded source rather than the host's real ones.
	// cleat#1410. Registered on the component linker only: a core-module guest
	// reaches these through preview1, which engine/wasi_policy.go covers.
	cbTypeWasiWallClockNow        // () -> datetime
	cbTypeWasiWallClockResolution // () -> datetime
	cbTypeWasiRandomU64           // () -> u64
	cbTypeWasiRandomBytes         // (u64) -> list<u8>
	cbTypeWasiRandomSeed          // () -> tuple<u64, u64>  (wasi:random/insecure-seed)
	cbTypeDurableLog              // (string) -> u64

	// durable-version interface
	cbTypeVersion    // () -> u64
	cbTypeMinVersion // () -> u64

	// durable-lifecycle interface
	cbTypeDurableDefer     // (string) -> result<string, call-failure>
	cbTypeContinueAsNew    // (string) -> u64
	cbTypePollCancellation // () -> string
	cbTypeDeferPhase       // (bool) -> ()

	// durable-signals interface
	cbTypeAwaitSignals // (string,u64) -> result<signal-outcome, call-failure>
	cbTypePollSignal   // (string) -> string
	// cbTypeSendSignalAndWait and cbTypeReplyToSignal were here until
	// 2026-09-06 (IMPROVEMENT-PLAN 3.220). Removing them shifts every later
	// value in this iota, which is safe because the numbers never leave Go:
	// the C side receives an opaque env handle and goComponentCallback looks
	// the entry up with lookupCB. Nothing serialises a cbType.
	cbTypeSignalWorkflow // (string,string,string) -> u64

	// durable-children interface
	cbTypeChildWorkflow            // (string,string) -> string
	cbTypeAwaitChild               // (string) -> result<string, call-failure>
	cbTypeAwaitAllChildren         // (string) -> result<string, call-failure>
	cbTypePollChild                // (string) -> string
	cbTypeAwaitAnyChild            // (string) -> result<string, call-failure>
	cbTypeChildWorkflowWithOptions // (string,string,u64,u64,string) -> string

	// durable-promises interface
	cbTypeCreatePromise  // (string[,u64]) -> result<string, call-failure>
	cbTypeAwaitPromise   // (string,u64) -> result<await-outcome, call-failure>
	cbTypeResolvePromise // (string,string) -> u64
	cbTypeRejectPromise  // (string,string) -> u64

	// durable-wait interface (cleat#4539)
	cbTypeWaitForEvent          // (string,string,string,string,u64) -> result<string, call-failure>
	cbTypeWaitForEventResumable // (string,string,string,string,u64,u64,u64) -> result<string, call-failure>

	// durable-state interface
	cbTypeSetQueryState // (string,string) -> u64

	// durable-handlers interface
	cbTypeRegisterUpdateHandler // (string) -> u64
	// cbTypeRegisterQueryHandler was removed in cleat#4108.
	cbTypePollUpdate     // () -> result<string, call-failure>
	cbTypeCompleteUpdate // (string,string,string) -> u64

	// durable-messaging interface
	cbTypeDurableSend    // (string,string,string) -> u64
	cbTypeScheduleInvoke // (string,string,string,u64) -> u64

	// durable-identity interface
	cbTypeWorkflowID // () -> string
	cbTypeRunID      // () -> string

	// plugin interface
	cbTypePluginCall          // (string,string,string) -> string
	cbTypePluginCallStreaming // (string,string,string) -> string

	// durable-lock interface
	cbTypeAcquireLock // (string,s64) -> s64
	cbTypeReleaseLock // (string) -> s64

	// durable-scope interface
	cbTypeSetScope // (string,string) -> result<string, call-failure>
	cbTypeGetScope // () -> scope
	cbTypeUUID     // (string) -> string

	// durable-stream-state interface

	// durable-extended-lifecycle interface
	cbTypeContinueAsNewVersioned // (string,u32) -> u64
	cbTypeSideEffect             // (string) -> string
	cbTypeSideEffectRecorded     // () -> result<side-effect-lookup, call-failure>
	cbTypeRunDetached            // (string,string) -> u64

	// durable-fetch interface
	cbTypeFetch // (string,string,string,string) -> string

	// durable-cron interface
	cbTypeScheduleCron // (string,string,string,string) -> string
	cbTypeDeleteCron   // (string) -> result<_, call-failure>; this was void until 0.8.0, which left the host's errCode no slot (cleat#5176)
	cbTypeListCrons    // () -> result<string, call-failure>; the errCode was discarded until 0.8.0 (cleat#5177)
)

type cbEntry struct {
	backend *wasmtimeBackend
	typ     cbType
	name    string
	// refusal, when set, makes the callback trap with this text instead of dispatching: a WASI preview 2 function the policy refuses
	// (wasiP2TrapFuncs, cleat#1381). It is checked before the cbType switch, so a refused function needs no case there.
	refusal string
	// emptyList, when set, answers the call with an empty list and dispatches nothing: wasi:filesystem/preopens get-directories, which a guest's libc
	// calls on its first path operation and which cleat answers "no directories" whatever the WasiConfig says (wasiP2EmptyResults).
	emptyList bool
}

// cbRegistry maps the id each linked host function carries (as its C env pointer) to the backend and callback type that serve it.
//
// IDS ARE MINTED FROM A COUNTER AND NEVER FROM THE MAP'S SIZE. They used to be len(entries)+1, which was only unique because nothing was ever
// removed: with entries {1,2,3}, removing 1 makes the next id 3 and overwrites a LIVE entry, so the callback that id belongs to would be
// served by another execution's backend. An execution now removes its own entries (cbScope), so the id must not depend on how many are left.
// A removed id is never reused, which also means a callback that somehow fired after its execution ended finds nothing and not a stranger.
var cbRegistry = struct {
	sync.Mutex
	entries map[uintptr]cbEntry
	next    uintptr
}{entries: make(map[uintptr]cbEntry)}

// registerCB adds one entry and returns its id. An execution registers through a cbScope, which remembers the ids so it can remove them.
func registerCB(b *wasmtimeBackend, typ cbType, names ...string) uintptr {
	cbRegistry.Lock()
	defer cbRegistry.Unlock()
	cbRegistry.next++
	id := cbRegistry.next
	var name string
	if len(names) != 0 && b.traceSession() != nil {
		name = names[0]
	}
	cbRegistry.entries[id] = cbEntry{backend: b, typ: typ, name: name}
	return id
}

// cbScope is the set of registry entries ONE execution registered, so that execution can remove exactly those and no other's (cleat#4257).
// Before it, nothing ever removed an entry: every component execution kept its per-execution backend, and with it the whole execution
// session, reachable from this package-level map for the life of the process (57 entries per execution on a minimal guest).
//
// It is not safe for concurrent use and does not need to be: an execution registers its imports on one goroutine before the guest runs.
type cbScope struct {
	ids []uintptr
}

func (sc *cbScope) register(b *wasmtimeBackend, typ cbType, names ...string) uintptr {
	id := registerCB(b, typ, names...)
	sc.ids = append(sc.ids, id)
	return id
}

// registerEmptyList registers a callback that answers with an empty list, whatever the backend is attached to.
func (sc *cbScope) registerEmptyList(b *wasmtimeBackend) uintptr {
	cbRegistry.Lock()
	cbRegistry.next++
	id := cbRegistry.next
	cbRegistry.entries[id] = cbEntry{backend: b, typ: cbTypeDefault, emptyList: true}
	cbRegistry.Unlock()
	sc.ids = append(sc.ids, id)
	return id
}

// registerRefusal registers a callback that traps with msg when called, whatever the backend is attached to.
func (sc *cbScope) registerRefusal(b *wasmtimeBackend, msg string) uintptr {
	cbRegistry.Lock()
	cbRegistry.next++
	id := cbRegistry.next
	cbRegistry.entries[id] = cbEntry{backend: b, typ: cbTypeDefault, refusal: msg}
	cbRegistry.Unlock()
	sc.ids = append(sc.ids, id)
	return id
}

// release removes every entry this scope registered. It must run AFTER nothing can call back: the linker, the store and the component are
// released by the execution's own defers, so the scope's release is deferred FIRST and therefore runs LAST. Calling it earlier would leave a
// live instance whose callbacks find no entry. goComponentCallback now answers that with a trap naming the id (cleat#4259). It used to answer
// with a success that wrote no results: a callback with a result then failed in wasmtime with an anonymous type mismatch that named
// nothing, and a callback with no result could succeed silently (read from the code, UNMEASURED). The counts are in the PR body, dated.
func (sc *cbScope) release() {
	if len(sc.ids) == 0 {
		return
	}
	cbRegistry.Lock()
	defer cbRegistry.Unlock()
	for _, id := range sc.ids {
		delete(cbRegistry.entries, id)
	}
	sc.ids = nil
}

func lookupCB(id uintptr) cbEntry {
	cbRegistry.Lock()
	defer cbRegistry.Unlock()
	return cbRegistry.entries[id]
}

// -- Go helper functions for reading/writing component vals ------------------

// argPtr returns a pointer to the i-th component val in the args array.
func argPtr(args *C.wasmtime_component_val_t, i int) *C.wasmtime_component_val_t {
	return (*C.wasmtime_component_val_t)(unsafe.Add(unsafe.Pointer(args), uintptr(i)*unsafe.Sizeof(*args)))
}

// readStrArg returns the i-th argument as a Go string, or "" if out of range.
func readStrArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) string {
	if int(nargs) <= i {
		return ""
	}
	a := argPtr(args, i)
	var slen C.size_t
	sdata := C.component_val_get_string(a, &slen)
	if sdata == nil {
		return ""
	}
	return C.GoStringN(sdata, C.int(slen))
}

// readU64Arg returns the i-th argument as a uint64, or 0 if out of range.
// Handles both WASMTIME_COMPONENT_U64 and WASMTIME_COMPONENT_S64 kinds.
func readU64Arg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) uint64 {
	if int(nargs) <= i {
		return 0
	}
	a := argPtr(args, i)
	return uint64(C.component_val_get_u64(a))
}

// readU64MsArg is readU64Arg for a millisecond timeout the guest supplies as a u64 (a wait's timeout): a value above 2^63-1 reads as 2^63-1, not as
// a negative int64 that every wait takes to mean "do not wait" (cleat#5182, saturateU64ToMs). It is for the four wait imports and sleep only.
func readU64MsArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) int64 {
	return saturateU64ToMs(readU64Arg(args, i, nargs))
}

// readBoolArg returns the i-th argument as a bool, or false if out of range or
// not a bool. false is the safe default for the one call that reads it:
// durable-defer-phase turning the phase OFF cannot make a defer body's call look
// like the workflow body's, which is the error the other direction makes.
func readBoolArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) bool {
	if int(nargs) <= i {
		return false
	}
	return bool(C.component_val_get_bool(argPtr(args, i)))
}

// readU32Arg returns the i-th argument as a uint32, or 0 if out of range.
// Handles both WASMTIME_COMPONENT_U32 and WASMTIME_COMPONENT_S32 kinds.
func readU32Arg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) uint32 {
	if int(nargs) <= i {
		return 0
	}
	a := argPtr(args, i)
	return uint32(C.component_val_get_u32(a))
}

// setResultU64 sets the first result value to a u64.
func setResultU64(results *C.wasmtime_component_val_t, nresults C.size_t, val uint64, trace *hostCallDispatch) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	C.component_val_set_u64(r, C.uint64_t(val))
	trace.recordWord(val)
}

// setResultU64Pair sets the first result value to a WIT `tuple<u64, u64>`, which is what wasi:random/insecure-seed returns. Registering that
// function with setResultU64 instead trapped every guest that called it ("type mismatch: expected tuple, found u64", cleat#4396).
func setResultU64Pair(results *C.wasmtime_component_val_t, nresults C.size_t, a, b uint64) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	C.component_val_set_u64_pair(r, C.uint64_t(a), C.uint64_t(b))
}

// setResultS64 sets the first result value to an s64. Use it for a function the
// WIT declares `-> s64`; setResultU64 on one traps (cleat#4081). Today that is
// exactly durable-acquire-lock and durable-release-lock -- every other import
// returns u64 -- which is why the defect went unseen: nothing had ever called
// either on a component.
func setResultS64(results *C.wasmtime_component_val_t, nresults C.size_t, val int64, trace *hostCallDispatch) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	C.component_val_set_s64(r, C.int64_t(val))
	trace.recordWord(uint64(val))
}

// setResultString sets the first result value to a WIT string.
// The C string memory is intentionally leaked -- wasmtime reads it after the
// callback returns and the host cannot free it.
func setResultString(results *C.wasmtime_component_val_t, nresults C.size_t, s string, trace *hostCallDispatch) {
	if int(nresults) < 1 {
		return
	}
	cStr := C.CString(s)
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	*r = C.make_component_val_string(cStr, C.size_t(len(s)))
	if trace != nil {
		trace.setAnswer(s)
	}
}

// setResultDatetime sets the first result to a WIT
// `datetime { seconds: u64, nanoseconds: u32 }` built from a millisecond
// epoch.
//
// The durable clock has millisecond resolution, so `nanoseconds` is always a
// whole number of milliseconds. Said here rather than left to be inferred from
// a run: a guest that measures elapsed time by subtracting two readings sees
// millisecond granularity, which is what wall-clock.resolution() below
// reports.
func setResultDatetime(results *C.wasmtime_component_val_t, nresults C.size_t, ms int64) {
	if int(nresults) < 1 {
		return
	}
	// Floor division, not truncation toward zero: a pre-epoch millisecond
	// must not round up into the following second and leave a negative
	// nanosecond remainder, and `seconds` is unsigned so the error would be
	// a wrap rather than a small offset.
	sec := ms / 1000
	rem := ms % 1000
	if rem < 0 {
		sec--
		rem += 1000
	}
	if sec < 0 {
		sec = 0 // the WIT type is unsigned; a clock before 1970 clamps
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	C.component_val_set_datetime(r, C.uint64_t(sec), C.uint32_t(rem*1e6))
}

// setResultListU8 sets the first result to a WIT `list<u8>`.
func setResultListU8(results *C.wasmtime_component_val_t, nresults C.size_t, b []byte) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	if len(b) == 0 {
		C.component_val_set_list_u8(r, nil, 0)
		return
	}
	C.component_val_set_list_u8(r, (*C.uint8_t)(unsafe.Pointer(&b[0])), C.size_t(len(b)))
}

// callOutcome is a host call's packed return value decoded into the three
// cases the WIT `result<string, call-failure>` distinguishes.
//
// The packed word is the core-module ABI's, and a component guest never sees
// it: this type is where the two representations meet. Everything the packed
// word can say that a bare `string` could not -- a stop, a failure, the
// failure's classification -- lives in these fields.
type callOutcome struct {
	suspended bool
	failed    bool
	code      uint32 // the packed word's callErrorCode; 0 when unclassified
	payload   string // the response on success, the error message on failure
	// unit marks a success with no payload, the `ok` of a `result<_, call-failure>` (durable-delete-cron, cleat#5176). It is set by the
	// dispatcher that knows its WIT type, never by decodeCallOutcome: the packed word cannot say whether the guest's ok carries a value.
	// A field rather than a test on len(payload), so an `ok("")` of a result<string, ...> (a poll with nothing pending) is not read as one.
	unit bool
	// ownSuspendWord marks a `suspended` that came from the call's OWN suspension word, not from the stop sentinel (callSuspendSentinel): the
	// three child awaits answer packAwaitChildResultSuspend (1<<62, ABI.md 2.22), which is the await suspending the run rather than a refusal.
	// setResultCallOutcome writes the same `err(suspended)` for both, and does NOT record a `stop` on the host-call trace for this one: the
	// core path's trace for the same await is `suspends` alone, and the conformance templates say so (cleat#5185).
	ownSuspendWord bool
}

// decodeCallOutcome turns a packed host-call result into a callOutcome.
//
// extractString differs per layout -- packDurableCallResult puts the length at
// bits 40-63 and packSimpleResult at bits 32-63 -- so the caller passes the
// layout of the handler it called, which also decides how the failure code is read. Getting that wrong returns ""
// for any response under 256 bytes rather than failing, which is why the two
// are not merged.
//
// The sentinel is tested FIRST and by mask, both deliberately. callSuspendSentinel
// is bit 31 (engine/memory.go), and for the two layouts this function decodes it
// is unreachable STRUCTURALLY rather than by a bound: packDurableCallResult takes
// `callErrorCode byte`, so that field only ever occupies bits 8-15 and bit 31 is
// zero for every input; packSimpleResult puts its length at bits 32-63 and an
// errCode byte at 0-7, leaving 8-31 clear. errBadParam (0xFFFFFFFF00000001) does
// not alias it either -- its low word is 1 -- which is worth having checked given
// 2.10, where that constant decoded into all three fields of this layout at once.
//
// "Free" means the host cannot produce it, though, not that the ordinary field
// decode ignores it. In the await-signals layout it lands inside the
// timed-out field. A decoder that read its fields first would read a stop as an
// ordinary result and carry on, which is the whole defect deferSegmentLanguages
// exists to prevent.
func decodeCallOutcome(packed int64, buf []byte, layout hostWordLayout) callOutcome {
	if uint64(packed)&uint64(callSuspendSentinel) != 0 {
		return callOutcome{suspended: true}
	}
	u := uint64(packed)
	if byte(u&0xFF) != 0 {
		return callOutcome{
			failed:  true,
			code:    layout.failureCode(u),
			payload: layout.extractString(packed, buf),
		}
	}
	return callOutcome{payload: layout.extractString(packed, buf)}
}

// hostWordLayout is which packed layout a handler returned. It replaces a parameter that was only the string extractor, because the
// extractor and the way the failure CODE is read must agree, and passing one without the other was the defect in cleat#4107: a simple
// word's bits 8-39 are 24 zero bits and the LOW BYTE OF THE MESSAGE LENGTH, so reading them as a code gave the guest
// (len(message) & 0xFF) << 24. With one value choosing both, the mismatched pair cannot be written.
type hostWordLayout int

const (
	// durableCallLayout is packDurableCallResult: responseLen<<40 | callErrorCode<<8 | errCode. The code is a classification.
	durableCallLayout hostWordLayout = iota
	// simpleLayout is packSimpleResult: extra<<32 | errCode. A failure carries no classification, so its code is 0 (unclassified); the
	// errCode byte is a different taxonomy (4 is "quota", where call error 4 is "invalid request") and is not mapped onto it.
	simpleLayout
)

func (l hostWordLayout) extractString(packed int64, buf []byte) string {
	if l == simpleLayout {
		return extractStringFromSimplePacked(packed, buf)
	}
	return extractStringFromPacked(packed, buf)
}

func (l hostWordLayout) failureCode(u uint64) uint32 {
	if l == simpleLayout {
		return 0
	}
	return uint32((u >> 8) & 0xFFFFFFFF)
}

// setResultCallOutcome writes a callOutcome into the first result slot as a
// WIT `result<string, call-failure>`, or as a `result<_, call-failure>` when
// out.unit is set (durable-delete-cron, cleat#5176): the ok then carries no
// value and records no answer on the trace.
//
// This replaces a setResultString that threw both error cases away. A failure
// arrived at the guest as an ordinary successful response carrying the error
// text; a stop arrived as an EMPTY successful response, because
// extractStringFromPacked read responseLen=0 out of the sentinel. Neither had
// any marker in it -- the "__CLEAT_ERROR__:" prefix the WIT documented and the
// Python SDK checked for has never had a producer anywhere in the host.
func setResultCallOutcome(results *C.wasmtime_component_val_t, nresults C.size_t, out callOutcome, trace *hostCallDispatch) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	switch {
	case out.suspended:
		C.component_val_set_call_suspended(r)
		if trace != nil && !out.ownSuspendWord {
			trace.setStop("call-outcome")
		}
	case out.failed:
		C.component_val_set_call_failed(r, C.uint32_t(out.code),
			C.CString(out.payload), C.size_t(len(out.payload)))
		if trace != nil {
			trace.FlagSources.ABICode = true
			trace.setCode(out.code)
			trace.setAnswer(out.payload)
			if trace.Identity == "wit:durable-wait-for-event-resumable" && out.code == uint32(callErrorUpdatePending) && !trace.answerTruncated {
				trace.setPairOut(out.payload)
			}
		}
	case out.unit:
		C.component_val_set_call_ok_unit(r)
	default:
		C.component_val_set_call_ok(r, C.CString(out.payload), C.size_t(len(out.payload)))
		if trace != nil {
			trace.setAnswer(out.payload)
		}
	}
}

// readNameArg returns the i-th string argument and whether it is a valid name:
// the check the core-module path applies to the same parameters through
// wasmtimeReadServiceName, and for the same reason -- a service, operation,
// promise, signal, lock or workflow name reaches storage keys, event rows and
// log lines, so it is restricted to [a-zA-Z0-9._-]+ and to MaxWasmStringLen.
//
// The component dispatchers called readStrArg for these and passed whatever the
// guest sent straight to the handler (cleat#3436, measured on a Python guest:
// "" and "bad name!" reached the service caller, the promise store and the
// signal store), so a name the core path refuses was accepted here.
func readNameArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) (string, bool) {
	s := readStrArg(args, i, nargs)
	return s, uint64(len(s)) <= uint64(MaxWasmStringLen) && validServiceName(s)
}

// readOptionalNameArg is readNameArg for a parameter where empty means "not
// given" (wasmtimeReadOptionalServiceName on the core path): "" is valid,
// anything else must be a valid name.
func readOptionalNameArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) (string, bool) {
	s := readStrArg(args, i, nargs)
	if s == "" {
		return s, true
	}
	return s, uint64(len(s)) <= uint64(MaxWasmStringLen) && validServiceName(s)
}

// invalidNameMessage is the text a guest sees when a dispatcher refuses a name.
func invalidNameMessage(call, param string) string {
	return "cleat: " + call + ": " + param + " is not a valid name (it must match [a-zA-Z0-9._-]+)"
}

// readPayloadArg returns the i-th string argument and whether it is within MaxWasmStringLen (cleat#4130). readStrArg copies an argument whole
// with no bound, which let a component guest hand the host a request as large as its own memory while the core-module path refused anything over
// the limit. Names already had the bound (readNameArg); this gives every other guest-supplied string the same one, and the limit is the CONFIGURED
// MaxWasmStringLen (--wasm-max-string-len), not a constant, so an operator who needs more can raise it.
func readPayloadArg(args *C.wasmtime_component_val_t, i int, nargs C.size_t) (string, bool) {
	s := readStrArg(args, i, nargs)
	return s, uint64(len(s)) <= uint64(MaxWasmStringLen)
}

// oversizeMessage is the text a guest sees when a dispatcher refuses a payload for its size.
func oversizeMessage(call, param string, n int) string {
	return fmt.Sprintf("cleat: %s: %s is %d bytes, over the configured limit of %d (--wasm-max-string-len)", call, param, n, MaxWasmStringLen)
}

// refuseOversizeWithCallFailure is refuseNameWithCallFailure for a payload over the limit: err(failed) classified invalid-request, no handler
// method runs, so no event is recorded and replay sees nothing.
func (b *wasmtimeBackend) refuseOversizeWithCallFailure(
	results *C.wasmtime_component_val_t, nresults C.size_t, call, param string, n int,
) *C.wasmtime_error_t {
	setResultCallOutcome(results, nresults, callOutcome{
		failed:  true,
		code:    uint32(callErrorInvalidRequest),
		payload: oversizeMessage(call, param, n),
	}, b.traceDispatch())
	return nil
}

// refuseOversizeWithoutAResult is refuseNameWithoutAResult for a payload over the limit, with the same trap-or-empty-string rule.
func (b *wasmtimeBackend) refuseOversizeWithoutAResult(
	call, param string, n int, results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	return b.refuseWithoutAResult(oversizeMessage(call, param, n), results, nresults)
}

// refuseNameWithCallFailure answers a `result<_, call-failure>` import with
// err(failed) classified callErrorInvalidRequest -- the classification
// badParamDurableCall gives the same refusal on the core path -- and returns nil,
// so the guest raises a CallError it can branch on. No handler method runs, so
// no event is recorded and replay sees nothing.
func (b *wasmtimeBackend) refuseNameWithCallFailure(
	results *C.wasmtime_component_val_t, nresults C.size_t, call, param string,
) *C.wasmtime_error_t {
	setResultCallOutcome(results, nresults, callOutcome{
		failed:  true,
		code:    uint32(callErrorInvalidRequest),
		payload: invalidNameMessage(call, param),
	}, b.traceDispatch())
	return nil
}

// refuseNameWithBadParam answers a u64/s64-returning import with errBadParam,
// the word every core-path host function returns for the same refusal.
func (b *wasmtimeBackend) refuseNameWithBadParam(results *C.wasmtime_component_val_t, nresults C.size_t) *C.wasmtime_error_t {
	setResultU64(results, nresults, errBadParam, b.traceDispatch())
	return nil
}

// refuseNameWithoutAResult refuses a name on an import whose WIT type has no
// place for a failure: a bare `-> string`, or no result at all. Neither can
// carry errBadParam as anything but text (the core path's answer), and an empty
// string is a plausible answer, so the guest is stopped by TRAPPING.
//
// It answers "" instead in a defer segment or while the guest drains its own
// defers: a trap there ends the instance, so the host could not run
// `run-deferred` and the cleanup the segment exists to run would be lost.
func (b *wasmtimeBackend) refuseNameWithoutAResult(
	call, param string, results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	return b.refuseWithoutAResult(invalidNameMessage(call, param), results, nresults)
}

// refuseWithoutAResult is the trap-or-empty-string refusal shared by names and oversize payloads.
func (b *wasmtimeBackend) refuseWithoutAResult(
	text string, results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	if !b.deferPhase && !b.guestIsDrainingDefers() {
		msg := C.CString(text)
		defer C.free(unsafe.Pointer(msg))
		return C.wasmtime_error_new(msg)
	}
	setResultString(results, nresults, "", b.traceDispatch())
	return nil
}

// pre050AwaitPromiseMessage is what a Python component built before 0.5.0 gets
// when it calls durable-await-promise. That import was `-> string` and is now
// `-> result<await-outcome, call-failure>` (cleat#3425), so such a component
// cannot be served: it has no way to receive a rejection, a timeout or a stop
// as anything but a value. It is refused on the call, with the import named,
// rather than left to wasmtime's "type mismatch: expected string, found
// result", which names neither the import's meaning nor the remedy.
const pre050AwaitPromiseMessage = "cleat: this component was built against the pre-0.5.0 signature of the " +
	"durable-await-promise import (func(id: string, timeout-ms: u64) -> string), which this host no longer " +
	"serves (it is now result<await-outcome, call-failure>). Rebuild the workflow with the 0.5.0 Python SDK."

// refusePre050AwaitPromise returns a trap for a component whose
// durable-await-promise does not return a `result`, nil otherwise. It runs
// BEFORE the host call, so a refused component records no promise event.
func refusePre050AwaitPromise(ty *C.wasmtime_component_func_type_t) *C.wasmtime_error_t {
	if C.component_func_result_is_result(ty) == 1 {
		return nil
	}
	msg := C.CString(pre050AwaitPromiseMessage)
	defer C.free(unsafe.Pointer(msg))
	return C.wasmtime_error_new(msg)
}

// missingCallbackEntryMessage is the trap text for a callback whose registry entry is missing (cleat#4259). It is read on the HOST side, in the
// failed run's error: a trap unwinds the guest, and neither SDK can catch it. A registered entry with a nil backend reads the same as a missing
// one at the guard, hence "no registry entry, or one with no backend".
func missingCallbackEntryMessage(id uintptr) string {
	return fmt.Sprintf("cleat: component callback id %d has no registry entry (or one with no backend): the host released this execution's "+
		"callbacks while its guest could still call them, or never registered this id. This is a host bug, not a workflow error (cleat#4259)", id)
}

// missingCallbackEntryTrap returns the wasmtime error for a missing callback entry. The id is a token (cleat#4417), formatted as a number.
func missingCallbackEntryTrap(id uintptr) *C.wasmtime_error_t {
	msg := C.CString(missingCallbackEntryMessage(id))
	defer C.free(unsafe.Pointer(msg))
	return C.wasmtime_error_new(msg)
}

// awaitOutcomeKind is the case of the WIT `await-outcome` variant a settled
// wait lands in. The values are the C helper's `kind` argument.
type awaitOutcomeKind int

const (
	awaitResolved awaitOutcomeKind = 0
	awaitRejected awaitOutcomeKind = 1
	awaitTimedOut awaitOutcomeKind = 2
)

// setResultAwaitOutcome writes `ok(await-outcome.<kind>(payload))` into the
// first result slot. The error cases of `result<await-outcome, call-failure>`
// go through setResultCallOutcome, which builds the same err half.
//
// trace is the dispatch's trace record, or nil. The payload is what the host hands the guest for a resolved or rejected promise and is recorded as
// the dispatch's answer, as setResultString records a string answer: the core ABI records the same text (the string the host writes to the
// guest's output buffer), and without this a component dispatch of this import has no answer for the conformance runner to compare (cleat#4193).
// A timed-out promise hands the guest no payload, so it records none.
func setResultAwaitOutcome(results *C.wasmtime_component_val_t, nresults C.size_t, kind awaitOutcomeKind, payload string, trace *hostCallDispatch) {
	if int(nresults) < 1 {
		return
	}
	if trace != nil && kind != awaitTimedOut {
		trace.setAnswer(payload)
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	if kind == awaitTimedOut {
		// timed-out carries no payload and the C helper ignores `s` for it, so a
		// C.CString here would be allocated and never freed (found in review).
		C.component_val_set_await_outcome(r, C.int(kind), nil, 0)
		return
	}
	C.component_val_set_await_outcome(r, C.int(kind), C.CString(payload), C.size_t(len(payload)))
}

// staleSignalScopeMessage is what a Python component built before the fix for
// cleat#3786 gets when it calls durable-await-signals or get-scope. Both imports
// took output pointers into the guest's linear memory, which a component host
// cannot write through, so such a component was handed the right LENGTHS and
// NUL bytes (await_signals) or an error code that was a string length
// (get_scope). They now return lifted values; the old shape cannot be served,
// and serving it would hand the workflow a signal with its name and payload
// erased.
//
// It is refused on the call, BEFORE the host runs, so a refused component
// consumes no delivery and records no await_signals or signal_received event: the
// signal stays queued for the rebuilt workflow.
const staleSignalScopeMessage = "cleat: this component was built against a cleat Python SDK with a known " +
	"signal/scope data-loss bug (cleat#3786): its durable-await-signals and get-scope imports could not " +
	"return the signal name and payload or the scope, and now return them as values. " +
	"Rebuild the workflow against cleat >= 0.6.0."

// refuseStaleSignalScope returns a trap for a component whose import does not
// declare the result type this host now serves, nil otherwise:
// `result<signal-outcome, call-failure>` for durable-await-signals, a `scope`
// record for get-scope. The declared type is the guest's (see
// component_func_result_is_result), so this is the one place the host can see
// which signature the component was built against: wasmtime checks a
// dynamically-typed host function against its caller only when it RETURNS,
// after the host work has run.
func refuseStaleSignalScope(typ cbType, ty *C.wasmtime_component_func_type_t) *C.wasmtime_error_t {
	served := false
	switch typ {
	case cbTypeAwaitSignals:
		served = C.component_func_result_is_result(ty) == 1
	case cbTypeGetScope:
		served = C.component_func_result_is_record(ty) == 1
	}
	if served {
		return nil
	}
	msg := C.CString(staleSignalScopeMessage)
	defer C.free(unsafe.Pointer(msg))
	return C.wasmtime_error_new(msg)
}

// staleDurableDeferMessage is what a component built before cleat#4079 gets when
// it calls durable-defer. That import returned a bare string, which has no bits
// to carry a stop, so the engine could not cut a killed run short at a defer
// registration; it now returns result<string, call-failure>.
//
// It is refused on the call, BEFORE the host runs, for the reason the signal and
// scope refusal above is: wasmtime checks a dynamically-typed host function
// against its caller only when it RETURNS, after the host has recorded the
// registration. Refusing first leaves the history untouched.
const staleDurableDeferMessage = "cleat: this component was built against a cleat SDK whose durable-defer " +
	"import returned a bare string, which cannot carry a stop (cleat#4079); it now returns " +
	"result<string, call-failure>. Rebuild the workflow against cleat >= 0.6.0."

// refuseStaleDurableDefer returns a trap for a component whose durable-defer
// import does not declare `result<...>`, nil otherwise. The declared type is the
// guest's (see component_func_result_is_result).
func refuseStaleDurableDefer(ty *C.wasmtime_component_func_type_t) *C.wasmtime_error_t {
	if C.component_func_result_is_result(ty) == 1 {
		return nil
	}
	msg := C.CString(staleDurableDeferMessage)
	defer C.free(unsafe.Pointer(msg))
	return C.wasmtime_error_new(msg)
}

// pre080CreatePromiseMessage is what a component built before 0.8.0 gets when it
// calls durable-create-promise. That import was `-> string` and is now
// `-> result<string, call-failure>` (cleat#5170), so such a component cannot be
// served: a defer-segment refusal and a replay divergence both arrived as the
// string, an empty id or the divergence text used as one, and the guest ran on.
// It is refused on the call, with the import named, rather than left to
// wasmtime's type mismatch, which names neither the import's meaning nor the
// remedy.
const pre080CreatePromiseMessage = "cleat: this component was built against the pre-0.8.0 signature of the " +
	"durable-create-promise import (func(name: string, ttl-ms: u64) -> string), which this host no longer " +
	"serves (it is now result<string, call-failure>). Rebuild the workflow with the 0.8.0 Python SDK or later."

// pre080PollUpdateMessage is what a component built before 0.8.0 gets when it
// calls durable-poll-update. That import was `func() -> string` and is now
// `-> result<string, call-failure>` (cleat#5145), so such a component cannot be
// served: a poll refused in a defer segment arrived as the empty string, which
// the SDK reads as "nothing pending", and the guest ran on.
const pre080PollUpdateMessage = "cleat: this component was built against the pre-0.8.0 signature of the " +
	"durable-poll-update import (func() -> string), which this host no longer " +
	"serves (it is now result<string, call-failure>). Rebuild the workflow with the 0.8.0 Python SDK or later."

// pre080SetScopeMessage is pre080PollUpdateMessage for set-scope: the import was
// `func(obj-type: string, inst-key: string) -> string` (cleat#5145).
const pre080SetScopeMessage = "cleat: this component was built against the pre-0.8.0 signature of the " +
	"set-scope import (func(obj-type: string, inst-key: string) -> string), which this host no longer " +
	"serves (it is now result<string, call-failure>). Rebuild the workflow with the 0.8.0 Python SDK or later."

// pre080DeleteCronMessage is pre080PollUpdateMessage for durable-delete-cron: the import was `func(schedule-id: string)` with NO return value, so
// its refusal says "no return value" where the others say `-> string` (cleat#5176).
const pre080DeleteCronMessage = "cleat: this component was built against the pre-0.8.0 signature of the " +
	"durable-delete-cron import (func(schedule-id: string), with no return value), which this host no longer " +
	"serves (it is now result<_, call-failure>). Rebuild the workflow with the 0.8.0 Python SDK or later."

// pre080ListCronsMessage is pre080PollUpdateMessage for durable-list-crons: the import was `func() -> string` (cleat#5177).
const pre080ListCronsMessage = "cleat: this component was built against the pre-0.8.0 signature of the " +
	"durable-list-crons import (func() -> string), which this host no longer " +
	"serves (it is now result<string, call-failure>). Rebuild the workflow with the 0.8.0 Python SDK or later."

// preChildAwaitResultMessage is pre080PollUpdateMessage for the three child awaits (cleat#5185): durable-await-child,
// durable-await-all-children and durable-await-any-child were `func(...) -> string`, so a pending await reached the guest as a trap or as
// an empty answer it read as "no children"/"nothing came back". They now return `result<string, call-failure>`, and a pending await is
// `err(suspended)`. Released 0.8.1 and earlier Python and C# SDKs built them the old way, so the text says "0.8.1 or earlier", not a
// bare "pre-0.8.0" (0.8.0 has shipped with the old type).
func preChildAwaitResultMessage(importName, oldSig string) string {
	return "cleat: this component was built against the old signature of the " + importName + " import (" + oldSig +
		"), which this host no longer serves (it is now result<string, call-failure>: a child that has not finished is err(suspended)). " +
		"It was built with a Python or C# SDK at 0.8.1 or earlier; rebuild the workflow with a later SDK."
}

var (
	preChildAwaitResultAwaitChildMessage = preChildAwaitResultMessage("durable-await-child",
		"func(run-id: string) -> string")
	preChildAwaitResultAwaitAllChildrenMessage = preChildAwaitResultMessage("durable-await-all-children",
		"func(run-ids-json: string) -> string")
	preChildAwaitResultAwaitAnyChildMessage = preChildAwaitResultMessage("durable-await-any-child",
		"func(run-ids-json: string) -> string")
)

// pre080ResultImports lists the imports that returned `-> string` or nothing before they became a `result<..., call-failure>` (0.8.0 for
// the first five rows, a later release for the child awaits, cleat#5185) and now return one, each
// with the refusal a component built against the old type gets. One table, so another import of that shape is one row (cleat#5170, cleat#5145,
// cleat#5176). component_func_result_is_result answers -1 for a void import and the check refuses on anything but 1, so both shapes need no more.
var pre080ResultImports = map[cbType]string{
	cbTypeCreatePromise: pre080CreatePromiseMessage,
	cbTypePollUpdate:    pre080PollUpdateMessage,
	cbTypeSetScope:      pre080SetScopeMessage,
	cbTypeDeleteCron:    pre080DeleteCronMessage,
	cbTypeListCrons:     pre080ListCronsMessage,

	cbTypeAwaitChild:       preChildAwaitResultAwaitChildMessage,
	cbTypeAwaitAllChildren: preChildAwaitResultAwaitAllChildrenMessage,
	cbTypeAwaitAnyChild:    preChildAwaitResultAwaitAnyChildMessage,
}

// refusePre080ResultImport returns a trap for a component whose import of this
// callback type does not return a `result`, nil otherwise -- the same direction
// refusePre050AwaitPromise reads, and for the same reason: the declared type is
// the guest's, and wasmtime checks a dynamically-typed host function against its
// caller only when it RETURNS, after the host has recorded the create, the
// delivery or the scope. Refusing first leaves the history untouched.
//
// A nil ty is answered nil: the unit-test trampoline (cgotestGoComponentCallback)
// calls without a type, and wasmtime never does.
func refusePre080ResultImport(typ cbType, ty *C.wasmtime_component_func_type_t) *C.wasmtime_error_t {
	text, ok := pre080ResultImports[typ]
	if !ok || ty == nil || C.component_func_result_is_result(ty) == 1 {
		return nil
	}
	msg := C.CString(text)
	defer C.free(unsafe.Pointer(msg))
	return C.wasmtime_error_new(msg)
}

// setResultSideEffectLookup writes `ok(side-effect-lookup.recorded(value))`, or `ok(side-effect-lookup.not-recorded)` when found is false.
// It allocates nothing for the payload in the second case: the C helper ignores the string for it.
func setResultSideEffectLookup(results *C.wasmtime_component_val_t, nresults C.size_t, found bool, value string) {
	if int(nresults) < 1 {
		return
	}
	r := (*C.wasmtime_component_val_t)(unsafe.Pointer(results))
	if !found {
		C.component_val_set_side_effect_lookup(r, 0, nil, 0)
		return
	}
	C.component_val_set_side_effect_lookup(r, 1, C.CString(value), C.size_t(len(value)))
}

// setResultSignalReceived writes `ok(signal-outcome.received({name, payload}))`
// into the first result slot.
func setResultSignalReceived(results *C.wasmtime_component_val_t, nresults C.size_t, name, payload string) {
	if int(nresults) < 1 {
		return
	}
	C.component_val_set_signal_outcome((*C.wasmtime_component_val_t)(unsafe.Pointer(results)), 0,
		C.CString(name), C.size_t(len(name)), C.CString(payload), C.size_t(len(payload)))
}

// setResultSignalTimedOut writes `ok(signal-outcome.timed-out)`. It allocates
// nothing for the payload: the C helper ignores the strings for this case, so a
// C.CString here would be allocated and never freed.
func setResultSignalTimedOut(results *C.wasmtime_component_val_t, nresults C.size_t) {
	if int(nresults) < 1 {
		return
	}
	C.component_val_set_signal_outcome((*C.wasmtime_component_val_t)(unsafe.Pointer(results)), 1, nil, 0, nil, 0)
}

// setResultScope writes the `scope` record {object-type, instance-key}.
func setResultScope(results *C.wasmtime_component_val_t, nresults C.size_t, objectType, instanceKey string) {
	if int(nresults) < 1 {
		return
	}
	C.component_val_set_scope((*C.wasmtime_component_val_t)(unsafe.Pointer(results)),
		C.CString(objectType), C.size_t(len(objectType)), C.CString(instanceKey), C.size_t(len(instanceKey)))
}

// extractStringFromPacked decodes the output string from a handler's packed
// return value. The packed format is:
//
//	(responseLen << 40) | (callErrorCode << 8) | errCode
func extractStringFromPacked(packed int64, buf []byte) string {
	r := uint64(packed)
	actualLen := uint32((r >> 40) & 0xFFFFFF)
	if actualLen > uint32(len(buf)) {
		actualLen = uint32(len(buf))
	}
	return string(buf[:actualLen])
}

// -- Go callback trampoline --------------------------------------------------
//
//export goComponentCallback
func goComponentCallback(
	env unsafe.Pointer, ctx *C.wasmtime_context_t,
	ty *C.wasmtime_component_func_type_t,
	args *C.wasmtime_component_val_t, nargs C.size_t,
	results *C.wasmtime_component_val_t, nresults C.size_t,
) *C.wasmtime_error_t {
	entry := lookupCB(uintptr(env))
	// TWO HALVES, DELIBERATELY DIFFERENT (cleat#4259).
	// A MISSING ENTRY TRAPS. In production no live entry is ever overwritten and a removed id is not handed to a later caller (the counter only
	// advances; some tests reset it). An execution removes its entries only after its store, linker and component are released
	// (cbScope.release), so a callback that finds no entry fired after its execution ended, or carries an id nobody registered. Both are host
	// bugs. This used to return a success without writing the results. A callback with a result then failed in wasmtime with "type mismatch:
	// expected result, found bool", which names nothing. A callback with no result has nothing left unwritten, so it returned success and the
	// guest carried on (read from the code, UNMEASURED). There is no defer-phase carve-out here, unlike refuseWithoutAResult: a drain that
	// finds its entries gone is the very case that must not be silent.
	// A NIL HANDLER STILL SUCCEEDS SILENTLY. A backend with no session attached is how tools and tests run a component, and most dispatchers
	// repeat the same check (component_callbacks.go; dispatchComponentDefault and dispatchWasiWallClockResolution do not). That half is deliberate and unchanged.
	if entry.backend == nil {
		return missingCallbackEntryTrap(uintptr(env))
	}
	// A REFUSED WASI FUNCTION TRAPS BEFORE THE NIL-HANDLER CARVE-OUT BELOW, which is for tools and tests that run a component with no session
	// attached. A policy refusal is not a host-call outcome and must not depend on whether a session is attached (cleat#1381).
	if entry.refusal != "" {
		msg := C.CString(entry.refusal)
		defer C.free(unsafe.Pointer(msg))
		return C.wasmtime_error_new(msg)
	}
	if entry.emptyList {
		setResultListU8(results, nresults, nil)
		return nil
	}
	if entry.backend.handler == nil {
		return nil
	}
	// The guest is not running while the host is, so what the host does on its behalf (a service call, a plugin call, a retry's backoff, a
	// database write) is not charged to --wasm-instance-timeout. The core-module path brackets every host function this way
	// (hostBudget, engine/wasmtime_hostbudget.go); the component path did not, so a durable call that took longer than the instance
	// timeout killed a Python or C# workflow with "execution time limit exceeded" while the flag's help said host time is not charged
	// (cleat#4174). One bracket here covers every callback, as hostFunc does for core. A nil budget (the fence disabled) is a no-op.
	entry.backend.budget.enterHost()
	defer entry.backend.budget.leaveHost()
	if entry.name != "" {
		if s := entry.backend.traceSession(); s != nil {
			d := s.beginHostCall("wit:" + entry.name)
			defer s.finishHostCall(d)
			if list, ok := hostCallHandle(strings.TrimPrefix(entry.name, "durable-")); ok && nargs > 0 {
				d.recordHandle(readStrArg(args, 0, nargs), list)
			}
			if entry.typ == cbTypeWaitForEventResumable && nargs >= 7 {
				d.PairIn = &HostCallTracePair{
					Deadline: int64(readU64Arg(args, 5, nargs)),
					Attempt:  int64(readU64Arg(args, 6, nargs)),
				}
			}
		}
	}
	// Before the switch, not in its arm: the stop-correspondence guard reads the
	// arms as `case cbTypeX: return ...dispatchX(`, and this check needs `ty`.
	if entry.typ == cbTypeAwaitPromise {
		if err := refusePre050AwaitPromise(ty); err != nil {
			return err
		}
	}
	if entry.typ == cbTypeAwaitSignals || entry.typ == cbTypeGetScope {
		if err := refuseStaleSignalScope(entry.typ, ty); err != nil {
			return err
		}
	}
	if err := refusePre080ResultImport(entry.typ, ty); err != nil {
		return err
	}
	if entry.typ == cbTypeDurableDefer {
		if err := refuseStaleDurableDefer(ty); err != nil {
			return err
		}
	}
	switch entry.typ {
	case cbTypeDurableCallString:
		return entry.backend.dispatchDurableCallString(args, nargs, results, nresults)
	case cbTypeDurableCallRetry:
		return entry.backend.dispatchDurableCallRetry(args, nargs, results, nresults)
	case cbTypeDurableCallHeartbeat:
		return entry.backend.dispatchDurableCallHeartbeat(args, nargs, results, nresults)
	case cbTypeDurableSleep:
		return entry.backend.dispatchDurableSleep(args, nargs, results, nresults)
	case cbTypeNow:
		return entry.backend.dispatchNow(args, nargs, results, nresults)
	case cbTypeRandom:
		return entry.backend.dispatchRandom(args, nargs, results, nresults)
	case cbTypeWasiWallClockNow:
		return entry.backend.dispatchWasiWallClockNow(args, nargs, results, nresults)
	case cbTypeWasiWallClockResolution:
		return entry.backend.dispatchWasiWallClockResolution(args, nargs, results, nresults)
	case cbTypeWasiRandomU64:
		return entry.backend.dispatchWasiRandomU64(args, nargs, results, nresults)
	case cbTypeWasiRandomBytes:
		return entry.backend.dispatchWasiRandomBytes(args, nargs, results, nresults)
	case cbTypeWasiRandomSeed:
		return entry.backend.dispatchWasiInsecureSeed(args, nargs, results, nresults)
	case cbTypeDurableLog:
		return entry.backend.dispatchDurableLog(args, nargs, results, nresults)
	case cbTypeVersion:
		return entry.backend.dispatchVersion(args, nargs, results, nresults)
	case cbTypeMinVersion:
		return entry.backend.dispatchMinVersion(args, nargs, results, nresults)
	case cbTypeDurableDefer:
		return entry.backend.dispatchDurableDefer(args, nargs, results, nresults)
	case cbTypeContinueAsNew:
		return entry.backend.dispatchContinueAsNew(args, nargs, results, nresults)
	case cbTypePollCancellation:
		return entry.backend.dispatchPollCancellation(args, nargs, results, nresults)
	case cbTypeAwaitSignals:
		return entry.backend.dispatchAwaitSignals(args, nargs, results, nresults)
	case cbTypePollSignal:
		return entry.backend.dispatchPollSignal(args, nargs, results, nresults)
	case cbTypeSignalWorkflow:
		return entry.backend.dispatchSignalWorkflow(args, nargs, results, nresults)
	case cbTypeChildWorkflow:
		return entry.backend.dispatchChildWorkflow(args, nargs, results, nresults)
	case cbTypeAwaitChild:
		return entry.backend.dispatchAwaitChild(args, nargs, results, nresults)
	case cbTypeAwaitAllChildren:
		return entry.backend.dispatchAwaitAllChildren(args, nargs, results, nresults)
	case cbTypePollChild:
		return entry.backend.dispatchPollChild(args, nargs, results, nresults)
	case cbTypeAwaitAnyChild:
		return entry.backend.dispatchAwaitAnyChild(args, nargs, results, nresults)
	case cbTypeChildWorkflowWithOptions:
		return entry.backend.dispatchChildWorkflowWithOptions(args, nargs, results, nresults)
	case cbTypeCreatePromise:
		return entry.backend.dispatchCreatePromise(args, nargs, results, nresults)
	case cbTypeAwaitPromise:
		return entry.backend.dispatchAwaitPromise(args, nargs, results, nresults)
	case cbTypeWaitForEvent:
		return entry.backend.dispatchWaitForEvent(args, nargs, results, nresults)
	case cbTypeWaitForEventResumable:
		return entry.backend.dispatchWaitForEventResumable(args, nargs, results, nresults)
	case cbTypeResolvePromise:
		return entry.backend.dispatchResolvePromise(args, nargs, results, nresults)
	case cbTypeRejectPromise:
		return entry.backend.dispatchRejectPromise(args, nargs, results, nresults)
	case cbTypeSetQueryState:
		return entry.backend.dispatchSetQueryState(args, nargs, results, nresults)
	case cbTypeRegisterUpdateHandler:
		return entry.backend.dispatchRegisterUpdateHandler(args, nargs, results, nresults)
	case cbTypePollUpdate:
		return entry.backend.dispatchPollUpdate(args, nargs, results, nresults)
	case cbTypeCompleteUpdate:
		return entry.backend.dispatchCompleteUpdate(args, nargs, results, nresults)
	case cbTypeDurableSend:
		return entry.backend.dispatchDurableSend(args, nargs, results, nresults)
	case cbTypeScheduleInvoke:
		return entry.backend.dispatchScheduleInvoke(args, nargs, results, nresults)
	case cbTypeWorkflowID:
		return entry.backend.dispatchWorkflowID(args, nargs, results, nresults)
	case cbTypeRunID:
		return entry.backend.dispatchRunID(args, nargs, results, nresults)
	case cbTypePluginCall:
		return entry.backend.dispatchPluginCall(args, nargs, results, nresults)
	case cbTypePluginCallStreaming:
		return entry.backend.dispatchPluginCallStreaming(args, nargs, results, nresults)
	case cbTypeAcquireLock:
		return entry.backend.dispatchAcquireLock(args, nargs, results, nresults)
	case cbTypeReleaseLock:
		return entry.backend.dispatchReleaseLock(args, nargs, results, nresults)
	case cbTypeSetScope:
		return entry.backend.dispatchSetScope(args, nargs, results, nresults)
	case cbTypeGetScope:
		return entry.backend.dispatchGetScope(args, nargs, results, nresults)
	case cbTypeUUID:
		return entry.backend.dispatchUUID(args, nargs, results, nresults)
	case cbTypeContinueAsNewVersioned:
		return entry.backend.dispatchContinueAsNewVersioned(args, nargs, results, nresults)
	case cbTypeSideEffect:
		return entry.backend.dispatchSideEffect(args, nargs, results, nresults)
	case cbTypeSideEffectRecorded:
		return entry.backend.dispatchSideEffectRecorded(args, nargs, results, nresults)
	case cbTypeRunDetached:
		return entry.backend.dispatchRunDetached(args, nargs, results, nresults)
	case cbTypeDeferPhase:
		return entry.backend.dispatchDeferPhase(args, nargs, results, nresults)
	case cbTypeFetch:
		return entry.backend.dispatchFetch(args, nargs, results, nresults)
	case cbTypeScheduleCron:
		return entry.backend.dispatchScheduleCron(args, nargs, results, nresults)
	case cbTypeDeleteCron:
		return entry.backend.dispatchDeleteCron(args, nargs, results, nresults)
	case cbTypeListCrons:
		return entry.backend.dispatchListCrons(args, nargs, results, nresults)
	default:
		// Deprecated fallback -- unregistered functions return 0.
		return entry.backend.dispatchComponentDefault(args, nargs, results, nresults)
	}
}

// =============================================================================
// dispatch methods (one per cbType)
// =============================================================================

// ---------------------------------------------------------------------------
// durable-call interface
// ---------------------------------------------------------------------------
// withCleatEntryKey returns input with a top-level "__cleat_entry__" field
// set to entryPoint, for the component world's single "run" export
// (componentRunExport) to hand to Python's own _dispatcher_run/_select
// (entry.py), which is the only reader of that key. cleat#2937.
//
// map[string]json.RawMessage, not a generic map[string]any: every OTHER field
// stays exactly the bytes it arrived as -- re-marshaling a decoded any would
// reformat a number or reorder keys in a payload this function never needed
// to touch except to add one.
//
// Empty/blank input is treated as `{}`, matching entry.py's own
// `json.loads(args_str) if args_str else {}` -- an empty workflow start has
// no parameters to carry, not no JSON object at all.
//
// INPUT THAT IS NOT A JSON OBJECT IS RETURNED UNCHANGED, not an error. Every
// real Python workflow start sends an object -- that is entry.py's own
// calling convention, not a Component Model requirement -- but this function
// runs on EVERY component execution, including this package's own synthetic
// WAT probes that lift a bare string through the ABI with no JSON inside it
// at all (component_no_decomposition_test.go's componentWithNoImports, whose
// `$lifted` function takes `(param "input" string)` directly). Those are
// legitimate exercises of the SAME backend path for reasons that have
// nothing to do with Python's dispatch convention, and forcing them into an
// object would fail a `json: cannot unmarshal string into Go value of type
// map[string]json.RawMessage` that is this function's own addition, not a
// defect in what it is testing.
func withCleatEntryKey(input []byte, entryPoint string) ([]byte, error) {
	fields := map[string]json.RawMessage{}
	if len(input) > 0 {
		if err := json.Unmarshal(input, &fields); err != nil {
			return input, nil
		}
	}
	encodedEntry, err := json.Marshal(entryPoint)
	if err != nil {
		return nil, fmt.Errorf("encode entry point %q: %w", entryPoint, err)
	}
	fields["__cleat_entry__"] = encodedEntry
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("re-encode workflow input: %w", err)
	}
	return out, nil
}

// ExecuteComponentCGo runs a Component Model guest on wasmtime's own component
// runtime.
//
// ctx carries the execution deadline. It is a parameter rather than
// context.Background() because passing Background here silently downgraded the
// execution fence for every component guest: configureStore takes the tighter
// of ctx's deadline and the backend's configured executionTimeout, so with no
// ctx deadline to reconcile against, a workflow configured with a 2s budget got
// the backend-wide 30s default instead. Measured before the fix, on a Python
// component that never returns: 2s budget, interrupted after 32.9s. The fence
// fired -- on the wrong deadline. See IMPROVEMENT-PLAN 3.31.
func (b *wasmtimeBackend) ExecuteComponentCGo(
	ctx context.Context, wasmBytes []byte, entryPoint string, input []byte, outBufSz uint32,
) (*ExecResult, error) {
	// THE FIRST DEFER, SO THE LAST TO RUN. Every callback this execution registers is removed when it returns, by any path, and only after the
	// store, linker and component below have been released: see cbScope.release (cleat#4257).
	scope := &cbScope{}
	defer scope.release()

	// A cache hit and a fresh compile both hand back a reference this call owns,
	// so the delete below is right for either (cleat#3748). It stays BEFORE
	// configureStore, as the compile always was: a hit leaves more of the
	// deadline, and an already-expired ctx must still reach configureStore's check
	// and not start a guest.
	component, err := b.acquireComponent(wasmBytes)
	if err != nil {
		return nil, err
	}
	defer C.wasmtime_component_delete(component)

	linker := componentLinkerNew(b.engine)
	if linker == nil {
		return nil, fmt.Errorf("component linker creation failed")
	}
	defer C.wasmtime_component_linker_delete(linker)

	store := wasmtime.NewStore(b.engine)
	defer store.Close()
	execTimeout, err := b.configureStore(ctx, store)
	if err != nil {
		return nil, err
	}
	// Guest execution time, not wall clock: see the bracket in goComponentCallback (cleat#4174). Armed below, immediately before the guest runs.
	b.budget = newHostBudget(store, execTimeout)
	// THIS BUILDER DOES NOT REGISTER THE FENCE RESTART, and that is deliberate: a run held through a wait gets fresh limits when it wakes, and this fence is one of them,
	// but Execute (backend_wasmtime.go) registers the restart BEFORE it dispatches here, and its closure reads b.budget when it runs, by which time that is the budget built
	// on the line above. There used to be a second registration here. It was redundant: removing it changed nothing, which is how it was found to be an equivalent mutant
	// and why no test could ever have shown it was needed. Two registrations also made every wake restart the fence twice.
	//
	// That puts a requirement on every caller, and it is checked and not trusted: TestEveryFunctionThatBuildsTheFenceBudgetRegistersItsRestartOrNamesWhyNot lists this
	// function as registered by its caller, and TestTheComponentPathIsOnlyReachedThroughExecuteWhichRegistersFirst fails if any other non-test code calls it, or if Execute
	// stops registering before the dispatch. The tests that call it directly (a_component_is_compiled_once, a_spent_deadline_is_not_a_one_millisecond_budget,
	// a_component_execution_releases_its_callbacks) hold no run, so a restart is meaningless to them.
	//
	// WHAT IS AND IS NOT SHOWN (a_real_component_is_held_through_a_sleep_and_charged_its_language_test.go): a real component held through a sleep completes in place; a C# run
	// held longer than the fence is not charged for the hold; a runaway loop after a hold is stopped about one fence after the wake. NOT shown by those rows: that the fence
	// is RESTARTED and not merely re-armed, because their guests use almost no guest time before the hold. The row that tells them apart is
	// a_held_component_restarts_the_fence_on_real_wasmtime_timing_test.go (a guest that computes before and after the hold, sized to the machine; nightly, behind the timing
	// tag, PYTHON ONLY); it goes red when restartFence is neutered and when Execute's registration is removed.
	// The one place a component's WASI is configured. Its stderr is bounded (cleat#5301); the environment is the two fixed variables the
	// wasi:cli/environment row of wasi_policy.go pins.
	if err := b.installGuestWasi(store, []string{"PYTHONHOME", "PYTHONPATH"}, []string{"/", "/"}); err != nil {
		return nil, err
	}

	// THE DEFAULT-FATAL HALF OF THE WASI PREVIEW 2 POLICY (wasi_policy.go, cleat#1381): refuse before anything is linked, so an interface the table
	// does not list never reaches wasmtime's own link error.
	importNames, err := checkWasiPreview2Policy(b.engine, component)
	if err != nil {
		return nil, err
	}

	C.wasmtime_component_linker_allow_shadowing(linker, true)

	if wasiErr := C.wasmtime_component_linker_add_wasip2(linker); wasiErr != nil {
		var msg C.wasm_byte_vec_t
		C.get_error_message(wasiErr, &msg)
		s := C.GoStringN(msg.data, C.int(msg.size))
		C.wasm_byte_vec_delete(&msg)
		C.wasmtime_error_delete(wasiErr)
		return nil, fmt.Errorf("wasi add: %s", s)
	}

	// Shadow the WASI clock and entropy interfaces before cleat's own, inside
	// the allow_shadowing bracket opened above and after add_wasip2 supplied
	// the real ones. cleat#1410.
	if err := b.registerWasiDeterminismImports(linker, wasiDeterminismVersionsOf(wasmBytes), scope); err != nil {
		return nil, fmt.Errorf("register wasi determinism imports: %w", err)
	}
	// LAYER B: trap the WASI capability roots the table marks fatal, still inside the shadowing bracket and after add_wasip2.
	if err := b.registerWasiPolicyTraps(linker, wasiPolicyVersionsOf(importNames), scope); err != nil {
		return nil, fmt.Errorf("register wasi policy traps: %w", err)
	}
	if err := b.registerCleatComponentImports(linker, scope); err != nil {
		return nil, fmt.Errorf("cleat component imports: %w", err)
	}

	instance, err := componentInstantiate(linker, store, component)
	if err != nil {
		// THE FENCE CAN FIRE HERE, NOT ONLY IN THE CALL BELOW, and until
		// wasmtime-go v48 it did not in practice -- which is why this path
		// returned the raw error for as long as it did.
		//
		// A componentize-py build is ~19 MB and its instantiation runs real
		// guest code: CPython's own module initialisation. That work is inside
		// the epoch budget, correctly, so a budget small enough relative to
		// that startup cost is exhausted before the export is ever called. The
		// v44->v48 bump moved it across that line and TestPythonComponentExecutionFence
		// caught it, reporting `wasm trap: component instantiate: wasm trap:
		// interrupt` where it wanted the configured limit named.
		//
		// Unclassified, that reads as a guest crash during startup rather than
		// the host enforcing a bound it was given -- the same confusion the
		// call path's comment twenty lines below describes, arriving through
		// the other door. Classify it the same way, so an operator sees which
		// flag to change.
		if limitErr := b.resourceLimitError(err, execTimeout); limitErr != nil {
			return nil, limitErr
		}
		return nil, err
	}

	fn, err := componentGetFunc(instance, store, componentRunExport)
	if err != nil {
		return nil, fmt.Errorf("component get func: %w", err)
	}

	dispatchInput, err := withCleatEntryKey(input, entryPoint)
	if err != nil {
		return nil, fmt.Errorf("component %s: %w", componentRunExport, err)
	}

	b.budget.arm()
	outcome, resultStr, callErr := componentCallRun(fn, store, string(dispatchInput))
	if callErr != nil {
		if p := componentReentryProbeFrom(ctx); p != nil {
			p("trapped", func() componentReentryResult { return b.componentProbeReenter(store, instance) })
		}
		// Name the limit that stopped it, the same way the core-module and
		// decomposition paths do. Without this an exhausted budget arrived as
		// a bare `wasm trap: interrupt` wrapped in a page of guest backtrace,
		// which reads like a guest crash rather than the host enforcing a
		// bound it was configured with.
		if limitErr := b.resourceLimitError(callErr, execTimeout); limitErr != nil {
			return nil, fmt.Errorf("host: component export %q: %w", entryPoint, limitErr)
		}
		return nil, fmt.Errorf("host: component export %q: %w", entryPoint, callErr)
	}

	if outcome == runOutcomeFailed {
		// The workflow body raised, and the guest's entry wrapper caught it and
		// said so in the type (cleat#3433). It used to arrive as a completed
		// {"error": ...} result, so a Python workflow that raised reported
		// success.
		//
		// Marked as a failure the GUEST reported, like the core-module path
		// marks one that came out through cleat_complete: the module did not
		// fault, so the error must not be labelled "wasm trap", which sends a
		// reader hunting a memory fault. The wrapper has already run the
		// registered defers on its way out.
		return nil, &GuestReturnedError{
			Err: fmt.Errorf("host: component export %q failed: %s", entryPoint, withModuleNotFoundHint(resultStr)),
		}
	}

	if outcome == runOutcomeSuspended {
		// A suspended guest deliberately does NOT drain its own defer table,
		// for the reason runGuestDefersAfterSuspend gives at length: the host
		// has to be the one to call the drain, because only the host can
		// bracket it so the defer bodies' calls are permitted while the
		// workflow body's are stopped.
		//
		// ONLY in a defer segment, exactly as the core-module path guards the same call (backend_wasmtime.go,
		// `if b.deferPhase`). In an ordinary run a suspension means the workflow is still alive and WAITING; draining
		// there ran its cleanup early (the defer body's calls are permitted during a drain and are recorded), and the
		// resume then diverged at the step the cleanup had taken (cleat#4194).
		//
		// And when the suspension is a CONTINUE-AS-NEW: that ends the run rather than pausing it, and a component guest that raises its suspend
		// sentinel after continue_as_new does not drain (the wrapper only drains on completion), so the host drain is the only thing that runs
		// the cleanup. Measured by cleat-review on the real component path: without this the cleanup of such a run never ran at all.
		if b.deferPhase || suspendedForContinueAsNew(b.handler) {
			b.componentRunGuestDefersAfterSuspend(store, instance, entryPoint)
		}
		return &ExecResult{Suspended: true}, nil
	}

	if p := componentReentryProbeFrom(ctx); p != nil {
		p("completed", func() componentReentryResult { return b.componentProbeReenter(store, instance) })
	}

	if resultStr == "" {
		return &ExecResult{Result: `"ok"`, Suspended: false}, nil
	}
	return &ExecResult{Result: resultStr, Suspended: false}, nil
}

// suspendedForContinueAsNew asks the session (when the backend has one) whether the suspension it is returning is a continue-as-new.
func suspendedForContinueAsNew(h HostHandler) bool {
	if s, ok := h.(interface{ suspendedForContinueAsNew() bool }); ok {
		return s.suspendedForContinueAsNew()
	}
	return false
}

// componentReentryProbeKey carries a TEST-ONLY probe on an execution's context. Nothing outside engine's tests attaches one, so in
// production componentReentryProbeFrom returns nil and ExecuteComponentCGo does nothing with it. It exists to pin one measurement
// (cleat#4079): whether wasmtime permits a component instance to be re-entered after a trap. The fresh-instance defer segment for
// a killed component run (flush.go runDefers; cmd/cleat-worker markKilledRunForItsDefers; docs/reference/workflow-lifecycle.md)
// is built on the answer being no. An in-place drain at the kill site cannot run the defers at all on a trapped instance, and if
// it could it would run each one a second time beside the segment. The probe is carried on the context rather than a package
// variable so that only the execution the test started can see it.
type componentReentryProbeKey struct{}

// componentReentryResult is what one re-entry attempt did. Step names which of the two steps produced Err: "lookup" is
// componentGetFunc (the run-deferred export index), "call" is componentRunDeferred. Step is empty when Err is nil.
type componentReentryResult struct {
	Step    string
	Ran     uint32
	Err     error
	Elapsed time.Duration
}

// componentReentryProbe is called once per execution, at stage "trapped" (the run export returned an error, the epoch fence
// included) or "completed" (the run export returned the completed outcome), with a function that re-enters THE SAME instance
// through run-deferred. It is never a drain: it runs no setDeferDrain bracket, and production never sets it. The callback must
// call reenter synchronously and must not keep it: the store and instance behind it are freed when ExecuteComponentCGo returns.
type componentReentryProbe func(stage string, reenter func() componentReentryResult)

func componentReentryProbeFrom(ctx context.Context) componentReentryProbe {
	p, _ := ctx.Value(componentReentryProbeKey{}).(componentReentryProbe)
	return p
}

// componentReentryProbeBound bounds a re-entry the probe makes. It is long enough that "the fence was still exhausted" (an
// interrupt within a tick or two) and "the guest ran" are told apart by Elapsed, and short enough that a permitted re-entry whose
// drain loops cannot hang the suite.
const componentReentryProbeBound = 10 * time.Second

// componentProbeReenter re-enters the instance through run-deferred and reports what happened. See componentReentryProbe.
func (b *wasmtimeBackend) componentProbeReenter(store *wasmtime.Store, instance *C.wasmtime_component_instance_t) componentReentryResult {
	// THE BUDGET, NOT ONLY THE DEADLINE. Every component host callback is bracketed by b.budget.enterHost/leaveHost
	// (goComponentCallback), and leaveHost re-arms the epoch deadline from the budget's remaining time, which after a fence kill
	// is exhausted and floors at one tick. Both guests' run-deferred make a host call first, so with the budget live a re-entry
	// that wasmtime PERMITS would be interrupted again one tick after its first host call and would read as "the fence was still
	// exhausted" rather than "re-entry worked". A nil budget is a no-op at every call site.
	saved := b.budget
	b.budget = nil
	defer func() { b.budget = saved }()
	store.SetEpochDeadline(uint64(componentReentryProbeBound / epochTickInterval))

	start := time.Now()
	fn, err := componentGetFunc(instance, store, componentDeferRunnerExport)
	if err != nil {
		return componentReentryResult{Step: "lookup", Err: err, Elapsed: time.Since(start)}
	}
	n, err := componentRunDeferred(fn, store)
	if err != nil {
		return componentReentryResult{Step: "call", Ran: n, Err: err, Elapsed: time.Since(start)}
	}
	return componentReentryResult{Ran: n, Elapsed: time.Since(start)}
}

// componentRunGuestDefersAfterSuspend drains a suspended component guest's
// defer table, on the same instance, through the world's `run-deferred` export.
//
// The Component Model counterpart of runGuestDefersAfterSuspend
// (backend_wasmtime.go), and it exists for exactly the reason that one does:
// 3.81 measured that refusing the defer bodies' own calls CONSUMES the cleanup
// rather than skipping it, because the table is taken before the first body
// runs. The bracket below is what makes the difference.
//
// It is deliberately not shared code with the core-module version. That one
// reaches a wasmtime.Instance through the Go bindings; this one holds a
// C.wasmtime_component_instance_t, and the two have no common type to write
// against. What they do share is the bracket, and that is the part with the
// measurement behind it.
//
// Silent when the guest exports no run-deferred: a component built against an
// older world has no defer table the host can reach, and a workflow with no
// defers is the overwhelmingly common case. The defer segment's own test is
// what catches a guest that should have had one.
func (b *wasmtimeBackend) componentRunGuestDefersAfterSuspend(
	store wasmtime.Storelike, instance *C.wasmtime_component_instance_t, entryPoint string,
) {
	fn, err := componentGetFunc(instance, store, componentDeferRunnerExport)
	if err != nil {
		return
	}

	// Asserted rather than required, exactly as in the core-module path: a
	// handler that does not implement it is a backend running without an
	// engine session, which has no calls to stop.
	if d, ok := b.handler.(interface{ setDeferDrain(bool) }); ok {
		d.setDeferDrain(true)
		defer d.setDeferDrain(false)
	}

	ran, callErr := componentRunDeferred(fn, store)
	if callErr != nil {
		b.log().Warn("a component defer segment's defers could not be run",
			"entry_point", entryPoint, "error", callErr)
		return
	}
	b.log().Info("ran a component defer segment's defers",
		"entry_point", entryPoint, "defers_run", ran)
}

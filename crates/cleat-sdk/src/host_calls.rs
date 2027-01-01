// HostCalls: Rust wrapper around the 18 WASM host function imports
// matching the cleat host runtime ABI from internal/host/imports.go.

use crate::memory;
use crate::signal_envelope::{decode_signal_envelope, encode_signal_envelope};
use crate::CallError;
use serde::{Deserialize, Serialize};
use std::collections::HashMap;
use std::time::Duration;

/// Marks the segment as suspending and returns the error to propagate.
///
/// Every suspend site goes through this rather than constructing
/// `CallError::Suspended` directly, so the thread-local backstop
/// (`crate::mark_suspended`) cannot be set on some paths and forgotten on
/// others. `#[cleat_entry]` reads that flag to catch a body that discards the
/// `Err` instead of propagating it.
fn suspend() -> CallError {
    crate::mark_suspended();
    CallError::Suspended
}

/// A wait's `Duration` as the milliseconds the host is given (cleat#4144).
///
/// `d.as_millis() as i64` did two wrong things. It TRUNCATED, so a positive sub-millisecond wait became 0, which the host
/// reads as "do not wait" and some SDKs read as "wait for ever"; a positive wait now rounds UP, so it is at least 1 ms.
/// And it WRAPPED: `as_millis` is a `u128`, and `as i64` keeps the low 64 bits, so a very long wait such as
/// `Duration::MAX` came out as an arbitrary, often negative, number. It now saturates at `i64::MAX`, which the host clamps
/// (cleat#4105). A zero `Duration` stays 0.
pub(crate) fn wait_ms(d: Duration) -> i64 {
    let ms = d.as_nanos().div_ceil(1_000_000);
    i64::try_from(ms).unwrap_or(i64::MAX)
}

/// Reports whether the host refused this call because the workflow is running
/// as a defer segment, marking the segment as suspending if so.
///
/// **Call this before decoding any field of the result.** Order is the
/// contract, not a style preference: in the await-signals layout bit 31 lands
/// inside the timed-out field, so a caller that decoded first would turn a stop
/// into an ordinary timeout and the workflow would run on -- doing the new work
/// the defer segment exists to prevent, with nothing to see.
///
/// It routes through [`suspend`] rather than setting the flag itself, so a stop
/// is indistinguishable from any other suspension to `#[cleat_entry]`'s
/// backstop. That matters for the host calls here that return
/// `(String, Option<String>)` rather than `Result<_, CallError>`: a workflow
/// body can discard the error half of a tuple, and the backstop is what still
/// ends the segment when it does. AssemblyScript has no equivalent, which is
/// why IMPROVEMENT-PLAN 3.106 records a weaker guarantee for that SDK than for
/// this one.
fn stop_requested(result: i64) -> bool {
    if result & memory::SUSPEND_STOP_BIT != 0 {
        let _ = suspend();
        return true;
    }
    false
}

/// What one call of [`HostCalls::wait_for_event_resumable_ms`] returned when it did not fail.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum WaitForEventOutcome {
    /// The wait is over: the claimed event, exactly what `wait_for_event_ms` returns.
    Event(String),
    /// The host interrupted the wait for a pending update: call-error 9, errCode 0, "D,K" in the buffer (READ: ABI.md 2.61,
    /// "The interrupted outcome"; engine/wait_for_event_interrupt.go). Poll updates, then call again with these two values.
    Interrupted { deadline_ms: i64, attempt: i64 },
}

/// The call-error code of the interrupted outcome (READ: ABI.md 2.61; engine/callerrors.go callErrorUpdatePending).
const CALL_ERROR_UPDATE_PENDING: u32 = 9;

/// Parse the "D,K" the host writes on call-error 9: two base-10 i64s separated by a comma, no JSON (READ: ABI.md 2.61).
fn parse_wait_interruption(text: &str) -> Option<(i64, i64)> {
    let (d, k) = text.split_once(',')?;
    Some((d.parse::<i64>().ok()?, k.parse::<i64>().ok()?))
}

/// What `await_signals` returned.
///
/// A named struct rather than the `(String, String, bool, Option<String>)`
/// tuple this used to be: three of those four fields were positional booleans
/// and strings, and the fourth was an error channel that is now the `Err` arm.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AwaitedSignal {
    /// The signal that arrived. Empty when `timed_out`.
    pub name: String,
    /// Its payload. Empty when `timed_out`.
    pub payload: String,
    /// True when the timeout elapsed before any named signal arrived. This is
    /// an ordinary outcome, not an error and not a suspension.
    pub timed_out: bool,
    /// The address to answer this signal at, non-empty only when the sender
    /// used `send_signal_and_wait` and is suspended waiting for a reply. Pass
    /// it to `reply_to_signal`. A signal sent with `signal_workflow` leaves it
    /// empty, which is how a receiver tells a request that wants an answer
    /// from a one-way notification. IMPROVEMENT-PLAN 3.220.
    pub reply_to: String,
}

/// All host function imports from the "env" WASM module.
/// Each returns i64 with a bit-packed result. Strings cross as (ptr, len) pairs.
mod imports {
    #[link(wasm_import_module = "env")]
    extern "C" {
        // cleatsleep - single i64 param
        pub fn cleat_sleep(duration_ms: i64) -> i64;

        // cleatnow - no params
        pub fn cleat_now() -> i64;

        // cleatrandom - no params
        pub fn cleat_random() -> i64;

        // cleatlog - one string in
        pub fn cleat_log(msg_ptr: *const u8, msg_len: u32) -> i64;

        // cleatversion - no params
        pub fn cleat_version() -> i64;

        // cleatmin_version - no params
        pub fn cleat_min_version() -> i64;

        // cleatdefer - one string in, one string out
        pub fn cleat_defer(
            desc_ptr: *const u8,
            desc_len: u32,
            defer_id_ptr: *mut u8,
            defer_id_max_len: u32,
        ) -> i64;

        // cleat_defer_phase - reports the start (1) and end (0) of the defer
        // drain. Records no event; it marks the events the drain produces so
        // the engine can tell a defer body's durable calls from the workflow
        // body's. cleat#1155.
        // Unused on non-wasm32 targets by construction: its only caller,
        // set_defer_phase, is cfg-gated because defer::run_deferred is unit
        // tested on the HOST, where calling an undefined import would not
        // link. The other externs here have no host-side caller and so need
        // no such gate.
        #[allow(dead_code)]
        pub fn cleat_defer_phase(on: u32) -> i64;

        // cleat_interrupt_requested - no params; 1 when the host asks the guest to stop (ABI.md 2.10b), 0 otherwise.
        pub fn cleat_interrupt_requested() -> i32;

        // cleatpoll_cancellation - one string out
        pub fn cleat_poll_cancellation(reason_ptr: *mut u8, reason_max_len: u32) -> i64;

        // cleatpoll_signal - one string in, one string out
        pub fn cleat_poll_signal(
            name_ptr: *const u8,
            name_len: u32,
            payload_ptr: *mut u8,
            payload_max_len: u32,
        ) -> i64;

        // cleat_poll_update - one string out (a JSON envelope)
        pub fn cleat_poll_update(envelope_ptr: *mut u8, envelope_max_len: u32) -> i64;

        // cleat_complete_update - three strings in
        pub fn cleat_complete_update(
            request_id_ptr: *const u8,
            request_id_len: u32,
            result_ptr: *const u8,
            result_len: u32,
            err_ptr: *const u8,
            err_len: u32,
        ) -> i64;

        // cleatcontinue_as_new - one string in
        pub fn cleat_continue_as_new(input_ptr: *const u8, input_len: u32) -> i64;

        // cleatchild_workflow - two strings in, one string out
        pub fn cleat_child_workflow(
            name_ptr: *const u8,
            name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            run_id_ptr: *mut u8,
            run_id_max_len: u32,
        ) -> i64;

        // cleat_child_workflow_with_options - two strings, i64 version, i64 priority, parentClosePolicy string, one string out
        pub fn cleat_child_workflow_with_options(
            name_ptr: *const u8,
            name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            version: i64,
            priority: i64,
            policy_ptr: *const u8,
            policy_len: u32,
            run_id_ptr: *mut u8,
            run_id_max_len: u32,
        ) -> i64;

        // cleatawait_child - one string in, one string out
        pub fn cleat_await_child(
            run_id_ptr: *const u8,
            run_id_len: u32,
            result_ptr: *mut u8,
            result_max_len: u32,
        ) -> i64;

        // durableawait_signals - strings + i64 mixed
        pub fn cleat_await_signals(
            names_ptr: *const u8,
            names_len: u32,
            timeout_ms: i64,
            sig_name_ptr: *mut u8,
            sig_name_max_len: u32,
            payload_ptr: *mut u8,
            payload_max_len: u32,
        ) -> i64;

        // durablewait_for_event - 4 strings in, i64, 1 string out
        //   (ptr,len x4, i64 timeout-ms, ptr, max-len) -> i64
        pub fn cleat_wait_for_event(
            plugin_ptr: *const u8,
            plugin_len: u32,
            func_ptr: *const u8,
            func_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            names_ptr: *const u8,
            names_len: u32,
            timeout_ms: i64,
            out_ptr: *mut u8,
            out_max_len: u32,
        ) -> i64;

        // durablewait_for_event_resumable (ABI 2.61): cleat_wait_for_event plus the original deadline and the attempt to
        // continue from. READ: ABI.md 2.61 -- returns call-error 9 with errCode 0 when the host interrupts the wait.
        pub fn cleat_wait_for_event_resumable(
            plugin_ptr: *const u8,
            plugin_len: u32,
            func_ptr: *const u8,
            func_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            names_ptr: *const u8,
            names_len: u32,
            timeout_ms: i64,
            deadline_ms: i64,
            start_attempt: i64,
            out_ptr: *mut u8,
            out_max_len: u32,
        ) -> i64;

        // setquerystate - two strings in
        pub fn set_query_state(
            key_ptr: *const u8,
            key_len: u32,
            val_ptr: *const u8,
            val_len: u32,
        ) -> i64;

        // durablecall - 4 strings in, 1 string out
        pub fn cleat_call(
            svc_ptr: *const u8,
            svc_len: u32,
            op_ptr: *const u8,
            op_len: u32,
            req_ptr: *const u8,
            req_len: u32,
            resp_ptr: *mut u8,
            resp_max_len: u32,
        ) -> i64;

        // durablecreate_promise - one string in, one string out (ABI 2.20)
        pub fn cleat_create_promise(
            name_ptr: *const u8,
            name_len: u32,
            id_out_ptr: *mut u8,
            id_out_max: u32,
        ) -> i64;

        // durableawait_promise - one string in, i64 timeout, one string out (ABI 2.21)
        pub fn cleat_await_promise(
            id_ptr: *const u8,
            id_len: u32,
            timeout_ms: i64,
            result_out_ptr: *mut u8,
            result_out_max: u32,
        ) -> i64;

        // durableregister_update_handler - one string in, void return (ABI 2.22)
        pub fn cleat_register_update_handler(name_ptr: *const u8, name_len: u32) -> i64;

        // cleat_send_signal_and_wait (ABI 2.23) and cleat_reply_to_signal
        // (ABI 2.24) are deliberately NOT imported. Both were inert
        // engine-side, and request/reply is now composed from
        // create_promise + signal_workflow + await_promise + resolve_promise
        // (IMPROVEMENT-PLAN 3.220). Declaring an extern this SDK never calls
        // would make every Rust guest import a host function it does not use.
        // The engine still exports both; removing the exports is a separate
        // change that has to come after every SDK stops importing them.

        // cleat_signal_workflow - 3 strings in (ABI 2.25)
        pub fn cleat_signal_workflow(
            target_ptr: *const u8,
            target_len: u32,
            signal_ptr: *const u8,
            signal_len: u32,
            payload_ptr: *const u8,
            payload_len: u32,
        ) -> i64;

        // cleat_set_scope - 2 strings in, 1 string out (ABI 2.26)
        pub fn cleat_set_scope(
            obj_type_ptr: *const u8,
            obj_type_len: u32,
            inst_key_ptr: *const u8,
            inst_key_len: u32,
            prev_scope_ptr: *mut u8,
            prev_scope_max_len: u32,
        ) -> i64;

        // cleat_get_scope - 2 string buffers out (ABI 2.27)
        pub fn cleat_get_scope(
            obj_type_ptr: *mut u8,
            obj_type_max_len: u32,
            inst_key_ptr: *mut u8,
            inst_key_max_len: u32,
        ) -> i64;

        // cleat_uuid - 1 string in, 1 string out (ABI 2.28)
        pub fn cleat_uuid(
            seed_ptr: *const u8,
            seed_len: u32,
            uuid_ptr: *mut u8,
            uuid_max_len: u32,
        ) -> i64;

        // plugin_call - ABI 2.19 (WASM import name is "plugin_call")
        #[link_name = "plugin_call"]
        pub fn cleat_plugin_call(
            plugin_name_ptr: *const u8,
            plugin_name_len: u32,
            function_name_ptr: *const u8,
            function_name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            response_ptr: *mut u8,
            response_max_len: u32,
        ) -> i64;

        // cleat_workflow_id - ABI 2.29, no params, one string out
        pub fn cleat_workflow_id(id_ptr: *mut u8, id_max_len: u32) -> i64;

        // cleat_run_id - ABI 2.30, no params, one string out
        pub fn cleat_run_id(id_ptr: *mut u8, id_max_len: u32) -> i64;

        // cleat_resolve_promise - ABI 2.31, two strings in
        pub fn cleat_resolve_promise(
            id_ptr: *const u8,
            id_len: u32,
            value_ptr: *const u8,
            value_len: u32,
        ) -> i64;

        // cleat_reject_promise - ABI 2.32, two strings in
        pub fn cleat_reject_promise(
            id_ptr: *const u8,
            id_len: u32,
            error_ptr: *const u8,
            error_len: u32,
        ) -> i64;

        // cleat_send - ABI 2.33, three strings in
        pub fn cleat_send(
            svc_ptr: *const u8,
            svc_len: u32,
            op_ptr: *const u8,
            op_len: u32,
            req_ptr: *const u8,
            req_len: u32,
        ) -> i64;

        // schedule_invoke - ABI 2.34, three strings in, i64 delay.
        // The host exports this as cleat_schedule_invoke. Without the
        // link_name the import is env::schedule_invoke, which no runtime
        // defines, and any module referencing it fails INSTANTIATION.
        #[link_name = "cleat_schedule_invoke"]
        pub fn schedule_invoke(
            svc_ptr: *const u8,
            svc_len: u32,
            op_ptr: *const u8,
            op_len: u32,
            req_ptr: *const u8,
            req_len: u32,
            delay_ms: i64,
        ) -> i64;

        // cleat_run_detached - ABI 2.36, two strings in
        pub fn cleat_run_detached(
            name_ptr: *const u8,
            name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
        ) -> i64;

        // cleat_start_detached - ABI 2.24a, two strings in, one string out.
        // The same work as cleat_run_detached, returning the run id. A separate
        // import rather than a wider cleat_run_detached because arity is part
        // of an import's type: widening one stops every already-deployed
        // binary INSTANTIATING, not just that call.
        pub fn cleat_start_detached(
            name_ptr: *const u8,
            name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            run_id_ptr: *mut u8,
            run_id_max_len: u32,
        ) -> i64;

        // The cron family. Present on the host since ABI 2.31 and bound by the
        // AssemblyScript and Python SDKs; Rust and Java declared no cron surface
        // at all, which is the stated reason tiers.yaml holds
        // workflow-callable-cron at tier 2. IMPROVEMENT-PLAN 3.241.

        // cleat_schedule_cron - four string pairs in, one string out (schedule ID)
        pub fn cleat_schedule_cron(
            wf_ptr: *const u8,
            wf_len: u32,
            cron_ptr: *const u8,
            cron_len: u32,
            tz_ptr: *const u8,
            tz_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            id_ptr: *mut u8,
            id_max_len: u32,
        ) -> i64;

        // cleat_delete_cron - one string in (schedule ID)
        pub fn cleat_delete_cron(id_ptr: *const u8, id_len: u32) -> i64;

        // cleat_list_crons - one string out (JSON array of schedules)
        pub fn cleat_list_crons(out_ptr: *mut u8, out_max_len: u32) -> i64;

        // cleat_await_all_children - ABI 2.43, one string in (JSON run_ids), one string out
        pub fn cleat_await_all_children(
            run_ids_ptr: *const u8,
            run_ids_len: u32,
            out_ptr: *mut u8,
            max_len: u32,
        ) -> i64;

        // cleat_poll_child - ABI 2.44, one string in (run_id), one string out, non-blocking
        pub fn cleat_poll_child(
            run_id_ptr: *const u8,
            run_id_len: u32,
            result_ptr: *mut u8,
            result_max_len: u32,
        ) -> i64;

        // cleat_await_any_child - ABI 2.45, one string in (JSON run_ids), one string out, blocking
        pub fn cleat_await_any_child(
            run_ids_ptr: *const u8,
            run_ids_len: u32,
            result_ptr: *mut u8,
            result_max_len: u32,
        ) -> i64;

        // cleat_call_retry - 3 string pairs, 4 i64, 1 string pair (nonRetryableErrorsJSON), 1 string out
        #[link_name = "cleat_call_retry"]
        pub fn cleat_call_with_retry(
            svc_ptr: *const u8,
            svc_len: u32,
            op_ptr: *const u8,
            op_len: u32,
            req_ptr: *const u8,
            req_len: u32,
            max_attempts: i64,
            initial_interval_ms: i64,
            backoff_coefficient_100x: i64,
            max_interval_ms: i64,
            non_retryable_ptr: *const u8,
            non_retryable_len: u32,
            resp_ptr: *mut u8,
            resp_max_len: u32,
        ) -> i64;

        // cleat_fetch - ABI 2.45, 4 strings in, 1 string out
        pub fn cleat_fetch(
            method_ptr: *const u8,
            method_len: u32,
            url_ptr: *const u8,
            url_len: u32,
            headers_ptr: *const u8,
            headers_len: u32,
            body_ptr: *const u8,
            body_len: u32,
            resp_ptr: *mut u8,
            resp_max_len: u32,
        ) -> i64;

        // cleat_acquire_lock - ABI 2.46, one string in, i64 ttl
        pub fn cleat_acquire_lock(key_ptr: *const u8, key_len: u32, ttl_ms: i64) -> i64;

        // cleat_release_lock - ABI 2.47, one string in
        pub fn cleat_release_lock(key_ptr: *const u8, key_len: u32) -> i64;

        // cleat_continue_as_new_versioned - (ptr,len,i32) -> i64
        pub fn cleat_continue_as_new_versioned(
            input_ptr: *const u8,
            input_len: u32,
            new_version: i32,
        ) -> i64;

        // cleat_call_heartbeat - (ptr,len x3, i64, ptr,maxLen) -> i64
        pub fn cleat_call_heartbeat(
            svc_ptr: *const u8,
            svc_len: u32,
            op_ptr: *const u8,
            op_len: u32,
            req_ptr: *const u8,
            req_len: u32,
            heartbeat_interval_ms: i64,
            resp_ptr: *mut u8,
            resp_max_len: u32,
        ) -> i64;

        // cleat_side_effect - (ptr,len, ptr,maxLen) -> i64
        pub fn cleat_side_effect(
            result_ptr: *const u8,
            result_len: u32,
            out_ptr: *mut u8,
            out_max_len: u32,
        ) -> i64;

        // cleat_side_effect_recorded - (ptr,maxLen) -> i64 (ABI 2.43a, cleat#4113)
        pub fn cleat_side_effect_recorded(out_ptr: *mut u8, out_max_len: u32) -> i64;

        // plugin_call_streaming - (ptr,len x4, ptr,maxLen) -> i64
        #[link_name = "plugin_call_streaming"]
        pub fn cleat_plugin_call_streaming(
            plugin_name_ptr: *const u8,
            plugin_name_len: u32,
            function_name_ptr: *const u8,
            function_name_len: u32,
            input_ptr: *const u8,
            input_len: u32,
            response_ptr: *mut u8,
            response_max_len: u32,
        ) -> i64;

        // cleat_json_parse - (ptr,len, ptr,maxLen) -> i64 (ABI 2.51)
        // Validates and canonicalizes JSON via the host's encoding/json.
        #[cfg(target_arch = "wasm32")]
        pub fn cleat_json_parse(
            json_ptr: *const u8,
            json_len: u32,
            out_ptr: *mut u8,
            out_max_len: u32,
        ) -> i64;

        // cleat_json_stringify - (ptr,len, ptr,maxLen) -> i64 (ABI 2.52)
        // Validates and re-serializes JSON via the host's encoding/json.
        // Identical behavior to cleat_json_parse; provided as a semantic alias.
        #[cfg(target_arch = "wasm32")]
        pub fn cleat_json_stringify(
            ptr: *const u8,
            len: u32,
            out_ptr: *mut u8,
            out_max_len: u32,
        ) -> i64;
    }
}

// set_defer_phase reports the start and end of the guest's defer drain.
//
// A free function: defer::run_deferred has no HostCalls value in scope, and
// `imports` is private to this module. A workflow calls HostCalls::defer_phase,
// which delegates here; the generated drain calls this directly. It is `pub`
// because a bridge whose drain is not written in Rust needs it: cleat-js-plugin
// drains a JavaScript registry, and without this a defer body's durable calls
// would be indistinguishable from the workflow body's in the recorded history,
// which is the defect cleat#1155 fixed for Rust. cleat#3826.
#[cfg(target_arch = "wasm32")]
#[doc(hidden)]
pub fn set_defer_phase(on: bool) {
    unsafe {
        imports::cleat_defer_phase(if on { 1 } else { 0 });
    }
}

#[cfg(not(target_arch = "wasm32"))]
#[doc(hidden)]
pub fn set_defer_phase(_on: bool) {}

/// The request of a retry binding as JSON text, or the `Failed` that says it would not serialize.
fn serialize_request<T: serde::Serialize>(request: &T) -> Result<String, CallError> {
    serde_json::to_string(request)
        .map_err(|e| CallError::Failed(format!("serialize request: {}", e)))
}

/// A retry binding's response text as `R`, or the `Failed` that says it would not deserialize.
fn deserialize_response<R: serde::de::DeserializeOwned>(response: &str) -> Result<R, CallError> {
    serde_json::from_str(response)
        .map_err(|e| CallError::Failed(format!("deserialize response: {}", e)))
}

/// The one place a wire call-error code becomes a [`CallError`] (cleat#5197): 6 is `RetryPolicyTooLong`, 7 is `OutputTruncated`,
/// and every other value, 0 included, is `Host` with the code and the host's message.
///
/// Column 0 and `pub(crate)` on purpose: `scripts/sdk-host-call-coverage.py` counts only the `    pub fn` methods of `HostCalls`,
/// so this is not a binding, and a test in `lib.rs` can call it. Code 7 drops the message (the variant's text says what to do);
/// code 6 drops it too, since nothing was called.
pub(crate) fn call_error_from_host(code: u32, message: String) -> CallError {
    match code {
        CALL_ERROR_RETRY_POLICY_TOO_LONG => CallError::RetryPolicyTooLong,
        CALL_ERROR_OUTPUT_TRUNCATED => CallError::OutputTruncated,
        _ => CallError::Host { code, message },
    }
}

// The durable-call bindings that keep the host's call-error code, as free functions (cleat#5196).
//
// `HostCalls::cleat_call`, `cleat_call_heartbeat`, `plugin_call` and `plugin_call_streaming` used to drop the code and return
// text; since cleat#5197 they return `Result<String, CallError>` and the code is `CallError::code()`. These free functions
// remain for a bridge whose guest language wants the host's TEXT unchanged for every code (cleat-js-plugin, for TypeScript):
// `CallError::OutputTruncated` has a fixed sentence of its own where the host wrote its message, and the TypeScript envelope
// is pinned to the host's message. `#[doc(hidden)] pub`, like `set_defer_phase` above, and free rather than methods so the
// Rust SDK's own method surface does not move.
//
// `CodedCallError::Failed` carries the decoded call-error code, INCLUDING 0: the host answers a failure with call-error 0 when it
// has no classification for it (a call cancelled before it was dispatched is one), and "failed with code 0" is a different
// statement from "failed, code unknown". A caller tells a failure from a success by `Err`, never by the code.

/// How a coded durable call failed.
#[doc(hidden)]
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum CodedCallError {
    /// The host refused the call because this segment is stopping (a defer segment, or a shutdown): the segment is marked
    /// suspended and the caller must not run on. Same word `CallError::Suspended` stands for elsewhere.
    Suspended,
    /// The host answered a failure: its call-error code and its message (the host's text when it wrote one).
    Failed { code: u32, message: String },
}

/// The retry policy of [`coded_call_with_host_retry`], in the units the host takes: every field `i64`, so a value the host
/// refuses (`max_attempts` below 1) or accepts (a negative interval, whose backoff the host floors to 1 ms) reaches the host as
/// itself and is answered THERE, with its own code.
#[doc(hidden)]
#[derive(Debug, Clone, PartialEq)]
pub struct CodedRetryPolicy<'a> {
    pub max_attempts: i64,
    pub initial_interval_ms: i64,
    /// The backoff coefficient in hundredths (`2.0` is `200`), as the host takes it.
    pub backoff_coefficient_100x: i64,
    pub max_interval_ms: i64,
    /// A JSON array of error codes that stop the retry.
    pub non_retryable_json: &'a str,
}

/// Turn the host's packed word and output buffer into a coded result.
///
/// The order is the contract: ask whether the host STOPPED the call before decoding anything (in the await-signals layout bit
/// 31 overlaps a real field, `stop_requested`'s comment), then decode, then take the host's message over the fallback.
fn coded_outcome(
    result: i64,
    buf: &[u8],
    fallback: impl FnOnce() -> String,
) -> Result<String, CodedCallError> {
    if stop_requested(result) {
        return Err(CodedCallError::Suspended);
    }
    let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
    if err_code != 0 {
        return Err(CodedCallError::Failed {
            code: call_error_code,
            message: memory::host_message_or(buf, response_len, fallback()),
        });
    }
    Ok(memory::read_result(buf, response_len))
}

/// The text a wait gives when the host wrote no message: the same for the two methods and their coded twins.
fn wait_for_event_fallback(plugin: &str, function: &str, result: i64) -> String {
    format!(
        "wait_for_event({}/{}) failed: host error code {}. The awaited function must be claim-shaped, and its source must match the registration.",
        plugin,
        function,
        (result as u64) & 0xFF
    )
}

/// The decode of one `cleat_wait_for_event_resumable` word (cleat#5270): a stop, an interruption (call-error 9 with errCode 0),
/// a failure carrying the host's code, or the event.
///
/// The word is decoded ONCE, by `coded_outcome`: `memory::decode_cleat_call_result` grows the output buffer on code 7, so a second
/// decode would grow it twice. The interruption is therefore recognised with the same bit positions the packing documents
/// (call-error code in bits 8-39, errCode in bits 0-7) before `coded_outcome` is asked about anything else.
fn resumable_outcome(
    result: i64,
    buf: &[u8],
    plugin: &str,
    function: &str,
) -> Result<WaitForEventOutcome, CodedCallError> {
    if stop_requested(result) {
        return Err(CodedCallError::Suspended);
    }
    let r = result as u64;
    let (call_error_code, err_code) = (((r >> 8) & 0xFFFF_FFFF) as u32, (r & 0xFF) as u8);
    if call_error_code == CALL_ERROR_UPDATE_PENDING && err_code == 0 {
        let response_len = ((r >> 40) & 0xFF_FFFF) as u32;
        let text = memory::read_result(buf, response_len);
        return match parse_wait_interruption(&text) {
            Some((d, k)) => Ok(WaitForEventOutcome::Interrupted {
                deadline_ms: d,
                attempt: k,
            }),
            None => Err(CodedCallError::Failed {
                code: CALL_ERROR_UPDATE_PENDING,
                message: format!(
                    "wait_for_event({}/{}): the host interrupted the wait for a pending update but its \"D,K\" payload {:?} is not two integers",
                    plugin, function, text
                ),
            }),
        };
    }
    coded_outcome(result, buf, || {
        wait_for_event_fallback(plugin, function, result)
    })
    .map(WaitForEventOutcome::Event)
}

/// A [`CodedCallError`] as the [`CallError`] a `HostCalls` method returns: the one place that decides how a wait's wire code
/// reads. Code 9 means "interrupted", which is not a failure on the wire; the only way it reaches here is an interruption whose
/// payload could not be parsed, and that is a failure with no code.
fn call_error_from_coded(e: CodedCallError) -> CallError {
    match e {
        CodedCallError::Suspended => CallError::Suspended,
        CodedCallError::Failed { code, message } if code == CALL_ERROR_UPDATE_PENDING => {
            CallError::Failed(message)
        }
        CodedCallError::Failed { code, message } => call_error_from_host(code, message),
    }
}

/// `HostCalls::cleat_call`, keeping the host's call-error code.
#[doc(hidden)]
pub fn coded_call(
    service: &str,
    operation: &str,
    request_json: &str,
) -> Result<String, CodedCallError> {
    let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_call(
            service.as_ptr(),
            service.len() as u32,
            operation.as_ptr(),
            operation.len() as u32,
            request_json.as_ptr(),
            request_json.len() as u32,
            resp_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &resp_buf, || {
        format!(
            "cleat_call(service=\"{}\", operation=\"{}\") failed: host error code {}.",
            service,
            operation,
            (result as u64) & 0xFF
        )
    })
}

/// `HostCalls::cleat_call_heartbeat`, keeping the host's call-error code.
#[doc(hidden)]
pub fn coded_call_heartbeat(
    service: &str,
    operation: &str,
    request_json: &str,
    heartbeat_interval_ms: i64,
) -> Result<String, CodedCallError> {
    let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_call_heartbeat(
            service.as_ptr(),
            service.len() as u32,
            operation.as_ptr(),
            operation.len() as u32,
            request_json.as_ptr(),
            request_json.len() as u32,
            heartbeat_interval_ms,
            resp_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &resp_buf, || {
        format!(
            "cleat_call_heartbeat(service=\"{}\", operation=\"{}\") failed: host error code {}.",
            service,
            operation,
            (result as u64) & 0xFF
        )
    })
}

/// `HostCalls::cleat_call_with_host_retry`, keeping the host's call-error code and testing the stop bit. A policy the host
/// declines as too long for one segment arrives as `Failed { code: 6, .. }` with the host's message; NOTHING falls back here.
#[doc(hidden)]
pub fn coded_call_with_host_retry(
    service: &str,
    operation: &str,
    request_json: &str,
    policy: &CodedRetryPolicy<'_>,
) -> Result<String, CodedCallError> {
    let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_call_with_retry(
            service.as_ptr(),
            service.len() as u32,
            operation.as_ptr(),
            operation.len() as u32,
            request_json.as_ptr(),
            request_json.len() as u32,
            policy.max_attempts,
            policy.initial_interval_ms,
            policy.backoff_coefficient_100x,
            policy.max_interval_ms,
            policy.non_retryable_json.as_ptr(),
            policy.non_retryable_json.len() as u32,
            resp_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &resp_buf, || {
        format!(
            "cleat_call_with_retry(service=\"{}\", operation=\"{}\") failed: host error code {}.",
            service,
            operation,
            (result as u64) & 0xFF
        )
    })
}

/// `HostCalls::plugin_call`, keeping the host's call-error code and its message for every code (cleat#5197: the method itself
/// returns a `CallError`, whose code-7 text is fixed). The fallback string is the method's, byte for byte.
#[doc(hidden)]
pub fn coded_plugin_call(
    plugin_name: &str,
    function_name: &str,
    input_json: &str,
) -> Result<String, CodedCallError> {
    let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_plugin_call(
            plugin_name.as_ptr(),
            plugin_name.len() as u32,
            function_name.as_ptr(),
            function_name.len() as u32,
            input_json.as_ptr(),
            input_json.len() as u32,
            resp_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &resp_buf, || {
        plugin_call_fallback("plugin_call", plugin_name, function_name, result)
    })
}

/// `HostCalls::plugin_call_streaming`, keeping the host's call-error code and its message for every code. See
/// [`coded_plugin_call`].
#[doc(hidden)]
pub fn coded_plugin_call_streaming(
    plugin_name: &str,
    function_name: &str,
    input_json: &str,
) -> Result<String, CodedCallError> {
    let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_plugin_call_streaming(
            plugin_name.as_ptr(),
            plugin_name.len() as u32,
            function_name.as_ptr(),
            function_name.len() as u32,
            input_json.as_ptr(),
            input_json.len() as u32,
            resp_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &resp_buf, || {
        plugin_call_fallback("plugin_call_streaming", plugin_name, function_name, result)
    })
}

/// The JSON array of signal names handed to `cleat_wait_for_event`, `cleat_wait_for_event_resumable` and `cleat_await_signals`.
///
/// Built by hand because five call sites used to run `serde_json::to_string(names).unwrap_or_else(..)` and, on an error, warn on
/// stderr and wait on `"[]"`: ZERO signals instead of the caller's list (cleat#5371). The error was unreachable for `&[&str]`, but
/// the fallback was a silent wrong answer, and the alternatives are a panic site in a wasm guest (`expect`, or
/// `Value::to_string`, whose `ToString` impl panics on a `Display` error). This has no failure path at all: no `Result`, no
/// panic site, no stderr. Its bytes equal `serde_json::to_string`'s (pinned by `signal_names_tests`), so the wire does not change:
/// `"` and `\` are escaped, 0x08, 0x09, 0x0A, 0x0C and 0x0D become `\b`, `\t`, `\n`, `\f` and `\r`, every other char below
/// 0x20 becomes `\u00xx` (lowercase hex), and everything else (0x7F, `/`, non-ASCII) is copied unchanged.
///
/// It reaches no import, so sharing it does not trip `plugin_deps_scan_test.go`.
fn signal_names_json(names: &[&str]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::from("[");
    for (i, name) in names.iter().enumerate() {
        if i > 0 {
            out.push(',');
        }
        out.push('"');
        for c in name.chars() {
            match c {
                '"' => out.push_str("\\\""),
                '\\' => out.push_str("\\\\"),
                '\u{08}' => out.push_str("\\b"),
                '\t' => out.push_str("\\t"),
                '\n' => out.push_str("\\n"),
                '\u{0c}' => out.push_str("\\f"),
                '\r' => out.push_str("\\r"),
                c if (c as u32) < 0x20 => {
                    let b = c as u32 as u8;
                    out.push_str("\\u00");
                    out.push(HEX[(b >> 4) as usize] as char);
                    out.push(HEX[(b & 0x0F) as usize] as char);
                }
                c => out.push(c),
            }
        }
        out.push('"');
    }
    out.push(']');
    out
}

/// `HostCalls::wait_for_event_ms`' inert path (one `cleat_wait_for_event`, no dispatch of updates), keeping the host's call-error
/// code AND its message for every code, including 7 (cleat#5270). For a bridge whose updates are dispatched elsewhere
/// (cleat-js-plugin). The import call is repeated here rather than shared: `plugin_deps_scan_test.go` reads which `pub fn`s
/// reach the raw import, and a private helper that did would fail it. [`signal_names_json`] is shared because it reaches no import.
#[doc(hidden)]
pub fn coded_wait_for_event(
    plugin: &str,
    function: &str,
    input_json: &str,
    signal_names: &[&str],
    timeout_ms: i64,
) -> Result<String, CodedCallError> {
    let names_json = signal_names_json(signal_names);
    let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_wait_for_event(
            plugin.as_ptr(),
            plugin.len() as u32,
            function.as_ptr(),
            function.len() as u32,
            input_json.as_ptr(),
            input_json.len() as u32,
            names_json.as_ptr(),
            names_json.len() as u32,
            timeout_ms,
            out_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    coded_outcome(result, &out_buf, || {
        wait_for_event_fallback(plugin, function, result)
    })
}

/// `HostCalls::wait_for_event_resumable_ms`, keeping the host's call-error code and its message for every code (cleat#5270).
/// See [`coded_wait_for_event`].
#[doc(hidden)]
#[allow(clippy::too_many_arguments)]
pub fn coded_wait_for_event_resumable(
    plugin: &str,
    function: &str,
    input_json: &str,
    signal_names: &[&str],
    timeout_ms: i64,
    deadline_ms: i64,
    start_attempt: i64,
) -> Result<WaitForEventOutcome, CodedCallError> {
    let names_json = signal_names_json(signal_names);
    let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
    let result = unsafe {
        imports::cleat_wait_for_event_resumable(
            plugin.as_ptr(),
            plugin.len() as u32,
            function.as_ptr(),
            function.len() as u32,
            input_json.as_ptr(),
            input_json.len() as u32,
            names_json.as_ptr(),
            names_json.len() as u32,
            timeout_ms,
            deadline_ms,
            start_attempt,
            out_buf.as_mut_ptr(),
            memory::out_buf_cap(),
        )
    };
    resumable_outcome(result, &out_buf, plugin, function)
}

/// The text a plugin binding gives when the host wrote no message: the same for the method and its coded twin, so a unit test
/// can compare them.
fn plugin_call_fallback(name: &str, plugin_name: &str, function_name: &str, result: i64) -> String {
    format!(
        "{}(plugin=\"{}\", function=\"{}\") failed: host error code {}.",
        name,
        plugin_name,
        function_name,
        (result as u64) & 0xFF
    )
}

/// Options for starting a child workflow with version control.
/// `version = 0` means default resolution (parent's version or latest).
#[derive(Default)]
pub struct ChildWorkflowOptions {
    /// Explicit workflow definition version to use.
    /// 0 = default resolution.
    pub version: i64,
    /// Parent close policy for the child workflow (e.g. "abandon", "terminate", "request_cancel").
    pub parent_close_policy: String,
    /// Priority for scheduling child workflow execution. 0 = highest priority; lower numbers are picked first.
    pub priority: i32,
}

/// High-level Rust wrapper around the WASM host function imports.
/// Mirrors the Go `cleat.HostCalls` interface (was `durable.HostCalls`; the
/// package was renamed and this pointer was not).
pub struct HostCalls;

impl HostCalls {
    /// Make a durable API call. Primary name: `call`.
    /// Mirrors Go's Call. This is the preferred name.
    /// `cleat_call` is retained for backward compatibility.
    pub fn call(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
    ) -> Result<String, CallError> {
        self.cleat_call(service, operation, request_json)
    }

    /// Make a durable API call. Mirrors Go's DurableCall.
    /// Returns the response JSON, or the failure as a [`CallError`]: `Suspended` for a stop, otherwise the host's call-error
    /// code via [`CallError::code`] and [`CallError::retryable`].
    ///
    /// Deprecated: Use `call` instead.
    pub fn cleat_call(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
    ) -> Result<String, CallError> {
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_call(
                service.as_ptr(),
                service.len() as u32,
                operation.as_ptr(),
                operation.len() as u32,
                request_json.as_ptr(),
                request_json.len() as u32,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(CallError::Suspended);
        }

        let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
        if err_code != 0 {
            let err_msg = memory::host_message_or(
                &resp_buf,
                response_len,
                format!(
                    "cleat_call(service=\"{}\", operation=\"{}\") failed: host error code {}.",
                    service, operation, err_code
                ),
            );
            return Err(call_error_from_host(call_error_code, err_msg));
        }
        Ok(memory::read_result(&resp_buf, response_len))
    }

    /// Sleep for a duration. Preferred over cleat_sleep_ms.
    pub fn cleat_sleep(&self, d: Duration) -> Result<(), CallError> {
        self.cleat_sleep_ms(d.as_millis() as i64)
    }

    /// Suspend execution for a duration in milliseconds. Mirrors Go's DurableSleep.
    ///
    /// On a fresh execution the host returns status = 1 (bits 56-63) or the
    /// direct `SUSPEND_SENTINEL` value. In either case this returns
    /// `Err(CallError::Suspended)`, and the caller must propagate it with `?`
    /// so the segment ends here. On replay the call returns status = 0 and this
    /// returns `Ok(())` -- the sleep is already satisfied and execution
    /// continues.
    pub fn cleat_sleep_ms(&self, ms: i64) -> Result<(), CallError> {
        self.dispatch_updates(); // dispatch point; see updates::dispatch_updates
        let result = unsafe { imports::cleat_sleep(ms) };
        // Some host runtimes return SUSPEND_SENTINEL directly.
        if result == memory::SUSPEND_SENTINEL {
            return Err(suspend());
        }
        let (status, _) = memory::decode_sleep_result(result);
        if status == memory::SLEEP_STATUS_SUSPEND {
            return Err(suspend());
        }
        Ok(())
    }

    /// Get current time in milliseconds since epoch. Mirrors Go's Now().
    pub fn now(&self) -> i64 {
        unsafe { imports::cleat_now() }
    }

    /// Get deterministic random value. Mirrors Go's Random().
    pub fn random(&self) -> i64 {
        unsafe { imports::cleat_random() }
    }

    /// Log a message. Mirrors Go's DurableLog.
    pub fn cleat_log(&self, message: &str) {
        unsafe {
            imports::cleat_log(message.as_ptr(), message.len() as u32);
        }
    }

    /// Get workflow definition version. Mirrors Go's Version().
    pub fn version(&self) -> i32 {
        (unsafe { imports::cleat_version() }) as i32
    }

    /// Get minimum supported version. Mirrors Go's MinVersion().
    pub fn min_version(&self) -> i32 {
        (unsafe { imports::cleat_min_version() }) as i32
    }

    /// Register cleanup to run on exit. Mirrors Go's DurableDefer.
    pub fn cleat_defer(&self, description: &str) -> (String, Option<String>) {
        let mut id_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_defer(
                description.as_ptr(),
                description.len() as u32,
                id_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // cleat#5253 (cleat#4285): the host refuses a registration after a suspension, in the segment of a continue-as-new or in a defer segment.
        // Read as an error code the stop word is a success, an empty id, and `defer_func` would then register a body the host never recorded.
        if stop_requested(result) {
            return (
                String::new(),
                Some("cleat: host refused this call -- the workflow has already suspended or is running its defer phase".to_string()),
            );
        }
        let (id_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return (String::new(), Some(memory::host_message_or(&id_buf, id_len, format!("defer(description=\"{}\") failed: host error code {}. Check that the defer description is valid.", description, err_code))));
        }
        let id = memory::read_result(&id_buf, id_len);
        (id, None)
    }

    /// Register cleanup WITH A BODY, to run when the workflow finishes or when
    /// the host kills it. Mirrors Go's DurableDeferFunc.
    ///
    /// `cleat_defer` above registers only a description: the host records that
    /// a defer exists, and nothing anywhere can run it. That is the whole of
    /// IMPROVEMENT-PLAN §3.73 -- the SDK documented cleanup that ran in LIFO
    /// order "analogous to Go's defer", and no mechanism existed to run it.
    /// This is the one with a closure attached.
    ///
    /// The returned ID is the host's, and is the key the body is stored under,
    /// so the two sides agree about which defer is which.
    /// The body returns `Result<(), CallError>`: `Err(Failed)` for cleanup that
    /// did not work, which is logged-and-skipped rather than stopping the
    /// remaining defers, and `Err(Suspended)` for a body that hit a suspending
    /// host call, which suspends the segment. It must not `panic!` -- see
    /// `defer::DeferEntry` for why nothing can catch that here.
    pub fn defer_func<F: FnOnce() -> Result<(), CallError> + 'static>(
        &self,
        f: F,
    ) -> (String, Option<String>) {
        // Refused BEFORE the host call -- IMPROVEMENT-PLAN 3.35 phase 4.
        // Registering here used to mint a real defer ID and write a durable
        // `defer` event that nothing could ever run, because run_deferred
        // drains the table before the first body starts.
        if crate::defer::in_defer_phase() {
            return (
                String::new(),
                Some(crate::defer::defer_phase_refusal("defer_func")),
            );
        }
        let (id, err) = self.cleat_defer("deferred function");
        if err.is_some() {
            return (id, err);
        }
        crate::defer::register_defer(id.clone(), Box::new(f));
        (id, None)
    }

    /// Whether the host is asking this run to stop now (ABI.md 2.10b, cleat#3922, cleat#5199).
    ///
    /// The host answers `true` only when the run's time or fuel budget is nearly spent, and a guest that stops on it gets to end
    /// before the hard trap does. Read the rest of this before using it, because what the guest does on `true` decides what the
    /// run reports. MEASURED 2026-12-27 on a real wasmtime run with the time arm (cleat#5273), `go test ./engine/ -run
    /// '^TestRustInterruptRequestedTrue$' -count=10`, 10 of 10 for each case: the result, the error and that the defer ran exactly
    /// once. Which drain ran it, and the fuel arm, are READ from `engine/backend_wasmtime.go` (`interruptError`,
    /// `runGuestDefersAfterKill`); the engine's own log line names the host drain for the trap case:
    ///
    /// - **A trap** is the way to end the run as the host's kill. Spell it `core::arch::wasm32::unreachable()`: the other spelling,
    ///   `std::process::abort()`, is refused by the determinism gate (R003, `cmd/cleat/vet_rust.go`) in a guest `cleat build`
    ///   accepts, and UNMEASURED here is whether the two lower to the same trap. The host reports the run as failed with its time
    ///   (or fuel) limit error ("execution time limit exceeded" in the measured case), and runs the workflow's defers in the host
    ///   drain (ABI.md 2.10c, R2). That is the kill with the cleanup kept, which is what this call exists for. This SDK's targets
    ///   have no unwinding (`panic=abort`), so a panic is a trap too, but one that reports a panic where the limit error was due
    ///   (READ, not measured).
    /// - **Returning `Err(..)` or `Ok(..)`** is not a trap. The run ends with the workflow's own result (`{"returned":true}` in the
    ///   measured case), and the defers run in the guest drain (R1), so a timeout kill becomes an ordinary failed or completed run.
    ///
    /// The answer is not deterministic: it depends on wall-clock time and fuel, and nothing is recorded, so a replay may answer
    /// differently. Never gate a durable call on it, and never let it decide which durable call a workflow makes next. It starts
    /// nothing, so it has no stop test (ABI.md 2.10c) and answers inside a defer segment.
    pub fn interrupt_requested(&self) -> bool {
        unsafe { imports::cleat_interrupt_requested() != 0 }
    }

    /// Tell the host that the code running next is, or is no longer, a defer drain.
    ///
    /// This is the low-level bracket [`crate::defer`]'s drain already makes around every deferred function, exposed so a program
    /// can make it itself. Workflow code should not need it, and calling it is the unusual case. It is a supported call, not a
    /// test hook, but a low-level one.
    ///
    /// What it does, read from the engine and not from a run: it sets the host's per-session defer-phase flag and the host
    /// answers 0 whatever the value, so there is no result to return. It records no event and takes no step. Called outside a
    /// drain it has these consequences:
    ///
    /// - Events the host records while the flag is on carry `in_defer_phase`, which dead-letter classification reads and which
    ///   the stoppable-event scans skip.
    /// - After a suspension, calls made while a phase that began earlier is still on are exempt from the cleat#4285 refusal. A
    ///   guest that keeps calling after a swallowed suspension can record calls that run again on resume. Pair every
    ///   `defer_phase(true)` with a `defer_phase(false)` and call nothing that can suspend between them.
    ///
    /// The SDK's own guard flag ([`crate::defer::in_defer_phase`], which makes `continue_as_new` and `defer_func` refuse inside a
    /// drain) is not touched: this method only tells the host. Off WASM it is a no-op, like the function it delegates to.
    pub fn defer_phase(&self, on: bool) {
        set_defer_phase(on);
    }

    /// Check for cancellation. Mirrors Go's PollCancellation.
    pub fn poll_cancellation(&self) -> (bool, String) {
        let mut reason_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_poll_cancellation(reason_buf.as_mut_ptr(), memory::out_buf_cap())
        };
        let (reason_len, cancelled) = memory::decode_poll_cancellation_result(result);
        let reason = if cancelled && reason_len > 0 {
            memory::read_result(&reason_buf, reason_len)
        } else {
            String::new()
        };
        (cancelled, reason)
    }

    /// Poll for a specific signal. Mirrors Go's PollSignal.
    pub fn poll_signal(&self, name: &str) -> (String, bool, Option<String>) {
        let mut payload_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_poll_signal(
                name.as_ptr(),
                name.len() as u32,
                payload_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (payload_len, found, err_code) = memory::decode_poll_signal_result(result);
        if err_code != 0 {
            return (String::new(), false, Some(memory::host_message_or(&payload_buf, payload_len, format!("poll_signal(name=\"{}\") failed: host error code {}. Check that the signal name is valid.", name, err_code))));
        }
        let payload = if found && payload_len > 0 {
            memory::read_result(&payload_buf, payload_len)
        } else {
            String::new()
        };
        (payload, found, None)
    }

    /// Continue as new. Mirrors Go's ContinueAsNew.
    pub fn continue_as_new(&self, input_json: &str) -> Result<(), String> {
        // IMPROVEMENT-PLAN 3.35 phase 4. Before the host call: the workflow's
        // result is already decided by the time defers run, so a recorded
        // continuation is one the worker will never take.
        if crate::defer::in_defer_phase() {
            return Err(crate::defer::defer_phase_refusal("continue_as_new"));
        }
        let result =
            unsafe { imports::cleat_continue_as_new(input_json.as_ptr(), input_json.len() as u32) };
        // cleat#4159: the host refuses a continuation in a defer segment. Read as a plain error code a stop is a success.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("continue_as_new(...) failed: host error code {}. Check that the input JSON is valid and continue-as-new is available.", err_code));
        }
        Ok(())
    }

    /// Start a child workflow. Mirrors Go's ChildWorkflow.
    pub fn child_workflow(&self, name: &str, input_json: &str) -> (String, Option<String>) {
        let mut run_id_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_child_workflow(
                name.as_ptr(),
                name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                run_id_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return (
                String::new(),
                Some(
                    "cleat: host refused this call -- the workflow is running its defer phase"
                        .to_string(),
                ),
            );
        }

        let (run_id_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return (String::new(), Some(memory::host_message_or(&run_id_buf, run_id_len, format!("child_workflow(name=\"{}\") failed: host error code {}. Check that the child workflow name is correct and the workflow definition exists.", name, err_code))));
        }
        let run_id = memory::read_result(&run_id_buf, run_id_len);
        (run_id, None)
    }

    /// Start a child workflow with options. Mirrors Go's ChildWorkflowWithOptions.
    pub fn child_workflow_with_options(
        &self,
        name: &str,
        input_json: &str,
        opts: &ChildWorkflowOptions,
    ) -> (String, Option<String>) {
        let mut run_id_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_child_workflow_with_options(
                name.as_ptr(),
                name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                opts.version,
                opts.priority as i64,
                opts.parent_close_policy.as_ptr(),
                opts.parent_close_policy.len() as u32,
                run_id_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return (
                String::new(),
                Some(
                    "cleat: host refused this call -- the workflow is running its defer phase"
                        .to_string(),
                ),
            );
        }

        let (run_id_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return (String::new(), Some(memory::host_message_or(&run_id_buf, run_id_len, format!("child_workflow_with_options(name=\"{}\", version={}) failed: host error code {}. Check that the child workflow name is correct.", name, opts.version, err_code))));
        }
        let run_id = memory::read_result(&run_id_buf, run_id_len);
        (run_id, None)
    }

    /// Await child workflow completion. Mirrors Go's AwaitChild.
    pub fn await_child(&self, run_id: &str) -> Result<String, CallError> {
        self.dispatch_updates(); // dispatch point; see updates::dispatch_updates
        let mut result_buf = vec![0u8; memory::out_buf_cap() as usize];
        let r = unsafe {
            imports::cleat_await_child(
                run_id.as_ptr(),
                run_id.len() as u32,
                result_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host returns SUSPEND_SENTINEL when the child has not completed
        // yet — the workflow must suspend.
        if r == memory::SUSPEND_SENTINEL {
            return Err(suspend());
        }
        let (result_len, err_code) = memory::decode_simple_result(r);
        if err_code != 0 {
            return Err(CallError::Failed(memory::host_message_or(&result_buf, result_len, format!("await_child(run_id=\"{}\") failed: host error code {}. Check that the run ID is valid.", run_id, err_code))));
        }
        Ok(memory::read_result(&result_buf, result_len))
    }

    /// Await external signals for a duration. Preferred over await_signals_ms.
    ///
    /// A zero `Duration` does NOT wait: a signal already pending is returned, and otherwise the result is a timeout at once. A positive
    /// `Duration` under a millisecond waits 1 ms. To wait without a limit pass `Duration::MAX`, which saturates (cleat#4144).
    pub fn await_signals(
        &self,
        signal_names: &[&str],
        timeout: Duration,
    ) -> Result<AwaitedSignal, CallError> {
        self.await_signals_ms(signal_names, wait_ms(timeout))
    }

    /// Await external signals in milliseconds. Mirrors Go's AwaitSignals. Zero or negative does not wait; `i64::MAX` waits without a limit.
    pub fn await_signals_ms(
        &self,
        signal_names: &[&str],
        timeout_ms: i64,
    ) -> Result<AwaitedSignal, CallError> {
        self.dispatch_updates(); // dispatch point; see updates::dispatch_updates
                                 // JSON-marshal the signal names array, matching Go's adapter.go behavior.
        let names_json = signal_names_json(signal_names);
        let mut sig_name_buf = vec![0u8; memory::out_buf_cap() as usize];
        let mut payload_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_await_signals(
                names_json.as_ptr(),
                names_json.len() as u32,
                timeout_ms,
                sig_name_buf.as_mut_ptr(),
                memory::out_buf_cap(),
                payload_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host returns SUSPEND_SENTINEL when no signal is available and a
        // non-zero timeout has been specified — the workflow must suspend.
        if result == memory::SUSPEND_SENTINEL {
            return Err(suspend());
        }
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(suspend());
        }

        let (sig_name_len, payload_len, timed_out, err_code) =
            memory::decode_await_signals_result(result);
        if err_code != 0 {
            // Two buffers here, unlike the others. The signal NAME buffer is
            // the one the host would write a reason into -- packAwaitSignalsResult
            // reports the name length in the same field -- so that is the one
            // read. Every DurableAwaitSignals path in engine/signaller.go passes
            // errCode 0, so in practice this branch fires only on errBadParam,
            // where nothing is written and host_message_or falls back. It is
            // wired anyway: "unreachable today" is a property of the host, and
            // the guest should not be the thing that has to change if it stops
            // being true.
            return Err(CallError::Failed(memory::host_message_or(
                &sig_name_buf,
                sig_name_len as u32,
                format!("await_signals(names={}, timeout_ms={}) failed: host error code {}. Check that the signal names are valid.", names_json, timeout_ms, err_code),
            )));
        }
        let name = memory::read_result(&sig_name_buf, sig_name_len as u32);
        let payload = if !timed_out && payload_len > 0 {
            memory::read_result(&payload_buf, payload_len as u32)
        } else {
            String::new()
        };
        // Strip the reply envelope, if this is a request/reply signal, so the
        // receiver reads its payload exactly as the sender passed it and gets
        // the address separately rather than having to parse it out.
        let (reply_to, payload) = match decode_signal_envelope(&payload) {
            Some((addr, inner)) => (addr, inner),
            None => (String::new(), payload),
        };
        Ok(AwaitedSignal {
            name,
            payload,
            timed_out,
            reply_to,
        })
    }

    /// Block until this workflow claims an external event, or until the timeout
    /// expires. Mirrors Go's WaitForEvent.
    ///
    /// The claim/register/re-claim loop lives in the host rather than in every
    /// application: a wake is not proof of a claimable event, and the host
    /// already knows that, so re-deciding it here would be a second copy of an
    /// invariant the host owns.
    ///
    /// `function` must be claim-shaped -- its JSON output carries a boolean
    /// `found`. `found` true returns the event; false means the host registers
    /// the workflow as an awaiter and waits. An output with no boolean `found`
    /// is reported as a failure rather than waited on, so a plugin that never
    /// answers the question cannot burn the caller's whole budget.
    pub fn wait_for_event(
        &self,
        plugin: &str,
        function: &str,
        input_json: &str,
        signal_names: &[&str],
        timeout: Duration,
    ) -> Result<String, CallError> {
        self.wait_for_event_ms(
            plugin,
            function,
            input_json,
            signal_names,
            timeout.as_millis() as i64,
        )
    }

    /// Wait for an external event in milliseconds. Mirrors Go's WaitForEvent.
    ///
    /// DISPATCH POINTS (cleat#4539). Updates are dispatched on entry. On a worker of this release, this also dispatches at the
    /// wake that follows an update arriving while the run is suspended inside a slice of the wait: the host returns
    /// "interrupted", this polls (and the poll lands on the wait's own await row), then calls again with the original
    /// deadline, so the wait still ends at the deadline it was given (READ: ABI.md 2.61; engine/wait_for_event_interrupt.go.
    /// MEASURED 2026-12-03: go test ./engine/ -run '^TestRustAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake$' -count=1).
    /// An update pending when a slice EXPIRES is handled at that wake too, on a worker with the engine's check F (part 2 of
    /// cleat#4539, cleat#4746): the host returns "interrupted" before the next await is recorded and the same branch handles it
    /// (READ: engine/wait_for_event_interrupt.go; MEASURED by the engine with a Go and a cgo guest, UNMEASURED with a Rust guest). With external dispatch on, or inside an update handler, this calls
    /// `cleat_wait_for_event` and keeps the old behaviour (READ: updates::dispatch_is_inert; MEASURED 2026-12-03:
    /// go test ./engine/ -run '^TestRustAWaitWhoseUpdatesAreDispatchedElsewhereKeepsTheOldBehaviour$' -count=1).
    ///
    /// A failure is a [`CallError`] carrying the host's call-error code (cleat#5270): a timeout, or an output with no boolean
    /// `found`, is `Host { code: 2, .. }` and so `retryable()` (MEASURED 2026-12-27 on both imports,
    /// `go test ./engine/ -run '^TestRustAWaitForEventHostFailureReadsAsItDidBefore$'`), and a replay divergence is `Host { code: 0, .. }`
    /// (READ: `engine/wait_for_event.go`). An oversize claimed output is `OutputTruncated`, whose text is fixed, not the host's.
    pub fn wait_for_event_ms(
        &self,
        plugin: &str,
        function: &str,
        input_json: &str,
        signal_names: &[&str],
        timeout_ms: i64,
    ) -> Result<String, CallError> {
        self.dispatch_updates(); // dispatch point; see updates::dispatch_updates
        if !crate::updates::dispatch_is_inert() {
            // The loop of ABI 2.61 (READ: ABI.md 2.61; the Go loop is cleat/runtime_signals.go WaitForEvent).
            let (mut deadline_ms, mut attempt) = (0i64, 0i64);
            loop {
                match self.wait_for_event_resumable_ms(
                    plugin,
                    function,
                    input_json,
                    signal_names,
                    timeout_ms,
                    deadline_ms,
                    attempt,
                )? {
                    WaitForEventOutcome::Event(e) => return Ok(e),
                    WaitForEventOutcome::Interrupted {
                        deadline_ms: d,
                        attempt: k,
                    } => {
                        // READ: ABI.md 2.61 -- this poll lands on the interrupted slice's await row and delivers the update.
                        self.dispatch_updates();
                        deadline_ms = d;
                        attempt = k;
                    }
                }
            }
        }
        // Inert dispatch (see updates::dispatch_is_inert): the single call to cleat_wait_for_event this function always made,
        // which the host never interrupts (READ: ABI.md 2.61, last paragraph).
        // JSON-marshal the signal names array, matching Go's adapter behavior and
        // await_signals_ms above.
        let names_json = signal_names_json(signal_names);
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_wait_for_event(
                plugin.as_ptr(),
                plugin.len() as u32,
                function.as_ptr(),
                function.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                names_json.as_ptr(),
                names_json.len() as u32,
                timeout_ms,
                out_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // Ask BEFORE decoding, and the reason is the layout: the host marks a
        // refusal with bit 31 (IMPROVEMENT-PLAN 3.84), and it returns that same
        // word when the await it performed merely SUSPENDED the run. Bit 31 sits
        // outside the durable-call packing, so a decoded stop reads as
        // responseLen=0, errCode=0 -- an empty SUCCESSFUL event, which a caller
        // would act on. Both cases mean the segment ends here.
        if stop_requested(result) {
            return Err(suspend());
        }
        // The decode keeps the host's call-error code (cleat#5270): a timeout reads `Host { code: 2, .. }`, as `cleat_call` does.
        coded_outcome(result, &out_buf, || {
            wait_for_event_fallback(plugin, function, result)
        })
        .map_err(call_error_from_coded)
    }

    /// One call of `cleat_wait_for_event_resumable` (ABI 2.61), WITHOUT the loop and WITHOUT dispatching updates.
    ///
    /// For a guest whose update handlers are not Rust closures (cleat-js-plugin: JavaScript dispatches them). On `Interrupted`
    /// it must poll updates itself, then call again with `deadline_ms` and `attempt` unchanged. READ: engine/wait_for_event_interrupt.go
    /// and ABI.md 2.61 -- the host leaves the interrupted slice's await row unconsumed for that poll. UNMEASURED: what a resumed
    /// call made WITHOUT the poll does; the mutant of engine/rust_wait_for_event_update_wake_test.go's T4 records one case.
    /// A Rust workflow calls `wait_for_event`, which calls this in a loop and dispatches updates between calls.
    /// Failures carry the host's call-error code, as in [`wait_for_event_ms`](Self::wait_for_event_ms) (cleat#5270). An interruption
    /// whose "D,K" payload cannot be parsed is `CallError::Failed` with no code: call-error 9 is not a failure on the wire.
    ///
    /// First call: `deadline_ms = 0`, `start_attempt = 0`. `timeout_ms` is the budget of the whole wait, passed on every
    /// call (READ: engine/wait_for_event.go waitForEventLoop checks it on every call).
    // The parameters are the import's own (READ: ABI.md 2.61): the five of wait_for_event_ms plus deadline_ms and start_attempt.
    #[allow(clippy::too_many_arguments)]
    pub fn wait_for_event_resumable_ms(
        &self,
        plugin: &str,
        function: &str,
        input_json: &str,
        signal_names: &[&str],
        timeout_ms: i64,
        deadline_ms: i64,
        start_attempt: i64,
    ) -> Result<WaitForEventOutcome, CallError> {
        let names_json = signal_names_json(signal_names);
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_wait_for_event_resumable(
                plugin.as_ptr(),
                plugin.len() as u32,
                function.as_ptr(),
                function.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                names_json.as_ptr(),
                names_json.len() as u32,
                timeout_ms,
                deadline_ms,
                start_attempt,
                out_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // Ask BEFORE decoding, for the reason given in wait_for_event_ms: a stop reads as an empty successful event once decoded.
        if stop_requested(result) {
            return Err(suspend());
        }
        resumable_outcome(result, &out_buf, plugin, function).map_err(call_error_from_coded)
    }

    /// Set query state. Mirrors Go's SetQueryState.
    pub fn set_query_state(&self, key: &str, value: &str) {
        unsafe {
            imports::set_query_state(
                key.as_ptr(),
                key.len() as u32,
                value.as_ptr(),
                value.len() as u32,
            );
        }
    }

    /// Create a durable promise. Mirrors Go's CreatePromise (ABI 2.20).
    /// Returns (promise_id, error).
    pub fn create_promise(&self, name: &str) -> (String, Option<String>) {
        let mut id_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_create_promise(
                name.as_ptr(),
                name.len() as u32,
                id_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses a promise created by a defer segment's workflow body
        // (cleat#4079 audit). The refusal reads as error code 0 with an empty id in
        // this layout, a SUCCESSFUL create_promise, so ask before decoding.
        if stop_requested(result) {
            return (
                String::new(),
                Some(
                    "cleat: host refused this call -- the workflow is running its defer phase"
                        .to_string(),
                ),
            );
        }
        let (id_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return (String::new(), Some(memory::host_message_or(&id_buf, id_len, format!("create_promise(name=\"{}\") failed: host error code {}. Check that the promise name is valid.", name, err_code))));
        }
        let id = memory::read_result(&id_buf, id_len);
        (id, None)
    }

    /// Await a durable promise for a duration. Preferred over await_promise_ms.
    ///
    /// A zero `Duration` does NOT wait: an already-settled promise is returned, and otherwise the result is a timeout at once. To wait
    /// without a limit pass `Duration::MAX`, which saturates (cleat#4144).
    pub fn await_promise(
        &self,
        promise_id: &str,
        timeout: Duration,
    ) -> (String, bool, Option<String>) {
        self.await_promise_ms(promise_id, wait_ms(timeout))
    }

    /// Await a durable promise in milliseconds. Mirrors Go's AwaitPromise (ABI 2.21). Zero or negative does not wait; `i64::MAX` waits
    /// without a limit.
    /// Returns (result, timed_out, error).
    pub fn await_promise_ms(
        &self,
        promise_id: &str,
        timeout_ms: i64,
    ) -> (String, bool, Option<String>) {
        self.dispatch_updates(); // dispatch point; see updates::dispatch_updates
        let mut result_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_await_promise(
                promise_id.as_ptr(),
                promise_id.len() as u32,
                timeout_ms,
                result_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // A fresh await that has to wait answers with the stop sentinel, not a
        // timed-out word (cleat#3383). Ask BEFORE decoding: bit 31 lands inside
        // this layout's timed-out field, so decoding first reads a suspend as a
        // timeout and the guest takes its timeout branch before the run stops.
        // stop_requested marks the segment suspending, so a body that discards
        // this tuple still ends it.
        if stop_requested(result) {
            return (
                String::new(),
                false,
                Some("cleat: await_promise stopped -- the workflow is suspending".to_string()),
            );
        }
        let (result_len, timed_out, err_code) = memory::decode_await_promise_result(result);
        if err_code != 0 {
            return (String::new(), timed_out, Some(memory::host_message_or(&result_buf, result_len, format!("await_promise(promise_id=\"{}\") failed: host error code {}. Check that the promise ID is valid.", promise_id, err_code))));
        }
        let result = if result_len > 0 {
            memory::read_result(&result_buf, result_len)
        } else {
            String::new()
        };
        (result, timed_out, None)
    }

    // There is no register_query_handler here (removed 2026-08-09, previously
    // ABI 2.35 / cleat_register_query_handler). It recorded a handler name
    // with the host but nothing ever routed an external query to it -- see
    // docs/determinism.md, "Why there is no RegisterQueryHandler". Use
    // set_query_state instead, which any caller can read via
    // GET /api/workflows/:id/query?key=X regardless of whether a worker
    // currently has it loaded. The host call itself was removed in cleat#4108.

    /// Register an update handler. Mirrors Go's RegisterUpdateHandler (ABI 2.22).
    pub fn register_update_handler(&self, name: &str) {
        unsafe {
            imports::cleat_register_update_handler(name.as_ptr(), name.len() as u32);
        }
    }

    /// Poll for the next pending update.
    ///
    /// Returns (envelope_json, found, error). Low-level: prefer
    /// [`dispatch_updates`](Self::dispatch_updates), which pairs this with
    /// handler lookup, validation, and the guarantee that every delivered
    /// update is answered. Delivery is durable, so an update returned here is
    /// recorded as delivered whether or not you complete it.
    pub fn poll_update(&self) -> (String, bool, Option<String>) {
        let mut envelope_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result =
            unsafe { imports::cleat_poll_update(envelope_buf.as_mut_ptr(), memory::out_buf_cap()) };
        // Ask before decoding: a stop is bit 31, which in this layout sits
        // inside the flags word a decoder would read as an ordinary result.
        if stop_requested(result) {
            return (
                String::new(),
                false,
                Some(
                    "cleat: host refused this call -- the workflow is running its defer phase"
                        .to_string(),
                ),
            );
        }
        let (envelope_len, found, err_code) = memory::decode_poll_signal_result(result);
        if err_code != 0 {
            return (
                String::new(),
                false,
                Some(memory::host_message_or(
                    &envelope_buf,
                    envelope_len,
                    format!("poll_update failed: host error code {}", err_code),
                )),
            );
        }
        if !found || envelope_len == 0 {
            return (String::new(), false, None);
        }
        let envelope = memory::read_result(&envelope_buf, envelope_len);
        (envelope, true, None)
    }

    /// Record an update handler's outcome and settle the caller's promise.
    ///
    /// A non-empty `err_msg` rejects; an empty one resolves. An empty `result`
    /// with an empty `err_msg` resolves -- an empty result is an outcome, not a
    /// missing one.
    ///
    /// Low-level: prefer [`dispatch_updates`](Self::dispatch_updates), which
    /// cannot forget to call this.
    pub fn complete_update(
        &self,
        request_id: &str,
        result_json: &str,
        err_msg: &str,
    ) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_complete_update(
                request_id.as_ptr(),
                request_id.len() as u32,
                result_json.as_ptr(),
                result_json.len() as u32,
                err_msg.as_ptr(),
                err_msg.len() as u32,
            )
        };
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let err_code = (result as u64 & 0xFFFF_FFFF) as u32;
        if err_code != 0 {
            return Err(format!(
                "complete_update failed: host error code {}",
                err_code
            ));
        }
        Ok(())
    }

    /// Call a plugin host function. Mirrors Go's PluginCall (ABI 2.19).
    /// Returns the response JSON, or the failure as a [`CallError`]: `Suspended` for a stop, otherwise the host's call-error
    /// code via [`CallError::code`] and [`CallError::retryable`].
    ///
    /// Plugin calls target Go host plugins rather than external services.
    /// They are journaled for deterministic replay, same as [`call`](Self::call).
    pub fn plugin_call(
        &self,
        plugin_name: &str,
        function_name: &str,
        input_json: &str,
    ) -> Result<String, CallError> {
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_plugin_call(
                plugin_name.as_ptr(),
                plugin_name.len() as u32,
                function_name.as_ptr(),
                function_name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(CallError::Suspended);
        }

        let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
        if err_code != 0 {
            let err_msg = memory::host_message_or(
                &resp_buf,
                response_len,
                plugin_call_fallback("plugin_call", plugin_name, function_name, result),
            );
            return Err(call_error_from_host(call_error_code, err_msg));
        }
        Ok(memory::read_result(&resp_buf, response_len))
    }

    /// Typed variant of [`plugin_call`](Self::plugin_call).
    /// Deserialises the JSON response into `T`.
    ///
    /// Returns the [`CallError`] `plugin_call` returned, unchanged, so `code()` and `retryable()` survive (cleat#5271). A response
    /// that does not deserialize is `CallError::Failed`. `?` still works in a workflow returning `Result<_, String>`
    /// (`From<CallError> for String`).
    pub fn plugin_call_typed<T: serde::de::DeserializeOwned>(
        &self,
        plugin_name: &str,
        function_name: &str,
        input_json: &str,
    ) -> Result<T, CallError> {
        let resp = self.plugin_call(plugin_name, function_name, input_json)?;
        serde_json::from_str(&resp)
            .map_err(|e| CallError::Failed(format!("deserializing plugin response: {}", e)))
    }

    /// Send a signal to a target workflow and wait for a response with a timeout duration. Preferred over send_signal_and_wait_ms.
    pub fn send_signal_and_wait(
        &self,
        target_run_id: &str,
        signal_name: &str,
        payload: &str,
        timeout: Duration,
    ) -> Result<String, CallError> {
        self.send_signal_and_wait_ms(
            target_run_id,
            signal_name,
            payload,
            timeout.as_millis() as i64,
        )
    }

    /// Send a signal to a target workflow and wait for a response in milliseconds. Mirrors Go's SendSignalAndWait.
    ///
    /// Composed from three durable primitives rather than being a host call of
    /// its own: a promise is the reply channel, its ID is the correlation ID,
    /// and answering is resolving it (IMPROVEMENT-PLAN 3.220). `cleat_send_signal_and_wait`
    /// was inert engine-side -- it never delivered the signal it then waited
    /// for -- so this is the first version that works at all.
    pub fn send_signal_and_wait_ms(
        &self,
        target_run_id: &str,
        signal_name: &str,
        payload: &str,
        timeout_ms: i64,
    ) -> Result<String, CallError> {
        let (reply_to, err) = self.create_promise(&format!("__reply:{}", signal_name));
        if let Some(e) = err {
            return Err(CallError::Failed(format!(
                "send_signal_and_wait: create reply promise: {}",
                e
            )));
        }
        let envelope = encode_signal_envelope(&reply_to, payload)
            .map_err(|e| CallError::Failed(format!("send_signal_and_wait: {}", e)))?;
        self.signal_workflow(target_run_id, signal_name, &envelope)
            .map_err(|e| {
                CallError::Failed(format!(
                    "send_signal_and_wait: send signal \"{}\" to \"{}\": {}",
                    signal_name, target_run_id, e
                ))
            })?;
        let (response, timed_out, err) = self.await_promise_ms(&reply_to, timeout_ms);
        if let Some(e) = err {
            return Err(CallError::Failed(format!(
                "send_signal_and_wait: await reply to signal \"{}\": {}",
                signal_name, e
            )));
        }
        // timed_out is a real timeout. Until cleat#3383 it was also true for a
        // SUSPENSION, and this comment said the guest could not tell the two
        // apart; a suspend now arrives as the stop sentinel, which
        // await_promise_ms turns into `err` above (and marks the segment
        // suspending). That Err is returned as a Failed here, which is still
        // correct: engine/executor.go treats a workflow error as a failure only
        // when suspendErr is nil, and the host set it, so the suspension wins
        // over the error that accompanied it.
        if timed_out {
            return Err(CallError::Failed(format!(
                "send_signal_and_wait: no reply to signal \"{}\" from workflow \"{}\" within {}ms",
                signal_name, target_run_id, timeout_ms
            )));
        }
        Ok(response)
    }

    /// Reply to a signal, sending a response back to the sender.
    /// Mirrors Go's ReplyToSignal.
    ///
    /// `correlation_id` is `AwaitedSignal::reply_to`, which is the reply
    /// promise's ID, so replying is resolving that promise. An ID matching no
    /// promise is an error rather than a silent success, which is what makes a
    /// stale address visible instead of leaving the sender suspended until its
    /// timeout.
    pub fn reply_to_signal(&self, correlation_id: &str, response: &str) -> Result<(), String> {
        if correlation_id.is_empty() {
            return Err("reply_to_signal: empty correlation ID. Pass AwaitedSignal::reply_to from the signal being answered; it is empty when the sender used signal_workflow and is not waiting for a reply.".to_string());
        }
        self.resolve_promise(correlation_id, response).map_err(|e| {
            format!(
                "reply_to_signal(correlation_id=\"{}\"): {}",
                correlation_id, e
            )
        })
    }

    /// Wait for at least min_count signals from the named set, with rejection tracking.
    /// Mirrors Go's AwaitSignalsWithQuorum.
    ///
    /// The error type is `CallError`, not `String`, so a suspension raised by
    /// the inner `await_signals_ms` PROPAGATES rather than being flattened into
    /// a failure message. Flattening it would hand the workflow an `Err` that
    /// reads like a quorum error for a segment that merely needs to resume.
    pub fn await_signals_with_quorum(
        &self,
        signal_names: &[String],
        min_count: i32,
        max_rejections: i32,
        timeout_ms: i64,
    ) -> Result<Vec<SignalResult>, CallError> {
        let deadline =
            std::time::Instant::now() + std::time::Duration::from_millis(timeout_ms as u64);
        Self::quorum_over(
            signal_names,
            min_count,
            max_rejections,
            timeout_ms,
            || {
                deadline
                    .saturating_duration_since(std::time::Instant::now())
                    .as_millis() as i64
            },
            |names, remaining| self.await_signals_ms(names, remaining),
        )
    }

    /// The quorum loop itself, over an injected `await_signals` rather than the
    /// `extern "C"` import.
    ///
    /// Split out so it can be TESTED. Every other method on this type calls an
    /// import that exists only inside a cleat WASM runtime, which is why the
    /// stop-bit tests in this file say they "cannot drive the HostCalls
    /// methods" and are held from the Go side instead. That was survivable for
    /// a bit-decoding helper. It was not survivable here: cleat#1132 is a
    /// LOGIC defect in this loop, in all five SDKs at once, and no test in any
    /// language could reach the logic to fail on it.
    ///
    /// `remaining_ms` is injected for the same reason and is not a clock
    /// abstraction -- tests hand it a constant so the deadline never fires,
    /// leaving the host's own `timed_out` as the only source of a timeout.
    pub(crate) fn quorum_over<R, A>(
        signal_names: &[String],
        min_count: i32,
        max_rejections: i32,
        timeout_ms: i64,
        remaining_ms: R,
        mut await_signals: A,
    ) -> Result<Vec<SignalResult>, CallError>
    where
        R: Fn() -> i64,
        A: FnMut(&[&str], i64) -> Result<AwaitedSignal, CallError>,
    {
        // A quorum of N over a set of M names is unsatisfiable when N > M, and
        // it used to spin to the timeout and report "got k/N signals" -- a
        // message that describes a slow sender rather than a caller asking for
        // something arithmetic forbids. Once names narrow it is guaranteed to
        // fail, so it is refused here as the programming error it is.
        if min_count > signal_names.len() as i32 {
            return Err(CallError::Failed(format!(
                "await_signals_with_quorum: quorum of {} over {} name(s) {:?} is unsatisfiable; \
                 a quorum counts DISTINCT names, so it cannot exceed the size of the set",
                min_count,
                signal_names.len(),
                signal_names
            )));
        }

        let mut results: Vec<SignalResult> = Vec::new();
        let mut rejection_count = 0;

        // CLONED, not borrowed-and-filtered in place. `remaining` narrows below,
        // and `signal_names` belongs to the caller -- a workflow may still be
        // holding it.
        let mut remaining: Vec<String> = signal_names.to_vec();

        while (results.len() as i32) < min_count {
            let remaining_time = remaining_ms();
            if remaining_time <= 0 {
                return Err(CallError::Failed(format!(
                    "quorum timeout after {}ms: got {}/{} signals",
                    timeout_ms,
                    results.len(),
                    min_count
                )));
            }

            let awaited: Vec<&str> = remaining.iter().map(|s| s.as_str()).collect();
            let sig = await_signals(&awaited, remaining_time)?;
            if sig.timed_out {
                return Err(CallError::Failed(format!(
                    "quorum timeout after {}ms: got {}/{} signals",
                    timeout_ms,
                    results.len(),
                    min_count
                )));
            }

            // A name outside the requested set has not been asked for, and
            // counting it would reinstate the defect through the other door:
            // narrowing what we ASK for is only half the fix if we accept
            // whatever arrives.
            //
            // A well-behaved host returns one of the names it was given, so
            // this is unreachable through the engine's own await. It is here
            // because the fix must not rest on that politeness.
            if !remaining.iter().any(|n| n == &sig.name) {
                return Err(CallError::Failed(format!(
                    "await_signals_with_quorum: awaited {:?} and received {:?}, which is not \
                     among them; a quorum counts distinct names and cannot count this one",
                    remaining, sig.name
                )));
            }

            let payload = sig.payload.clone();
            let name = sig.name.clone();
            results.push(SignalResult {
                name: sig.name,
                payload: sig.payload,
                timed_out: false,
            });

            // Narrow the set: this name has voted, and a quorum counts VOTERS.
            //
            // Without this, every await was handed the full `signal_names`, so
            // three deliveries of one name satisfied a quorum of three with the
            // other two never sent (cleat#1132). The variable here was called
            // `remaining_names` and the comment above it described a `.filter()`
            // that was not in the code -- an affirmation nothing implemented,
            // which is why Rust was the SDK an auditor was most likely to skip.
            //
            // A rejection narrows too. A voter that votes no has voted, and
            // leaving it in the set would let one rejector trip max_rejections
            // alone -- the same defect wearing the other outcome.
            if let Some(i) = remaining.iter().position(|n| n == &name) {
                remaining.remove(i);
            }

            // Check for rejection if max_rejections >= 0.
            if max_rejections >= 0 && !payload.is_empty() {
                if let Ok(payload_map) = serde_json::from_str::<serde_json::Value>(&payload) {
                    if let Some(rejected) = payload_map.get("rejected").and_then(|v| v.as_bool()) {
                        if rejected {
                            rejection_count += 1;
                            if rejection_count > max_rejections {
                                return Err(CallError::Failed(format!(
                                    "quorum exceeded max rejections ({})",
                                    max_rejections
                                )));
                            }
                        }
                    }
                }
            }
        }

        Ok(results)
    }

    /// Send a signal to a target workflow (fire-and-forget).
    /// Mirrors Go's SignalWorkflow.
    pub fn signal_workflow(
        &self,
        target_run_id: &str,
        signal_name: &str,
        payload: &str,
    ) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_signal_workflow(
                target_run_id.as_ptr(),
                target_run_id.len() as u32,
                signal_name.as_ptr(),
                signal_name.len() as u32,
                payload.as_ptr(),
                payload.len() as u32,
            )
        };
        // The host refuses new work in a defer segment and marks the refusal with
        // bit 31 (IMPROVEMENT-PLAN 3.302). Ask BEFORE decoding: decode_simple_result
        // reads errCode from the low byte, where a stop is 0 -- an ordinary success
        // for a fire-and-forget call, so the guest would report the send as done.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("signal_workflow(target_run_id=\"{}\", signal_name=\"{}\") failed: host error code {}. Check that the target run ID and signal name are valid.", target_run_id, signal_name, err_code));
        }
        Ok(())
    }

    /// Set the virtual object scope. Returns the previous scope.
    /// Mirrors Go's SetScope.
    pub fn set_scope(&self, object_type: &str, instance_key: &str) -> String {
        let mut prev_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_set_scope(
                object_type.as_ptr(),
                object_type.len() as u32,
                instance_key.as_ptr(),
                instance_key.len() as u32,
                prev_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses a scope taken by a defer segment's workflow body
        // (cleat#4079 audit). This function has no error channel, so the stop goes
        // through suspend() inside stop_requested, which is what still ends the
        // segment when the body ignores the return.
        if stop_requested(result) {
            return String::new();
        }
        let (prev_len, _err_code) = memory::decode_simple_result(result);
        if prev_len > 0 {
            memory::read_result(&prev_buf, prev_len)
        } else {
            String::new()
        }
    }

    /// Get the current virtual object scope.
    /// Mirrors Go's GetScope.
    pub fn get_scope(&self) -> (String, String) {
        let mut obj_type_buf = vec![0u8; memory::out_buf_cap() as usize];
        let mut inst_key_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_get_scope(
                obj_type_buf.as_mut_ptr(),
                memory::out_buf_cap(),
                inst_key_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (obj_type_len, inst_key_len) = memory::decode_get_scope_result(result);
        let obj_type = if obj_type_len > 0 {
            memory::read_result(&obj_type_buf, obj_type_len)
        } else {
            String::new()
        };
        let inst_key = if inst_key_len > 0 {
            memory::read_result(&inst_key_buf, inst_key_len)
        } else {
            String::new()
        };
        (obj_type, inst_key)
    }

    /// Clear the virtual object scope. Returns the previous scope.
    /// Mirrors Go's ClearScope.
    pub fn clear_scope(&self) -> String {
        // Clear scope by setting it to empty strings.
        let mut prev_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_set_scope(
                std::ptr::null(),
                0u32,
                std::ptr::null(),
                0u32,
                prev_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (prev_len, _err_code) = memory::decode_simple_result(result);
        if prev_len > 0 {
            memory::read_result(&prev_buf, prev_len)
        } else {
            String::new()
        }
    }

    /// Generate a deterministic UUID from a seed.
    /// Mirrors Go's UUID.
    pub fn uuid(&self, seed: &str) -> String {
        let mut uuid_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_uuid(
                seed.as_ptr(),
                seed.len() as u32,
                uuid_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (uuid_len, _err_code) = memory::decode_simple_result(result);
        if uuid_len > 0 {
            memory::read_result(&uuid_buf, uuid_len)
        } else {
            String::new()
        }
    }

    /// Get the current workflow ID.
    pub fn workflow_id(&self) -> String {
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe { imports::cleat_workflow_id(buf.as_mut_ptr(), memory::out_buf_cap()) };
        let (id_len, _err_code) = memory::decode_simple_result(result);
        if id_len > 0 {
            memory::read_result(&buf, id_len)
        } else {
            String::new()
        }
    }

    /// Get the current run ID.
    pub fn run_id(&self) -> String {
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe { imports::cleat_run_id(buf.as_mut_ptr(), memory::out_buf_cap()) };
        let (id_len, _err_code) = memory::decode_simple_result(result);
        if id_len > 0 {
            memory::read_result(&buf, id_len)
        } else {
            String::new()
        }
    }

    /// Resolve a promise with a value. Mirrors Go's ResolvePromise.
    pub fn resolve_promise(&self, promise_id: &str, value: &str) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_resolve_promise(
                promise_id.as_ptr(),
                promise_id.len() as u32,
                value.as_ptr(),
                value.len() as u32,
            )
        };
        // The host refuses this call in a defer segment (cleat#4079): settling a promise is an effect another run may be
        // waiting on. Ask BEFORE decoding: decode_simple_result reads errCode from the low byte, where a stop is 0, an
        // ordinary success, so the guest would report the promise settled.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("resolve_promise(promise_id=\"{}\") failed: host error code {}. Check that the promise ID is valid.", promise_id, err_code));
        }
        Ok(())
    }

    /// Reject a promise with an error. Mirrors Go's RejectPromise.
    pub fn reject_promise(&self, promise_id: &str, error: &str) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_reject_promise(
                promise_id.as_ptr(),
                promise_id.len() as u32,
                error.as_ptr(),
                error.len() as u32,
            )
        };
        // The host refuses this call in a defer segment (cleat#4079): settling a promise is an effect another run may be
        // waiting on. Ask BEFORE decoding: decode_simple_result reads errCode from the low byte, where a stop is 0, an
        // ordinary success, so the guest would report the promise settled.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("reject_promise(promise_id=\"{}\") failed: host error code {}. Check that the promise ID is valid.", promise_id, err_code));
        }
        Ok(())
    }

    /// Fire-and-forget durable call. Mirrors Go's DurableSend.
    pub fn cleat_send(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
    ) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_send(
                service.as_ptr(),
                service.len() as u32,
                operation.as_ptr(),
                operation.len() as u32,
                request_json.as_ptr(),
                request_json.len() as u32,
            )
        };
        // The host refuses new work in a defer segment and marks the refusal with
        // bit 31 (IMPROVEMENT-PLAN 3.302). Ask BEFORE decoding: decode_simple_result
        // reads errCode from the low byte, where a stop is 0 -- an ordinary success
        // for a fire-and-forget call, so the guest would report the send as done.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("cleat_send(service=\"{}\", operation=\"{}\") failed: host error code {}. Check that the service and operation names are valid.", service, operation, err_code));
        }
        Ok(())
    }

    /// Schedule an invoke with a delay duration. Preferred over schedule_invoke_ms.
    pub fn schedule_invoke(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        delay: Duration,
    ) -> Result<(), String> {
        self.schedule_invoke_ms(service, operation, request_json, delay.as_millis() as i64)
    }

    /// Schedule an invoke with a delay in milliseconds. Mirrors Go's ScheduleInvoke.
    pub fn schedule_invoke_ms(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        delay_ms: i64,
    ) -> Result<(), String> {
        let result = unsafe {
            imports::schedule_invoke(
                service.as_ptr(),
                service.len() as u32,
                operation.as_ptr(),
                operation.len() as u32,
                request_json.as_ptr(),
                request_json.len() as u32,
                delay_ms,
            )
        };
        // The host refuses new work in a defer segment and marks the refusal with
        // bit 31 (IMPROVEMENT-PLAN 3.302). Ask BEFORE decoding: decode_simple_result
        // reads errCode from the low byte, where a stop is 0 -- an ordinary success
        // for a fire-and-forget call, so the guest would report the send as done.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("schedule_invoke(service=\"{}\", operation=\"{}\") failed: host error code {}. Check that the service and operation are valid.", service, operation, err_code));
        }
        Ok(())
    }

    /// Create a recurring workflow trigger from a cron expression.
    ///
    /// Returns the schedule ID, which `delete_cron` takes. Mirrors Go's
    /// `ScheduleCron(workflowName, cronExpr, timezone, inputJSON)`.
    ///
    /// `timezone` is optional: `""` means the engine's default. It is read
    /// host-side as a payload rather than as a required string, which is what
    /// makes the empty value legal rather than a bad-parameter error.
    pub fn schedule_cron(
        &self,
        workflow_name: &str,
        cron_expr: &str,
        timezone: &str,
        input_json: &str,
    ) -> Result<String, String> {
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_schedule_cron(
                workflow_name.as_ptr(),
                workflow_name.len() as u32,
                cron_expr.as_ptr(),
                cron_expr.len() as u32,
                timezone.as_ptr(),
                timezone.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // Ask BEFORE decoding. A cron schedule is new work with the longest
        // reach of anything in this family -- it registers a RECURRING trigger,
        // so a workflow that kept going after a refusal would leave something
        // starting fresh runs indefinitely. decode_simple_result reads errCode
        // from the low byte, where a stop is 0, and the length as 0: an empty
        // SUCCESSFUL response carrying an empty schedule ID.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (result_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            // Read the BUFFER, not the code. The host writes its own message
            // there on failure -- engine/schedules.go writes rec.Err into the
            // id buffer and returns packSimpleResult(1, written) -- so a guest
            // that prints the bare code throws away the only thing that says
            // what went wrong. That is IMPROVEMENT-PLAN 3.200, fixed there for
            // the generated Go adapters.
            //
            // Note this does NOT match what most of this file does: 15 of the
            // 22 wrappers here that have an output buffer still report a bare
            // code. The five that read it are cleat_call, cleat_call_heartbeat,
            // cleat_fetch, plugin_call and plugin_call_streaming. Following the
            // majority would have been the easy call and the wrong one; the
            // remaining 15 are tracked separately.
            // host_message_or, NOT read_result plus an is_empty() check: on a
            // bad-parameter refusal the host writes nothing, yet the sentinel
            // still decodes to a length of 4294967295, so read_result clamps it
            // to the (zero-filled) buffer and returns 64 KiB of NULs -- which is
            // non-empty, so the fallback below it was unreachable on exactly the
            // path it existed for. cleat#4035.
            return Err(memory::host_message_or(
                &buf,
                result_len,
                format!(
                "schedule_cron(workflow_name=\"{}\", cron_expr=\"{}\") failed: host error code {}.",
                workflow_name, cron_expr, err_code
            ),
            ));
        }
        Ok(memory::read_result(&buf, result_len))
    }

    /// Remove a previously registered cron schedule by its ID.
    ///
    /// The host refuses this in a defer segment's workflow body, past the end
    /// of its recorded history, and marks the refusal with bit 31 (cleat#4083).
    /// It was unguarded until then, and a terminated workflow's segment deleted
    /// a schedule the workflow had not reached. The refusal reads as error code
    /// 0 in this layout, which is a SUCCESSFUL delete, so the stop is tested
    /// before the result is decoded. A defer body's own call is not refused.
    pub fn delete_cron(&self, schedule_id: &str) -> Result<(), String> {
        let result =
            unsafe { imports::cleat_delete_cron(schedule_id.as_ptr(), schedule_id.len() as u32) };
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!(
                "delete_cron(schedule_id=\"{}\") failed: host error code {}. Check that the schedule ID exists.",
                schedule_id, err_code
            ));
        }
        Ok(())
    }

    /// List all registered cron schedules, as a JSON array.
    ///
    /// No stop-bit check, deliberately: this is a read that changes no schedule,
    /// so the host never refuses it (cleat#4083 left it unguarded on purpose).
    /// Unlike `delete_cron`, a refusal is not possible.
    pub fn list_crons(&self) -> Result<String, String> {
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe { imports::cleat_list_crons(buf.as_mut_ptr(), memory::out_buf_cap()) };
        let (result_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            // The host's message, not the code -- and host_message_or rather
            // than read_result, for the reason spelled out in schedule_cron:
            // an unwritten buffer decodes to a bogus length and reads back as
            // 64 KiB of NULs. cleat#4035.
            return Err(memory::host_message_or(
                &buf,
                result_len,
                format!("list_crons() failed: host error code {}.", err_code),
            ));
        }
        Ok(memory::read_result(&buf, result_len))
    }

    /// Run a child workflow detached (fire-and-forget).
    ///
    /// This does NOT mirror Go's `RunDetached`, though it used to say so. The
    /// two take different things and are not ports of each other:
    ///
    /// It did not mirror Go's for a long time, and this comment recorded the
    /// divergence: Go's took `fn func(h HostCalls) error`, a closure, which
    /// cannot cross the ABI, so Go's method was never wired to the import and
    /// its unwired branch returned nil -- a silent success. #806 changed Go's
    /// exported signature to `RunDetached(name, inputJSON string) error`, so
    /// the three agree now:
    ///
    /// ```text
    /// Rust    run_detached(name: &str, input_json: &str) -> Result<(), String>
    /// engine  cleat_run_detached(name, inputJSON)
    /// Go      RunDetached(name, inputJSON string) error
    /// ```
    ///
    /// See [`Self::start_detached`] for the form that hands back the run id.
    pub fn run_detached(&self, name: &str, input_json: &str) -> Result<(), String> {
        let result = unsafe {
            imports::cleat_run_detached(
                name.as_ptr(),
                name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.111). Ask BEFORE decoding: this call
        // decodes as a simple result, in which bit 31 is not a field, so a stop
        // read field-first is an err_code of 0 -- a SUCCESS.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }

        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("run_detached(name=\"{}\") failed: host error code {}. Check that the workflow name is correct.", name, err_code));
        }
        Ok(())
    }

    /// Start a detached workflow and return its run id.
    ///
    /// Identical to [`Self::run_detached`] except that the run id the host
    /// already computes is written back, so the caller has a handle to the run
    /// -- to poll it, signal it, or record it somewhere durable. `run_detached`
    /// computes the same id and discards it.
    ///
    /// The started workflow is NOT a child: this workflow does not await it, is
    /// not its parent, and completing or being cancelled does not affect it.
    pub fn start_detached(&self, name: &str, input_json: &str) -> Result<String, String> {
        let mut run_id_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_start_detached(
                name.as_ptr(),
                name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                run_id_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.111). Ask BEFORE decoding: this call
        // decodes as a simple result, in which bit 31 is not a field, so a stop
        // read field-first is an err_code of 0 -- a SUCCESS.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }

        let (run_id_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(memory::host_message_or(&run_id_buf, run_id_len, format!("start_detached(name=\"{}\") failed: host error code {}. Check that the workflow name is correct.", name, err_code)));
        }
        Ok(memory::read_result(&run_id_buf, run_id_len))
    }

    /// Await all children workflows. Returns aggregated JSON results.
    pub fn await_all_children(&self, run_ids: &[&str]) -> Result<String, CallError> {
        let run_ids_json = serde_json::to_string(run_ids)
            .map_err(|e| CallError::Failed(format!("serialize run_ids: {}", e)))?;
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_await_all_children(
                run_ids_json.as_ptr(),
                run_ids_json.len() as u32,
                buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        if result == memory::SUSPEND_SENTINEL {
            return Err(suspend());
        }
        let (result_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(CallError::Failed(memory::host_message_or(&buf, result_len, format!("await_all_children(run_ids={}) failed: host error code {}. Check that the run IDs are valid.", run_ids_json, err_code))));
        }
        let resp = memory::read_result(&buf, result_len);
        Ok(resp)
    }

    /// Poll a single child workflow for completion without suspending. Returns (result, error).
    pub fn poll_child(&self, run_id: &str) -> (String, Option<String>) {
        let mut result_buf = vec![0u8; memory::out_buf_cap() as usize];
        let r = unsafe {
            imports::cleat_poll_child(
                run_id.as_ptr(),
                run_id.len() as u32,
                result_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (result_len, err_code) = memory::decode_simple_result(r);
        if err_code != 0 {
            return (String::new(), Some(memory::host_message_or(&result_buf, result_len, format!("poll_child(run_id=\"{}\") failed: host error code {}. Check that the run ID is valid.", run_id, err_code))));
        }
        let result = memory::read_result(&result_buf, result_len);
        (result, None)
    }

    /// Await any of the given child workflows to complete. Returns the result JSON.
    pub fn await_any_child(&self, run_ids: &[&str]) -> Result<String, CallError> {
        let run_ids_json = serde_json::to_string(run_ids)
            .map_err(|e| CallError::Failed(format!("serialize run_ids: {}", e)))?;
        let mut buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_await_any_child(
                run_ids_json.as_ptr(),
                run_ids_json.len() as u32,
                buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        if result == memory::SUSPEND_SENTINEL {
            return Err(suspend());
        }
        let (result_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(CallError::Failed(memory::host_message_or(&buf, result_len, format!("await_any_child(run_ids={}) failed: host error code {}. Check that the run IDs are valid.", run_ids_json, err_code))));
        }
        let resp = memory::read_result(&buf, result_len);
        Ok(resp)
    }

    /// Typed version of child_workflow using serde for serialization.
    pub fn child_workflow_typed<T: serde::Serialize>(
        &self,
        name: &str,
        input: &T,
    ) -> Result<String, String> {
        let input_json =
            serde_json::to_string(input).map_err(|e| format!("serialize input: {}", e))?;
        let (run_id, err) = self.child_workflow(name, &input_json);
        if let Some(e) = err {
            return Err(e);
        }
        Ok(run_id)
    }

    /// Typed version of await_child using serde for deserialization.
    pub fn await_child_typed<T: serde::de::DeserializeOwned>(
        &self,
        run_id: &str,
    ) -> Result<T, String> {
        let result_json = self.await_child(run_id).map_err(|e| e.to_string())?;
        serde_json::from_str(&result_json).map_err(|e| format!("deserialize result: {}", e))
    }

    /// Typed version of cleat_call using serde for serialization/deserialization.
    ///
    /// Returns the [`CallError`] `cleat_call` returned, unchanged, so `code()` and `retryable()` survive (cleat#5271). A request
    /// that does not serialize, or a response that does not deserialize, is `CallError::Failed`.
    pub fn cleat_call_typed<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        service: &str,
        operation: &str,
        request: &T,
    ) -> Result<R, CallError> {
        let request_json = serialize_request(request)?;
        let resp_json = self.cleat_call(service, operation, &request_json)?;
        deserialize_response(&resp_json)
    }

    /// Durable call with a retry policy, run wherever the policy belongs.
    ///
    /// A policy whose worst-case total backoff fits in the tenant's host-retry
    /// budget runs on the HOST, inside one segment, holding the worker -- the way
    /// non-durable code would do it, which for a retry finishing in seconds is
    /// what a caller expects. A longer policy suspends between attempts instead,
    /// releasing the worker, at the cost of one segment and one replay per
    /// backoff.
    ///
    /// IMPROVEMENT-PLAN 3.88. This method used to take the host path for ANY
    /// policy, which is what the Go SDK now avoids and what made an hour-long
    /// backoff hold a worker for an hour -- or, since 3.90 gave wall clock its
    /// own bound, get the invocation killed at `--wasm-wall-clock-ceiling`
    /// rather than completing. Changed 2026-09-03 while the SDK had no users.
    ///
    /// Use `cleat_call_with_host_retry` to demand the host loop regardless.
    /// The error type is `CallError` because ONE of the two paths suspends: a
    /// policy too long for the host loop falls through to `sdk_level_retry`,
    /// which sleeps between attempts. Which path a policy takes is decided by
    /// the HOST, which refuses a too-long policy with
    /// `CallError::RetryPolicyTooLong` before making any call -- so a caller
    /// cannot tell from the call site whether this one suspends, which is
    /// exactly why it must be able to say so in its type.
    ///
    /// The decision used to be made here, against a constant compiled into this
    /// crate. It moved to the host so a tenant can set its own budget and an
    /// operator can cap it; IMPROVEMENT-PLAN 3.94 step 4.
    pub fn cleat_call_with_retry<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        service: &str,
        operation: &str,
        request: &T,
        retry_policy: &RetryPolicy,
    ) -> Result<R, CallError> {
        let request_json = serialize_request(request)?;
        let response =
            self.cleat_call_with_retry_json(service, operation, &request_json, retry_policy)?;
        deserialize_response(&response)
    }

    /// [`cleat_call_with_retry`](Self::cleat_call_with_retry) taking the request as JSON text, and returning the response text.
    ///
    /// The text goes to the host byte for byte, with no serde round trip in between (cleat#5235): a caller that already holds
    /// the request as text (a request near the host's payload cap, or one whose key order or number formatting matters) gets
    /// exactly what it passed, as the Go and Python SDKs do. The SDK-level fallback sends the same bytes.
    pub fn cleat_call_with_retry_json(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        retry_policy: &RetryPolicy,
    ) -> Result<String, CallError> {
        match self.cleat_call_with_host_retry_json(service, operation, request_json, retry_policy) {
            // Refused as too long for one segment. Nothing was called and no
            // attempt was consumed, so the SDK loop starts from attempt 1.
            Err(CallError::RetryPolicyTooLong) => {
                self.sdk_level_retry_json(service, operation, request_json, retry_policy)
            }
            other => other,
        }
    }

    /// Durable call whose retry policy runs on the HOST, whatever its length.
    ///
    /// The explicit form, and the mirror of Go's
    /// `HostCallsImpl.DurableCallWithRetry`: this crate applies no threshold of
    /// its own, because a caller naming this function has asked for the host
    /// loop specifically.
    ///
    /// The HOST still applies the tenant's budget and can refuse, returning
    /// `Err(CallError::RetryPolicyTooLong)`. Unlike `cleat_call_with_retry`
    /// this method does NOT fall back for you. That narrowing is deliberate: a
    /// long policy here used to be "the caller's choice", and on a shared
    /// deployment the budget bounds how long one tenant may hold a worker slot,
    /// so a guest able to opt out would make the limit advisory.
    ///
    /// One history event for the whole logical call, and the only path that
    /// produces the `retries exhausted` prefix the worker dead-letters on.
    /// The host loop backs off in-process and returns once, so this call does
    /// not suspend BETWEEN attempts. It can still return
    /// `Err(CallError::Suspended)`: the host refuses new work in a defer
    /// segment, and the refusal is read through
    /// [`cleat_call_with_host_retry_json`](Self::cleat_call_with_host_retry_json)
    /// before anything is decoded (cleat#5198). Treat that `Err` as the end of
    /// the segment, as every other durable call here. The error type is
    /// `CallError` so that the two retry entry points are substitutable and a
    /// caller can switch between them without rewriting its error handling.
    pub fn cleat_call_with_host_retry<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        service: &str,
        operation: &str,
        request: &T,
        retry_policy: &RetryPolicy,
    ) -> Result<R, CallError> {
        let request_json = serialize_request(request)?;
        let response =
            self.cleat_call_with_host_retry_json(service, operation, &request_json, retry_policy)?;
        deserialize_response(&response)
    }

    /// [`cleat_call_with_host_retry`](Self::cleat_call_with_host_retry) taking the request as JSON text, and returning the
    /// response text. The text goes to the host byte for byte (cleat#5235), as the Go and Python SDKs send it.
    ///
    /// This is the binding: the stop-bit test (cleat#5198) and the decode live here, and the serde form wraps it.
    pub fn cleat_call_with_host_retry_json(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        retry_policy: &RetryPolicy,
    ) -> Result<String, CallError> {
        let non_retryable_json = serde_json::to_string(&retry_policy.non_retryable_errors)
            .map_err(|e| CallError::Failed(format!("serialize non-retryable errors: {}", e)))?;
        let backoff_coefficient_100x = (retry_policy.backoff_multiplier * 100.0) as i64;
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_call_with_retry(
                service.as_ptr(),
                service.len() as u32,
                operation.as_ptr(),
                operation.len() as u32,
                request_json.as_ptr(),
                request_json.len() as u32,
                retry_policy.max_attempts as i64,
                retry_policy.initial_interval_ms as i64,
                backoff_coefficient_100x,
                retry_policy.maximum_interval_ms as i64,
                non_retryable_json.as_ptr(),
                non_retryable_json.len() as u32,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal with bit 31 (cleat#5198). Ask BEFORE decoding,
        // as `cleat_call` does: a stop read field-first is an ordinary failure, and the workflow would run on in a segment
        // that exists to prevent new work. `cleat_call_with_retry` delegates here, so it inherits the test.
        if stop_requested(result) {
            return Err(CallError::Suspended);
        }
        let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
        if err_code != 0 {
            // `call_error_from_host` turns code 6, the host's refusal of a policy too long for one segment, into
            // `RetryPolicyTooLong`. It is not a call failure: nothing was called.
            let err_msg = memory::host_message_or(&resp_buf, response_len, format!("cleat_call_with_retry(service=\"{}\", operation=\"{}\") failed: host error code {}.", service, operation, err_code));
            return Err(call_error_from_host(call_error_code, err_msg));
        }
        Ok(memory::read_result(&resp_buf, response_len))
    }

    /// The SDK-level retry loop: one attempt per segment, suspending in between.
    ///
    /// Mirrors `cleat/runtime.go`'s fallback loop deliberately, down to the
    /// backoff formula and the terminal message, because the two SDKs
    /// disagreeing about what one `RetryPolicy` means is the defect 3.88 is
    /// about. In particular the message is NOT the host loop's
    /// `retries exhausted` prefix, so a workflow exhausting a long policy is
    /// not dead-letterable -- on either SDK, now, rather than on one.
    ///
    /// This loop SUSPENDS, so its error type is `CallError` rather than
    /// `String`: the backoff `cleat_sleep_ms` between attempts returns
    /// `Err(CallError::Suspended)` and it is propagated with `?`, ending the
    /// segment. On the next segment replay fast-forwards the recorded attempts
    /// and the same sleep returns `Ok`, so the loop continues where it left off.
    ///
    /// Discarding that `Err` would re-issue the call after a sleep that had not
    /// happened. The compiler caught exactly that here during 3.87 -- the
    /// `#[must_use]` on `Result` flagged a bare `self.cleat_sleep_ms(..);` --
    /// which the panic version could not, because a panic left the loop by
    /// aborting the instance.
    fn sdk_level_retry_json(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        retry_policy: &RetryPolicy,
    ) -> Result<String, CallError> {
        let mut last_err = String::new();

        // The last attempt's code, kept so the exhausted error carries it (`None`: the last failure had none).
        let mut last_code: Option<u32> = None;

        for attempt in 1..=retry_policy.max_attempts {
            match self.cleat_call(service, operation, request_json) {
                Ok(resp_json) => return Ok(resp_json),
                // A stop ends the loop: the segment is suspending and a sleep and a second attempt would run new work in it.
                Err(CallError::Suspended) => return Err(CallError::Suspended),
                Err(err) => {
                    if is_non_retryable(&err, &retry_policy.non_retryable_errors) {
                        // The original error, so `code()` and `retryable()` survive.
                        return Err(err);
                    }
                    last_code = err.code();
                    last_err = err.to_string();
                }
            }

            if attempt < retry_policy.max_attempts {
                let mut backoff = (retry_policy.initial_interval_ms as f64)
                    * retry_policy.backoff_multiplier.powi((attempt - 1) as i32);
                if retry_policy.maximum_interval_ms > 0
                    && backoff > retry_policy.maximum_interval_ms as f64
                {
                    backoff = retry_policy.maximum_interval_ms as f64;
                }
                self.cleat_sleep_ms(backoff as i64)?;
            }
        }

        let message = format!(
            "durable: call {}.{} retry exhausted after {} attempts: {}",
            service, operation, retry_policy.max_attempts, last_err
        );
        Err(match last_code {
            Some(code) => call_error_from_host(code, message),
            None => CallError::Failed(message),
        })
    }

    /// Make an HTTP fetch request to an external endpoint.
    /// The headers parameter is a JSON object of string key-value pairs.
    /// Returns a FetchResult with status, headers, and body.
    pub fn cleat_fetch(
        &self,
        method: &str,
        url: &str,
        headers: &str,
        body: &str,
    ) -> Result<FetchResult, String> {
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_fetch(
                method.as_ptr(),
                method.len() as u32,
                url.as_ptr(),
                url.len() as u32,
                headers.as_ptr(),
                headers.len() as u32,
                body.as_ptr(),
                body.len() as u32,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }

        // cleat_fetch is packed with packSimpleResult (engine/memory.go:427), which puts the response length at bits
        // 32-63 -- so it is decoded with decode_simple_result, not decode_cleat_call_result, which reads bits 40-63.
        // Reading it the durable way returned 0 for every response under 256 bytes and a truncated length above that,
        // so every Rust guest's fetch parsed an empty buffer and failed with "parse fetch response: EOF ...". The other
        // six wrappers that use the durable decoder call hosts that really do pack durably; this one did not.
        let (response_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            let err_msg = memory::host_message_or(
                &resp_buf,
                response_len,
                format!(
                    "cleat_fetch(method=\"{}\", url=\"{}\") failed: host error code {}.",
                    method, url, err_code
                ),
            );
            return Err(err_msg);
        }
        let resp = memory::read_result(&resp_buf, response_len);
        serde_json::from_str(&resp).map_err(|e| format!("parse fetch response: {}", e))
    }

    /// Convenience method for HTTP GET requests.
    pub fn fetch_get(&self, url: &str) -> Result<FetchResult, String> {
        self.cleat_fetch("GET", url, "{}", "")
    }

    /// Acquire a concurrency lock with a TTL duration. Preferred over acquire_lock_ms.
    pub fn acquire_lock(&self, key: &str, ttl: Duration) -> (bool, Option<String>) {
        self.acquire_lock_ms(key, ttl.as_millis() as i64)
    }

    /// Acquire a concurrency lock in milliseconds. Mirrors Go's AcquireLockMs.
    /// Returns (acquired, error_message).
    pub fn acquire_lock_ms(&self, key: &str, ttl_ms: i64) -> (bool, Option<String>) {
        let result = unsafe { imports::cleat_acquire_lock(key.as_ptr(), key.len() as u32, ttl_ms) };
        // The host refuses new work in a defer segment and marks the refusal with
        // bit 31 (IMPROVEMENT-PLAN 3.301). Ask BEFORE decoding: this layout puts
        // `acquired` at bit 8 and errCode in the low byte, so a stop decodes as
        // errCode=0, acquired=false -- an ordinary "someone else holds it", and
        // the workflow takes its did-not-get-the-lock branch and runs on.
        if stop_requested(result) {
            return (
                false,
                Some(
                    "cleat: host refused this call -- the workflow is running its defer phase"
                        .to_string(),
                ),
            );
        }

        let err_code = (result as u64 & 0xFF) as u8;
        let acquired = ((result as u64 >> 8) & 0x1) != 0;
        if err_code != 0 {
            return (false, Some(format!("acquire_lock(key=\"{}\", ttl_ms={}) failed: host error code {}. Check that the lock key is valid.", key, ttl_ms, err_code)));
        }
        (acquired, None)
    }

    /// Release a concurrency lock previously acquired by this workflow.
    /// Mirrors Go's ReleaseLock.
    /// Returns None on success, or Some(error_message) on failure.
    pub fn release_lock(&self, key: &str) -> Option<String> {
        let result = unsafe { imports::cleat_release_lock(key.as_ptr(), key.len() as u32) };
        let err_code = (result as u64 & 0xFF) as u8;
        if err_code != 0 {
            return Some(format!("release_lock(key=\"{}\") failed: host error code {}. Check that the lock key is valid and the lock is held.", key, err_code));
        }
        None
    }

    // ── R1.1: continue_as_new_versioned ───────────────────────────────────

    /// Continue as new with an explicit version. Mirrors Go's ContinueAsNewWithVersion.
    pub fn continue_as_new_versioned(
        &self,
        input_json: &str,
        new_version: i32,
    ) -> Result<(), String> {
        // IMPROVEMENT-PLAN 3.35 phase 4. Before the host call: the workflow's
        // result is already decided by the time defers run, so a recorded
        // continuation is one the worker will never take.
        if crate::defer::in_defer_phase() {
            return Err(crate::defer::defer_phase_refusal(
                "continue_as_new_versioned",
            ));
        }
        let result = unsafe {
            imports::cleat_continue_as_new_versioned(
                input_json.as_ptr(),
                input_json.len() as u32,
                new_version,
            )
        };
        // cleat#4159: the host refuses a continuation in a defer segment. Read as a plain error code a stop is a success.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (_extra, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(format!("continue_as_new_versioned(...) failed: host error code {}. Check that the input JSON is valid.", err_code));
        }
        Ok(())
    }

    // ── R1.2: cleat_call_heartbeat ────────────────────────────────────────

    /// Durable call with heartbeat. Mirrors Go's DurableCallWithHeartbeat.
    /// Returns the response JSON, or the failure as a [`CallError`]: `Suspended` for a stop, otherwise the host's call-error
    /// code via [`CallError::code`] and [`CallError::retryable`].
    pub fn cleat_call_heartbeat(
        &self,
        service: &str,
        operation: &str,
        request_json: &str,
        heartbeat_interval_ms: i64,
    ) -> Result<String, CallError> {
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_call_heartbeat(
                service.as_ptr(),
                service.len() as u32,
                operation.as_ptr(),
                operation.len() as u32,
                request_json.as_ptr(),
                request_json.len() as u32,
                heartbeat_interval_ms,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(CallError::Suspended);
        }

        let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
        if err_code != 0 {
            let err_msg = memory::host_message_or(&resp_buf, response_len, format!("cleat_call_heartbeat(service=\"{}\", operation=\"{}\") failed: host error code {}.", service, operation, err_code));
            return Err(call_error_from_host(call_error_code, err_msg));
        }
        Ok(memory::read_result(&resp_buf, response_len))
    }

    /// Typed version of cleat_call_heartbeat using serde for serialization/deserialization.
    ///
    /// Returns the [`CallError`] `cleat_call_heartbeat` returned, unchanged (cleat#5271). See [`cleat_call_typed`](Self::cleat_call_typed).
    pub fn cleat_call_heartbeat_typed<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        service: &str,
        operation: &str,
        request: &T,
        heartbeat_interval_ms: i64,
    ) -> Result<R, CallError> {
        let request_json = serialize_request(request)?;
        let resp_json =
            self.cleat_call_heartbeat(service, operation, &request_json, heartbeat_interval_ms)?;
        deserialize_response(&resp_json)
    }

    // ── R1.3: cleat_side_effect ──────────────────────────────────────────

    /// Record a non-deterministic computation result in event history on first
    /// execution, returning the cached result on replay. Mirrors Go's SideEffect.
    ///
    /// The value was computed BEFORE the host could be asked, so this cannot stop the computation running again on replay (the host now
    /// returns the recorded value instead of failing the replay). To freeze a value, use [`Self::side_effect_with`] (cleat#4113).
    pub fn side_effect(&self, computed_result: &str) -> Result<String, String> {
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_side_effect(
                computed_result.as_ptr(),
                computed_result.len() as u32,
                out_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // Bit 31 before any field. IMPROVEMENT-PLAN 3.300.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (out_len, err_code) = memory::decode_simple_result(result);
        if err_code != 0 {
            return Err(memory::host_message_or(
                &out_buf,
                out_len,
                format!(
                    "side_effect(...) failed: host error code {}. Check that the input is valid.",
                    err_code
                ),
            ));
        }
        let out = memory::read_result(&out_buf, out_len);
        Ok(out)
    }

    /// Typed version of side_effect using serde for serialization/deserialization.
    ///
    /// Takes an already computed value, so it cannot freeze anything: the computation ran before the host could be asked. Prefer
    /// [`Self::side_effect_typed_with`].
    pub fn side_effect_typed<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        computed: &T,
    ) -> Result<R, String> {
        let input_json =
            serde_json::to_string(computed).map_err(|e| format!("serialize input: {}", e))?;
        let result_json = self.side_effect(&input_json)?;
        serde_json::from_str(&result_json).map_err(|e| format!("deserialize result: {}", e))
    }

    /// Ask the host whether the history already holds the value of the side effect at this step (cleat#4113, ABI 2.43a).
    ///
    /// `Ok(Some(v))`: it does, the step is consumed, and the caller must NOT run its function or call [`Self::side_effect`].
    /// `Ok(None)`: nothing is recorded and nothing changed. `Err`: a refused call (the workflow is stopping) or a replay divergence.
    pub fn side_effect_recorded(&self) -> Result<Option<String>, String> {
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_side_effect_recorded(out_buf.as_mut_ptr(), memory::out_buf_cap())
        };
        // Bit 31 before any field: a fresh lookup in a stopped workflow is refused so the function never runs.
        if stop_requested(result) {
            return Err(
                "cleat: host refused this call -- the workflow is running its defer phase"
                    .to_string(),
            );
        }
        let (out_len, status) = memory::decode_simple_result(result);
        match status {
            0 => Ok(Some(memory::read_result(&out_buf, out_len))),
            2 => Ok(None),
            code => Err(memory::host_message_or(
                &out_buf,
                out_len,
                format!("side_effect_recorded() failed: host status {}.", code),
            )),
        }
    }

    /// Freeze a value: call `f` once, on first execution, and record its result; on every replay return the recorded value WITHOUT calling
    /// `f` (cleat#4113). `f` must not make host calls: each consumes a step of the history.
    ///
    /// This is [`Self::side_effect`] done in the order that works: ask the host first, compute only if nothing is recorded.
    pub fn side_effect_with<F: FnOnce() -> String>(&self, f: F) -> Result<String, String> {
        if let Some(recorded) = self.side_effect_recorded()? {
            return Ok(recorded);
        }
        self.side_effect(&f())
    }

    /// [`Self::side_effect_with`] with serde on both sides.
    pub fn side_effect_typed_with<R, F>(&self, f: F) -> Result<R, String>
    where
        R: serde::Serialize + serde::de::DeserializeOwned,
        F: FnOnce() -> R,
    {
        let json = self.side_effect_with(|| {
            serde_json::to_string(&f()).unwrap_or_else(|e| format!("\"__serialize_error: {}\"", e))
        })?;
        serde_json::from_str(&json).map_err(|e| format!("deserialize result: {}", e))
    }

    // ── R1.4: plugin_call_streaming ──────────────────────────────────────

    /// Call a plugin function with streaming support. Mirrors Go's PluginCallStreaming.
    /// Returns the response JSON, or the failure as a [`CallError`]: `Suspended` for a stop, otherwise the host's call-error
    /// code via [`CallError::code`] and [`CallError::retryable`].
    pub fn plugin_call_streaming(
        &self,
        plugin_name: &str,
        function_name: &str,
        input_json: &str,
    ) -> Result<String, CallError> {
        let mut resp_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_plugin_call_streaming(
                plugin_name.as_ptr(),
                plugin_name.len() as u32,
                function_name.as_ptr(),
                function_name.len() as u32,
                input_json.as_ptr(),
                input_json.len() as u32,
                resp_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        // The host refuses new work in a defer segment and marks the refusal
        // with bit 31 (IMPROVEMENT-PLAN 3.84). Ask BEFORE decoding: in the
        // await-signals layout that bit overlaps a real field, so decoding
        // first would read a stop as an ordinary result.
        if stop_requested(result) {
            return Err(CallError::Suspended);
        }

        let (response_len, call_error_code, err_code) = memory::decode_cleat_call_result(result);
        if err_code != 0 {
            let err_msg = memory::host_message_or(
                &resp_buf,
                response_len,
                plugin_call_fallback("plugin_call_streaming", plugin_name, function_name, result),
            );
            return Err(call_error_from_host(call_error_code, err_msg));
        }
        Ok(memory::read_result(&resp_buf, response_len))
    }

    /// Typed version of plugin_call_streaming using serde for serialization/deserialization.
    ///
    /// Returns the [`CallError`] `plugin_call_streaming` returned, unchanged (cleat#5271). See [`cleat_call_typed`](Self::cleat_call_typed).
    pub fn plugin_call_streaming_typed<T: serde::Serialize, R: serde::de::DeserializeOwned>(
        &self,
        plugin_name: &str,
        function_name: &str,
        request: &T,
    ) -> Result<R, CallError> {
        let request_json = serialize_request(request)?;
        let resp_json = self.plugin_call_streaming(plugin_name, function_name, &request_json)?;
        deserialize_response(&resp_json)
    }

    /// Validate and canonicalize a JSON string via the host's encoding/json.
    ///
    /// Parses the input JSON, then re-serializes it with sorted keys and
    /// canonical formatting. Returns `Some(normalized_json)` on success,
    /// `None` if the input is not valid JSON or exceeds the 65536-byte
    /// output buffer.
    #[cfg(target_arch = "wasm32")]
    pub fn json_parse(&self, json: &str) -> Option<String> {
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_json_parse(
                json.as_ptr(),
                json.len() as u32,
                out_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (written, err_code) = memory::decode_simple_result(result);
        if err_code != 0 || written == 0 {
            return None;
        }
        Some(memory::read_result(&out_buf, written))
    }

    /// Non-WASM stub for `json_parse`.
    /// Returns the input unchanged (no host normalization available on native targets).
    #[cfg(not(target_arch = "wasm32"))]
    pub fn json_parse(&self, json: &str) -> Option<String> {
        Some(json.to_string())
    }

    /// Validate and re-serialize a JSON value via the host's encoding/json.
    ///
    /// Identical behavior to `json_parse` — both parse then re-serialize
    /// through the host's `encoding/json`. Provided as a semantic alias for
    /// SDK ergonomics. Returns `Some(normalized_json)` on success,
    /// `None` if the input is not valid JSON or exceeds the 65536-byte
    /// output buffer.
    #[cfg(target_arch = "wasm32")]
    pub fn json_stringify(&self, value: &str) -> Option<String> {
        let mut out_buf = vec![0u8; memory::out_buf_cap() as usize];
        let result = unsafe {
            imports::cleat_json_stringify(
                value.as_ptr(),
                value.len() as u32,
                out_buf.as_mut_ptr(),
                memory::out_buf_cap(),
            )
        };
        let (written, err_code) = memory::decode_simple_result(result);
        if err_code != 0 || written == 0 {
            return None;
        }
        Some(memory::read_result(&out_buf, written))
    }

    /// Non-WASM stub for `json_stringify`.
    /// Returns the input unchanged (no host normalization available on native targets).
    #[cfg(not(target_arch = "wasm32"))]
    pub fn json_stringify(&self, value: &str) -> Option<String> {
        Some(value.to_string())
    }
}

/// Result of an await_signals call.
#[derive(Debug, Clone)]
pub struct SignalResult {
    pub name: String,
    pub payload: String,
    pub timed_out: bool,
}

/// `callErrorCode` 6 -- the host declined to run a retry policy in one segment.
///
/// Wire ABI, defined in `ABI.md` and packed by the engine. A value here can be
/// added but never changed; this crate decodes it and must not guess.
pub const CALL_ERROR_RETRY_POLICY_TOO_LONG: u32 = 6;

/// `callErrorCode` 7 -- the host had more to write than this guest's output
/// buffer could hold, so the value received is a PREFIX of the real one.
///
/// Before cleat#1312 the host cut the value silently and reported only the
/// bytes it wrote, so a truncated response and a short one were the same thing
/// from here.
///
/// Wire ABI, defined in `ABI.md` and packed by the engine. A value here can be
/// added but never changed; this crate decodes it and must not guess.
pub const CALL_ERROR_OUTPUT_TRUNCATED: u32 = 7;

/// Whether `err` is one the caller declared non-retryable.
///
/// The rule is Go's `isNonRetryable` (`cleat/runtime_workflow.go`): an entry
/// matches when the failure's text EQUALS it or starts with `entry + ":"`.
/// Never a substring, because a short entry such as `"4"` would then stop the
/// retry of `error 404`, and a sentence that merely MENTIONS a code
/// (`RETRY_LATER: after INSUFFICIENT_FUNDS clears`) would stop it too. An empty
/// entry is skipped: `contains("")` is always true, so it used to stop every
/// retry. Case is significant, as in Go.
fn is_non_retryable(err: &CallError, declared: &[String]) -> bool {
    let text = err.to_string();
    declared.iter().any(|code| {
        !code.is_empty()
            && (text == *code
                || text
                    .strip_prefix(code.as_str())
                    .is_some_and(|rest| rest.starts_with(':')))
    })
}

/// Retry policy for cleat_call_with_retry.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RetryPolicy {
    pub max_attempts: u32,
    pub initial_interval_ms: u64,
    pub backoff_multiplier: f64,
    pub maximum_interval_ms: u64,
    /// Error codes that must not be retried. An entry matches a failure whose
    /// text EQUALS it, or starts with the entry followed by `:` (the
    /// `code: message` form a service speaks), exactly as the Go SDK's
    /// `isNonRetryable` does; it is NOT a substring match, and an empty entry
    /// matches nothing. Serialized as JSON array when passed to the host.
    #[serde(default)]
    pub non_retryable_errors: Vec<String>,
}

/// Result from an HTTP fetch request.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct FetchResult {
    pub status: u16,
    #[serde(default)]
    pub headers: HashMap<String, String>,
    #[serde(default)]
    pub body: String,
}

#[cfg(test)]
mod stop_bit_tests {
    use super::*;

    // IMPROVEMENT-PLAN 3.84, 3.107. The host marks a call it refuses in a defer
    // segment with bit 31. Until this existed the Rust SDK read that word
    // through whichever layout the call it made returns, and every one of those
    // readings is a plausible ordinary result.
    //
    // These test stop_requested and the layout overlap directly. They cannot
    // drive the HostCalls methods, because those call `extern "C"` imports that
    // only exist inside a cleat WASM runtime. The structural guarantee that
    // every method calls stop_requested before decoding is held from the other
    // side, by engine/rust_sdk_stop_bit_parity_test.go.

    #[test]
    fn a_refused_call_is_recognised_and_marks_the_segment_suspending() {
        crate::clear_suspended();
        assert!(stop_requested(memory::SUSPEND_STOP_BIT));
        assert!(
            crate::is_suspended(),
            "stop_requested must route through suspend() so the \
            #[cleat_entry] backstop still ends the segment when a workflow body discards the \
            error half of a tuple return"
        );
    }

    // cleat_fetch is packed with packSimpleResult (length at bits 32-63), and used to be decoded with
    // decode_cleat_call_result (length at bits 40-63). Every response under 256 bytes therefore decoded as a ZERO length, so the
    // guest parsed an empty buffer and reported "parse fetch response: EOF while parsing a value". This test DOCUMENTS the two
    // layouts and states their difference as an assertion; it does NOT catch a wrapper that uses the wrong decoder (it passes on
    // the old decoder too), because every wrapper calls an `extern "C"` import that exists only inside a WASM runtime. What goes
    // red on the old decoder is an end-to-end test of a fetch: tests/typescript/typescript_utilities_test.go.
    #[test]
    fn a_simple_result_carries_its_length_at_bits_32_to_63() {
        for len in [0u32, 1, 40, 255, 256, 1024, 65535] {
            // What engine/memory.go packSimpleResult(errCode=0, written=len) returns.
            let packed: i64 = (len as i64) << 32;
            let (simple_len, err_code) = memory::decode_simple_result(packed);
            assert_eq!(
                simple_len, len,
                "decode_simple_result lost the length of a {}-byte response",
                len
            );
            assert_eq!(err_code, 0);

            // The durable decoder reads bits 40-63, which is len >> 8 -- the defect, stated as an assertion so the two
            // layouts cannot be confused again without this failing.
            let (durable_len, _, _) = memory::decode_cleat_call_result(packed);
            assert_eq!(
                durable_len,
                len >> 8,
                "the durable decoder reads a different field; that is why fetch broke"
            );
        }
    }

    #[test]
    fn an_ordinary_success_is_left_alone() {
        crate::clear_suspended();
        // A successful cleat_call: response_len=1024 in bits 40-63, err_code=0.
        let ok: i64 = 1024 << 40;
        assert!(!stop_requested(ok));
        assert!(!crate::is_suspended());
        let (response_len, _, err_code) = memory::decode_cleat_call_result(ok);
        assert_eq!(response_len, 1024);
        assert_eq!(err_code, 0);
    }

    #[test]
    fn an_ordinary_failure_is_left_alone() {
        // err_code=1 with a message in the buffer is a normal failure, not a
        // stop. A guard that fired on any non-zero word would break every error
        // path in the SDK.
        crate::clear_suspended();
        let err: i64 = (12 << 40) | 1;
        assert!(!stop_requested(err));
        assert!(!crate::is_suspended());
    }

    #[test]
    fn the_stop_bit_is_not_the_export_suspend_sentinel() {
        // The two travel in opposite directions and confusing them is silent:
        // SUSPEND_SENTINEL is bit 62, what the guest returns to the host from an
        // export, and the host never sets it in a result word.
        crate::clear_suspended();
        assert_eq!(memory::SUSPEND_STOP_BIT, 1 << 31);
        assert_eq!(memory::SUSPEND_SENTINEL, 1 << 62);
        assert_eq!(memory::SUSPEND_STOP_BIT & memory::SUSPEND_SENTINEL, 0);
        assert!(!stop_requested(memory::SUSPEND_SENTINEL));
    }

    #[test]
    fn decoding_first_would_read_a_stop_as_a_timeout() {
        // Why stop_requested must be called BEFORE any field is decoded, stated
        // as a test rather than as a comment. In the await-signals layout bit 31
        // lands inside the timed-out field, so a caller that decoded first would
        // report a normal timeout and the workflow would carry on -- doing the
        // new work the defer segment exists to prevent, with nothing to see.
        //
        // If this ever fails because the layout moved, the ordering requirement
        // has not gone away; it has moved to whichever field now overlaps bit 31.
        let (_, _, timed_out, _) = memory::decode_await_signals_result(memory::SUSPEND_STOP_BIT);
        assert!(
            timed_out,
            "bit 31 no longer lands in the await-signals timed-out field; \
            re-check which field it overlaps and update the ordering note on stop_requested"
        );
    }
}

#[cfg(test)]
mod quorum_conformance {
    use super::*;
    use serde_json::Value;

    // The table is shared with every other SDK, embedded at compile time so a
    // test binary run from any directory reads the same bytes. cleat#1136: the
    // quorum defect was identical in five languages and no test compared them,
    // which is why it survived a fix in one of them.
    const CASES: &str = include_str!(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../tests/conformance/quorum_cases.json"
    ));

    /// Map this SDK's wording onto the table's semantic tag.
    ///
    /// The table deliberately does not carry message text -- five SDKs word
    /// these differently and always will. This function is the translation, and
    /// it is the only place in the Rust tests that knows a message string.
    fn kind_of(err: &CallError) -> String {
        let msg = format!("{:?}", err);
        for (needle, kind) in [
            ("unsatisfiable", "unsatisfiable"),
            ("which is not", "out_of_set"),
            ("quorum timeout", "timeout"),
            ("max rejections", "rejections"),
        ] {
            if msg.contains(needle) {
                return kind.to_string();
            }
        }
        format!("UNCLASSIFIED({})", msg)
    }

    fn strings(v: &Value) -> Vec<String> {
        v.as_array()
            .unwrap()
            .iter()
            .map(|s| s.as_str().unwrap().to_string())
            .collect()
    }

    #[test]
    fn every_case_in_the_shared_table_holds() {
        let doc: Value = serde_json::from_str(CASES).expect("the shared table must parse");
        let cases = doc["cases"].as_array().expect("cases must be an array");
        assert!(!cases.is_empty(), "an empty table would pass vacuously");

        for case in cases {
            let name = case["name"].as_str().unwrap();
            let signal_names = strings(&case["signal_names"]);
            let min_count = case["min_count"].as_i64().unwrap() as i32;
            let max_rejections = case["max_rejections"].as_i64().unwrap() as i32;
            let polite = case["host"].as_str().unwrap() == "polite";
            let deliveries = strings(&case["deliveries"]);
            let payload_for = |n: &str| -> String {
                case.get("payloads")
                    .and_then(|p| p.get(n))
                    .and_then(|p| p.as_str())
                    .unwrap_or("{\"ok\":true}")
                    .to_string()
            };
            let expect = &case["expect"];

            // The caller's own collection, kept to check it is not edited.
            let caller_set = signal_names.clone();

            let mut asked: Vec<Vec<String>> = Vec::new();
            let mut i = 0usize;
            let timed_out = AwaitedSignal {
                name: String::new(),
                payload: String::new(),
                timed_out: true,
                reply_to: String::new(),
            };

            // remaining_ms is a constant: the deadline must never be what ends a
            // case, so the host's own timed_out is the only source of a timeout
            // and the assertions are about the loop rather than about the clock.
            let outcome = HostCalls::quorum_over(
                &signal_names,
                min_count,
                max_rejections,
                60_000,
                || 60_000,
                |want, _ms| {
                    asked.push(want.iter().map(|s| s.to_string()).collect());
                    while i < deliveries.len() {
                        let n = deliveries[i].clone();
                        i += 1;
                        // A polite host hands over a queued name only while that
                        // name is still awaited, which is what the engine does.
                        // An impolite one hands over whatever is queued.
                        if !polite || want.iter().any(|w| *w == n) {
                            return Ok(AwaitedSignal {
                                payload: payload_for(&n),
                                name: n,
                                timed_out: false,
                                reply_to: String::new(),
                            });
                        }
                    }
                    Ok(timed_out.clone())
                },
            );

            match expect["outcome"].as_str().unwrap() {
                "ok" => {
                    let got = outcome
                        .unwrap_or_else(|e| panic!("{}: expected success, got {:?}", name, e));
                    let got_names: Vec<String> = got.iter().map(|r| r.name.clone()).collect();
                    assert_eq!(
                        got_names,
                        strings(&expect["result_names"]),
                        "{}: result names",
                        name
                    );
                }
                "error" => {
                    let err = match outcome {
                        Ok(got) => {
                            let got_names: Vec<String> =
                                got.iter().map(|r| r.name.clone()).collect();
                            panic!("{}: expected an error, got {:?}", name, got_names)
                        }
                        Err(e) => e,
                    };
                    assert_eq!(
                        kind_of(&err),
                        expect["error_kind"].as_str().unwrap(),
                        "{}: failed for the wrong reason: {:?}",
                        name,
                        err
                    );
                }
                other => panic!("{}: unknown expected outcome {:?}", name, other),
            }

            // The narrowing is the mechanism, and this is the assertion that
            // sees it. Checking only the outcome passes against an
            // implementation that fails for an unrelated reason.
            let want_asked: Vec<Vec<String>> = expect["awaited_sets"]
                .as_array()
                .unwrap()
                .iter()
                .map(strings)
                .collect();
            assert_eq!(asked, want_asked, "{}: the sets it awaited", name);

            if expect
                .get("caller_set_unchanged")
                .and_then(|v| v.as_bool())
                .unwrap_or(false)
            {
                assert_eq!(
                    signal_names, caller_set,
                    "{}: the caller's set was edited",
                    name
                );
            }
        }
    }
}

#[cfg(test)]
mod refused_parameter_tests {
    //! cleat#4035. Host-side stubs for the externs let the REAL wrappers run in a
    //! unit test, which is the only way this regression can be asserted: the bug is
    //! in how each wrapper decodes an error, so a test over a shared helper would
    //! stay green while any call site reverted.
    //!
    //! Every stub writes NOTHING into the caller's buffer and returns errBadParam
    //! (0xFFFFFFFF_00000001) -- exactly what engine/imports.go returns when its ABI
    //! wrapper refuses a parameter before the handler runs.
    //!
    //! `list_crons` takes no parameter, so it cannot reach that refusal by bad input;
    //! it is in the table because it decoded the payload the same way and the host
    //! can still refuse a call it will not serve. The other seven are reached by any
    //! parameter the wrapper refuses.

    use super::*;

    const ERR_BAD_PARAM: i64 = 0xFFFFFFFF_00000001u64 as i64;

    #[no_mangle]
    pub extern "C" fn cleat_schedule_cron(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _g: *const u8,
        _h: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn cleat_list_crons(_out: *mut u8, _out_max: u32) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn cleat_call(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn cleat_call_retry(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _g: i64,
        _h: i64,
        _i: i64,
        _j: i64,
        _k: *const u8,
        _l: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn cleat_call_heartbeat(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _g: i64,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn plugin_call(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn plugin_call_streaming(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    #[no_mangle]
    pub extern "C" fn cleat_fetch(
        _a: *const u8,
        _b: u32,
        _c: *const u8,
        _d: u32,
        _e: *const u8,
        _f: u32,
        _g: *const u8,
        _h: u32,
        _out: *mut u8,
        _out_max: u32,
    ) -> i64 {
        ERR_BAD_PARAM
    }

    /// The message of a refused call, asserting the failure kept the host's word: errBadParam's call-error field is
    /// `0xFF00_0000` (`(0xFFFFFFFF_00000001 >> 8) & 0xFFFF_FFFF`), a value outside the engine's table, passed through as it is
    /// (cleat#5197) rather than classified.
    fn refused_message<T: std::fmt::Debug>(r: Result<T, CallError>) -> String {
        match r {
            Err(CallError::Host { code, message }) => {
                assert_eq!(
                    code, 0xFF00_0000,
                    "a parameter refusal keeps the host's word"
                );
                message
            }
            other => panic!("refused: expected Err(Host), got {other:?}"),
        }
    }

    /// Every call site that decoded the error payload by hand before cleat#4035.
    /// Each entry returns the wrapper's error text.
    #[test]
    fn a_refused_parameter_never_returns_the_unwritten_buffer() {
        type Case = (&'static str, Box<dyn Fn() -> String>);
        let cases: Vec<Case> = vec![
            (
                "schedule_cron",
                Box::new(|| {
                    HostCalls
                        .schedule_cron("", "0 0 1 1 *", "", "{}")
                        .expect_err("refused")
                }),
            ),
            (
                "list_crons",
                Box::new(|| HostCalls.list_crons().expect_err("refused")),
            ),
            (
                "cleat_call",
                Box::new(|| refused_message(HostCalls.cleat_call("", "", "{}"))),
            ),
            (
                "cleat_call_with_host_retry_json",
                Box::new(|| {
                    refused_message(HostCalls.cleat_call_with_host_retry_json(
                        "",
                        "",
                        "{}",
                        &RetryPolicy {
                            max_attempts: 1,
                            initial_interval_ms: 1,
                            backoff_multiplier: 1.0,
                            maximum_interval_ms: 1,
                            non_retryable_errors: vec![],
                        },
                    ))
                }),
            ),
            (
                "cleat_call_with_retry",
                Box::new(|| {
                    let r: Result<serde_json::Value, _> = HostCalls.cleat_call_with_host_retry(
                        "",
                        "",
                        &serde_json::json!({}),
                        &RetryPolicy {
                            max_attempts: 1,
                            initial_interval_ms: 1,
                            backoff_multiplier: 1.0,
                            maximum_interval_ms: 1,
                            non_retryable_errors: vec![],
                        },
                    );
                    // The MESSAGE, not the Debug form: `{:?}` escapes a NUL as `\0`, which
                    // would slip past the NUL count this table is built on.
                    refused_message(r)
                }),
            ),
            (
                "cleat_call_heartbeat",
                Box::new(|| refused_message(HostCalls.cleat_call_heartbeat("", "", "{}", 1000))),
            ),
            (
                "plugin_call",
                Box::new(|| refused_message(HostCalls.plugin_call("", "", "{}"))),
            ),
            (
                "plugin_call_streaming",
                Box::new(|| refused_message(HostCalls.plugin_call_streaming("", "", "{}"))),
            ),
            (
                "cleat_fetch",
                Box::new(|| {
                    HostCalls
                        .cleat_fetch("GET", "", "", "")
                        .expect_err("refused")
                }),
            ),
        ];

        // Collect every case rather than stopping at the first: a mutation that reverts
        // one call site must name THAT call, and a table that panics on the first failure
        // cannot tell a reader which of the eight came back.
        let total = cases.len();
        let mut failures = Vec::new();
        for (name, call) in cases {
            let err = call();
            let nuls = err.chars().filter(|c| *c == '\0').count();
            if nuls != 0 {
                failures.push(format!(
                    "{name}: the error is {} bytes and {nuls} of them are NUL. The wrapper read an \
                     unwritten buffer because errBadParam's length field decodes to 4294967295 and \
                     read_result clamps it to the buffer (cleat#4035).",
                    err.len()
                ));
            } else if !err.contains("host error code 1") {
                failures.push(format!(
                    "{name}: with no message from the host the error must name the code, got {err:?}"
                ));
            }
        }
        assert!(
            failures.is_empty(),
            "{} of {} call sites still read the unwritten buffer:\n  {}",
            failures.len(),
            total,
            failures.join("\n  ")
        );
    }
}

#[cfg(test)]
mod wait_ms_tests {
    use super::{parse_wait_interruption, wait_ms};
    use std::time::Duration;

    // cleat#4144: a positive wait is never 0 and a huge one never wraps.
    #[test]
    fn a_positive_wait_rounds_up_and_is_never_zero() {
        assert_eq!(wait_ms(Duration::from_nanos(1)), 1);
        assert_eq!(wait_ms(Duration::from_micros(400)), 1);
        assert_eq!(wait_ms(Duration::from_millis(1)), 1);
        assert_eq!(wait_ms(Duration::from_nanos(1_000_001)), 2);
        assert_eq!(wait_ms(Duration::from_millis(1500)), 1500);
    }

    #[test]
    fn zero_stays_zero() {
        assert_eq!(wait_ms(Duration::ZERO), 0);
    }

    #[test]
    fn a_wait_too_long_for_the_host_saturates_instead_of_wrapping() {
        assert_eq!(wait_ms(Duration::MAX), i64::MAX);
        // The old expression, for the record: its low 64 bits are not i64::MAX, and are not even positive for this value.
        assert_ne!(Duration::MAX.as_millis() as i64, i64::MAX);
    }

    #[test]
    fn parse_wait_interruption_parses_the_hosts_d_k() {
        assert_eq!(parse_wait_interruption("60000,3"), Some((60000, 3)));
        assert_eq!(
            parse_wait_interruption("1764720000000,0"),
            Some((1764720000000, 0))
        );
        for bad in ["", "5", "a,b", "1,2,3", " 1,2", "1,"] {
            assert_eq!(parse_wait_interruption(bad), None, "{:?}", bad);
        }
    }
}

#[cfg(test)]
mod call_error_from_host_tests {
    use super::*;

    #[test]
    fn code_6_and_7_become_their_named_variants() {
        assert_eq!(
            call_error_from_host(6, "m".into()),
            CallError::RetryPolicyTooLong
        );
        assert_eq!(
            call_error_from_host(7, "m".into()),
            CallError::OutputTruncated
        );
        assert_eq!(
            call_error_from_host(0, "m".into()),
            CallError::Host {
                code: 0,
                message: "m".into()
            }
        );
        assert_eq!(call_error_from_host(2, "m".into()).code(), Some(2));
    }

    /// The method and its coded twin give a stop, a code and a message the same way, and the twin keeps the host's text for code
    /// 7 where the method's `OutputTruncated` has a fixed sentence (the TypeScript envelope depends on the text).
    #[test]
    fn the_plugin_fallback_is_one_text_for_the_method_and_its_twin() {
        let w = (3u64 << 8) | 1; // code 3, errCode 1
        let t = plugin_call_fallback("plugin_call", "p", "f", w as i64);
        assert_eq!(
            t,
            "plugin_call(plugin=\"p\", function=\"f\") failed: host error code 1."
        );
        let twin = coded_outcome(w as i64, &[0u8; 8], || t.clone());
        assert_eq!(
            twin,
            Err(CodedCallError::Failed {
                code: 3,
                message: t
            })
        );
    }

    /// The four REAL bindings, not the helpers under them (cleat#5197). The `plugin_call` and `plugin_call_streaming` test
    /// stubs in `refused_parameter_tests` answer errBadParam and write nothing, so every binding falls back to its own text:
    /// the method and its coded twin must give the same one, and the host's call-error code must reach both. Pointing a
    /// binding at the wrong name, or giving one a text of its own, makes a pair disagree here.
    #[test]
    fn the_plugin_bindings_and_their_twins_fall_back_to_the_same_text() {
        // errBadParam's call-error field, as `refused_message` in `refused_parameter_tests` derives it.
        const BAD_PARAM_CODE: u32 = 0xFF00_0000;
        type Pair = (
            &'static str,
            Result<String, CallError>,
            Result<String, CodedCallError>,
        );
        let pairs: Vec<Pair> = vec![
            (
                "plugin_call",
                HostCalls.plugin_call("p", "f", "{}"),
                coded_plugin_call("p", "f", "{}"),
            ),
            (
                "plugin_call_streaming",
                HostCalls.plugin_call_streaming("p", "f", "{}"),
                coded_plugin_call_streaming("p", "f", "{}"),
            ),
        ];
        for (name, method, twin) in pairs {
            let want = format!("{name}(plugin=\"p\", function=\"f\") failed: host error code 1.");
            assert_eq!(
                method,
                Err(CallError::Host {
                    code: BAD_PARAM_CODE,
                    message: want.clone()
                }),
                "{name}: the method"
            );
            assert_eq!(
                twin,
                Err(CodedCallError::Failed {
                    code: BAD_PARAM_CODE,
                    message: want
                }),
                "{name}: the coded twin"
            );
        }
    }
}

#[cfg(test)]
mod coded_outcome_tests {
    //! cleat#5196. `coded_outcome` is the one place the coded durable-call functions decide success, stop or failure, so it is
    //! tested directly: the three functions around it call `extern "C"` imports that exist only inside a WASM runtime. The
    //! end-to-end measurement is the TypeScript conformance leg and `tests/typescript`.

    use super::*;

    /// The packed word `packDurableCallResult` writes: length in bits 40-63, call-error code in bits 8-39, errCode in 0-7.
    fn word(len: u64, call_error_code: u64, err_code: u64) -> i64 {
        ((len << 40) | (call_error_code << 8) | err_code) as i64
    }

    fn buf_with(text: &str) -> Vec<u8> {
        let mut b = vec![0u8; 64];
        b[..text.len()].copy_from_slice(text.as_bytes());
        b
    }

    // R1: the stop half of cleat#5215. A stopped call is a suspension, and it is recognised BEFORE the word is decoded.
    #[test]
    fn a_stopped_call_is_a_suspension_and_marks_the_segment() {
        crate::clear_suspended();
        let got = coded_outcome(memory::SUSPEND_STOP_BIT, &[0u8; 8], || "fallback".into());
        assert_eq!(got, Err(CodedCallError::Suspended));
        assert!(
            crate::is_suspended(),
            "the stop must raise the segment's suspended flag"
        );
        crate::clear_suspended();
    }

    // R2: a failure whose call-error code is 0 is still a failure, carrying code 0. Keying the failure on the code would
    // turn "cancelled before dispatch" into a success.
    #[test]
    fn a_failure_with_call_error_code_zero_is_a_failure_carrying_zero() {
        let got = coded_outcome(word(0, 0, 1), &buf_with("cancelled"), || "fallback".into());
        assert_eq!(
            got,
            Err(CodedCallError::Failed {
                code: 0,
                message: "fallback".into()
            })
        );
    }

    // R3: the host's own message wins over the fallback, and the code is the decoded one (6: a refused retry policy).
    #[test]
    fn a_failure_carries_the_hosts_code_and_the_hosts_message() {
        let text = "retry policy rejected: too long";
        let got = coded_outcome(word(text.len() as u64, 6, 1), &buf_with(text), || {
            "fallback".into()
        });
        assert_eq!(
            got,
            Err(CodedCallError::Failed {
                code: 6,
                message: text.into()
            })
        );
    }

    // R4: no error code in the word: the response text, read to its length.
    #[test]
    fn a_word_without_an_error_is_the_response() {
        let got = coded_outcome(word(2, 0, 0), &buf_with("{}x"), || "fallback".into());
        assert_eq!(got, Ok("{}".to_string()));
    }
}

#[cfg(test)]
mod defer_phase_binding_tests {
    use super::*;

    // The public call tells the host only. It must not touch the SDK's own guard flag, because that flag makes
    // continue_as_new and defer_func refuse, and a workflow that brackets a phase by hand has not entered the drain.
    // Off wasm32 the host call is a no-op, so this pins the half a host-target test can see: the call links, does not
    // panic, and leaves the flag false both after `true` and after `false`.
    #[test]
    fn defer_phase_tells_the_host_only() {
        let h = HostCalls;
        h.defer_phase(true);
        assert!(!crate::defer::in_defer_phase());
        h.defer_phase(false);
        assert!(!crate::defer::in_defer_phase());
    }
}

#[cfg(test)]
mod non_retryable_tests {
    //! cleat#5274. `is_non_retryable` is Go's `isNonRetryable` (`cleat/runtime_workflow.go`): equality or a `code:` prefix, never
    //! a substring. The Go rows these mirror are `TestACodeMatchesInWhateverCaseTheServiceUses` and its siblings.

    use super::*;

    fn declared(entries: &[&str]) -> Vec<String> {
        entries.iter().map(|s| s.to_string()).collect()
    }

    fn failed(text: &str) -> CallError {
        CallError::Failed(text.into())
    }

    #[test]
    fn a_declared_code_stops_on_equality() {
        assert!(is_non_retryable(
            &failed("INSUFFICIENT_FUNDS"),
            &declared(&["INSUFFICIENT_FUNDS"])
        ));
    }

    #[test]
    fn a_declared_code_stops_on_its_colon_prefix() {
        let err = failed("INSUFFICIENT_FUNDS: balance too low (correlation_id=abc123)");
        assert!(is_non_retryable(&err, &declared(&["INSUFFICIENT_FUNDS"])));
    }

    #[test]
    fn a_code_mentioned_in_a_sentence_does_not_stop() {
        let err = failed("RETRY_LATER: after INSUFFICIENT_FUNDS clears");
        assert!(!is_non_retryable(&err, &declared(&["INSUFFICIENT_FUNDS"])));
    }

    #[test]
    fn a_short_entry_that_is_a_substring_does_not_stop() {
        assert!(!is_non_retryable(&failed("error 404"), &declared(&["4"])));
    }

    // A prefix without the colon is not a match either: `RATE` must not stop `RATE_LIMITED`.
    #[test]
    fn a_prefix_without_the_colon_does_not_stop() {
        assert!(!is_non_retryable(
            &failed("RATE_LIMITED: slow down"),
            &declared(&["RATE"])
        ));
    }

    // `contains("")` is always true, so an empty entry used to stop every retry.
    #[test]
    fn an_empty_entry_matches_nothing() {
        assert!(!is_non_retryable(&failed("anything"), &declared(&[""])));
        assert!(!is_non_retryable(&failed(""), &declared(&[""])));
        assert!(!is_non_retryable(&failed("anything"), &[]));
    }

    // Case is significant, as in Go: the entry is what the caller DECLARED, compared as written.
    #[test]
    fn any_spelling_of_a_declared_code_matches_as_written() {
        for code in ["InvalidRequest", "rate.limited", "Err404"] {
            assert!(
                is_non_retryable(&failed(code), &declared(&[code])),
                "{code}"
            );
            assert!(
                is_non_retryable(&failed(&format!("{code}: detail")), &declared(&[code])),
                "{code}: detail"
            );
        }
        assert!(!is_non_retryable(
            &failed("invalidrequest"),
            &declared(&["InvalidRequest"])
        ));
    }

    // The text compared is the error's own Display, so a coded failure matches on the host's message.
    #[test]
    fn a_coded_failure_matches_on_the_hosts_message() {
        let err = CallError::Host {
            code: 2,
            message: "UNAVAILABLE: try later".into(),
        };
        assert!(is_non_retryable(&err, &declared(&["UNAVAILABLE"])));
    }
}

#[cfg(test)]
mod wait_outcome_tests {
    //! cleat#5270. `resumable_outcome` and `call_error_from_coded` are the decode of the two wait methods, which call `extern "C"`
    //! imports that exist only inside a WASM runtime. The end-to-end measurement is `engine/rust_wait_for_event_update_wake_test.go`.

    use super::*;

    fn word(len: u64, call_error_code: u64, err_code: u64) -> i64 {
        ((len << 40) | (call_error_code << 8) | err_code) as i64
    }

    fn buf_with(text: &str) -> Vec<u8> {
        let mut b = vec![0u8; 64];
        b[..text.len()].copy_from_slice(text.as_bytes());
        b
    }

    fn outcome(w: i64, text: &str) -> Result<WaitForEventOutcome, CodedCallError> {
        resumable_outcome(w, &buf_with(text), "p", "f")
    }

    #[test]
    fn a_stop_is_a_suspension_and_marks_the_segment() {
        crate::clear_suspended();
        assert_eq!(
            resumable_outcome(memory::SUSPEND_STOP_BIT, &[0u8; 8], "p", "f"),
            Err(CodedCallError::Suspended)
        );
        assert!(crate::is_suspended());
        crate::clear_suspended();
    }

    #[test]
    fn an_interruption_carries_its_deadline_and_attempt() {
        assert_eq!(
            outcome(word(6, 9, 0), "1700,3"),
            Ok(WaitForEventOutcome::Interrupted {
                deadline_ms: 1700,
                attempt: 3
            })
        );
    }

    #[test]
    fn an_unparseable_interruption_is_a_failure_that_says_so() {
        let got = outcome(word(1, 9, 0), "x");
        let Err(CodedCallError::Failed { code, message }) = got else {
            panic!("want a failure, got {got:?}");
        };
        assert_eq!(code, 9);
        assert!(message.contains("is not two integers"), "{message}");
    }

    #[test]
    fn a_failure_carries_the_hosts_code_and_message() {
        let m = "deadline exceeded";
        assert_eq!(
            outcome(word(m.len() as u64, 2, 1), m),
            Err(CodedCallError::Failed {
                code: 2,
                message: m.into()
            })
        );
        // Code 7 keeps the host's text here; `call_error_from_coded` is what turns it into the variant.
        assert_eq!(
            outcome(word(m.len() as u64, 7, 7), m),
            Err(CodedCallError::Failed {
                code: 7,
                message: m.into()
            })
        );
        assert_eq!(
            outcome(word(m.len() as u64, 0, 1), m),
            Err(CodedCallError::Failed {
                code: 0,
                message: m.into()
            })
        );
    }

    #[test]
    fn a_failure_without_a_host_message_names_the_error_code() {
        let got = outcome(word(0, 0, 1), "");
        let Err(CodedCallError::Failed { message, .. }) = got else {
            panic!("want a failure, got {got:?}");
        };
        assert!(
            message.contains("wait_for_event(p/f) failed: host error code 1."),
            "{message}"
        );
    }

    #[test]
    fn a_word_without_an_error_is_the_event() {
        assert_eq!(
            outcome(word(2, 0, 0), "{}x"),
            Ok(WaitForEventOutcome::Event("{}".into()))
        );
    }

    #[test]
    fn a_wait_failure_maps_to_the_hosts_call_error() {
        let f = |code, m: &str| CodedCallError::Failed {
            code,
            message: m.into(),
        };
        // 2 is the retryable "unavailable" the engine answers a wait timeout with; the text is the host's.
        let e = call_error_from_coded(f(2, "timed out"));
        assert_eq!(e.code(), Some(2));
        assert!(e.retryable());
        assert_eq!(e.to_string(), "timed out");
        assert_eq!(
            call_error_from_coded(f(7, "too big")),
            CallError::OutputTruncated
        );
        assert_eq!(call_error_from_coded(f(0, "m")).code(), Some(0));
        // 9 is not a failure on the wire: the only way it arrives here is an unparseable interruption.
        let nine = call_error_from_coded(f(9, "m"));
        assert_eq!(nine, CallError::Failed("m".into()));
        assert_eq!(nine.code(), None);
        assert_eq!(
            call_error_from_coded(CodedCallError::Suspended),
            CallError::Suspended
        );
    }
}

#[cfg(test)]
mod typed_wrapper_tests {
    //! cleat#5271. The four `*_typed` wrappers return the `CallError` of the call under them. A signature is the claim, so this
    //! is a compile-time pin: coercing each to a function pointer of the stated type fails to build if one goes back to `String`.

    use super::*;

    #[test]
    fn the_typed_wrappers_return_call_error() {
        let _a: fn(&HostCalls, &str, &str, &i32) -> Result<i32, CallError> =
            HostCalls::cleat_call_typed::<i32, i32>;
        let _b: fn(&HostCalls, &str, &str, &i32, i64) -> Result<i32, CallError> =
            HostCalls::cleat_call_heartbeat_typed::<i32, i32>;
        let _c: fn(&HostCalls, &str, &str, &str) -> Result<i32, CallError> =
            HostCalls::plugin_call_typed::<i32>;
        let _d: fn(&HostCalls, &str, &str, &i32) -> Result<i32, CallError> =
            HostCalls::plugin_call_streaming_typed::<i32, i32>;
    }

    #[test]
    fn a_serde_failure_is_a_failed_with_todays_text() {
        // A map with a non-string key is a serialization error in serde_json.
        let bad: std::collections::HashMap<(i32, i32), i32> = [((1, 2), 3)].into_iter().collect();
        match serialize_request(&bad) {
            Err(CallError::Failed(m)) => assert!(m.starts_with("serialize request: "), "{m}"),
            other => panic!("{other:?}"),
        }
        match deserialize_response::<i32>("not json") {
            Err(CallError::Failed(m)) => assert!(m.starts_with("deserialize response: "), "{m}"),
            other => panic!("{other:?}"),
        }
    }
}

#[cfg(test)]
mod signal_names_tests {
    //! cleat#5371. The five wait/await call sites hand `signal_names_json`'s bytes to the host import. A test over the encoder
    //! alone stays green if a site stops calling it (or reverts to a `"[]"` fallback), so T3-T7 run the REAL wrappers against
    //! stubbed imports that record the names argument they were given.

    use super::*;
    use std::cell::RefCell;

    /// A result word with no stop bit that is not `SUSPEND_SENTINEL`: it decodes as call-error 1 with no message, so every
    /// wrapper returns `Err` and never grows its buffer.
    const STUB_WORD: i64 = 1;

    thread_local! {
        /// (the import that was called, the names bytes it was given)
        static CAPTURED: RefCell<Option<(&'static str, Vec<u8>)>> = const { RefCell::new(None) };
    }

    fn capture(import: &'static str, ptr: *const u8, len: u32) {
        // SAFETY: the wrapper under test passes the pointer and length of a live `String`.
        let bytes = unsafe { std::slice::from_raw_parts(ptr, len as usize) }.to_vec();
        CAPTURED.with(|c| *c.borrow_mut() = Some((import, bytes)));
    }

    #[no_mangle]
    pub extern "C" fn cleat_await_signals(
        names_ptr: *const u8,
        names_len: u32,
        _timeout_ms: i64,
        _sig_name_ptr: *mut u8,
        _sig_name_max_len: u32,
        _payload_ptr: *mut u8,
        _payload_max_len: u32,
    ) -> i64 {
        capture("cleat_await_signals", names_ptr, names_len);
        STUB_WORD
    }

    #[no_mangle]
    pub extern "C" fn cleat_wait_for_event(
        _plugin_ptr: *const u8,
        _plugin_len: u32,
        _func_ptr: *const u8,
        _func_len: u32,
        _input_ptr: *const u8,
        _input_len: u32,
        names_ptr: *const u8,
        names_len: u32,
        _timeout_ms: i64,
        _out_ptr: *mut u8,
        _out_max_len: u32,
    ) -> i64 {
        capture("cleat_wait_for_event", names_ptr, names_len);
        STUB_WORD
    }

    #[no_mangle]
    pub extern "C" fn cleat_wait_for_event_resumable(
        _plugin_ptr: *const u8,
        _plugin_len: u32,
        _func_ptr: *const u8,
        _func_len: u32,
        _input_ptr: *const u8,
        _input_len: u32,
        names_ptr: *const u8,
        names_len: u32,
        _timeout_ms: i64,
        _deadline_ms: i64,
        _start_attempt: i64,
        _out_ptr: *mut u8,
        _out_max_len: u32,
    ) -> i64 {
        capture("cleat_wait_for_event_resumable", names_ptr, names_len);
        STUB_WORD
    }

    // Link-only: `dispatch_updates` links these two imports even though external dispatch stops it calling them. Never
    // reached while the guard below is set; 0 decodes as not-found / success if one were.
    #[no_mangle]
    pub extern "C" fn cleat_poll_update(_envelope_ptr: *mut u8, _envelope_max_len: u32) -> i64 {
        0
    }

    #[no_mangle]
    pub extern "C" fn cleat_complete_update(
        _request_id_ptr: *const u8,
        _request_id_len: u32,
        _result_ptr: *const u8,
        _result_len: u32,
        _err_ptr: *const u8,
        _err_len: u32,
    ) -> i64 {
        0
    }

    /// Turns external dispatch on for one test (so `wait_for_event_ms` takes its inert path, not the resumable loop) and off
    /// again on drop.
    struct ExternalDispatch;
    impl ExternalDispatch {
        fn on() -> Self {
            crate::updates::set_external_dispatch(true);
            ExternalDispatch
        }
    }
    impl Drop for ExternalDispatch {
        fn drop(&mut self) {
            crate::updates::set_external_dispatch(false);
        }
    }

    const NAMES: [&str; 10] = [
        "a\"b",
        "c\\d",
        "e\nf",
        "\u{1}",
        "\u{1f}",
        "\u{7f}",
        "ünï/日本",
        "😀",
        "",
        "plain",
    ];

    fn serde_bytes(names: &[&str]) -> Vec<u8> {
        serde_json::to_string(names).unwrap().into_bytes()
    }

    /// Takes the capture, asserts which import it came from, and that the names bytes are exactly the caller's list.
    fn assert_import_got_the_callers_names(import: &str) {
        let (called, bytes) = CAPTURED
            .with(|c| c.borrow_mut().take())
            .unwrap_or_else(|| panic!("{import} was never called"));
        assert_eq!(called, import);
        assert_eq!(
            String::from_utf8_lossy(&bytes),
            String::from_utf8_lossy(&serde_bytes(&NAMES))
        );
        let back: Vec<String> =
            serde_json::from_slice(&bytes).expect("the import was given valid JSON");
        assert_eq!(back, NAMES.to_vec());
    }

    fn clear() {
        CAPTURED.with(|c| *c.borrow_mut() = None);
    }

    #[test]
    fn encoder_matches_serde_json_for_every_ascii_char() {
        for cp in 0u32..=0x7f {
            let c = char::from_u32(cp).unwrap();
            let name = format!("x{c}y");
            assert_eq!(
                signal_names_json(&[name.as_str()]).into_bytes(),
                serde_bytes(&[name.as_str()]),
                "U+{cp:04X}"
            );
        }
    }

    #[test]
    fn encoder_round_trips_the_escape_cases() {
        let json = signal_names_json(&NAMES);
        assert_eq!(json.as_bytes(), serde_bytes(&NAMES).as_slice());
        let back: Vec<String> = serde_json::from_str(&json).unwrap();
        assert_eq!(back, NAMES.to_vec());
        assert_eq!(signal_names_json(&[]), "[]");
        assert_eq!(signal_names_json(&["a", "b"]), r#"["a","b"]"#);
    }

    #[test]
    fn coded_wait_for_event_hands_the_callers_names_to_the_import() {
        clear();
        let r = coded_wait_for_event("p", "f", "{}", &NAMES, 5);
        assert!(r.is_err(), "{r:?}");
        assert_import_got_the_callers_names("cleat_wait_for_event");
    }

    #[test]
    fn coded_wait_for_event_resumable_hands_the_callers_names_to_the_import() {
        clear();
        let r = coded_wait_for_event_resumable("p", "f", "{}", &NAMES, 5, 0, 0);
        assert!(r.is_err(), "{r:?}");
        assert_import_got_the_callers_names("cleat_wait_for_event_resumable");
    }

    #[test]
    fn await_signals_ms_hands_the_callers_names_to_the_import() {
        clear();
        let _g = ExternalDispatch::on();
        let err = HostCalls
            .await_signals_ms(&NAMES, 5)
            .expect_err("the stub returns an error word");
        let msg = match err {
            CallError::Failed(m) => m,
            other => panic!("{other:?}"),
        };
        assert!(
            msg.contains(&signal_names_json(&NAMES)),
            "the failure text names the encoded list: {msg}"
        );
        assert_import_got_the_callers_names("cleat_await_signals");
    }

    #[test]
    fn wait_for_event_ms_inert_path_hands_the_callers_names_to_the_import() {
        clear();
        let _g = ExternalDispatch::on();
        let r = HostCalls.wait_for_event_ms("p", "f", "{}", &NAMES, 5);
        assert!(r.is_err(), "{r:?}");
        // The plain import (not the resumable one) proves the inert path was reached.
        assert_import_got_the_callers_names("cleat_wait_for_event");
    }

    #[test]
    fn wait_for_event_resumable_ms_hands_the_callers_names_to_the_import() {
        clear();
        let _g = ExternalDispatch::on();
        let r = HostCalls.wait_for_event_resumable_ms("p", "f", "{}", &NAMES, 5, 0, 0);
        assert!(r.is_err(), "{r:?}");
        assert_import_got_the_callers_names("cleat_wait_for_event_resumable");
    }
}

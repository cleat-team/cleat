//! cleat-js: a Javy plugin that binds cleat's host calls into QuickJS and bridges cleat's guest ABI.
//!
//! cleat's ABI (ABI.md section 1) is `entry(args_ptr, args_len, out_ptr, max_out_len) -> i64`, and a Javy-built module
//! can only export `() -> ()` functions. `cleat-js-link` generates, per entry point, a function of the ABI's type that
//! calls `cleat_set_io`, then Javy's export, then `cleat_take_result`. The JavaScript in between reads its input with
//! `__cleat_args()` and writes its result with `__cleat_result(json)` or `__cleat_fail(message)` (the SDK layer,
//! packages/cleat-ts, does both).
//!
//! SUSPENSION (plan section 4.4). The host-call bindings are `cleat-sdk`'s `HostCalls`, unchanged: they decode the
//! suspend sentinel and the defer-phase stop bit and set the SDK's suspended flag. Each binding here returns
//! `{"suspended":true}` when that flag is set, and the TypeScript layer turns that into a promise that never settles.
//! Nothing is thrown, so a user's `try`/`catch` cannot swallow a suspension and no `finally` runs. (In a HOST drain the
//! TypeScript layer rejects a suspension that reaches `settle()` instead, so the older defer bodies run; see `index.ts`
//! and ABI.md 2.10c.) After the entry's
//! microtasks drain, `cleat_take_result` returns SUSPEND_SENTINEL if the flag is set. Once the flag is set, further
//! bindings short-circuit without calling the host, so a segment records nothing past the call that suspended it.
//!
//! DEFER SEGMENTS (cleat#3826). A segment that suspends does not drain its own defers: the host calls the module's
//! `__cleat_run_deferred` export itself, with `inDeferDrain` set. For this guest that export is `cleat_run_drain` below,
//! republished under that name by `cleat-js-link`. Before it existed the host found no such export and silently ran
//! nothing: a defer segment suspended correctly and recorded no defer calls at all.

use std::cell::{Cell, RefCell};

mod groups;

use cleat_sdk::HostCalls;
use cleat_sdk::host_calls::{CodedCallError, coded_call};
use javy_plugin_api::{
    Config, import_namespace,
    javy::{Runtime, quickjs::prelude::Func},
};
use serde_json::{Value, json};

// The namespace a dynamically linked module would import this plugin's exports from. Unused in static mode.
import_namespace!("cleat-js-plugin-v0");

const SUSPEND_SENTINEL: i64 = 1 << 62;
const SUSPENDED: &str = r#"{"suspended":true}"#;

/// Comma-separated shim names to leave OUT of this build (see shims.js). Empty in every shipped build; set only by the
/// determinism control builds (`CLEAT_SHIMS_OFF=random cargo build ...`), so each control removes exactly one shim.
const SHIMS_OFF: &str = match option_env!("CLEAT_SHIMS_OFF") {
    Some(v) => v,
    None => "",
};

/// A fault to inject, for a control build only (`CLEAT_FAULT=random-nonnumeric`). Empty in every shipped build. It exists so the
/// claim "the random shim fails loudly on a host answer it cannot read" is run against a host that actually gives one, rather
/// than asserted: no real host call returns a non-number here.
const FAULT: &str = match option_env!("CLEAT_FAULT") {
    Some(v) => v,
    None => "",
};

#[derive(Default)]
struct Io {
    args_ptr: u32,
    args_len: u32,
    out_ptr: u32,
    out_max: u32,
    /// Bytes written to the output buffer, and the ABI error code that goes with them.
    written: Option<(u32, u32)>,
}

thread_local! {
    static IO: RefCell<Io> = RefCell::new(Io::default());
}

/// Copies `s` into the host's output buffer, truncating to its capacity. Returns the bytes written.
fn write_out(io: &Io, s: &str) -> u32 {
    let bytes = s.as_bytes();
    let n = bytes.len().min(io.out_max as usize);
    // SAFETY: the host passed (out_ptr, out_max) as a writable region of this module's linear memory for the
    // duration of the call, and `n` is clamped to it.
    unsafe {
        std::ptr::copy_nonoverlapping(bytes.as_ptr(), io.out_ptr as *mut u8, n);
    }
    n as u32
}

#[unsafe(export_name = "cleat_set_io")]
pub extern "C" fn cleat_set_io(args_ptr: u32, args_len: u32, out_ptr: u32, out_max: u32) {
    // A WASM instance can serve more than one call, and a flag left set by the previous segment would suspend this one
    // before it did anything (cleat-sdk's own #[cleat_entry] clears it for the same reason).
    cleat_sdk::clear_suspended();
    // The same for HOST_DRAINING: a host drain that trapped (a fuel or budget stop does not unwind, so `HostDrainGuard` never
    // ran) would otherwise make a later entry's suspensions reject and let `__cleat_defer_body_begin` clear a guest drain's
    // flag (R1). The engine does not reach that today: `Execute` creates a store per call and nothing pools an instance (see
    // tests/typescript/typescript_defer_kill_test.go). This guards an embedder that reuses an instance after a trap.
    HOST_DRAINING.with(|f| f.set(false));
    IO.with(|io| {
        *io.borrow_mut() = Io {
            args_ptr,
            args_len,
            out_ptr,
            out_max,
            written: None,
        };
    });
}

/// The packed ABI result: error code in the low 32 bits, bytes written in the high 32; or SUSPEND_SENTINEL. A workflow
/// that wrote no result and did not suspend is an error, so "returned nothing" cannot be mistaken for an empty success.
#[unsafe(export_name = "cleat_take_result")]
pub extern "C" fn cleat_take_result() -> i64 {
    if cleat_sdk::is_suspended() {
        cleat_sdk::clear_suspended();
        IO.with(|io| io.borrow_mut().written = None);
        return SUSPEND_SENTINEL;
    }
    IO.with(|io| {
        let mut io = io.borrow_mut();
        let (len, code) = match io.written {
            Some(w) => w,
            None => (
                write_out(&io, r#"{"error":"the workflow returned no result"}"#),
                1,
            ),
        };
        io.written = None;
        ((len as i64) << 32) | (code as i64)
    })
}

thread_local! {
    /// Set for the whole of `cleat_run_drain`, including the microtasks `invoke` runs before it returns: the drain's bodies
    /// run as promise jobs inside that call. Read by `__cleat_host_draining` and `__cleat_defer_body_begin`.
    static HOST_DRAINING: Cell<bool> = const { Cell::new(false) };
}

/// Clears `HOST_DRAINING` on every exit from `cleat_run_drain` that unwinds, as cleat-sdk's phase guard does for the defer
/// phase. A trap does not unwind, which is why `cleat_set_io` clears it too.
struct HostDrainGuard;

impl Drop for HostDrainGuard {
    fn drop(&mut self) {
        HOST_DRAINING.with(|f| f.set(false));
    }
}

thread_local! {
    /// How many defer bodies the JavaScript drain ran, reported by `__cleat_drain_done` and read back by `cleat_run_drain`.
    static DRAINED: RefCell<i64> = const { RefCell::new(0) };
}

/// The module `cleat_run_drain` evaluates: it calls the drain the entry point registered on `globalThis`. A module of
/// its own rather than a Javy export, because a Javy export can run only ONCE per instance -- its wrapper copies the
/// bytecode out of a passive data segment and drops the segment -- and the entry point has already used it.
const DRAIN_SRC: &[u8] =
    b"if (typeof globalThis.__cleat_drain === 'function') { globalThis.__cleat_drain(); }";

/// The host-driven defer drain (cleat#3826), which `cleat-js-link` publishes as `__cleat_run_deferred`, the name the host
/// looks up. A defer segment that suspends does not drain its own table, so the host calls this itself, with
/// `inDeferDrain` set, and the calls the bodies make are the segment's real work. It returns the number of bodies run.
///
/// The suspended flag is cleared on the way in as well as on the way out, because `guarded` refuses every binding while
/// it is set, which would refuse the very calls this exists to make. NOT exercised by the defer-segment test, and
/// measured so: removing the clear at the start leaves it green, because `cleat_take_result` has already cleared the flag
/// of a segment that suspended normally. It is here for a drain that follows a kill, where an entry point trapped with the
/// flag up and `cleat_take_result` never ran. That case has no test yet. The clear on the way out is for the reason
/// `cleat-sdk`'s own `__cleat_run_deferred` gives: the workflow is already decided, so there is no segment left to
/// suspend, and a flag left set would make the next call on this instance look suspended.
///
/// This follows ABI.md 2.10c R2, for a suspension that reaches `settle()` (`index.ts`): `HOST_DRAINING` is held for the whole
/// call, each body begins with the flag cleared (`__cleat_defer_body_begin`, per BODY and never per call), and a suspending
/// body is abandoned at its wait (the R2 residue: nothing resumes a host drain). A body that suspends through
/// `groups/updates.ts`' own never-settling promise still stalls the drain (a `continueAsNew` in a defer body no longer does: it
/// rejects before any host call, cleat#5212), and so does a body
/// that catches its suspension and then waits, because the wait's update poll is refused (cleat#4183, not done here).
/// Before cleat#4183 a suspending body stalled the drain and the older bodies did not run.
#[unsafe(export_name = "cleat_run_drain")]
pub extern "C" fn cleat_run_drain() -> i64 {
    cleat_sdk::clear_suspended();
    DRAINED.with(|d| *d.borrow_mut() = 0);
    HOST_DRAINING.with(|f| f.set(true));
    // A named binding: it must live until `invoke` returns, which runs the drain's microtasks. `let _ = ...` would drop it now.
    let _draining = HostDrainGuard;
    let drained =
        javy_plugin_api::compile_src(DRAIN_SRC).and_then(|bc| javy_plugin_api::invoke(&bc, None));
    match drained {
        Ok(()) => {}
        // Not an abort, unlike Javy's own `invoke` export: the host treats a trap here as "defers could not be run", and a
        // body that threw must not stop the rest of the cleanup. The count simply stays at what was reported.
        Err(e) => eprintln!("cleat-js: the defer drain failed: {e}"),
    }
    cleat_sdk::clear_suspended();
    DRAINED.with(|d| std::mem::take(&mut *d.borrow_mut()))
}

/// At most 80 characters of `s`, quoted with `{:?}` and ending in `…` when anything was cut. An error message that echoes a
/// caller's argument must not grow with it. (`{:.80?}` would not do: `str`'s `Debug` ignores precision.)
fn clip(s: &str) -> String {
    let head: String = s.chars().take(80).collect();
    let cut = s.chars().nth(80).is_some();
    format!("{:?}{}", head, if cut { "…" } else { "" })
}

fn json_string(message: &str) -> String {
    Value::String(message.to_string()).to_string()
}

/// A binding's JSON envelope: `{"suspended":true}`, `{"err":"..."}`, or `{"ok":<value>}`. Short-circuits (the host is
/// not called) while the suspended flag is up, so a segment records nothing past the call that suspended it.
///
/// Within a body that has handled its own suspension it still refuses every effectful binding (O2, ABI.md 2.10c),
/// `__cleat_poll_update` included. What that does in JavaScript depends on the call: a direct call's `settle()` rejects
/// again, but a wait's `dispatchThen` turns the refused poll into its own never-settling promise (`groups/updates.ts`), which
/// parks the body. The unguarded reads (`now`, `uuid`, `workflow_id`, `run_id`, `version`, `get_scope`, `json_stringify`)
/// are not routed through here and still answer. Between the bodies of a HOST drain the flag is cleared by
/// `__cleat_defer_body_begin` (R2); nothing else clears it.
pub(crate) fn guarded(f: impl FnOnce() -> Value) -> String {
    if cleat_sdk::is_suspended() {
        return SUSPENDED.to_string();
    }
    let v = f();
    if cleat_sdk::is_suspended() {
        return SUSPENDED.to_string();
    }
    v.to_string()
}

/// A binding's envelope when the host's answer carries no code worth keeping: `{"err":"<text>"}` or `{"ok":<text>}`. See
/// [`coded`] for the three bindings that do keep it.
pub(crate) fn pair(r: (String, Option<String>)) -> Value {
    match r {
        (_, Some(e)) => json!({ "err": e }),
        (v, None) => json!({ "ok": v }),
    }
}

/// The envelope of a binding that keeps the host's call-error code (cleat#5196): `{"ok":<text>}`, or on a failure the host
/// answered `{"err":"<host message>","code":<u32>}`. `code` is present exactly when the host returned a failure word, and its
/// value is the decoded call-error code INCLUDING 0 (a call cancelled before dispatch is a failure with code 0, which is not the
/// same statement as "failed, code unknown"). A failure this plugin makes itself (a request that is not JSON) has no code and
/// is built by the caller as `{"err":...}` alone. A stop is `{"err":"suspended"}`, which `guarded` replaces with the suspend
/// envelope because the flag is up; the arm exists only so the match is total.
///
/// Three bindings use it, `__cleat_call` (so `ctx.call` and `ctx.callRaw`), `__cleat_call_heartbeat` and `__cleat_call_retry`;
/// every other binding keeps `pair` and a text-only error. `retryable` is not on the wire: the host's word has no such field, and
/// the TypeScript layer derives it from the code, as Go and Python do.
pub(crate) fn coded(r: Result<String, CodedCallError>) -> Value {
    match r {
        Ok(v) => json!({ "ok": v }),
        Err(CodedCallError::Failed { code, message }) => json!({ "err": message, "code": code }),
        Err(CodedCallError::Suspended) => json!({ "err": "suspended" }),
    }
}

fn modify_runtime(runtime: Runtime) -> Runtime {
    runtime.context().with(|ctx| {
        let g = ctx.globals();
        // ---- the ABI bridge ------------------------------------------------------------------------------------
        g.set(
            "__cleat_args",
            Func::from(|| -> String {
                IO.with(|io| {
                    let io = io.borrow();
                    // SAFETY: (args_ptr, args_len) is the input region the host wrote before the call.
                    let b = unsafe { std::slice::from_raw_parts(io.args_ptr as *const u8, io.args_len as usize) };
                    String::from_utf8_lossy(b).into_owned()
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_result",
            Func::from(|json: String| {
                IO.with(|io| {
                    let mut io = io.borrow_mut();
                    let n = write_out(&io, &json);
                    io.written = Some((n, 0));
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_fail",
            Func::from(|message: String| {
                IO.with(|io| {
                    let mut io = io.borrow_mut();
                    let n = write_out(&io, &format!(r#"{{"error":{}}}"#, json_string(&message)));
                    io.written = Some((n, 1));
                })
            }),
        )
        .unwrap();
        g.set("__cleat_suspended", Func::from(|| -> bool { cleat_sdk::is_suspended() })).unwrap();
        g.set("__cleat_host_draining", Func::from(|| -> bool { HOST_DRAINING.with(|f| f.get()) })).unwrap();
        // ABI.md 2.10c R2: the per-BODY clear a host drain makes before each defer body. A no-op outside a host drain, so neither
        // the guest's own drain (R1) nor a workflow body can use it to clear a suspension.
        g.set(
            "__cleat_defer_body_begin",
            Func::from(|| {
                if HOST_DRAINING.with(|f| f.get()) {
                    cleat_sdk::clear_suspended();
                }
            }),
        )
        .unwrap();

        // ---- host calls (the subset bound so far; cleat#3827 binds the rest) ------------------------------------------------
        g.set(
            "__cleat_call",
            Func::from(|service: String, operation: String, request: String| -> String {
                guarded(|| coded(coded_call(&service, &operation, &request)))
            }),
        )
        .unwrap();
        g.set(
            "__cleat_sleep",
            Func::from(|ms: f64| -> String {
                guarded(|| match HostCalls.cleat_sleep_ms(ms as i64) {
                    Ok(()) => json!({ "ok": null }),
                    Err(e) => json!({ "err": format!("{e:?}") }),
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_await_signals",
            Func::from(|names_json: String, timeout_ms: f64| -> String {
                guarded(|| {
                    let names: Vec<String> = serde_json::from_str(&names_json).unwrap_or_default();
                    let refs: Vec<&str> = names.iter().map(String::as_str).collect();
                    match HostCalls.await_signals_ms(&refs, timeout_ms as i64) {
                        Ok(s) => json!({ "ok": { "name": s.name, "payload": s.payload, "timedOut": s.timed_out, "replyTo": s.reply_to } }),
                        Err(e) => json!({ "err": format!("{e:?}") }),
                    }
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_child_workflow",
            Func::from(|name: String, input: String| -> String { guarded(|| pair(HostCalls.child_workflow(&name, &input))) }),
        )
        .unwrap();
        g.set(
            "__cleat_await_child",
            Func::from(|run_id: String| -> String {
                guarded(|| match HostCalls.await_child(&run_id) {
                    Ok(v) => json!({ "ok": v }),
                    Err(e) => json!({ "err": format!("{e:?}") }),
                })
            }),
        )
        .unwrap();
        g.set("__cleat_now", Func::from(|| -> f64 { HostCalls.now() as f64 })).unwrap();
        // The host's random value is a full i64; a JS number is not, so it crosses as a decimal string.
        g.set(
            "__cleat_random",
            Func::from(|| -> String {
                if FAULT == "random-nonnumeric" {
                    return SUSPENDED.to_string();
                }
                HostCalls.random().to_string()
            }),
        )
        .unwrap();
        g.set("__cleat_uuid", Func::from(|seed: String| -> String { HostCalls.uuid(&seed) })).unwrap();
        // DurableLog: a host call the Go twin makes four times. Short-circuited once this segment has suspended, like the others.
        g.set(
            "__cleat_log",
            Func::from(|message: String| {
                if !cleat_sdk::is_suspended() {
                    HostCalls.cleat_log(&message)
                }
            }),
        )
        .unwrap();
        // The host's canonical JSON (ABI 6.3, cleat_json_stringify): parse and re-encode through Go's encoding/json, so keys are
        // sorted and the byte form is the one every other language's SDK is meant to produce. Empty string = the host refused it
        // (invalid JSON), which the SDK turns into an error rather than passing the text through.
        g.set(
            "__cleat_json_stringify",
            Func::from(|text: String| -> String { HostCalls.json_stringify(&text).unwrap_or_default() }),
        )
        .unwrap();
        g.set("__cleat_workflow_id", Func::from(|| -> String { HostCalls.workflow_id() })).unwrap();
        g.set(
            "__cleat_set_query_state",
            Func::from(|key: String, value: String| {
                if !cleat_sdk::is_suspended() {
                    HostCalls.set_query_state(&key, &value)
                }
            }),
        )
        .unwrap();
        g.set(
            "__cleat_side_effect",
            Func::from(|computed: String| -> String {
                guarded(|| match HostCalls.side_effect(&computed) {
                    Ok(v) => json!({ "ok": v }),
                    Err(e) => json!({ "err": e }),
                })
            }),
        )
        .unwrap();
        // cleat#4113: "is the value of this side effect already recorded?", asked BEFORE the function runs so it does not run on a replay.
        // `{"ok":{"recorded":"<value>"}}` when it is, `{"ok":null}` when nothing is, `{"err":...}` / `{"suspended":true}` otherwise.
        g.set(
            "__cleat_side_effect_recorded",
            Func::from(|| -> String {
                guarded(|| match HostCalls.side_effect_recorded() {
                    Ok(Some(v)) => json!({ "ok": { "recorded": v } }),
                    Ok(None) => json!({ "ok": null }),
                    Err(e) => json!({ "err": e }),
                })
            }),
        )
        .unwrap();
        // ---- workflow metadata, scope and cancellation (cleat#3827) ------------------------------------------------
        // Reads, so unguarded: they record nothing and cannot fail, and the plugin leaves its other reads (`now`,
        // `workflow_id`, `uuid`) unguarded for the same reason.
        g.set("__cleat_version", Func::from(|| -> f64 { HostCalls.version() as f64 })).unwrap();
        g.set("__cleat_min_version", Func::from(|| -> f64 { HostCalls.min_version() as f64 })).unwrap();
        g.set("__cleat_run_id", Func::from(|| -> String { HostCalls.run_id() })).unwrap();
        g.set(
            "__cleat_poll_cancellation",
            Func::from(|| -> String {
                let (cancelled, reason) = HostCalls.poll_cancellation();
                json!({ "cancelled": cancelled, "reason": reason }).to_string()
            }),
        )
        .unwrap();
        g.set(
            "__cleat_get_scope",
            Func::from(|| -> String {
                let (object_type, instance_key) = HostCalls.get_scope();
                json!({ "objectType": object_type, "instanceKey": instance_key }).to_string()
            }),
        )
        .unwrap();
        // Effectful, so it goes through `guarded` like every other effectful call: it records a scope acquisition, and a
        // segment must record nothing past the call that suspended it. Measured, not assumed (cleat#3827): with this
        // binding unguarded, a workflow that calls it after a `sleep` gets a scope_acquired event recorded for a scope the
        // run does not hold.
        //
        // The previous scope crosses as BOTH a pair and the host's `vo:<type>:<key>:` string (`text`, cleat#5211): the pair so
        // this layer's two scope calls agree with each other, the text because Go and Python return it and a second encoder of
        // the host's format would have to be kept in step with the `split_once` below by hand. A non-empty answer in a form this
        // does not recognise is an ERROR rather than an empty scope: silently emptying it would report "I held nothing" for a
        // run that held something.
        g.set(
            "__cleat_set_scope",
            Func::from(|object_type: String, instance_key: String| -> String {
                guarded(|| match HostCalls.set_scope(&object_type, &instance_key) {
                    prev if prev.is_empty() => json!({ "ok": { "objectType": "", "instanceKey": "", "text": "" } }),
                    // The host answers an argument it refuses with an error code and writes NO text, so the SDK reads its whole
                    // zeroed answer buffer (see `host_message_or` in cleat-sdk, which documents this signature): a first byte of
                    // NUL is a refusal, not a scope. The host validates the names before it records anything (cleat#5250), so the
                    // previous scope still holds. A `:` is one such name: the engine accepts only ASCII letters, digits, `.`, `_`, `-`.
                    prev if prev.starts_with('\0') => json!({ "err": format!(
                        "cleat: the host refused setScope({}, {}) and took no scope: an object type and an instance key must be non-empty, at most the host's string limit, and contain only ASCII letters, digits, '.', '_' and '-'",
                        clip(&object_type),
                        clip(&instance_key)
                    ) }),
                    prev => match prev.strip_prefix("vo:").and_then(|s| s.strip_suffix(':')).and_then(|s| s.split_once(':')) {
                        Some((t, k)) => json!({ "ok": { "objectType": t, "instanceKey": k, "text": prev } }),
                        None => json!({ "err": format!("the host reported a previous scope in a form this binding does not know: {}", clip(&prev)) }),
                    },
                })
            }),
        )
        .unwrap();
        // ---- durable promises (cleat#3827) ---------------------------------------------------------------------------
        // All four are effectful (create records the event that asserts the promise exists; settle records the outcome),
        // so all four are guarded. await_promise is the one that waits, and a suspension reaches TypeScript as a promise
        // that never settles, as with every other waiting call in this layer.
        g.set("__cleat_create_promise", Func::from(|name: String| -> String { guarded(|| pair(HostCalls.create_promise(&name))) })).unwrap();
        g.set(
            "__cleat_await_promise",
            Func::from(|promise_id: String, timeout_ms: f64| -> String {
                guarded(|| match HostCalls.await_promise_ms(&promise_id, timeout_ms as i64) {
                    (_, _, Some(e)) => json!({ "err": e }),
                    (value, timed_out, None) => json!({ "ok": { "value": value, "timedOut": timed_out } }),
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_resolve_promise",
            Func::from(|promise_id: String, value: String| -> String {
                guarded(|| match HostCalls.resolve_promise(&promise_id, &value) {
                    Ok(()) => json!({ "ok": null }),
                    Err(e) => json!({ "err": e }),
                })
            }),
        )
        .unwrap();
        g.set(
            "__cleat_reject_promise",
            Func::from(|promise_id: String, error: String| -> String {
                guarded(|| match HostCalls.reject_promise(&promise_id, &error) {
                    Ok(()) => json!({ "ok": null }),
                    Err(e) => json!({ "err": e }),
                })
            }),
        )
        .unwrap();
        // ---- deferred work (cleat#3826) -----------------------------------------------------------------------------
        // cleat_defer mints the host's durable ID for a defer segment and records it; the BODY lives in the JavaScript
        // registry (index.ts), which is why the phase call below is exposed at all. Effectful, so guarded.
        g.set("__cleat_defer", Func::from(|description: String| -> String { guarded(|| pair(HostCalls.cleat_defer(&description))) })).unwrap();
        // Brackets the JavaScript drain so the host can tell a defer body's durable calls from the workflow body's
        // (cleat#1155). Records no event itself; void.
        g.set("__cleat_defer_phase", Func::from(|on: bool| { cleat_sdk::host_calls::set_defer_phase(on) })).unwrap();
        g.set("__cleat_drain_done", Func::from(|n: i32| { DRAINED.with(|d| *d.borrow_mut() = n as i64) })).unwrap();
        // ---- the host calls cleat#3827 adds, one module per group (src/groups/) ----------------------------------------
        groups::install_all(&g);
        g.set("__cleat_shims_off", SHIMS_OFF).unwrap();
        ctx.eval::<(), _>(include_str!("shims.js")).unwrap();
    });
    // cleat#3922: the soft kill. QuickJS calls this handler from its own bytecode loop; returning true raises
    // an exception user code cannot catch, and -- unlike a wasmtime trap, which abandons whatever the guest was
    // doing -- the Rust call frames RETURN, so no borrow is left outstanding when the host drains the workflow's
    // defers. The host answers 1 only near the end of the execution budget, and never during a drain.
    #[cfg(target_arch = "wasm32")]
    {
        runtime
            .context()
            .runtime()
            .set_interrupt_handler(Some(Box::new(|| unsafe {
                cleat_interrupt_requested() != 0
            })));
    }
    runtime
}

#[cfg(target_arch = "wasm32")]
#[link(wasm_import_module = "env")]
unsafe extern "C" {
    fn cleat_interrupt_requested() -> i32;
}

fn config() -> Config {
    let mut c = Config::default();
    // Needed so the promise continuations of an `async` workflow are drained after the entry function returns; without
    // it Javy refuses a pending job. A promise that never settles (a suspension) is not an error with it on.
    c.event_loop(true);
    c
}

#[unsafe(export_name = "initialize-runtime")]
pub extern "C" fn initialize_runtime() {
    javy_plugin_api::initialize_runtime(config, modify_runtime).unwrap();
}

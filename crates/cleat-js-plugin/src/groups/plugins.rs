//! The `plugins` group of host-call bindings (cleat#3827 group I): `plugin_call`, `plugin_call_streaming`,
//! `cleat_wait_for_event` and `cleat_wait_for_event_resumable` (cleat#4539).
//!
//! `wait_for_event` shares the registry rather than the shape: `engine/wait_for_event.go` runs a claim loop that calls
//! `s.PluginCall` on every attempt, so the same scripted function answers it. Conventions:
//! `packages/cleat-ts/groups/README.md`.

use cleat_sdk::HostCalls;
use cleat_sdk::host_calls::{
    CodedCallError, WaitForEventOutcome, coded_plugin_call, coded_plugin_call_streaming,
    coded_wait_for_event, coded_wait_for_event_resumable,
};
use javy_plugin_api::javy::quickjs::{Object, prelude::Func};
use serde_json::json;

use crate::{guarded, pair};

/// The envelope of `plugin_call` and `plugin_call_streaming`: `{"ok":<text>}`, or `{"err":<host message>}` with no `code`
/// field, as before cleat#5197 gave `HostCalls::plugin_call` a `Result` (whose code-7 text is a fixed sentence, where the
/// TypeScript layer has always been handed the host's own message, so these bindings use the coded twins). A stop is
/// `{"err":"suspended"}`, which `guarded` replaces with the suspend envelope because the flag is up.
fn text_pair(r: Result<String, CodedCallError>) -> serde_json::Value {
    match r {
        Ok(v) => pair((v, None)),
        Err(CodedCallError::Failed { message, .. }) => pair((String::new(), Some(message))),
        Err(CodedCallError::Suspended) => pair((String::new(), Some("suspended".into()))),
    }
}

pub(crate) fn install(g: &Object<'_>) {
    // plugin_call and plugin_call_streaming are the two unprefixed exports, so their globals cannot follow the
    // `__cleat_<export>` spelling the rest of the tree uses; the export is named in the inventory file instead.
    g.set(
        "__cleat_plugin_call",
        Func::from(
            |plugin: String, function: String, input: String| -> String {
                guarded(|| text_pair(coded_plugin_call(&plugin, &function, &input)))
            },
        ),
    )
    .unwrap();

    g.set(
        "__cleat_plugin_call_streaming",
        Func::from(
            |plugin: String, function: String, input: String| -> String {
                guarded(|| text_pair(coded_plugin_call_streaming(&plugin, &function, &input)))
            },
        ),
    )
    .unwrap();

    // timeoutMs is a JS number, so it arrives as f64 and is truncated toward zero; the host takes an i64. The signal
    // names arrive as a JSON array string because that is what the ABI carries, and the SDK wrapper wants `&[&str]`,
    // so the array is parsed here rather than handed to it as text.
    //
    // Guarded like the other two, and for a sharper reason: the engine's claim loop makes a FRESH plugin call on its
    // first attempt, so an unguarded wait records a plugin_call past a suspension exactly as an unguarded plugin_call
    // would.
    //
    // `ctx.waitForEvent` no longer calls this binding (it calls `__cleat_wait_for_event_resumable`, below), so this one
    // is reached only by a caller of the raw global. It stays installed because it is bound in the inventory
    // (`host-calls.d/plugins.json`). READ: a guest built before cleat#4539 links only this import (the host registers only the
    // imports a module asks for), and the engine answers an import of that name without the interrupted outcome (ABI.md 2.61); the
    // new test's "old" mode MEASURES the old binding's behaviour on this head. It calls `coded_wait_for_event` (the SDK's coded
    // twin of `wait_for_event_ms`' inert path: one `cleat_wait_for_event`, no resumable import, no loop), which READ: is the single
    // old call, and keeps the host's code and message for every code (cleat#5270). Keep its guard: the invariant belongs to the binding.
    g.set(
        "__cleat_wait_for_event",
        Func::from(
            |plugin: String,
             function: String,
             input: String,
             names_json: String,
             timeout_ms: f64|
             -> String {
                guarded(|| {
                    let names: Vec<String> = serde_json::from_str(&names_json).unwrap_or_default();
                    let refs: Vec<&str> = names.iter().map(String::as_str).collect();
                    // What `wait_for_event_ms` does on its inert path (this plugin dispatches updates itself), through the coded
                    // twin so the host's own text reaches TypeScript for every code (cleat#5270: the method's code 7 text is fixed).
                    HostCalls.dispatch_updates();
                    match coded_wait_for_event(&plugin, &function, &input, &refs, timeout_ms as i64)
                    {
                        Ok(v) => pair((v, None)),
                        Err(CodedCallError::Failed { message, .. }) => {
                            pair((String::new(), Some(message)))
                        }
                        Err(CodedCallError::Suspended) => {
                            pair((String::new(), Some("workflow suspended".into())))
                        }
                    }
                })
            },
        ),
    )
    .unwrap();

    // ONE resumable call (cleat#4539, ABI.md 2.61), never a loop: the update handlers are JavaScript, so the loop and the
    // poll between its calls live in `groups/plugins.ts`. Call `coded_wait_for_event_resumable` here, never `wait_for_event_ms` or
    // `coded_wait_for_event`. READ: those make the old single call, so a guest would never see the interruption. UNMEASURED: no
    // mutant puts it there.
    //
    // The deadline and the attempt cross the boundary as decimal STRINGS, so no f64 question arises and JavaScript only
    // hands back what the host gave. Envelope, in the style of the siblings (`ok`/`err`/`suspended`):
    //   {"ok":{"event":s}}  the wait is over; `s` is exactly what `__cleat_wait_for_event` returns
    //   {"ok":{"interrupted":{"deadlineMs":s,"attempt":s}}}  the host interrupted the wait for a pending update
    //   {"err":s}           every failure, with the same text the old binding gives
    //   {"suspended":true}  the stop bit, which `coded_wait_for_event_resumable` tests before decoding the word (it returns
    //                       `CodedCallError::Suspended`; the binding currently reports that as `{"err":"workflow suspended"}`)
    // Guarded like its siblings: a late call after a suspension is answered "suspended" without reaching the host.
    // TWO layers refuse such a late call: this guard, and the engine's step dispatcher (cleat#4285, refuseIfSuspendedWith).
    // MEASURED 2026-12-03 on this head, `go test ./tests/typescript/ -run '^TestTypeScriptAWaitForEventResumableCallAfterASuspensionRecordsNothing$'
    // -count=1`, one mutant at a time: removing this guard alone is green, removing the dispatcher's refusal alone is green, and removing both is red
    // ("the segment recorded plugin_call AFTER the call that suspended it"). So that test sees this guard only while the dispatcher's refusal is also gone.
    g.set(
        "__cleat_wait_for_event_resumable",
        Func::from(
            |plugin: String,
             function: String,
             input: String,
             names_json: String,
             timeout_ms: f64,
             deadline_ms: String,
             start_attempt: String|
             -> String {
                guarded(|| {
                    let (Ok(d), Ok(k)) = (deadline_ms.parse::<i64>(), start_attempt.parse::<i64>()) else {
                        return json!({ "err": format!(
                            "waitForEvent: the deadline {deadline_ms:?} and attempt {start_attempt:?} handed back to the host are not base-10 integers"
                        ) });
                    };
                    let names: Vec<String> = serde_json::from_str(&names_json).unwrap_or_default();
                    let refs: Vec<&str> = names.iter().map(String::as_str).collect();
                    match coded_wait_for_event_resumable(
                        &plugin,
                        &function,
                        &input,
                        &refs,
                        timeout_ms as i64,
                        d,
                        k,
                    ) {
                        Ok(WaitForEventOutcome::Event(v)) => json!({ "ok": { "event": v } }),
                        Ok(WaitForEventOutcome::Interrupted { deadline_ms, attempt }) => json!({
                            "ok": { "interrupted": {
                                "deadlineMs": deadline_ms.to_string(),
                                "attempt": attempt.to_string(),
                            } }
                        }),
                        Err(CodedCallError::Failed { message, .. }) => json!({ "err": message }),
                        Err(CodedCallError::Suspended) => json!({ "err": "workflow suspended" }),
                    }
                })
            },
        ),
    )
    .unwrap();
}

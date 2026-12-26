//! The `continuation` group of host-call bindings (cleat#3827): `cleat_continue_as_new` and `cleat_continue_as_new_versioned`.
//! (The group is `continuation` and not `continue`: that is a Rust keyword, so `mod continue;` does not compile.)
//!
//! WHAT THE HOST DOES, which is not what "suspends" suggests. `engine/lifecycle.go` records a `continue_as_new` event, sets the
//! segment's suspension reason to `continue_as_new` with the new input, and RETURNS SUCCESS to the guest. The guest is not stopped
//! by the call: it runs on until it returns, and the worker then starts the new run. `groups/continuation.ts` therefore resolves
//! the promise, as Go's and Python's calls return, and this file only reports the host's answer (cleat#5212).
//!
//! NEITHER IS A DISPATCH POINT. Neither the Go nor the Rust SDK dispatches updates before continuing as new, so this does not
//! either; an update that arrives after the last dispatch point is not delivered to the run that is being replaced.
//!
//! NEITHER MARKS THE SEGMENT SUSPENDED NOW, and both did until cleat#5212. The host does not either: its ContinueAsNew sets the
//! suspension reason and returns 0, which is not the sentinel the SDK's other suspending wrappers see. The mark existed because
//! an accepted continuation left the segment looking live, so a guarded call made after it (an unawaited `continueAsNew` followed
//! by `await ctx.listCrons()`) reached the host and recorded an event for a run that had been replaced (found by cleat-review on
//! cleat#4043, measured as history `[continue_as_new, list_crons]`). It also made the call's promise never settle, and made
//! `__cleat_log` do nothing, so the step's close bracket was never reached where Go and Python reach it.
//!
//! TWO THINGS HOLD THE LINE INSTEAD. In the body, the host refuses a call after the continuation (cleat#4285, `suspendedAlready`
//! in `engine/durablecalls.go`): a refusing step answers the stop word, which `stop_requested` turns into `suspend()`, and the
//! calls that cannot refuse (`listCrons` among them) answer an ordinary error; neither records an event. In the guest's own drain
//! after a continuation the host does not refuse, so `index.ts` refuses `defer` and `continueAsNew` there itself, as Go's and
//! Rust's SDKs do.
//!
//! BOTH ARE GUARDED: each records an event, and a segment must record nothing past the call that suspended it. This one matters more
//! than most: a continue_as_new made after the segment had suspended would OVERWRITE that suspension's reason, so the run would
//! restart instead of waiting for its sleep. The defer-phase refusal is the SDK's (`HostCalls::continue_as_new` checks it before the
//! call, because the host does not), and arrives here as an ordinary error.
//!
//! THE VERSION IS CHECKED HERE. The engine takes an `i32` and treats 0 as "the current version", so a TypeScript number that is
//! negative, fractional, not finite or too large would be truncated or wrapped into some other version. It must be a whole number from
//! 1 to `i32::MAX`. The message names no number: formatting an `f64` pulls the float `Display` code into the plugin (cleat#4031 measured
//! about 20 KB for that), and the caller knows what it passed.

use javy_plugin_api::javy::quickjs::{Object, prelude::Func};
use serde_json::json;

use crate::guarded;
use cleat_sdk::HostCalls;

pub(crate) fn install(g: &Object<'_>) {
    g.set(
        "__cleat_continue_as_new",
        Func::from(|input_json: String| -> String {
            guarded(|| match HostCalls.continue_as_new(&input_json) {
                Ok(()) => json!({ "ok": null }),
                Err(e) => json!({ "err": e }),
            })
        }),
    )
    .unwrap();

    g.set(
        "__cleat_continue_as_new_versioned",
        Func::from(|input_json: String, version: f64| -> String {
            guarded(|| {
                if !version.is_finite() || version.fract() != 0.0 || version < 1.0 || version > i32::MAX as f64 {
                    return json!({ "err": "continueAsNew: options.version must be a whole number from 1 to 2147483647 (omit it to stay on the current version)" });
                }
                match HostCalls.continue_as_new_versioned(&input_json, version as i32) {
                    Ok(()) => json!({ "ok": null }),
                    Err(e) => json!({ "err": e }),
                }
            })
        }),
    )
    .unwrap();
}

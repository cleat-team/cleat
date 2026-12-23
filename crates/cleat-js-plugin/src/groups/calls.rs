//! The `calls` group of host-call bindings (cleat#3827): the durable-call variants beyond `cleat_call`.
//!
//! FOUR CALLS, TWO SHAPES. `cleat_send` and `cleat_schedule_invoke` are fire-and-forget and answer a status. `call_heartbeat` and
//! `call_retry` answer a response or an error. All four write, so all four go through `guarded`.
//!
//! THE RETRY CALL DOES NOT FALL BACK (cleat#5215). It was written to, and that was the defect.
//!
//! When the host declines a policy as too long for the tenant's host-retry budget it answers call-error 6 and dispatches nothing.
//! This binding used `cleat_call_with_retry`, which answers a 6 by running the policy itself -- one attempt per segment, sleeping
//! between them -- so a call the host refused ended `ok`. Go's `DurableCallWithRetry`, Python's `call_with_retry` and Rust's
//! `cleat_call_with_host_retry` do not do that: the refusal is the call's failure, with code 6. The binding now asks the host
//! once, through `coded_call_with_host_retry`, and hands the answer on unchanged. A workflow that wants a long policy writes the
//! loop itself with `ctx.sleep`.
//!
//! A stop is a suspension, not an error: the host refuses new work in a defer segment with the stop bit, which `coded_call_with_host_retry`
//! tests before it decodes the word and which raises the suspended flag `guarded` reads on the way out.
//!
//! CODES. `call_heartbeat` and `call_retry` answer `{"err":..., "code":<u32>}` like `__cleat_call` does (`lib.rs`, `coded`), so the
//! TypeScript layer can say why a call failed. The binding refuses nothing about the VALUES it is given: the host refuses
//! `maxAttempts` below 1 with code 4 and a non-positive heartbeat interval with code 4, and accepts a negative retry interval
//! (its backoff is floored to 1 ms, as in Go and Python; the case table's `V.initial-interval-ms` says any interval is
//! accepted). It refuses only what it cannot represent (text that is not JSON) -- except a request the SDK marks as `rawText`, which
//! `call_retry` sends as given (cleat#5241).
//!
//! Conventions: `packages/cleat-ts/groups/README.md`.

use cleat_sdk::HostCalls;
use cleat_sdk::host_calls::{CodedRetryPolicy, coded_call_heartbeat, coded_call_with_host_retry};
use javy_plugin_api::javy::quickjs::Object;
use javy_plugin_api::javy::quickjs::prelude::Func;
use serde_json::{Value, json};

use crate::{coded, guarded};

/// The policy as the TS layer writes it: camelCase, and the names the majority of the SDKs use.
///
/// Read field by field rather than through `#[derive(Deserialize)]`, because `serde` is not a direct dependency of this crate --
/// only `serde_json` is -- and adding one would change `Cargo.lock`, a file nine groups are written against in parallel. Note
/// that `cleat-sdk`'s own `RetryPolicy` has NO serde rename, so handing it the guest's JSON directly fails on `missing field
/// max_attempts`; that was measured, not guessed. The field that differs most between SDKs is the multiplier: Rust calls it
/// `backoff_multiplier`, while Go, Python and the AssemblyScript docs call it a coefficient.
struct PolicyJSON {
    max_attempts: i64,
    initial_interval_ms: i64,
    backoff_coefficient: f64,
    max_interval_ms: i64,
    non_retryable_errors: Vec<String>,
}

fn parse_policy(text: &str) -> Result<PolicyJSON, String> {
    let v: Value =
        serde_json::from_str(text).map_err(|e| format!("the retry policy was not JSON: {e}"))?;
    let int = |name: &str| -> Result<i64, String> {
        v.get(name)
            .and_then(Value::as_i64)
            .ok_or_else(|| format!("the retry policy has no integer \"{name}\" field"))
    };
    let max_attempts = int("maxAttempts")?;
    let initial = int("initialIntervalMs")?;
    let max_interval = int("maxIntervalMs")?;
    let coefficient = v
        .get("backoffCoefficient")
        .and_then(Value::as_f64)
        .ok_or_else(|| {
            "the retry policy has no numeric \"backoffCoefficient\" field".to_string()
        })?;
    // No range check: the host refuses `maxAttempts` below 1 with code 4, and accepts a negative interval (its backoff is
    // floored to 1 ms, as in Go and Python); the value reaches it as itself (cleat#5216). The fields are i64 for that reason,
    // so nothing wraps on the way.
    let non_retryable: Vec<String> = match v.get("nonRetryableErrors") {
        None | Some(Value::Null) => Vec::new(),
        Some(list) => serde_json::from_value(list.clone()).map_err(|e| {
            format!("the retry policy's nonRetryableErrors was not an array of strings: {e}")
        })?,
    };
    Ok(PolicyJSON {
        max_attempts,
        initial_interval_ms: initial,
        backoff_coefficient: coefficient,
        max_interval_ms: max_interval,
        non_retryable_errors: non_retryable,
    })
}

pub(crate) fn install(g: &Object<'_>) {
    // (service, operation, request, policyJSON). The policy crosses as one JSON OBJECT rather than five positional numbers
    // because rquickjs binds at most seven arguments to a closure, and because a JSON object is the one form whose field
    // names are readable at the boundary -- `backoffCoefficient: 2` rather than a bare `200` scaled to hundredths.
    g.set(
        "__cleat_call_retry",
        Func::from(
            |service: String,
             operation: String,
             request: String,
             policy_json: String,
             raw_request: bool|
             -> String {
                guarded(|| {
                    let raw = match parse_policy(&policy_json) {
                        Ok(p) => p,
                        Err(e) => return json!({ "err": e }),
                    };
                    // The policy crosses as the host takes it: i64 fields, the coefficient in hundredths (the arithmetic of
                    // `HostCalls::cleat_call_with_host_retry`), and the non-retryable codes as a JSON array.
                    let non_retryable_json = match serde_json::to_string(&raw.non_retryable_errors) {
                        Ok(t) => t,
                        Err(e) => {
                            return json!({ "err": format!("the retry policy's nonRetryableErrors could not be written: {e}") });
                        }
                    };
                    let policy = CodedRetryPolicy {
                        max_attempts: raw.max_attempts,
                        initial_interval_ms: raw.initial_interval_ms,
                        backoff_coefficient_100x: (raw.backoff_coefficient * 100.0) as i64,
                        max_interval_ms: raw.max_interval_ms,
                        non_retryable_json: &non_retryable_json,
                    };
                    // A VALUE's request is re-serialised from the parsed value, as before, so the bytes the host records do not
                    // move. A request that is not JSON is refused here instead of being sent as the JSON string of a string.
                    // `raw_request` is the SDK's `rawText(...)` (cleat#5241): the caller's text goes to the host byte for byte, as
                    // Go and Python send it, and need not be JSON. A host that is handed text it cannot use refuses it itself.
                    let request_text = if raw_request {
                        request
                    } else {
                        match serde_json::from_str::<Value>(&request) {
                            Ok(v) => v.to_string(),
                            Err(e) => return json!({ "err": format!("the request was not JSON: {e}") }),
                        }
                    };
                    // `coded_call_with_host_retry`, NOT `cleat_call_with_retry`: it asks the host once and hands back what the
                    // host answered, a refusal (code 6) and a stop included. Nothing is run here on the host's behalf.
                    match coded_call_with_host_retry(&service, &operation, &request_text, &policy) {
                        // JSON text, as `__cleat_call` answers, so the TS layer has one decoding rule for every call. A response
                        // that is not JSON is the plugin's failure, not the host's, and so carries no code.
                        Ok(text) => match serde_json::from_str::<Value>(&text) {
                            Ok(v) => json!({ "ok": v.to_string() }),
                            Err(e) => json!({ "err": format!("deserialize response: {e}") }),
                        },
                        failed => coded(failed),
                    }
                })
            },
        ),
    )
    .unwrap();
    g.set(
        "__cleat_call_heartbeat",
        Func::from(
            |service: String,
             operation: String,
             request: String,
             heartbeat_interval_ms: f64|
             -> String {
                guarded(|| {
                    coded(coded_call_heartbeat(
                        &service,
                        &operation,
                        &request,
                        heartbeat_interval_ms as i64,
                    ))
                })
            },
        ),
    )
    .unwrap();
    g.set(
        "__cleat_send",
        Func::from(
            |service: String, operation: String, request: String| -> String {
                guarded(
                    || match HostCalls.cleat_send(&service, &operation, &request) {
                        Ok(()) => json!({ "ok": null }),
                        Err(e) => json!({ "err": e }),
                    },
                )
            },
        ),
    )
    .unwrap();
    g.set(
        "__cleat_schedule_invoke",
        Func::from(
            |service: String, operation: String, request: String, delay_ms: f64| -> String {
                guarded(|| {
                    match HostCalls.schedule_invoke_ms(
                        &service,
                        &operation,
                        &request,
                        delay_ms as i64,
                    ) {
                        Ok(()) => json!({ "ok": null }),
                        Err(e) => json!({ "err": e }),
                    }
                })
            },
        ),
    )
    .unwrap();
}

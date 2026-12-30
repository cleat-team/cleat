// Rust workflow example for cleat durable execution.
// Uses the cleat-sdk crate and #[cleat_entry] proc-macro.
//
// Built with `cleat build --target rust` (wasm32-unknown-unknown). The engine's
// tests build it with `cargo build --target wasm32-wasip1 --release`.

use cleat_macro::cleat_entry;
use cleat_sdk::{HostCalls, Json};
use serde::{Deserialize, Serialize};

/// Cart item matching the Go CartItem struct.
#[derive(Debug, Serialize, Deserialize)]
struct CartItem {
    sku: String,
    quantity: i32,
}

#[derive(Debug, Serialize, Deserialize)]
struct Reservation {
    reservation_id: String,
    total_cents: i64,
}

#[derive(Debug, Serialize, Deserialize)]
struct Charge {
    charge_id: String,
    #[serde(default)]
    amount: i64,
}

#[derive(Debug, Serialize, Deserialize)]
struct PlaceOrderInput {
    user_id: String,
    cart: Vec<CartItem>,
}

/// Place an order: validate inventory, process payment, fulfill, notify.
/// The fulfilment service's tracking response, and the workflow's result.
///
/// Serialize as well as Deserialize because place_order returns it: the
/// boundary contract is a string containing a JSON-encoded object, and letting
/// serde produce that from a typed value is how Rust satisfies it in one step.
#[derive(Serialize, Deserialize)]
struct Tracking {
    tracking_id: String,
}

#[cleat_entry]
fn place_order(h: &HostCalls, input: PlaceOrderInput) -> Result<Tracking, String> {
    if input.cart.is_empty() {
        return Err("cart is empty".to_string());
    }

    h.cleat_log(&format!("Starting order for user {}", input.user_id));

    // Step 1: Validate and reserve inventory
    let reserve_input = serde_json::json!({
        "user_id": input.user_id,
        "cart": input.cart,
    });
    let reservation_json = h
        .cleat_call("inventory", "Reserve", &reserve_input.to_string())
        .map_err(|e| format!("inventory reserve failed: {}", e))?;
    let reservation: Reservation = serde_json::from_str(&reservation_json)
        .map_err(|e| format!("bad reservation response: {}", e))?;
    h.cleat_log(&format!(
        "Reserved inventory: {}",
        reservation.reservation_id
    ));

    // Step 2: Process payment
    let payment_input = serde_json::json!({
        "user_id": input.user_id,
        "amount_cents": reservation.total_cents,
    });
    let charge_json = match h.cleat_call("payments", "Charge", &payment_input.to_string()) {
        Ok(v) => v,
        // A suspension is not a payment failure: end the segment, do not compensate.
        Err(cleat_sdk::CallError::Suspended) => return Err("suspended".to_string()),
        Err(e) => {
            // Compensate: release reservation
            let _ = h.cleat_call(
                "inventory",
                "Release",
                &serde_json::json!({"reservation_id": &reservation.reservation_id}).to_string(),
            );
            return Err(format!("payment failed: {}", e));
        }
    };
    let charge: Charge =
        serde_json::from_str(&charge_json).map_err(|e| format!("bad charge response: {}", e))?;
    h.cleat_log(&format!("Payment processed: {}", charge.charge_id));

    // Step 3: Fulfill order
    let fulfillment_input = serde_json::json!({
        "reservation_id": reservation.reservation_id,
        "charge_id": charge.charge_id,
    });
    let tracking_json =
        match h.cleat_call("shipping", "CreateShipment", &fulfillment_input.to_string()) {
            Ok(v) => v,
            Err(cleat_sdk::CallError::Suspended) => return Err("suspended".to_string()),
            Err(e) => {
                // Compensate: refund + release
                let _ = h.cleat_call(
                    "payments",
                    "Refund",
                    &serde_json::json!({"charge_id": &charge.charge_id}).to_string(),
                );
                let _ = h.cleat_call(
                    "inventory",
                    "Release",
                    &serde_json::json!({"reservation_id": &reservation.reservation_id}).to_string(),
                );
                return Err(format!("fulfillment failed: {}", e));
            }
        };

    let tracking: Tracking = serde_json::from_str(&tracking_json)
        .map_err(|e| format!("bad tracking response: {}", e))?;

    // Step 4: Notify customer (best-effort)
    let _ = h.cleat_call(
        "notifications",
        "SendEmail",
        &serde_json::json!({"user_id": input.user_id, "tracking_id": tracking.tracking_id})
            .to_string(),
    );

    h.cleat_log(&format!("Order complete: {}", tracking.tracking_id));

    // Return the object, not the bare id.
    //
    // The boundary contract is a string containing a JSON-encoded object.
    // Ok(tracking.tracking_id) gave serde a String, which it serialised to
    // "TRACK-123456" -- a JSON string, not an object. Go's fixture had the same
    // shape, so the two AGREED by both being wrong and the cross-replay result
    // comparison passed.
    //
    // Rust does not need the SDK changed for this: format_cleat_result already
    // serialises a typed value exactly once, so returning the struct produces
    // the object directly. Go has no typed-result path, so its fixture builds
    // the JSON text and the generated wrapper passes it through. Different
    // routes, identical bytes -- which is what the cross-language comparison
    // checks.
    Ok(tracking)
}

/// A cancellation-aware entry point.
#[cleat_entry]
fn cancel_order(h: &HostCalls, input: PlaceOrderInput) -> Result<serde_json::Value, String> {
    h.cleat_log(&format!(
        "Starting cancelable order for user {}",
        input.user_id
    ));

    let (cancelled, reason) = h.poll_cancellation();
    if cancelled {
        // A value, not a string of JSON: `#[cleat_entry]` encodes the Ok value, so a String would be encoded twice.
        return Ok(serde_json::json!({"cancelled": true, "reason": reason}));
    }

    h.cleat_log("Cancelable order processing...");
    let res_json = h
        .cleat_call(
            "inventory",
            "Reserve",
            &serde_json::json!({"user_id": input.user_id, "cart": input.cart}).to_string(),
        )
        .map_err(|e| format!("failed: {}", e))?;
    // An empty successful body maps to null, not to an error: the old code returned Ok("") there.
    if res_json.is_empty() {
        return Ok(serde_json::Value::Null);
    }
    serde_json::from_str(&res_json).map_err(|e| format!("inventory.Reserve returned non-JSON: {e}"))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn test_decode_export_result() {
        let (err_code, actual_len) = cleat_sdk::memory::decode_export_result(0x0000_0042_0000_0000);
        assert_eq!(err_code, 0);
        assert_eq!(actual_len, 0x42);
    }

    #[test]
    fn test_encode_export_result() {
        let result = cleat_sdk::memory::encode_export_result(0, 100);
        let (err_code, actual_len) = cleat_sdk::memory::decode_export_result(result as u64);
        assert_eq!(err_code, 0);
        assert_eq!(actual_len, 100);
    }

    #[test]
    fn test_decode_cleat_call_result() {
        let result: i64 = (42u64 << 40) as i64;
        let (response_len, call_error_code, err_code) =
            cleat_sdk::memory::decode_cleat_call_result(result);
        assert_eq!(response_len, 42);
        assert_eq!(call_error_code, 0);
        assert_eq!(err_code, 0);
    }

    #[test]
    fn test_decode_sleep_result() {
        let result: i64 = ((1u64) << 56 | 5000) as i64;
        let (status, duration) = cleat_sdk::memory::decode_sleep_result(result);
        assert_eq!(status, cleat_sdk::memory::SLEEP_STATUS_SUSPEND);
        assert_eq!(duration, 5000);
    }
}

/// An entry point whose cleanup has a body.
///
/// `h.cleat_defer(description)` registers a description and nothing more: the
/// host records that a defer exists and no code anywhere runs it. That was true
/// of every Rust workflow until IMPROVEMENT-PLAN §3.73, and the SDK documented
/// it as cleanup that runs.
///
/// `defer_func` is the one with a closure attached. The generated
/// `#[cleat_entry]` wrapper drains the table when this returns, so the calls
/// below arrive in the order body, second, first -- LIFO, because a defer
/// releases what the defer before it acquired.
#[cleat_entry]
fn defer_order(h: &HostCalls, input: PlaceOrderInput) -> Result<serde_json::Value, String> {
    let user = input.user_id.clone();
    h.defer_func(move || {
        let _ = HostCalls.cleat_call(
            "notifications",
            "first",
            &format!("{{\"user\":\"{}\"}}", user),
        );
        Ok(())
    });
    h.defer_func(|| {
        let _ = HostCalls.cleat_call("notifications", "second", "{}");
        Ok(())
    });

    let _ = h.cleat_call("inventory", "body", "{}");
    Ok(serde_json::json!({"deferred": true}))
}

/// cleat#4183: the cross-SDK defer-suspension fixture (ABI.md section 2.10c).
/// OLDER is registered first, NEWER second, so the drain runs NEWER first.
/// NEWER suspends in its sleep; no body catches anything.
#[cleat_entry]
fn defer_suspends_in_drain(
    h: &HostCalls,
    _input: serde_json::Value,
) -> Result<serde_json::Value, String> {
    h.defer_func(|| {
        HostCalls.call("cleanup", "older", "{}")?;
        Ok(())
    });
    h.defer_func(|| {
        HostCalls.call("cleanup", "newer_before", "{}")?;
        HostCalls.cleat_sleep_ms(60_000)?;
        HostCalls.call("cleanup", "newer_after", "{}")?;
        Ok(())
    });
    h.call("work", "body", "{}")?;
    Ok(serde_json::json!({"result": "done"}))
}

/// Suspension declared with NO host call in the way -- the mask-free probe.
///
/// Before IMPROVEMENT-PLAN 3.87 this raised
/// `std::panic::panic_any(SuspendSentinel)` and `#[cleat_entry]` was documented
/// as intercepting it with `catch_unwind`. It never could: `wasm32-wasip1`
/// builds with `panic=abort`, so the panic aborted -- `unreachable`, a trap --
/// and every Rust suspension was a trapped guest.
///
/// Why no host call: the suspending host functions (`cleat_sleep`,
/// `cleat_await_child`, `cleat_await_signals`) record the suspension on the
/// HOST before returning, and `engine/executor.go` lets that win over any error
/// beside it. A probe that went through one of them would report a clean
/// suspension whether the guest worked or trapped -- which is exactly how this
/// bug hid for as long as the SDK existed. Setting the flag directly leaves the
/// host with nothing recorded, so the only thing that can produce a suspension
/// here is the guest's own wrapper.
///
/// Keep this entry point; `engine/rust_suspend_test.go` is its only caller.
#[cleat_entry]
fn suspend_probe(_h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    cleat_sdk::mark_suspended();
    Ok("{\"unreachable\":true}".to_string())
}

/// cleat#4113: one frozen value and a count of how often its function ran. The count is a local the closure captures, not a static: every
/// execution is a fresh WASM instance, so a first run reports 1 and a replay that returns the recorded value without calling the function reports
/// 0, and `cleat build --target rust` refuses a static atomic (R007, global mutable state) in an entry point. Keep this entry point;
/// `engine/rust_side_effect_test.go` is its only caller.
#[cleat_entry]
fn side_effect_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    let mut ran = 0usize;
    let value = h.side_effect_with(|| {
        ran += 1;
        format!("\"computed-in-run-{}\"", ran)
    })?;
    Ok(format!("{{\"value\":{},\"ran\":{}}}", value, ran))
}

/// The ordinary shape: a real sleep, propagated with `?`.
#[cleat_entry]
fn sleep_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    // The `?` is the mechanism -- the compiler will not let the value be used,
    // so the segment ends here.
    h.cleat_sleep_ms(300_000)?;
    Ok("{\"unreachable\":true}".to_string())
}

/// The same sleep, DISCARDED rather than propagated -- the backstop probe.
///
/// This is the case the type system cannot reach: `let _ = ...` throws the
/// `Err(CallError::Suspended)` away and the body returns a value of its own.
/// Reporting that value would complete a workflow the host has already recorded
/// as suspended -- the exact failure the panic version had, reintroduced by the
/// fix for it.
///
/// `#[cleat_entry]` checks `cleat_sdk::is_suspended()` before it formats the
/// result, so the body's value must never reach the host. The test asserts on
/// the returned result string, not on the suspension: the host records this
/// sleep itself, so `susp != nil` here proves nothing on its own.
/// IMPROVEMENT-PLAN 3.87.
#[cleat_entry]
fn sleep_discard_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    let _ = h.cleat_sleep_ms(300_000);
    Ok("{\"discarded_the_suspension\":true}".to_string())
}

/// A workflow that exhausts a retry policy through the HOST-side retry loop.
///
/// This is the half of the retry story the Go SDK cannot reach.
/// `HostCalls::cleat_call_with_retry` calls the `cleat_call_retry` import
/// directly, so the loop -- attempts, backoff, exhaustion -- runs on the host
/// inside a single host call, and the whole thing is ONE history event and ONE
/// segment. Go's `DurableCallWithOptions` falls back to an SDK-level loop that
/// backs off with a durable sleep instead, turning an N-attempt policy into N
/// segments; see `engine/retry_backoff_test.go`.
///
/// The error the host mints when the policy exhausts is prefixed
/// `retries exhausted: `, which is exactly the substring the worker's
/// dead-letter predicate matches (`cmd/cleat-worker/setup.go`). So the two SDKs
/// currently disagree about whether an exhausting retry is dead-letterable, and
/// this entry point is the evidence for the Rust side of that.
///
/// Intervals are 1ms because the point is the exhaustion, not the wait. Unlike
/// the Go fixture this does not make the timing load-bearing: the host loop
/// sleeps in-process and never consults a clock the test can race.
///
/// Keep this entry point: it is the whole of `engine/rust_host_retry_test.go`'s
/// evidence and has no other caller.
#[cleat_entry]
fn retry_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    let policy = cleat_sdk::RetryPolicy {
        max_attempts: 2,
        initial_interval_ms: 1,
        backoff_multiplier: 1.0,
        maximum_interval_ms: 1,
        non_retryable_errors: vec![],
    };
    let _: serde_json::Value =
        h.cleat_call_with_retry("always-fails", "op", &serde_json::json!({}), &policy)?;
    Ok("{\"unreachable\":true}".to_string())
}

/// A retry policy too long to hold a worker for, on the Rust SDK.
///
/// The mirror of testdata/deferfunc's DeferOnLongRetryPolicy, and the other
/// side of the threshold from `retry_probe`. IMPROVEMENT-PLAN 3.88: three
/// attempts two minutes apart is four minutes of waiting, which must suspend
/// between attempts rather than run on the host -- holding a worker that long
/// would exceed --wasm-wall-clock-ceiling and get the invocation killed, where
/// suspending completes it.
///
/// Before 2026-09-03 this SDK took the host path for ANY policy, so this entry
/// point would have held the worker for four minutes. Keep it: it and
/// `retry_probe` together are what stop the threshold regressing to
/// always-host or always-SDK, and neither alone would catch that.
#[cleat_entry]
fn retry_long_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    let policy = cleat_sdk::RetryPolicy {
        max_attempts: 3,
        initial_interval_ms: 120_000,
        backoff_multiplier: 1.0,
        maximum_interval_ms: 120_000,
        non_retryable_errors: vec![],
    };
    let _: serde_json::Value =
        h.cleat_call_with_retry("always-fails", "op", &serde_json::json!({}), &policy)?;
    Ok("{\"unreachable\":true}".to_string())
}

/// Two calls to a service that answers with a response larger than the SDK's starting 64 KiB buffer (cleat#4132).
///
/// The first call is truncated by the host (code 7) and fails, and that is the SDK growing its buffer for the calls after it: the failed call
/// has already run and recorded its effect, so it cannot be rescued. The second call, to the same service, then receives the whole response.
/// This is the behaviour the Go adapter has had since cleat#1384, and `engine/rust_big_response_test.go` is the evidence for the Rust side.
///
/// Keep this entry point: it has no other caller.
#[cleat_entry]
fn big_response_probe(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    let first = h.cleat_call("big", "op", "{}");
    let second = h.cleat_call("big", "op", "{}");
    // A failed call's length is 0, as the empty string the tuple form gave it. The first call's failure is code 7, `OutputTruncated`.
    let len = |r: &Result<String, cleat_sdk::CallError>| r.as_ref().map_or(0, String::len);
    Ok(format!(
        "{{\"first_failed\":{},\"first_len\":{},\"second_failed\":{},\"second_len\":{}}}",
        first.is_err(),
        len(&first),
        second.is_err(),
        len(&second)
    ))
}

/// Register an update handler and dispatch once.
///
/// The guest of `TestRustUpdateHandlerRoundTrip` (cleat#4615). No Rust entry point registered an update handler before this one, so nothing ran a Rust
/// handler against the real engine: the SDK's native tests drive `dispatch_with` through a seam, and `poll_update` and `complete_update` exist only in a
/// WASM guest. The handler's answer is a fixed object so the test can read it back from the caller's promise. `dispatch_updates` is called by hand
/// because this entry makes no other host call that is a dispatch point; a real workflow reaches one at its first call, sleep or wait.
#[cleat_entry]
fn claim_update(h: &HostCalls, _input: PlaceOrderInput) -> Result<String, String> {
    h.register_update_handler_fn(
        "claim",
        |_payload| Json::raw("{\"claimed\":true}"),
        None::<fn(&str) -> Result<(), String>>,
    );
    h.dispatch_updates();
    Ok("{\"status\":\"done\"}".to_string())
}

#[derive(Deserialize, Default)]
struct WaitForEventInput {
    #[serde(default)]
    mode: String,
    /// The plugin the wait claims through. It defaults to `claimplug`, the test double engine/rust_wait_for_event_update_wake_test.go
    /// registers, and is read from the input rather than written as a literal on purpose (cleat#4526): the build records a literal
    /// plugin name as a dependency of the WHOLE module, and no real worker has `claimplug`, so a literal made every entry point of
    /// this crate unrunnable on one (the claim-time check releases the run), including the live test that deploys it.
    #[serde(default = "claim_plugin")]
    plugin: String,
}

fn claim_plugin() -> String {
    "claimplug".to_string()
}

/// The Rust twin of the Go fixture testdata/updatewaitforevent (cleat#4539). engine/rust_wait_for_event_update_wake_test.go measures
/// when the update is handled; keep this entry point, it has no other caller.
///
/// mode "external" exists ONLY for that test's T4. It emulates cleat-js-plugin, which turns this SDK's dispatch off because JavaScript
/// dispatches its updates. It lives in this crate because this is the only Rust guest the engine tests build (READ: engine
/// buildRustWasm). A Rust workflow must never call set_external_dispatch (READ: its doc in crates/cleat-sdk/src/updates.rs).
///
/// The count is a captured `Rc<Cell<i64>>`, not a static: `cleat build --target rust` refuses a static atomic (READ: cmd/cleat/vet_rust.go, rule R007).
#[cleat_entry]
fn update_during_wait_for_event(
    h: &HostCalls,
    input: WaitForEventInput,
) -> Result<serde_json::Value, String> {
    // Set on EVERY call, never inherited from an earlier one.
    cleat_sdk::updates::set_external_dispatch(input.mode == "external");
    let applied = std::rc::Rc::new(std::cell::Cell::new(0i64));
    let a = applied.clone();
    h.register_update_handler_fn(
        "bump",
        move |_p| {
            a.set(a.get() + 1);
            Json::raw(format!("{{\"n\":{}}}", a.get()))
        },
        None::<fn(&str) -> Result<(), String>>,
    );
    let (event, error, code) = match h.wait_for_event(
        &input.plugin,
        "claim",
        "{}",
        &["__evt:claim"],
        std::time::Duration::from_secs(60),
    ) {
        Ok(e) => (e, String::new(), None),
        // #[cleat_entry]'s suspended flag decides the outcome, not this value.
        Err(cleat_sdk::CallError::Suspended) => return Err("suspended".into()),
        // The host's call-error code (cleat#5270), which engine/rust_wait_for_event_update_wake_test.go asserts on.
        Err(e) => (String::new(), e.to_string(), e.code()),
    };
    h.dispatch_updates();
    Ok(
        serde_json::json!({"n": applied.get(), "event": event, "failed": !error.is_empty(), "error": error, "code": code}),
    )
}

#[derive(Deserialize, Default)]
struct InterruptProbeInput {
    /// "abort" traps once the host asks the run to stop; anything else returns.
    #[serde(default)]
    mode: String,
}

/// A wasm trap with no panic machinery around it. `std::process::abort()` is the other spelling, and `cleat build` refuses it
/// (R003, cmd/cleat/vet_rust.go forbids the `std::process` prefix), so a guest the build gate accepts uses this one.
fn trap() -> ! {
    #[cfg(target_arch = "wasm32")]
    {
        core::arch::wasm32::unreachable()
    }
    #[cfg(not(target_arch = "wasm32"))]
    {
        unreachable!("interrupt_probe traps only on wasm32")
    }
}

/// cleat#5273: a guest that spins until the host answers `interrupt_requested` true, then either traps (mode "abort") or
/// returns (any other mode). engine/rust_interrupt_requested_test.go measures what each reports; keep this entry point, it has
/// no other caller. The defer is the cleanup the kill is supposed to keep.
#[cleat_entry]
fn interrupt_probe(h: &HostCalls, input: InterruptProbeInput) -> Result<serde_json::Value, String> {
    h.defer_func(|| {
        let _ = HostCalls.cleat_call("inventory", "cleanup", "{}");
        Ok(())
    });
    while !h.interrupt_requested() {
        core::hint::spin_loop();
    }
    if input.mode == "abort" {
        trap();
    }
    Ok(serde_json::json!({"returned": true}))
}

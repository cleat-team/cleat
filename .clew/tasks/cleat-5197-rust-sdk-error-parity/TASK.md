cleat#5197/#5198/#5199/#5235: Rust SDK call-error codes, stop bit, interrupt poll, raw JSON request text

Read cleat#5197, #5198, #5199, #5235, #5236 and the code at your base: `crates/cleat-sdk/src/host_calls.rs`, the Rust SDK tests, `tests/hostcalls/known-failures.json`, `tests/hostcalls/inventory.json`, `docs/design/cross-sdk-conformance.md`. One PR, in this order:

**1. #5198 (correctness, first).** `cleat_call_with_host_retry` and `cleat_call_with_retry` never test the stop bit: in a defer segment (a terminated workflow) the host refuses new work with bit 31 of the call result and the guest sees an ordinary failure and runs on. Test `stop_requested(result)` in both before decoding, as `cleat_call`, `await_signals_ms` and `plugin_call_streaming` already do (mark the segment suspect as they do). Remove the known-failure row for `retry/refused-in-a-defer-segment` (`durable-call-retry`, mode d0) when the case is green.

**2. #5197 (the error model).** `HostCalls::call` / `cleat_call` decode `(response_len, call_error_code, err_code)` and discard the code; the heartbeat/plugin/retry bindings return text or `CallError::Failed`; `CallError::OutputTruncated` (code 7) is never constructed; no binding exposes `retryable`. Return the wire call-error code from the failing bindings (a typed error or a second tuple field — your choice, state it), construct `OutputTruncated` from code 7, and decide whether `retryable` is exposed (if yes, make it match the other SDKs' classification: state where you read that). Pre-1.0 breaking API changes are acceptable; record them in the changelog fragment. Remove the Rust known-failure rows the codes close when they are green.

**3. #5199.** The host registers `cleat_interrupt_requested` and the shared table has a K3 row (`interrupt-requested/value`); the Rust SDK declares no such import. Either add the import, a `HostCalls` method and the Rust conformance arm, or record the absence as permanent in the guard's allowlist with the reason — decide from what the host offers and how the other SDKs use it; state the choice.

**4. #5235.** `cleat_call_with_host_retry` / `cleat_call_with_retry` (`host_calls.rs:2423`) take only a `serde::Serialize` request; add a form that hands the request to the binding as JSON text without a serde round-trip, as Go and Python do. Remove the four `retry/payload-*` rows citing #5232 when green.

**5. #5236.** Re-point the Rust known-failure rows that cite Java issues (#5208, #5232) to Rust-owned issues (the Rust ones this task lands, or new issues you file for what remains); remove every row this task makes pass.

Verify: the hostcalls conformance Rust leg (the command `docs/design/cross-sdk-conformance.md` documents), `cargo test` on `cleat-sdk`, and the inventory/known-failure guard scripts the repo runs. Mutants for the changed decisions where practical.

Not in scope: Java/C#/TypeScript SDK gaps (#5232, #5208, the TS issues), engine behaviour, `docs/design/` rewrites.

PR: READY; `Closes #5197`, `Closes #5198`, `Closes #5199`, `Closes #5235`, `Closes #5236` on their own lines, `Refs #4193`; body Summary, Verification (commands and result lines), Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.

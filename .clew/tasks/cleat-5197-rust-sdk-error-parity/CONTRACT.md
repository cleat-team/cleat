Rust SDK parity: call-error codes, retry stop bit, interrupt-requested import, raw JSON request text, known-failure rows (cleat#5197, #5198, #5199, #5235, #5236; Refs #4193)

## Scope

- #5198: stop-bit test in `cleat_call_with_host_retry` and `cleat_call_with_retry`.
- #5197: expose the wire call-error code from the failing Rust bindings, construct `OutputTruncated`, decide and (if exposed) implement `retryable`.
- #5199: `cleat_interrupt_requested` import + method + Rust conformance arm, or a permanent allowlist record with the reason.
- #5235: a JSON-text request form for both retry bindings.
- #5236: re-point the Rust known-failure rows that cite Java issues to Rust-owned ones; remove rows made green.

**Not:** Java, C#, TypeScript SDK code; engine/host behaviour changes; other conformance legs; `docs/design/` rewrites.

## Files

`crates/cleat-sdk/src/host_calls.rs` and other `crates/cleat-sdk/` files it needs (`memory.rs`, `lib.rs`, error types) and their tests; the Rust conformance guest arm under `tests/hostcalls/` (guest file(s) and the harness entry for the Rust leg); `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/` only where a Rust row changes; any guard allowlist the repo keeps for conformance identities; one `changelog.d/` fragment. Anything else it needs, name it in the PR body.

## Tests and safety

Run the Rust conformance leg per `docs/design/cross-sdk-conformance.md`, `cargo test` in `crates/cleat-sdk` (and the workspace if the repo requires it), and the inventory / known-failure guard scripts. A known-failure row is removed only when its case is green at the head. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5197`, `Closes #5198`, `Closes #5199`, `Closes #5235`, `Closes #5236` on their own lines, `Refs #4193`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5197-rust-sdk-error-parity`; merge by the agent; never merge on red.

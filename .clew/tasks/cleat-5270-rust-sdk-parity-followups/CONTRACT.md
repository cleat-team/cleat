# Contract: cleat-5270-rust-sdk-parity-followups

serial-after: cleat-5242-rust-java-csharp-sdk-parity

Real serial hold: both edit the Rust SDK and its conformance guest, and may edit `tests/hostcalls/inventory.json`. cleat-5242-rust-java-csharp-sdk-parity has merged (PR #5282, 2026-12-27T04:20:08Z, develop `cf20673e5a221740edfcfd3697e4a5dfe27b0901`) and owns the Rust `defer_phase` public binding and the `side_effect`/`defer_phase` conformance arms; this task runs now and does not touch `defer_phase` or the `side_effect` arms.

## Scope

- #5270, #5271, #5272, #5274 (Rust SDK), #5273 (test for the interrupt-true path), as the task text says.
- One PR. No migration.

**Not:** Java, C#, Python, TypeScript SDKs; the `defer_phase` public binding or its conformance arms (#5242); engine or host changes; new conformance cases not needed by these issues.

## Files

- `crates/cleat-sdk/src/host_calls.rs`, `crates/cleat-sdk/src/lib.rs`, `crates/cleat-sdk/src/test.rs`, `crates/cleat-sdk/src/defer.rs` only if the typed wrappers retry path needs it, other files under `crates/cleat-sdk/src/` that the issues name (state each in the PR);
- `crates/cleat-test/src/lib.rs` and its tests;
- Rust SDK tests and examples under `crates/cleat-sdk/` and `crates/cleat-test/` that use the changed signatures;
- `tests/hostcalls/testdata/guests/rust/src/lib.rs` and `tests/hostcalls/inventory.json` / `tests/hostcalls/known-failures.json` only if a Rust row changes (say why), `tests/hostcalls/` runner files only if the guard requires;
- `scripts/skip-ledger.d/` fragments only if a new skip is unavoidable, `scripts/skip-baseline.txt` only if the repo's rule requires it, `scripts/entity-contract.tsv` / `scripts/migration-citation-baseline.txt` / `cmd/cleatctl/coretables.go` only if a guard requires it;
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the Rust SDK and `cleat-test` tests as the repo runs them, the Rust hostcalls leg if any file under `tests/hostcalls/` changes, and the inventory / known-failure guard scripts if touched. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5270`, `Closes #5271`, `Closes #5272`, `Closes #5274` on their own lines, `Refs #5273` (or `Closes #5273` only if its test ran and passed), `Refs #5197`, `Refs #4193`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5270-rust-sdk-parity-followups`; merge by the agent; never merge on red.

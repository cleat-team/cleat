# Contract: cleat-5242-rust-java-csharp-sdk-parity

serial-after: cleat-5219-ts-sdk-parity

Real serial hold: both edit `tests/hostcalls/inventory.json` and `tests/hostcalls/known-failures.json`. cleat-5219-ts-sdk-parity is in flight and owns the TypeScript guest, TypeScript SDK files and TypeScript rows; this task does not touch them. This task is dispatched only after cleat-5219-ts-sdk-parity has merged; if it is still open at start, stop and say so.

## Scope

- #5242: a public binding that dispatches `core:cleat_defer_phase` alone in the Rust SDK and in the Java SDK, plus the `defer_phase` arm in each conformance guest; run the `durable-defer-phase` case on both legs; update `expected_unsupported` / the identity rows to what the run shows.
- #5243 (C#, Rust, Java parts): the `side_effect` arm in the C#, Rust and Java conformance guests calling each SDK's existing public direct write; run the `side-effect` case on those legs; update `expected_unsupported` / identity rows. The TypeScript part of #5243 is cleat-5219-ts-sdk-parity's.

**Not:** TypeScript SDK, guest or rows; C# `durable-defer-phase` (#5206); engine or host behaviour; rewrites of `docs/design/`.

## Files

- `crates/cleat-sdk/src/host_calls.rs`, `crates/cleat-sdk/src/defer.rs`, `crates/cleat-sdk/src/lib.rs` and Rust SDK tests beside them;
- `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `crates/cleat-java/src/main/java/cleat/Defer.java`, `crates/cleat-java/src/main/java/cleat/TestHostCalls.java` and Java tests under `crates/cleat-java/src/test/java/cleat/`;
- `tests/hostcalls/testdata/guests/rust/src/lib.rs`, `tests/hostcalls/testdata/guests/rust/Cargo.toml`, `tests/hostcalls/testdata/guests/rust/Cargo.lock` (only if the binding needs a re-export), `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`;
- `packages/cleat-csharp/conformance/ConformanceScript.cs`, `packages/cleat-csharp/conformance/ConformanceScript.Dispatch.cs` (and a group file under `packages/cleat-csharp/conformance/` only if the script dispatch needs it);
- `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/durable-defer-phase.json` only if a case file must change (say why in the PR), `tests/hostcalls/calls.json` only if an op-table entry must change, any hostcalls runner or guard file under `tests/hostcalls/` that the new arms need (name it in the PR);
- `scripts/skip-ledger.d/hostcalls-java.tsv` and other `scripts/skip-ledger.d/` fragments only if a new skip is unavoidable, `scripts/skip-baseline.txt` only if the repo's rule requires it, `scripts/entity-contract.tsv` / `scripts/migration-citation-baseline.txt` only if a guard requires it, `cmd/cleatctl/coretables.go` only if a guard requires it;
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the Rust SDK tests (`cargo test -p cleat-sdk` or as the repo runs them), the Java SDK tests as the repo runs them (gradle wrapper in `tests/hostcalls/testdata/guests/java/` for the guest build), the hostcalls suite legs for Rust, Java and C# as `docs/design/cross-sdk-conformance.md` describes, and the inventory / known-failure guard scripts. A known-failure or `expected_unsupported` row is removed only when its case is green at the head. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5242`, `Closes #5243` on their own lines, `Refs #4193`, `Refs #5169`, `Refs #5192`; body Summary, Verification (each command with its result line, and which legs ran), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5242-rust-java-csharp-sdk-parity`; merge by the agent; never merge on red.

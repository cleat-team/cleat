# Contract: cleat-5202-java-csharp-sdk-parity-followups-2

serial-after: cleat-5270-rust-sdk-parity-followups

Real serial hold: both may edit `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json` and the conformance scripts. cleat-5270-rust-sdk-parity-followups has merged (PR #5287, 2026-12-27T07:35:42Z, develop `9a2fd2e5`); this task runs now. It does not touch Rust SDK files or rows.

## Scope

- Java: #5232, #5210, #5209, #5208. C#: #5205, #5204, #5203, #5202, as the task text says.
- One PR. No migration.

**Not:** Rust SDK or its guest, TypeScript SDK or its guest, C# `durable-defer-phase` (#5206), engine or host changes.

## Files

- Java: `crates/cleat-java/src/main/java/cleat/HostCalls.java`, `CleatResult.java`, `Defer.java`, `RetryPolicy.java`, other files under `crates/cleat-java/src/main/java/cleat/` that the issues name (state each), `crates/cleat-java/src/test/java/cleat/` tests, `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`;
- C#: `packages/cleat-csharp/src/Bindings/HostCalls.cs` and the `HostCalls.*.cs` files the issues name, `packages/cleat-csharp/src/Runtime/DeferTable.cs`, other files under `packages/cleat-csharp/src/` that the issues name (state each), `packages/cleat-csharp/conformance/ConformanceScript.cs`, `ConformanceScript.Dispatch.cs`, the group files under `packages/cleat-csharp/conformance/` the arms touch, `packages/cleat-csharp/tests/` / `tests/csharp/` tests and `tests/csharp/unbound.d/wait.txt` only as #5202 requires;
- `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/` only if a case file must change (say why), `tests/hostcalls/calls.json` only if an op-table entry must change, `tests/hostcalls/` runner or guard files only if the new arms need it (name it);
- `scripts/skip-ledger.d/hostcalls-java.tsv` and other `scripts/skip-ledger.d/` fragments only if a new skip is unavoidable, `scripts/skip-baseline.txt` / `scripts/entity-contract.tsv` / `scripts/migration-citation-baseline.txt` / `cmd/cleatctl/coretables.go` only if a guard requires it;
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the Java SDK tests as the repo runs them, the C# suite (`dotnet test`) as the repo runs it, the hostcalls Java and C# legs per `docs/design/cross-sdk-conformance.md`, and the inventory / known-failure guard scripts. An `expected_unsupported` or known-failure row is removed only when its case is green at the head. State which legs ran and which did not. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5232`, `Closes #5210`, `Closes #5209`, `Closes #5208`, `Closes #5205`, `Closes #5204`, `Closes #5203`, `Closes #5202` on their own lines (drop one to `Refs` if its blocker is recorded instead of fixed), `Refs #4193`; body Summary, Verification (each command with its result line, and which legs ran), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5202-java-csharp-sdk-parity-followups-2`; merge by the agent; never merge on red.

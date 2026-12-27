# Contract: cleat-5227-conformance-followups

serial-after: cleat-5202-java-csharp-sdk-parity-followups-2

Real serial hold: edits `tests/hostcalls/inventory.json`, `known-failures.json`, the case files, the runner and the guests, which the three SDK parity tasks (cleat-5242, cleat-5270, cleat-5202) also touch. Dispatch only after cleat-5202-java-csharp-sdk-parity-followups-2 has merged. No migration, no engine behaviour change expected.

## Scope

- #5164, #5187, #5224, #5225, #5227 as the task text says. One PR.

**Not:** SDK public API changes for side-effect/defer_phase, the call-error follow-ups, engine behaviour changes beyond what a guest needs, unrelated cases.

## Files

- `tests/hostcalls/runner/` (the files the effect comparison and case decoding live in — name each in the PR), `tests/hostcalls/guard/schema.go` and the guard tests beside it, `tests/hostcalls/cases/durable-run-detached.json`, `tests/hostcalls/cases/durable-await-all-children.json`, the cases the new limit rows need (name them), `tests/hostcalls/calls.json` only if an op-table entry changes, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`;
- the guests: `tests/hostcalls/testdata/guests/go/workflow.go`, `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/testdata/guests/rust/src/lib.rs`, `tests/hostcalls/testdata/guests/typescript/workflow.ts`, `tests/hostcalls/testdata/guests/java/src/main/java/com/cleat/hostcalls/ScriptGuest.java`, `packages/cleat-csharp/conformance/ConformanceScript.cs`, `ConformanceScript.Dispatch.cs` and the group files under `packages/cleat-csharp/conformance/` the arms touch, and their SDK tests where the repo keeps them;
- `packages/cleat-csharp/src/Bindings/HostCalls.G.cs` (remarks comment only for #5225);
- a skip-ledger fragment or any guard baseline/allowlist file only if the repo's tree-scanning guards require one for this change (name it in the PR body);
- one `changelog.d/` fragment.

Anything else it needs, name it in the PR body.

## Tests and safety

Run the hostcalls suite legs for the SDKs whose guest or case changes (per `docs/design/cross-sdk-conformance.md`), the aggregate/inventory/known-failure guard scripts, and the targeted SDK tests. An `expected_unsupported` or known-failure row is removed only when its case is green at the head. The shared machine rules apply: no `go clean -cache`/`-modcache` or prune; kill only a PID you started; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work; never print or log a credential or secret; no containers unless a test needs one you created and removed.

## PR

READY; `Closes #5164`, `Closes #5187`, `Closes #5224`, `Closes #5225`, `Closes #5227` on their own lines (drop one to `Refs` with the reason in the body if a real blocker remains), `Refs #4193`; body Summary, Verification (each command with its result line, and which legs ran), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5227-conformance-followups`; merge by the agent; never merge on red.

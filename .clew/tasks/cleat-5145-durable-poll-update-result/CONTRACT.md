The WIT fix for cleat#5145 and the same-class `set-scope` defect (found by S4d's plan review; both calls return a bare string today), owner-decided 2026-12-21 for 0.8.0 (a breaking SDK change is acceptable in a minor: clew-dogfood is the only user). **Dispatched ahead of the post-S4 wave on 2026-12-22 so the S4d K4 `set-scope` case can be written against a fixed WIT** (S4d's plan review is held on this decision). S4d is not running while this task runs.

## Scope

`durable-poll-update` and `set-scope` return `result<string, call-failure>` on the component path: both WIT signatures, both engine dispatchers through `decodeCallOutcome`/`setResultCallOutcome`, regenerated Python bindings and the `poll_update`/`set_scope` wrappers, C# bindings and `Translate` try/catch as #5174 did for promises, stop-correspondence guard exemptions, stale pre-0.8.0 component refusal, ABI.md updates, real-component tests, and the conformance cleanup (delete the one #5145 known-failures entry, Python guest arms decode for poll_update and set_scope, durable-poll-update.json only if an assertion changed). Verify the other half of #5145 (status code on a successful string callback) is already recorded by `trace.recordWordCode` and do not regress it. Do not write the K4 `durable-set-scope.json` case or flip the set-scope row/inventory (S4d owns them).

## Files

`python-sdk/wit/cleat.wit`, `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_handlers.py`, `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_scope.py`, `python-sdk/cleat_sdk/host_calls.py`, `python-sdk/tests/` (signature snapshots only if one pins these imports), `packages/cleat-csharp/src/Bindings/HostCalls.F.cs`, `packages/cleat-csharp/src/Bindings/HostCalls.D.cs` (and `Runtime/UpdateDispatch.cs` / `tests/csharp/` or `conformance/` only if the plan proves a change is needed), `engine/component_callbacks.go`, `engine/component_cgo.go` only if needed, `engine/stop_correspondence_guard_test.go`, `contract/capabilities.yaml` only if it mirrors the signatures, `ABI.md`, `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/durable-poll-update.json` only if an assertion changed, `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `changelog.d/`, and new engine/python test files (name each in the PR body); any other file the plan proves is required (name it in the PR body).

## Tests and safety

Run the Go and Python hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Each new conditional skip needs its skip-ledger fragment and baseline line. No dialect-gated tests expected; if one is added, run per-dialect with only that DSN, read skips, add the ledger fragment. A pre-0.8.0-shaped component is a testdata fixture under tests; read the repo's testdata-fixture guard before adding it. If the merge phase reports a conflict with the base, leave it to the coordinator.

## PR

READY; `Closes #5145`; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.

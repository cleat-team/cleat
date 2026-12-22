The WIT fixes for cleat#5176 and cleat#5177, owner-decided 2026-12-21 for 0.8.0 (a breaking SDK change is acceptable in a minor: clew-dogfood is the only user). Base: current `develop`, which includes `cleat-5145-durable-poll-update-result` (PR #5189, same WIT/bindings/dispatcher files — read its diff and its `upgrade` changelog entry first).

## Scope

`durable-delete-cron` returns `result<_, call-failure>` and `durable-list-crons` returns `result<string, call-failure>` on the component path: the two WIT signatures, the two engine dispatchers through `decodeCallOutcome`/`setResultCallOutcome`, regenerated Python bindings and the `delete_cron`/`list_crons` wrappers, C# bindings with the `Translate` try/catch as #5174 did, stop-correspondence guard exemptions, stale pre-0.8.0 component refusal for the two calls, ABI.md updates, real-component tests, and the conformance flips (new `durable-delete-cron.json` case, the `durable-delete-cron` row to required, both delete-cron identities to covered, the `durable-list-crons` `N.no-store` na replaced by a real assertion, `TestGatedMilestoneRealTree`'s pending set updated).

## Files

`python-sdk/wit/cleat.wit`, `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_cron.py`, `python-sdk/cleat_sdk/host_calls.py`, `python-sdk/tests/`, `packages/cleat-csharp/src/Bindings/HostCalls.F.cs` (and the C# wrappers/tests only if the plan proves a change is needed), `engine/component_callbacks.go`, `engine/component_cgo.go` only if needed, `engine/schedules.go` only if needed, `engine/stop_correspondence_guard_test.go`, `contract/capabilities.yaml` only if it mirrors the signatures, `ABI.md`, `tests/hostcalls/cases/durable-delete-cron.json` (new), `tests/hostcalls/cases/durable-list-crons.json`, `tests/hostcalls/calls.json` (the `durable-delete-cron` row only), `tests/hostcalls/inventory.json` (the delete-cron identities in the go and python sections only — do not touch any S5/S6 SDK section), `tests/hostcalls/testdata/guests/python/workflow.py` (the cron_delete/cron_list arms only), `tests/hostcalls/guard/check_test.go` (`TestGatedMilestoneRealTree`'s pending set only), `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `changelog.d/`, and new engine/python test files (name each in the PR body); any other file the plan proves is required (name it in the PR body).

## Tests and safety

Run the Go and Python hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Each new conditional skip needs its skip-ledger fragment and baseline line. No dialect-gated tests expected; if one is added, run per-dialect with only that DSN, read skips, add the ledger fragment. A pre-0.8.0-shaped component is a testdata fixture under tests; read the repo's testdata-fixture guard before adding it.

## Parallel wave note (coordinator, 2026-12-21)

Dispatched when it becomes ready, possibly while S5/S6/expressibility tasks are still in flight. Shared hub files (`calls.json`, `inventory.json`, `known-failures.json`, `cases/`, `scripts/skip-baseline.txt`, `skip-ledger.d/`) are kept in this task's own section only, append-only; the coordinator resolves union merge conflicts at merge time. Read the tree as it is at your base, not any sibling task's assumptions.

## PR

READY; `Closes #5176` and `Closes #5177` on their own lines; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.

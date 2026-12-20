serial-after: cleat-4193-s3b-k1-cases-core-2

The WIT fix for cleat#5170, owned by the owner for 0.8.0 (2026-12-19). Dispatched after #5171 (S3b) merges and before S3c so the conformance tree settles on the fixed signature.

## Scope

`durable-create-promise` returns `result<string, call-failure>` on the component path: WIT signature, engine dispatcher, regenerated Python bindings and `create_promise` wrapper, stop-correspondence guard exemption, stale pre-0.8.0 component refusal, ABI.md 2.26d update, real-component tests, and the conformance flips (inventory to covered, Python guest arm, remove the two #5170 known-failures entries).

## Files

`python-sdk/wit/cleat.wit`, `python-sdk/cleat_sdk/_wit/wit_world/imports/durable_promises.py`, `python-sdk/cleat_sdk/host_calls.py`, `python-sdk/tests/` (signature snapshot only if one pins this import), `engine/component_callbacks.go`, `engine/component_cgo.go`, `engine/stop_correspondence_guard_test.go`, `engine/promises.go` only if needed, `ABI.md`, `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/inventory.json`, `tests/hostcalls/known-failures.json`, `tests/hostcalls/cases/durable-create-promise.json` (only if an assertion changed), `scripts/skip-ledger.d/`, `scripts/skip-baseline.txt`, `changelog.d/`, and new engine/python test and testdata files (name each in the PR body); any other file the plan proves is required (name it in the PR body).

## Tests and safety

Run the Go and Python hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Each new conditional skip needs its skip-ledger fragment and baseline line. No dialect-gated tests expected; if one is added, run per-dialect with only that DSN, read skips, add the ledger fragment. A pre-0.8.0-shaped component is a testdata fixture under tests; read the repo's testdata-fixture guard before adding it.

## PR

READY; `Closes #5170`; `Refs #4193`; body carries Summary, Verification, Deviations (or none), Not done; trailers contiguous and last. Merge by the agent; never merge on red.

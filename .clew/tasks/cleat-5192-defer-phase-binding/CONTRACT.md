serial-after: cleat-5164-5165-5166-expressibility

`durable-defer-phase` has no public binding a conformance arm can call (cleat#5192, filed by S4d 2026-12-22; owner decided 2026-12-22 to fix in 0.8.0 via a public binding + conformance case). Base: current `develop` (includes #5194 S4d, #5195 #5176/#5177, #5189 #5145).

## Scope

A public binding on Python's `HostCalls` and on the Go HostCalls surface (the generated/runtime method an arm can call — S4d's Go `continue-as-new-versioned` arm and `optable.go` show how the runner checks arms); the K4 case file `tests/hostcalls/cases/durable-defer-phase.json`, guest arms and op rows, the `calls.json` row to `required`, Go/Python inventory identities to `covered`, `TestGatedMilestoneRealTree`'s K4 pending set updated; unit/e2e tests; changelog. Done when: the case runs and passes on both legs and the aggregate, the row and both identities are flipped, and the PR is green.

**Not:** other host calls, C#/other SDKs' sections (C# is S6's), engine behaviour, WIT changes, the design document beyond a cite.

## Files

`python-sdk/cleat_sdk/host_calls.py`, `python-sdk/cleat_sdk/defer.py`, `python-sdk/tests/`, `wasm/generator.go` and `wasm/adapter_metadata.go` (only if the Go method is generated there), Go SDK files (`cleat/*.go`), `tests/hostcalls/cases/durable-defer-phase.json` (new), `tests/hostcalls/testdata/guests/go/workflow.go`, `tests/hostcalls/testdata/guests/python/workflow.py`, `tests/hostcalls/runner/optable.go` (Go and Python keys only), `tests/hostcalls/calls.json` (`durable-defer-phase` row only), `tests/hostcalls/inventory.json` (Go `core:cleat_defer_phase`, Python `wit:durable-defer-phase` only), `tests/hostcalls/guard/check_test.go` (`writtenK4`/`pendingK4`/`TestGatedMilestoneRealTree` only), `docs/design/cross-sdk-conformance.md` / `ABI.md` only if a rule or cite needs it, `changelog.d/`, new test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-22)

Dispatched alongside the S5/S6/expressibility wave. Shared hub files stay append-only in this task's own section; the coordinator resolves union merge conflicts at merge time: `tests/hostcalls/runner/optable.go` (Go and Python keys only), `tests/hostcalls/inventory.json` (Go/Python rows only — do not touch S5/S6 SDK sections), `tests/hostcalls/calls.json` (`durable-defer-phase` row only), `tests/hostcalls/cases/durable-defer-phase.json`, guest files (own arms only), `tests/hostcalls/guard/check_test.go` (K4 rows only). Do not edit another task's files or reformat shared files. Do not force-push or rebase over another PR's files.

## Tests and safety

Run both hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the Python and Go SDK test suites, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. No dialect-gated tests expected. Every new conditional skip needs its skip-ledger fragment and baseline line; a testdata fixture trips the repo's fixture guards — read them before adding one. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the public binding against the SDK's existing surface and off-WASM behaviour; the case against the measured traces; no other SDK's rows changed.

## PR

READY; `Closes #5192`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent.

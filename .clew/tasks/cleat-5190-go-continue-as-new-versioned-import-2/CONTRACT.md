serial-after: cleat-5164-5165-5166-expressibility

A Go workflow that calls `ContinueAsNewWithVersion` cannot be instantiated on the wasmtime backend: the generated Go guest import is `(i32 i32 i64)` while the host registers `(i32 i32 i32)` and ABI.md §2.18 says i32 (cleat#5190, filed by S4d 2026-12-22; owner decided 2026-12-22 to fix in 0.8.0). Base: current `develop` (includes #5194 S4d).

## Contract revision (coordinator, 2026-12-22)

The previous run (`cleat-5190-go-continue-as-new-versioned-import`) reached plan_review round 3 with both reviewers raising the same one BLOCKER: `## Files` omitted `wasm/adapter_component.go`, which the core fix needs (the import-argument loop at :455-469 has no `kindInt32` case, so flipping `generator.go:209` alone would emit a two-argument call against a three-parameter import). `wasm/adapter_component.go` (import-argument loop only) is listed above now; the `optable.go` clause also names the `NoArm` comment above the Go key at :199-202. Both round-3 reviewers wrote that the design and every anchor held. The previous run's artifacts (`exploration.md`, `plan.md`, `review-plan-round1..3-*.md`, `review-plan.md`) are at `task_state/cleat-5190-go-continue-as-new-versioned-import/artifacts/`.

## Scope

Align the Go guest's `cleat_continue_as_new_versioned` import with the ABI and the host (i32), keeping the public Go method source-compatible if the plan allows, with a range check or a stated public-surface break; add a test that instantiates a Go guest importing the call; add the Go conformance arm/op row and flip Go's `core:cleat_continue_as_new_versioned` to `covered` so `continue-as-new-versioned` runs on both legs; ABI/lines; changelog. Done when: a Go guest importing the call instantiates and runs, the conformance case passes on both legs and the aggregate, and the PR is green.

**Not:** other host calls, the engine host signature unless the plan proves the ABI wrong, the design document, S5/S6.

## Files

`wasm/generator.go`, `wasm/adapter_metadata.go`, `wasm/adapter_component.go` (the import-argument loop only), `wasm/hostfunctions_completeness_test.go`, `cleat/runtime.go`, `cleat/runtime_workflow.go`, `cleat/cleattest/cleattest.go` (only if needed), `engine/wasmtime_hostfuncs_workflow.go` and `engine/imports.go` (only if the plan moves the host instead), `ABI.md`, `tests/hostcalls/testdata/guests/go/workflow.go`, `tests/hostcalls/cases/continue-as-new-versioned.json`, `tests/hostcalls/runner/optable.go` (Go key, and the `NoArm` comment immediately above it at :199-202), `tests/hostcalls/inventory.json` (Go `continue-as-new-versioned` rows only), `tests/hostcalls/guard/check_test.go` (only if the pending/expected set needs it — S4d edited it last), `changelog.d/`, new test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-22)

Dispatched alongside the S5/S6/expressibility wave. Shared hub files stay append-only in this task's own section; the coordinator resolves union merge conflicts at merge time: `tests/hostcalls/runner/optable.go` (Go key and the `NoArm` comment above it), `tests/hostcalls/inventory.json` (Go rows only), `tests/hostcalls/cases/continue-as-new-versioned.json`, `tests/hostcalls/testdata/guests/go/workflow.go`, `ABI.md`/cites. Do not edit another task's files or reformat shared files. Do not force-push or rebase over another PR's files.

## Tests and safety

Run both hostcalls legs as the workflow does, the aggregate over both artifacts, `go vet ./...`, the wasm and Go SDK tests, the guard/runner tests and the repo's tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. No dialect-gated tests expected. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: the ABI §2.18 anchor against both sides; the instantiation test's old-import red; the conformance flip.

## PR

READY; `Closes #5190`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent.

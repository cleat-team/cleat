B2 of the 0.8.0 hostile review (cleat#5253): the durable-defer stop word is decoded as success by Rust and Java (and TypeScript through the Rust binding), so a defer registration the host refused after a suspension is registered and its body runs. Base: current `develop` (includes #5252). Owner disposition 2026-12-24: fix before RC1.

## Scope

Make `cleat_defer` decode the stop bit as the sibling host calls do (Rust `HostCalls::cleat_defer`, Java `HostCalls.cleatDefer`), make TypeScript's `ctx.defer` not register/return an id when the host refused (it calls the Rust binding), remove the stale `DurableDefer` exemptions and add the stop sites to the coverage test, regression tests for Rust/Java/TypeScript (refused post-suspension defer vs a defer registered before continue-as-new), changelog fragment. Done when a post-suspension `defer` is refused in all three SDKs, the coverage test lists `DurableDefer` for Rust and Java, tests pass, and the PR is green.

**Not:** other host calls, Go/Python/C#, O1/#5185 bookkeeping, other hostile-review findings.

## Files

`crates/cleat-sdk/src/host_calls.rs` and its tests, `crates/cleat-java/src/main/java/cleat/HostCalls.java` and `crates/cleat-java/src/test/java/cleat/` tests, `crates/cleat-js-plugin/src/lib.rs` only if the binding must surface the refusal, `packages/cleat-ts/index.ts` and `tests/typescript/` (test workflows and tests), `engine/sdk_stop_site_coverage_test.go`, `tests/hostcalls/testdata/guests/` and `tests/hostcalls/cases/durable-defer.json` / `tests/hostcalls/inventory.json` / `tests/hostcalls/known-failures.json` only if a conformance tuple is added (name each in the PR body), `changelog.d/`, new test files (name each in the PR body).

## Parallel wave (coordinator, 2026-12-24)

This runs with four sibling hostile-review fix tasks (cleat#5254 CI gates, #5255/#5256 conformance S1/S4, #5257 wasm parse, #5258/#5259 docs). Files are disjoint; shared hub files stay append-only in this task's own section; the coordinator resolves any union conflict. Do not edit another task's files or reformat shared files.

## Tests and safety

Run the crate tests/clippy/fmt the repo runs for cleat-sdk and cleat-java, `go test` on the engine coverage test and the packages the change touches, the TypeScript SDK tests and the hostcalls legs affected, `go vet ./...`, and the tree-scanning guards before the first push; report unrun checks UNMEASURED with reason. Mutations per changed rule, red for its own reason and restored by content. No dialect-gated test expected; if one is added, run per-dialect with only that DSN, read skips, add the skip-ledger fragment. Shared machine: never `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral containers removed on exit; never print/copy credentials; check the low-disk marker before heavy work. Reviewers read: each SDK's stop handling against its sibling methods; the TS path end to end; the coverage-test exemption removal; the tests.

## PR

READY; `Closes #5253`, `Refs #4193` on their own lines; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; merge by the agent; never merge on red.

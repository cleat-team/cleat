# Contract: cleat-4108-remove-register-query-handler (remove durable-register-query-handler from WIT, engine and SDKs; breaking change OK)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `python-sdk/wit/cleat.wit`
- `engine/component_callbacks.go`
- `engine/imports.go`
- `engine/component_cgo.go`
- `engine/backend_wasmtime.go`
- `engine/lifecycle.go`
- `wasm/component_rewrite.go`
- `engine/testdata/csharp_defer_order/wit/cleat.wit`
- `cleat/runtime.go`
- `crates/cleat-java/src/main/java/cleat/HostCalls.java`
- `crates/cleat-java/src/main/java/cleat/TestHostCalls.java`
- `crates/cleat-sdk/src/host_calls.rs`
- `packages/cleat-csharp/src/Bindings/HostCalls.Updates.cs`
- `tests/csharp/unbound.d/e.txt`
- `tests/hostcalls/calls.json`
- `tests/hostcalls/inventory.json`
- `tests/hostcalls/guard/check.go`
- `scripts/check-python-sdk-surface.py`
- `contract/capabilities.yaml`
- `tiers.yaml`
- `LANGUAGE_SUPPORT.md`
- `ABI.md`
- `docs/design/cross-sdk-conformance.md`
- `docs/determinism.md`
- `docs/reference/sdk-api.md`
- `docs/migration/from-temporal.md`
- **Not**: other unbound entries; a replacement query routing; a compatibility shim for old guests (owner decision 2026-12-31: breaking change OK). Anything else `git grep` finds, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every `register-query-handler` / `RegisterQueryHandler` site found by `git grep` at the pushed head is removed or updated; no stale reference, no dead binding, no skipped guard.
- The WIT interface no longer declares the function; the engine callback table and dispatcher no longer have it; each SDK binding (Go, Java, Rust, C#) is gone; the C# unbound list no longer names it; the inventory/guard/drift/tier/capability checks pass and would fail if a stale entry were left.
- The ABI/versioning decision is stated from `ABI.md` and the `wasm` version fields and followed; the changelog fragment names the breaking change.
- Toolchain runs are given with commands and result lines, or labelled UNMEASURED; guards; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4108` on its own line; body: every removed site, the versioning decision, the breaking-change note, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4108-remove-register-query-handler` and nothing else. Merge is by the agent; never merge on red.

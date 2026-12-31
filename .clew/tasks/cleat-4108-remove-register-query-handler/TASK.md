cleat#4108: remove durable-register-query-handler from the WIT, the engine and every SDK binding (owner: breaking change OK)

Read cleat#4108, `docs/determinism.md` ("Why there is no RegisterQueryHandler"), `docs/contributor/SDK_README_TEMPLATE.md`, `ABI.md`, `tiers.yaml`, `contract/capabilities.yaml`, and the code at your base.

**Owner decision (2026-12-31): a breaking change to the component interface is acceptable at this stage** — remove the function from the WIT and the engine; do not keep a compatibility shim for guests built against an older WIT. State the compatibility consequence plainly in the PR body and in the ABI/changelog entry.

**Today (READ the issue):** `python-sdk/wit/cleat.wit` still declares `durable-register-query-handler: func(name: string) -> u64;` in the `durable-handlers` interface, and the engine still implements it (`engine/component_callbacks.go`, `dispatchRegisterQueryHandler`, and the `durable-register-query-handler` entry in the callback table). Every SDK removed its `register_query_handler` on 2026-08-09; no worker code routes an external query back to it; the C# SDK lists it as a permanent unbound entry (`tests/csharp/unbound.d/e.txt`).

**For this task.** ONE PR to `develop`, READY, `Closes #4108`, branch `feature/cleat-4108-remove-register-query-handler`:

1. **Re-derive every site at your head:** `git grep -n 'register-query-handler'` and `git grep -n 'RegisterQueryHandler'` (the issue's list includes `python-sdk/wit/cleat.wit`, `engine/component_callbacks.go`, `engine/imports.go`, `engine/component_cgo.go`, `engine/backend_wasmtime.go`, `engine/lifecycle.go`, `wasm/component_rewrite.go`, `engine/testdata/csharp_defer_order/wit/cleat.wit`, the Go/Java/Rust/C# SDK bindings — `cleat/runtime.go`, `crates/cleat-java/src/main/java/cleat/HostCalls.java` and `TestHostCalls.java`, `crates/cleat-sdk/src/host_calls.rs`, `packages/cleat-csharp/src/Bindings/HostCalls.Updates.cs` — plus `tests/csharp/unbound.d/e.txt`, `tests/hostcalls/calls.json`, `inventory.json`, `guard/check.go`, `scripts/check-python-sdk-surface.py`, `contract/capabilities.yaml`, `tiers.yaml`, `LANGUAGE_SUPPORT.md`, `ABI.md`, `docs/design/cross-sdk-conformance.md`, `docs/determinism.md`, `docs/reference/sdk-api.md`, `docs/migration/from-temporal.md`, and the test/mock host handlers).
2. **Remove the function** from the WIT `durable-handlers` interface, the engine callback table and dispatcher, the host import lists and any rewrite rule; remove each SDK's binding (Go, Java, Rust, C#) and the C# unbound list entry; update the drift/guard/inventory/tier/capability checks so they still pass with the function gone (each must fail if a stale reference is left).
3. **Versioning per the repo's rules:** read `ABI.md` and `wasm`'s ABI version fields — say whether removing a WIT function bumps `CurrentABIVersion`/`MinCompatibleVersion` or only the changelog records it, and follow what the repo's own tests and docs require; add the changelog fragment naming the breaking change (rule 2).
4. **Tests:** every test that named the function is removed or updated; compile and run the engine, Go SDK, Rust SDK, Java, C# (C# toolchain under `CLEAT_REQUIRE_TOOLCHAINS=csharp`, tests under `tests/csharp/`) and the hostcalls inventory/guard/drift tests; state which toolchains could not run on this machine and label them UNMEASURED.
5. **Verify** (each command with its result line): `go build ./...`, `go vet ./...`, the targeted engine/SDK tests, the hostcalls checks, the C#/Java/Rust builds or tests where runnable, the repo's tree-scanning guards, `bash scripts/lint.sh`, `scripts/check-changelog.sh origin/develop HEAD`.
6. **Not in scope:** other unbound entries; adding any replacement query routing; compatibility shims for old guests (owner: not needed now).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4108` on its own line; body: every removed site, the versioning decision, the breaking-change note, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.

# Read the versioned memory request on each fresh execution and enforce it in the existing Wasmtime limiter.

**Parent:** cleat-4202-per-type-memory-limit

## Scope

Read via WorkflowMemoryLimitReader for the claimed tenant/name/version on the fresh worker dispatch path even with warm memory/disk byte caches. Do not store the value in those caches or lease metadata. If the store lacks WorkflowMemoryLimitReader, use the operator default. If an implemented reader returns any error, including sql.ErrNoRows for a missing definition, use existing retry/release handling before entering the guest. A successful zero read resolves to the operator default. Audit worker claim modes and keep held invocations on their original store and cap; a fresh replay resolves again. Route the ordinary and defer PerExecution calls through an optional PerExecutionWithMemoryLimit(timeout time.Duration, maxMemoryMB int) WasmBackend method. Preserve WasmBackend and its timeout-only fallback. Wasmtime copies the base limits and clamps the request against the backend's actual configured default before applying the existing configureStore limiter to both core and component stores. For nonpositive or above-default requests preserve the default; avoid integer overflow by comparing the request against the safe whole-MiB bound before multiplying. The supported persisted range is 0 through 2147483647. Preserve timeout and preflight behavior.

Test zero, equal, lower, negative and stale above-default requests under a custom default; prove a real guest can grow within the effective limit and is refused beyond it. Cover component limiter, timeout-only backend, defer execution, separate runs, absent reader, missing row, other metadata read failure and warm-cache same-byte redeploy. Bypass the clamp and show the above-default test red, then restore green.

## Files

- engine/run_limits.go
- engine/backend.go
- engine/backend_wasmtime.go
- engine/executor.go
- cmd/cleat-worker/setup.go
- Adjacent tests and narrowly scoped fixtures for the listed code
- changelog.d/4202-runtime.md
- scripts/skip-ledger.d/4202-runtime.tsv if required

## Coupling

- cleat-4202-per-type-memory-limit-core-metric TIGHT
- cleat-4202-per-type-memory-limit-native-metric LOOSE
- cleat-4202-per-type-memory-limit-storage TIGHT
- cleat-4202-per-type-memory-limit-deploy MEDIUM

## Verification and delivery

Target develop. Use Refs #4202 on its own line, a READY PR with Summary, Verification including the named red-before and restored green where applicable, Deviations (or none), and Not done. Keep commit trailers contiguous and last; merge is by the agent. Add an issue-specific changelog fragment for shipped changes and a skip-ledger fragment for any skips after inspecting per-dialect output. Before first push run current tree-scanning guards from .github/workflows/ci.yml, including skips, docs consistency, workflow and changelog guards. Test only in the private worktree, use ephemeral loopback ports and session-suffixed resources, remove only resources created by this session, and follow the parent's cache, network, and credential restrictions. Never close #4202 in a child PR.

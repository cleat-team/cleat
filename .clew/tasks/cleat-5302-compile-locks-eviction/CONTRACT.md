# Contract: cleat-5302-compile-locks-eviction (review E6: prune compileLocks on eviction)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`engine/backend_wasmtime.go`, `engine/component_cache_cgo.go`, `engine/module_cache.go`, the new and existing tests (name the new file in the PR), `changelog.d/5302-compile-locks-eviction.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Two goroutines can never compile the same key concurrently after the change — the PR explains the mechanism and the test proves it (run with `-race`).
- PerExecution copies share compileLocks; the deletion is safe against them.
- The eviction hook's existing ResidentSet behaviour is unchanged.
- Tests do not sleep to settle; mutants named, red before and restored.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5302` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5302-compile-locks-eviction`; merge is by the agent; never merge on red.
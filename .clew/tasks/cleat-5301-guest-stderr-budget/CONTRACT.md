# Contract: cleat-5301-guest-stderr-budget (review E5: cap guest stderr)

serial-after: cleat-5302-compile-locks-eviction

Real serial hold: cleat-5302-compile-locks-eviction also edits `engine/backend_wasmtime.go` (the InheritStderr call at :886). Dispatch after 5302 merges; re-run preflight.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`engine/backend_wasmtime.go`, `engine/component_cgo.go`, `engine/wasmtime_wasi.go`, `engine/wasi_policy.go`, the new and existing tests (name the new file in the PR), `changelog.d/5301-guest-stderr-budget.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Both paths are bounded: a probe or unit for the core module path AND the component path.
- The truncation marker is written once, by the host, and says how many bytes were kept.
- Output under the budget is byte-for-byte what it was.
- wasi_policy.go's table still matches its test and the code.
- A test that waits has a bounded timeout; never sleeps to settle; mutants red before and restored.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5301` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5301-guest-stderr-budget`; merge is by the agent; never merge on red.
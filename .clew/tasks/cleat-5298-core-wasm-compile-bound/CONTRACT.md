# Contract: cleat-5298-core-wasm-compile-bound (review E2: bound the core-module compile)

serial-after: cleat-3552-s5e-guarded-schedule-routes-header

Real serial hold: this task edits `engine/backend_wasmtime.go` and `engine/component_cgo.go`/`engine/component_precompile_cgo.go`, and 5301 merged 06:26Z (#5336). The S5e task (parent + its decomposed children) lists `cmd/cleat-worker/main.go`, which this task also edits, so dispatch only after the S5e task has completed, and re-run preflight.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`engine/backend_wasmtime.go`, `engine/component_cgo.go`, `engine/component_precompile_cgo.go` (and the stub if its signature changes), `cmd/cleat-worker/compile_headroom.go`, `cmd/cleat-worker/config.go`, `cmd/cleat-worker/main.go`, the new and existing tests (name them in the PR), the docs/flag help that describe compile behaviour (name them), `changelog.d/5298-core-wasm-compile-bound.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- A core module compile can no longer hang or OOM the worker unbounded: the bound is a real timeout and/or child process, tested.
- The component path's flags, refusal window and fallback behave exactly as before; --component-precompile=false stays coherent for core modules.
- The serialized module loads into the cache; a cached module does not compile at all; PerExecution copies share the cache.
- Tests do not sleep to settle; mutants red before and restored.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5298` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5298-core-wasm-compile-bound`; merge is by the agent; never merge on red.
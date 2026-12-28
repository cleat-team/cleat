# Contract: cleat-5320-ts-entry-point-schemas (TypeScript start-input schemas)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`cmd/cleat/build_ts.go`, `cmd/cleat/deploy_target_direct.go` (only if the sidecar wiring needs it), the new emitter file(s) under `cmd/cleat-ts-meta/` or `packages/cleat-ts/` (name them in the PR), `packages/cleat-ts/build.sh`, `packages/cleat-ts/bootstrap.sh`, `packages/cleat-ts/package.json`, `packages/cleat-ts/toolchain.lock`, the new and existing tests (name them), any doc page that describes start-input validation or the ts build (name each in the PR), `changelog.d/5320-ts-entry-point-schemas.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- An unsupported type emits NO schema (never a wrong one); the supported subset is listed and tested.
- The schema shape matches engine.EntryPointSchema and what the worker's validator reads; the worker is unchanged.
- A new toolchain dependency is pinned in toolchain.lock and installed by bootstrap.sh; the CI step that runs the ts build is named and still works.
- Tests go through the real validator/route path, not a hand-written check; mutants red before and restored.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes nothing.` on its own line; `Refs #5320`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5320-ts-entry-point-schemas`; merge is by the agent; never merge on red.
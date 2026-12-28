# Contract: cleat-5315-5317-deploy-entry-point-and-versioning-doc (deploy refusal + versioning doc)

serial-after: cleat-3552-s5e-guarded-schedule-routes-header

Real serial hold: this task edits `cmd/cleat-worker/server.go` (handleCreateDefinition), which the S5 chain (S5c-1, S5c-2b, S5e) edits. Dispatch after S5e has merged, and re-run preflight.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`cmd/cleat-worker/server.go`, the new test file in `cmd/cleat-worker/` (name it in the PR), `docs/explanation/workflow-versioning.md`, `ABI.md`, `changelog.d/5315-deploy-entry-point-refusal.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- A module whose metadata cannot be read at all is STILL accepted; only readable-metadata-and-unstartable is refused, and the legacy `__entry_point` case is handled explicitly and tested.
- The refusal is a 400 before any write; the message says what fixes it.
- versioning.md's claims match the code at the pushed head (upsert at store_deployment.go, refusal at workflow_def_replacement.go, --force in the how-to).
- Mutants red before and restored; no sleeps to settle.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5315`, `Closes #5317` on their own lines; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5315-5317-deploy-entry-point-and-versioning-doc`; merge is by the agent; never merge on red.
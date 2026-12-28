# Contract: cleat-5318-strict-deploy-body (strict decode of the deploy body)

serial-after: cleat-3552-s5e-guarded-schedule-routes-header

Real serial hold: this task edits `cmd/cleat-worker/server.go` (the deploy handler / decode helper), which the S5 chain edits. Dispatch after S5e has merged, and re-run preflight. (If cleat-5315-5317 is dispatched first, this becomes serial after it instead — the coordinator updates this line.)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`cmd/cleat-worker/server.go`, the new test file in `cmd/cleat-worker/` (name it in the PR), `cmd/cleat/` client files only if the audit finds one sending an undeclared field (name it), `changelog.d/5318-strict-deploy-body.md` only if the repo's changelog rules count it. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Only the deploy route changed; other decodeJSONBody callers behave as before.
- Declared-but-ignored fields (entry_points) are still accepted; older clients still deploy.
- The caller audit is real: each sender named and checked, not assumed.
- Mutants red before and restored; no sleeps to settle.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5318` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5318-strict-deploy-body`; merge is by the agent; never merge on red.
# Contract: cleat-5360-admin-api-doc-fixes (admin-api.md: MySQL drain bullet + operator-scope table rows)

No serial-after: docs-only, and only `docs/operations/admin-api.md` is edited. No open PR or in-flight task names it (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/operations/admin-api.md` only (the drain refusal list at :968-985, the operator-scope table at :60-72, the recovery-key refusal table near :491-500, and any other current-state sentence the `GateRefusals`/`LegacyPlans` grep finds). `changelog.d/` only if the repo's changelog-fragment guard counts a docs change (say what the guard printed). Anything else: none expected; name it in the PR body if needed. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- The MySQL bullet now says `LegacyPlans` (step −1 ends it) and the sharded bullet says `GateRefusals` (501 on drop-plan); the lost-key case is not mis-stated.
- The five new routes are rows in the operator-scope table with the right scope (drained suspend/drop/resume: operator credential; cancel-guarded and set-enabled-guarded: tenant key), pointing at their sections.
- The recovery-key table item is done or explained.
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5360` on its own line; `Closes #5362` on its own line; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5360-admin-api-docs`; merge is by the agent; never merge on red.

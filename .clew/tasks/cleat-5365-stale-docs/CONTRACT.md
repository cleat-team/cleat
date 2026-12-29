# Contract: cleat-5365-stale-docs (stale statements, the empty report file, dated lines)

No serial-after: docs-only; the files below belong to no other task in flight (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/audits/open-issue-audit-pass-1.md`, `docs/design/attested-actor.md`, `docs/subagent-implementation-report.md` (delete or fill), `docs/how-to/deploy-workflows.md`, `docs/operations/change-feed.md`, `docs/design/deploy-targets.md`, `docs/benchmarks/resident-latency-breakdown.md`, `docs/reference/multi-tenancy.md`, `./README.md`, `docs/design/stub-tier-findings.md`, `docs/design/schedule-coverage-guard.md`, plus any file that links to `docs/subagent-implementation-report.md` if it is deleted (name it). `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none expected. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Each closed-issue claim names the commit that fixed it and the code still shows it (quoted line).
- `docs/subagent-implementation-report.md` is deleted or filled and no link dangles.
- The capabilities sentences are either corrected with the code path cited or carry a dated SUPERSEDED note.
- No sentence that is still true at the head was "fixed".
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5365` on its own line; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5365-stale-docs`; merge is by the agent; never merge on red.

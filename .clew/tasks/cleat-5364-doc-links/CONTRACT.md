# Contract: cleat-5364-doc-links (broken relative links and dead anchors, verified list)

No serial-after: docs-only; the files below belong to no other task in flight (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/reference/error-codes.md`, `docs/troubleshooting.md`, `docs/contributor/plugins/plugin-migration-guide.md`, `docs/contributor/plugins/plugin-security.md`, `docs/operations/deploying-to-production.md`, `docs/operations/upgrading.md`, `./CHANGELOG.md` (line 696 or nearby only — never `[Unreleased]`). `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none expected. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Each corrected anchor matches a real heading id at the head (read the heading, slug it as GitHub does); each corrected path resolves to a file that exists.
- Only the listed files changed; `CHANGELOG.md` `[Unreleased]` untouched.
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5364` on its own line; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5364-doc-links`; merge is by the agent; never merge on red.

# Contract: cleat-5366-contributing-md-fixes (CONTRIBUTING.md, CLAUDE.md, ARCHITECTURE.md stale statements)

No serial-after: docs-only; the files below belong to no other task in flight (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`./CONTRIBUTING.md`, `./CLAUDE.md`, `./ARCHITECTURE.md`, `./IMPROVEMENT-PLAN.md` (line 890 or the single sentence only). `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none expected. **CONTRACT.md wins where this file and the task disagree.**

**Not** `NOTICE` (owner decision pending), any other doc, code.

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Every number in the changed lines matches a command's output quoted in the PR (the `ls`/`find`/`wc` and the manifest versions).
- The AI-disclosure link resolves to `.github/PULL_REQUEST_TEMPLATE.md#ai-disclosure`.
- The `docs/review-status.md` citations are past tense and accurate.
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5366` on its own line; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5366-contributing-md-fixes`; merge is by the agent; never merge on red.

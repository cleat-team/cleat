# Contract: cleat-5372-notice-url (NOTICE: repo URL to github.com/cleat-team/cleat)

No serial-after: docs-only; `./NOTICE` is named by no other task in flight or open PR. Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`./NOTICE` only (line 5's URL). `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none. **CONTRACT.md wins where this file and the task disagree.**

- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- `NOTICE` line 5 reads `https://github.com/cleat-team/cleat`; nothing else in the file changed.
- The sweep's other `rcownie/cleat` hits are dated history and untouched.
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5372` on its own line; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5372-notice-url`; merge is by the agent; never merge on red.

# Contract: cleat-5323-ts-bundle-scan-measurement (false-positive rate of a TS bundle scan)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/design/ts-bundle-scan-false-positives-measured.md` (new). No production or test code; no committed build output. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in the doc or the PR body.

## Reviewer hot spots

- Every `file:line` in the doc and PR body exists at the pushed head.
- The numbers come from a real esbuild bundle and a stated method, not a guess; the esbuild version and how the bundle was produced are named.
- Each count separates the workflow's own source from bundled runtime/dependency code.
- The verdict says which globals would falsely refuse a correct workflow today.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5323` on its own line; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5323-ts-bundle-scan-measurement`; merge is by the agent; never merge on red.
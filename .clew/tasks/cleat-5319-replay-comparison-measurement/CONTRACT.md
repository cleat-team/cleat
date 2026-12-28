# Contract: cleat-5319-replay-comparison-measurement (what replay compares, per call type)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/design/replay-request-comparison.md` (new). No production or test code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED; claims you cannot place stay out or are marked UNMEASURED with what to run.
- Data boundary (SECURITY.md): no credential, token, key or secret in the doc, a test, a log or the PR body.

## Reviewer hot spots

- Every `file:line` in the doc and the PR body exists at the pushed head — check with grep at the head.
- The table covers every call type the dispatcher handles; none silently omitted.
- "caught" vs "not compared" follows the code, not the docs or the intent.
- A test is named only if grep finds it; otherwise "none".
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5319` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5319-replay-comparison-measurement`; merge is by the agent; never merge on red.
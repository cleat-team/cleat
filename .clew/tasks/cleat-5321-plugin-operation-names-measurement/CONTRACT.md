# Contract: cleat-5321-plugin-operation-names-measurement (measure plugin operation-name checking)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`docs/design/plugin-operation-names-measured.md` (new). No production or test code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED; claims you cannot place stay out or are marked UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in the doc or the PR body.

## Reviewer hot spots

- Every `file:line` in the doc and PR body exists at the pushed head.
- The per-SDK table covers all six SDKs; "records names only" vs "records nothing" is read from the code, not assumed.
- Where a plugin's operation names live is named per plugin, not generalised from one.
- The candidate check says honestly whether it is build-time or deploy-time, which SDKs it covers, and its false-positive risk.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5321` on its own line; body Summary, Verification, Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5321-plugin-operation-names-measurement`; merge is by the agent; never merge on red.
# Contract: cleat-5322-replay-harness-python-ts (replay-regression harness for Python and TypeScript)

serial-after: cleat-5320-ts-entry-point-schemas

Real serial hold: cleat-5320-ts-entry-point-schemas is in flight and its Files name `packages/cleat-ts/` (the toolchain files); this task edits `packages/cleat-ts/testing.ts` and `testing.test.ts`. Dispatch after 5320 has merged (or the coordinator re-checks once 5320's files are settled), and re-run preflight.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`python-sdk/cleat_sdk/test_harness.py`, `packages/cleat-ts/testing.ts`, `packages/cleat-ts/testing.test.ts`, the new Python test file (name it in the PR), any SDK doc page that lists the test-harness API (name each in the PR), `changelog.d/5322-replay-harness-python-ts.md` only if the repo's changelog rules count it. No Go production code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret in a test, log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- The semantics (key, canonicalisation, divergence rule, reset) are stated and match Go's where claimed; differences are named and justified.
- Tests cover both SDKs and the changed-argument case the Go harness pins; mutants red before and restored.
- No real network or model calls in tests; bounded timeouts.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5322` on its own line; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5322-replay-harness-python-ts`; merge is by the agent; never merge on red.
# Contract: cleat-5367-sdk-readme-defer-phase (Rust and Java SDK READMEs: defer_phase row)

No serial-after: docs-only; the two READMEs belong to no other task in flight (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`crates/cleat-sdk/README.md`, `crates/cleat-java/README.md`. `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none expected. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Both rows state the real signature (`defer_phase(&self, on: bool)`; `deferPhase(boolean on)`), that it returns nothing, records nothing, and that the pair must bracket a drain with no suspension between; each summary matches the code's doc comment.
- Markdown tables still render; no other file changed.
- Docs only; no code change.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5367` on its own line; `Refs #5242`; `Refs #5243`; body Summary, Verification (each command with its result line), Deviations (or none); commits end with trailers contiguous and last; branch `feature/cleat-5367-sdk-readme-defer-phase`; merge is by the agent; never merge on red.

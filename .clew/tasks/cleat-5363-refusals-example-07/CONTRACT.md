# Contract: cleat-5363-refusals-example-07 (examples/refusals 07: TypeScript schema shipped in #5320)

No serial-after: docs/examples-only. No open PR or in-flight task names these files (cleat-5186 touches python-sdk only). Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`examples/refusals/README.md`, `examples/refusals/07-start-input/README.md`, `examples/refusals/07-start-input/run.sh` and `examples/refusals/07-start-input/testdata/` files only if the TypeScript row needs one (name each), `examples/refusals/run.sh` only if the pin or the row cannot be refreshed without it (name the change). `changelog.d/` only if the repo's changelog-fragment guard counts this change. Anything else: none expected. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED.
- Data boundary (SECURITY.md): no credential, token, key or secret value in the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- No file says cleat#5320 is open or that TypeScript builds no schema; the pin at `examples/refusals/README.md:4-5` is updated to the commit/date the quotes came from.
- If the re-run ran: its output is in the PR (MEASURED). If not: the READ cites exist and the PR says the re-run was not done and why.
- Other entries untouched, or (if `--all` was re-run) re-pinned consistently in the same commit.
- The static example test passes (name the command and its result line).
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5363` on its own line; `Refs #5320`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5363-refusals-example-07`; merge is by the agent; never merge on red.

# Contract: cleat-5316-refusal-examples (runnable examples for the ten early refusals)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`examples/refusals/` (new: one directory per entry with source + README.md, a top-level README.md, and the runner `examples/refusals/run.sh`), an existing examples test or CI step only if it must list the new directory (name it in the PR), `changelog.d/5316-refusal-examples.md` only if the repo's changelog rules count it. No product code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED; every quoted refusal message is MEASURED by the runner in this environment.
- Data boundary (SECURITY.md): no credential, token, key or secret in an example, a test, a log or the PR body.

## Reviewer hot spots

- Every `file:line` in the PR body exists at the pushed head.
- Each example is small and actually refuses for the reason its README says; the runner output in the PR body is real.
- Examples for Go, Python and TypeScript only; where a language's rule is missing, say so (UNMEASURED), do not fake it.
- The repo's package/test guards pass with the new directory (name which guard and how it was checked).
- The runner has bounded timeouts, uses no network or real model calls, and prints what it is waiting for.
- Shared machine: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## PR

READY; `Closes #5316` on its own line; `Refs #5319`; body Summary, Verification (the runner output), Deviations (or none), Not done; commits end with trailers contiguous and last; branch `feature/cleat-5316-refusal-examples`; merge is by the agent; never merge on red.
# Contract: cleat-3923-wasm-tools-single-version (one pinned wasm-tools version and digest across every workflow and the python-toolchain Dockerfile)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`.github/workflows/tier1-gate.yml`, `.github/workflows/e2e-cross-language.yml`, `.github/workflows/chaos.yml`, `.github/workflows/engine-stack-move.yml`, `.github/workflows/hostcalls.yml`, `scripts/docker/python-toolchain.Dockerfile`, `scripts/fetch-wasm-tools.sh` (only if a shared default or digest table is added there). No `changelog.d/` fragment unless a guard requires one (CI-only change; say so on its own line in the PR body).

**Not**: the engine, SDK or Python build scripts; caching or retry policy; any other toolchain pin; `release/*`. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every pin site on develop is listed (grep) and now carries ONE version string and ONE sha256; the digest is re-derived, not copied.
- The choice is backed by a measurement quoted in the PR body.
- `scripts/fetch-wasm-tools.sh --self-test`; `bash scripts/lint.sh`; the workflow guard; the grep proof; the Dockerfile digest check present or the reason stated.
- Only the listed files changed; the PR says what is UNMEASURED until CI runs.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the chosen version and measurement, each site with its digest, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3923-wasm-tools-single-version` and nothing else. Merge is by the agent; never merge on red.

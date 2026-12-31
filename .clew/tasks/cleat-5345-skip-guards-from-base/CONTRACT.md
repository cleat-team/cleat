# Contract: cleat-5345-skip-guards-from-base (check-skip-budget.sh and check-skips.sh judged from the base commit; ledger and baseline read from the PR tree)

serial-after: cleat-3923-wasm-tools-single-version

The base is current `develop` after #3923 merges (it edits `.github/workflows/tier1-gate.yml` and `e2e-cross-language.yml`). The PR targets `develop`. Nothing touches `release/*`.

## Files

`.github/workflows/tier1-gate.yml`, `.github/workflows/ci.yml`, `.github/workflows/csharp-tier2.yml`, `.github/workflows/e2e-cross-language.yml`, `.github/workflows/engine-race.yml`, `.github/workflows/full-matrix.yml`, `.github/workflows/hostcalls.yml`, `.github/workflows/multi-db-ci.yml`, `.github/workflows/plugin-harness-ci.yml`, `.github/workflows/soak.yml`, `.github/actions/` (only a new composite action, if you add one — name it), `scripts/check-skip-budget.sh`, `scripts/check-skips.sh`, and a test file for the new behaviour next to them if the repo keeps one (name it). No `changelog.d/` fragment unless a guard requires one (CI-only; say so on its own line in the PR body).

**Not**: `tier-gate.sh`, `tiers.yaml`, the hostcalls guard, any ledger/baseline RULE, the workflow steps that do not run a skip script. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every call site on develop is listed and converted; none still runs the PR-tree copy for the judging run; the PR's `--self-test` steps stay on the PR copy (stated).
- The design reads PR-tree DATA with base-commit CODE, and its transitional behaviour on this PR (base copy = old script) is stated and measured in the local simulation.
- Base checkout: same ref expression as the tier1 verdict step, `path: trusted`, sparse `scripts`, `persist-credentials: false`; a push event uses `github.sha`.
- The local simulation output is quoted; `bash -n`; both `--self-test`s; the workflow guard; `bash scripts/lint.sh`; only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: every call site, the design and its transitional behaviour, the simulation output, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5345-skip-guards-from-base` and nothing else. Merge is by the agent; never merge on red.

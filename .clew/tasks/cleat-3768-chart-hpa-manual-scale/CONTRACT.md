# Contract: cleat-3768-chart-hpa-manual-scale (chart: helm upgrade after a manual non-zero scale, Helm 4 SSA, HPA off)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `charts/cleat/templates/deployment.yaml`
- `charts/cleat/templates/hpa.yaml`
- `charts/cleat/values.yaml`
- `docs/operations/upgrading.md`
- **Not**: the default `replicaCount`; the HPA-on path beyond not breaking it; `charts/cleat/templates/` files other than those named unless the PR names the change and why; #3761/#3760 behaviour. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The choice — a chart change or a documented workaround — is stated with its reasoning and its measured evidence; any cluster-dependent number is MEASURED with the command and result line or labelled UNMEASURED.
- `helm template` renders correctly for `autoscaling.enabled` true and false (including `--dry-run`/`lookup` consequences if `lookup` is used); the chart tests pass.
- `docs/operations/upgrading.md` states the operator rule clearly; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD`.
- Only the listed files changed unless the PR names more.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3768` on its own line; body: what changed, the measurements, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3768-chart-hpa-manual-scale` and nothing else. Merge is by the agent; never merge on red.

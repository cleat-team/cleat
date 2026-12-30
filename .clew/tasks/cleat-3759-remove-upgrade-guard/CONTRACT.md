# Contract: cleat-3759-remove-upgrade-guard (Helm chart: delete the 0.5.x stop-first upgrade guard and its value, test and doc paragraph)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`charts/cleat/templates/upgrade-guard.yaml`, `charts/cleat/templates/_upgrade-guard.tpl`, `charts/cleat/values.yaml`, `charts/cleat/Chart.yaml` (only the version if the chart's own rules require a bump — say why), `tests/manifests/a_chart_refuses_a_live_050_upgrade_test.go`, `tests/manifests/a_chart_image_tag_defaults_to_the_chart_appversion_test.go`, `docs/operations/upgrading.md`, one new `changelog.d/` fragment.

**Not**: `--migrate-only` or any binary guard (#3760); any other chart template, value or doc; `CHANGELOG.md`; release tags. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Every `upgrade-guard` / `allowLiveWorkers` reference on develop is either deleted or explained (the PR lists the grep).
- Before/after `helm template` lines with a `0.5.x` tag: refused before, renders after; guard manifests gone; `helm lint` clean.
- `go test ./tests/manifests/...`; `bash scripts/lint.sh`; the tree-scanning guards that read `charts/` pass.
- The changelog fragment follows `changelog.d/README.md` (section `removed` or `upgrade`, with the reason); only the listed files changed; nothing else in the chart changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: what was removed and why, the before/after lines, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3759-remove-upgrade-guard` and nothing else. Merge is by the agent; never merge on red.

chart: remove the 0.5-to-0.6 stop-first upgrade guard (upgrade-guard.yaml, upgrade.allowLiveWorkers) now that 0.6.0 has shipped

Read cleat#3759 (follow-up to #3758). The guard exists only for the 0.5.0 to 0.6.0 release step: it matches a `0.5.x` live image tag, so it protects nothing for any later step, and 0.6.0 has long since shipped (the chart is at `appVersion: "0.8.1"`). Read `git grep -n 'upgrade-guard\|allowLiveWorkers\|allow_live_workers' origin/develop` for every site; at `96e96e04` they are:

- `charts/cleat/templates/upgrade-guard.yaml`, `charts/cleat/templates/_upgrade-guard.tpl` — delete both;
- `charts/cleat/values.yaml` — the `upgrade.allowLiveWorkers` value and its comment;
- `tests/manifests/a_chart_refuses_a_live_050_upgrade_test.go` — the Go test that pins the guard's decision logic (read it first: keep any assertion that is not about the guard; delete the file only if all of it is);
- `tests/manifests/a_chart_image_tag_defaults_to_the_chart_appversion_test.go` — only if it references the guard (check before touching);
- `docs/operations/upgrading.md` — the Helm paragraph the guard added ("Moving from 0.5.0 to 0.6.0") and its UPGRADE NOTES line, if they are no longer true of the supported path. Read the page: keep stop-first guidance only where a supported upgrade path still needs it, and say in the PR body which sentence you removed and why.
- `CHANGELOG.md` mentions the guard historically — do not edit it.

**For this task.** ONE PR to `develop`, READY, `Closes #3759`, `Refs #3758`, branch `feature/cleat-3759-remove-upgrade-guard`.

1. **Before/after proof**: run `helm template` with a `0.5.x` live image tag (read the guard's own matcher for the value it keys on) — the guard refuses before the change; after the change the chart renders and no guard manifest is emitted. Also `helm lint charts/cleat` and `helm template` with the default values.
2. **Changelog**: the change touches a shipped chart template; add one `changelog.d/3759-remove-upgrade-guard.md` (follow `changelog.d/README.md`: `section: removed` or `upgrade` — pick by its rule; say which and why). Run `python3 scripts/check-changelog-fragments.py` (or `scripts/lint.sh`).
3. **Verify** (each command with its result line): the helm commands above; `go test ./tests/manifests/... -count=1`; `bash scripts/lint.sh`; the repo's tree-scanning guards that scan `charts/` (find them with `git grep -n charts/ scripts/check-*.sh scripts/check-*.py`). If `helm` is not installed locally, say so and report which proof is UNMEASURED — do not leave the before/after as a claim.
4. **Not in scope:** the `--migrate-only` live-heartbeat guard (#3760 — a separate issue, do not build it here); any other chart template or value; editing `CHANGELOG.md`; releasing or bumping the chart version.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3759` and `Refs #3758` on their own lines; body: what was removed and why, the before/after helm output lines, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED; no credential value.

CONTRACT.md is binding and wins where this file and it disagree.

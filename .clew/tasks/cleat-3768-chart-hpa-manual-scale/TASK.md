cleat#3768: chart: helm upgrade after a manual non-zero kubectl scale conflicts on .spec.replicas under Helm 4 server-side apply (HPA off)

Read cleat#3768, #3761 and #3760, `charts/cleat/templates/deployment.yaml` and `charts/cleat/templates/hpa.yaml`, `charts/cleat/values.yaml` (`autoscaling.enabled`, `replicaCount`), `docs/operations/upgrading.md`, and the chart tests at your base.

**Measured in the issue (k3s v1.31.5, Helm 4.3.0, `autoscaling.enabled=false`, `replicaCount=3`):** `helm install` → replicas 3; `kubectl scale --replicas=5` → 5; `helm upgrade` fails with `conflict with "kubectl" with subresource "scale" using apps/v1: .spec.replicas`, replicas stay 5. A manual scale to 0 lets `helm upgrade` succeed (the old stop-first procedure). Not measured: Helm 3, `--force-conflicts`, a scale to 1 or 2.

**For this task.** ONE PR to `develop`, READY, `Closes #3768`, branch `feature/cleat-3768-chart-hpa-manual-scale`:

1. **Reproduce or settle by measurement where the environment allows** (a throwaway k3s/kind cluster or the chart test machinery; if no cluster can be started on this machine, say so and label it UNMEASURED, using the issue's table as READ evidence).
2. **Decide and do one of:** a chart change that keeps `helm upgrade` working after a manual non-zero scale with the HPA off (state whether the chart can avoid owning `.spec.replicas` in that mode — e.g. `lookup` of the live replica count or another measured option — and its render/test consequences, including what happens on install and with `--dry-run`), or document the workaround if no chart change is safe. Whatever the choice, measure `helm upgrade --force-conflicts` and a scale to 1, 2 and 5 on Helm 4 (and Helm 3 if available), and record the results.
3. **Update the docs** (`docs/operations/upgrading.md` and any chart README/values comment that describes scaling): state the rule for operators — with the HPA off, scale via Helm values or use the measured workaround; say why a scale to 0 behaved differently if you can explain it, or leave it unexplained as the issue does.
4. **Verify** (each command with its result line): `helm template` (and `helm lint` if the repo uses it) render before/after for `autoscaling.enabled` true and false and for the changed path; the chart test script the repo runs; each measurement above with its result line; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD` (fragment if user-visible).
5. **Not in scope:** #3761/#3760 (already fixed); changing the default `replicaCount`; the HPA-on path beyond not breaking it; the 0.5→0.6 stop-first guard (removed in #3759).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3768` on its own line; body: the choice (chart change or document), the measurements, each command with its result line, Deviations (or none), Not done, containers created (or none); every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.

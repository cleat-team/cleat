# Contract: cleat-5369-metrics-monitoring (Grafana panels / alert rules / metrics reference for the four new residency and plugin metrics)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`monitoring/grafana-dashboard.json`, `monitoring/grafana/dashboard.json`, `monitoring/prometheus/alerts.yml`, `monitoring/prometheus/alerts_test.yml`, `monitoring/prometheus/dashboard_metrics_test.go`, `monitoring/prometheus/dashboard_queries_match_metric_labels_test.go`, `docs/reference/worker-config.md` (the metrics description, only if documenting a series), one `changelog.d/` fragment only if a guard requires one.

**Not**: `monitoring/prometheus/metrics.go` (definitions, names, labels, buckets), any Go code under `engine/` or `cmd/`, alerts for other series, `monitoring/docker-compose.yml`, datasources or provisioning. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- Each of the four metrics is either in a dashboard panel or alert rule, or named in the PR body with the reason it is not; queries use only labels that exist on the metric.
- `go test ./monitoring/... -count=1` (incl. `TestDashboardMetricsExist`, `TestDashboardGroupingLabelsExistOnTheMetric`), JSON valid, `promtool check rules`, `bash scripts/lint.sh`; each with its result line.
- Only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: what was added and why, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5369-metrics-monitoring` and nothing else. Merge is by the agent; never merge on red.

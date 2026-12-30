monitoring: the four new residency and plugin metrics are in no alert rule or Grafana dashboard — add panels/alerts or say in the metrics reference why not

Read cleat#5369 and `docs/design/residency-eviction-decision.md` / `docs/reference/worker-config.md` where the series are described. The four metrics (defined in `monitoring/prometheus/metrics.go` at `96e96e04`: `cleat_resident_hold_duration_seconds` ~:361, `cleat_resident_refused_history_events_total` ~:375, `cleat_resident_evicted_history_events_total` ~:379, `cleat_plugin_operations_total` ~:580) appear in no alert rule (`monitoring/prometheus/alerts.yml`) and no dashboard (`monitoring/grafana-dashboard.json`, `monitoring/grafana/dashboard.json`). Their stated purpose is to collect the cleat#5049 residency window "from a real worker".

**For this task.** ONE PR to `develop`, READY, `Closes #5369`, branch `feature/cleat-5369-metrics-monitoring`.

1. **Read the metric definitions and their labels first** (histogram labels `kind`/`outcome` for hold duration; the refusal/eviction series' labels; `plugin`/`tenant`/`operation` for plugin operations), then add:
   - Grafana panels for the residency window the issue names: hold duration by kind and outcome (a histogram heatmap or percentiles), the refused and evicted history-event counters, and plugin operations by plugin/operation. Queries must use only labels that exist on the metric — `TestDashboardMetricsExist` and `TestDashboardGroupingLabelsExistOnTheMetric` (monitoring/prometheus/dashboard_metrics_test.go, dashboard_queries_match_metric_labels_test.go) read the dashboard JSON against `metrics.go` and will catch a wrong name or `by (...)` label.
   - Alert rules only where an alert is genuinely wanted; say in the PR body which of the four has one and why the others do not (a hold-duration histogram and a per-tenant operation counter may not need a paging alert). Rules must pass `promtool check rules` via the existing alerts test (`monitoring/prometheus/alerts_test.yml`, alerts.yml header).
   - If you instead document in the metrics reference that a series is not dashboarded yet, say why — the issue allows that for any series where a panel would not help; the default is to add the panel.
2. **Verify** (each command with its result line): `go test ./monitoring/... -count=1`; the JSON validity of any dashboard you edited (`python3 -m json.tool <file> > /dev/null`); `promtool check rules monitoring/prometheus/alerts.yml` (or whatever CI runs — find it); `bash scripts/lint.sh`. One `changelog.d/` fragment only if `scripts/check-changelog-fragments.py` requires one for `monitoring/` paths (follow `changelog.d/README.md`; if it does not count, say so on its own line in the PR body).
3. **Not in scope:** changing the metric definitions, names, labels or buckets (only the dashboard/alerts/docs side); adding alerts for other metrics; the worker code; `monitoring/docker-compose.yml` or provisioning files unless a new datasource is needed (it is not).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5369` on its own line; body: the panels and rules added (and any series deliberately left undocumented/dashboardless, with the reason), each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.

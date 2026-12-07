cleat#4515 S5: per-service call and outcome counters and a duration histogram, the guest-chosen `operation` label removed from `cleat_call_retries_total`, and its panel grouped `by (service)`

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `cmd/cleat-worker/setup.go` (the declared-call path and its settlement points), `engine/durablecalls.go` (the retry counter's attributes), `monitoring/prometheus/metrics.go`, `monitoring/grafana/dashboard.json` (the one panel at line ~1772), the three monitoring guard tests named below, `docs/` only where a page states the removed label, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result. It adds no migration and no flag.**

## Why this task exists

`docs/design/declared-services.md` §7 (decision 5, READ at `origin/develop` `9f2e37af`) settles the metrics: two new series carrying `service` and a fixed outcome set and **no operation label**, because the guest chooses the operation and an unbounded published label is the worse cost; and the existing `operation` label on `cleat_call_retries_total` is removed in S5, with the Grafana panel that groups by it changed to `by (service)` in the same PR and both announced in the changelog fragment. S1 to S4 are merged (the call hardening, the services file, the credential and headers, the grants); S5 is the observability the operator needs to run them.

**Read at your head, and say in the PR what differs:** `monitoring/prometheus/metrics.go` (`cleat_call_retries_total` at about line 273; `RecordCallRetry` and `RecordCall`); `engine/durablecalls.go`'s call sites of `RecordCallRetry` (design fact 27: it passes `service` AND `operation` today); `cmd/cleat-worker/setup.go`'s `forwardToService` and the S1–S4 settlement points (success set, permanent status, transient status, redirect refusal, oversize, per-service timeout, grant refusal); `monitoring/prometheus/counter_help_matches_total_sample_test.go`, `dashboard_metrics_test.go` and `dashboard_queries_match_metric_labels_test.go` (READ: the last reads caller-supplied labels with the AST and its `knownGroupingMismatches` is empty and may only shrink, so a panel grouping by a label the metric no longer carries turns it red — the panel change lands in the same PR); `monitoring/grafana/dashboard.json` line ~1772.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4515` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **`monitoring/prometheus/metrics.go`:** an `Int64Counter` `cleat_service_calls_total` and a `Float64Histogram` `cleat_service_call_duration_seconds`, each carrying exactly `service` and `outcome`; the outcome values are the fixed eight of design §7: `ok`, `client_error`, `server_error`, `timeout`, `refused`, `not_granted`, `redirect`, `oversize`. **No `operation` label anywhere on the new series.**
2. **Record them where a declared-service call settles**, not where a call starts: in `forwardToService`'s path (and say what the replay caller does and why). Each HTTP attempt increments the counter exactly once and observes the histogram once, with the one outcome that attempt ended in; a call that retried twice is two increments and the PR says so with the test that counts them. **Every settlement point maps to exactly one outcome** — `refused` covers a refused name, path escape or operation outside the allowlist (counted even though nothing was dialled); `redirect` the S1 3xx refusal; `oversize` the body cap; `not_granted` S4's grant refusal; `timeout` the per-service timeout; `client_error`/`server_error` the permanent/transient status classes; `ok` the S1 success set. Name each settlement point in the plan, and if two of them can fire for one attempt, say which wins and test it.
3. **Remove the `operation` attribute** from the `RecordCallRetry` call site(s) in `engine/durablecalls.go` (keep `service`), and update the metric's help text only if it names labels. `cleat_calls_total` is **unchanged** (label `workflow_name` only).
4. **`monitoring/grafana/dashboard.json`:** the panel whose expr groups `cleat_call_retries_total` `by (service, operation)` at ~line 1772 becomes `by (service)`. Change that panel only; add no new panel.
5. **One Info log line per call** (service, outcome, duration, status), without body, headers or any secret. Today there is only a Debug line (design fact 27).
6. **Tests:**
   - A **cardinality test** (design §7): 1,000 distinct operation names on one service produce at most one series per (service, outcome). Mutant: add an `operation` label to the recording — red.
   - An **outcome test per class**: each of the eight outcomes is recorded for its cause, with a mutant that drops that class (the counter never reads it) or double counts one attempt — red.
   - A **retry-count test**: a call retried once records two attempts and the outcome of each.
   - The three named guards stay green: `counter_help_matches_total_sample_test.go`, `dashboard_metrics_test.go`, `dashboard_queries_match_metric_labels_test.go` (the last must still pass with `knownGroupingMismatches` empty; do not add an exemption).
7. **One `changelog.d/` fragment** (`changed:`) that announces both published-label changes: the `operation` label removed from `cleat_call_retries_total`, and the panel now grouping by `service`.

**Not for this task:** S6 (database declarations, the worker-row hash), S7 (SDK documentation), any flag, any migration, the per-tenant retention setting, `tiers.yaml`, and no change to the success set, the size cap, the timeout, the grant check or the classification (S1–S4 built those; this slice only records them).

## Acceptance

- The two new series exist with exactly `service` and `outcome`; `grep` shows no `operation` on `cleat_service_calls*` and none on the retry recording.
- Each of the eight outcomes is provably recorded (test + mutant, red names shown in the PR), and the cardinality test passes.
- The dashboard panel is `by (service)` and all three monitoring guards pass.
- No behaviour change beyond the removed label, the new series and the Info line; stated in the PR.

CONTRACT.md is binding and wins where this file and it disagree.

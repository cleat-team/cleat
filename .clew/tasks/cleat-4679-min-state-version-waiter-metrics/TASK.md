cleat#4679 min_state_version waiters: expose in-flight gauge and 429 refusal counter in worker metrics

## Why this task exists

Follow-up to cleat#4552: a worker caps `min_state_version` waits at 256 (`maxStateVersionWaiters` in `cmd/cleat-worker/state_version_wait.go`) and answers `429` with `detail: state_version_waiters_exceeded` past that, but nothing records how many waits a worker holds or how many refusals it has returned. An operator cannot see the cap being hit.

## For this task (issue cleat#4679, item 1 only)

Implement item 1 of cleat#4679: add a gauge for `min_state_version` waits currently in flight and a counter for `429 state_version_waiters_exceeded` refusals to the worker's existing metrics (`monitoring/prometheus` `Metrics`, served on `/metrics` via `cmd/cleat-worker/metrics.go`). Wire them where the wait slot is taken/released and the refusal is returned (`cmd/cleat-worker/state_version_wait.go:106-123`; `server.go:142-145` holds `stateVersionWaiters`/`stateVersionWaiterCap`). Follow the existing metric naming/label conventions in `monitoring/prometheus/metrics.go` and the repo's metrics guard tests (e.g. `duration_buckets_and_labels_test.go`, `dashboard_metrics_test.go`). Keep the gauge accurate through the normal path, client cancellation and the refusal path (never negative).

**Item 2 of #4679 is NOT built unless a measurement demands it.** The issue says the concurrent-poll limit below the pool size must only be built against a measurement of a loaded worker showing heartbeat or claim delay with many waiters. Do not build it on a guess; record it under Not done as UNMEASURED, with the issue's stated condition.

## Acceptance

- Gauge value reflects waits in flight (incremented when a wait takes a slot, decremented when it ends — answered, timed out, or client cancelled) and the counter increments once per `429 state_version_waiters_exceeded` refusal, with unit tests (including a refusal test using `stateVersionWaiterCap = 1`/`2` as the existing waiter-cap test does, and a test that the gauge returns to zero). Record each new assertion's red-before (metric absent or refusal uncounted on the base). No `$RANDOM`, no sleep-based timing assumptions; deterministic fixtures only. No DB dialect tests are expected; if a test skips, add its `scripts/skip-ledger.d/` fragment and run per-dialect with only that DSN.
- PR: `Refs #4679` on its own line; READY PR; summary, verification with red-before, Deviations (or none), Not done (item 2 UNMEASURED), changelog fragment `changelog.d/4679-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.

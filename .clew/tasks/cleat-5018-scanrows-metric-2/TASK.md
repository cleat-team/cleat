cleat#5018 (re-dispatch): the scan-cost harness counts index-recheck rejects, and a run prices every bar it crosses

**Scope, first line: the measurement harness's own honesty — no engine behaviour changes.**

## Why this task exists

Filed from PR #5015's review (accepted with the gap named). Two defects in `engine/the_change_feed_sweeps_scan_cost_measure_test.go`:
1. `scan_rows` is documented as "rows the scan read" and the harness accepts bitmap heap scans, but a **lossy** bitmap heap scan reads rows and then rejects some by an index recheck; those rows are excluded from the count. The plans recorded in #4863 had no bitmap, so their numbers stand — but the metric over-claims for a shape it accepts.
2. A run that crosses more than one bar priced only the furthest (`first_5m` at 554 ms is past bar (a)'s 250 ms; the body priced only bar (c)).

## For this task

1. Make `scan_rows` mean "rows the executor actually read": parse the plan for index-recheck rejects (`Rows Removed by Index Recheck`, and the bitmap lossy note) and add them, or narrow the metric's documented definition to what it counts and refuse a lossy-bitmap plan shape at measurement time. Say which and why.
2. Add a fixture that forces a lossy bitmap heap scan (a small `work_mem` and a table large enough to spill) and a test that pins the number it produces. If no fixture produces a lossy scan on a small table, say so and take the narrowing route.
3. In the harness doc (`docs/benchmarks/change-feed-sweeper-scan.md`), add the rule: a run prices **every** bar it crosses, not only the furthest, with #4863's `first_5m` as the worked example.

## Not for this task

- #4863's decision (measured-and-fine at 1M rows) — this does not reopen it.
- Adding an index.

## Acceptance

- `Refs #5018` (it fixes the issue: `Closes #5018`). `no-changelog: test harness and benchmark doc`.
- The body carries: which shape the metric now means, the fixture and its red-before, the doc rule, Deviations (or "none"), Not done.
- The self-test path (`CLEAT_FEED_MEASURE_SELFTEST_ONLY=1`) still passes with no database.

CONTRACT.md is binding and wins where this file and it disagree.

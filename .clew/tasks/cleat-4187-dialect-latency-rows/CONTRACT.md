**Parent:** cleat-4187-latency-benchmark

## Scope
The latency campaign for Go and Python on all three dialects: add tests/chaos/residency_bench_dialects_test.go using the swDialect precedent (tests/chaos/signal_wake_dialects_bench_test.go:69-130) - per-dialect env var (CLEAT_TEST_MYSQL / CLEAT_TEST_MSSQL; PostgreSQL keeps its existing invocation), sql driver name, worker --driver, placeholder, nowExpr/nowPlus2s, and the instances table name (no workflow_leases on these dialects). Deliver rows start, signal (held + suspended), timer, history (K = 0, 10, 100, 500) and queries, in the on/off/on2 arms, for BOTH guests, with raw JSONL committed under docs/benchmarks/resident-latency/raw/ - including fresh PostgreSQL rows for Go and Python (none are committed today; the results exist only as issue comments), which double as the anchor check: a re-run far off the published numbers (start 76.6 ms, signal 8 s held on 40 ms vs off 95 ms, separated) means the parameterisation changed something it must not. Keep tests/chaos/residency_bench_test.go's PostgreSQL SQL byte-identical (existing rows must stay comparable); reuse its arms, separation test, path checks and UNMEASURED handling rather than reinventing them. The Python build needs the Linux cleat-py-toolchain container (componentize-py cannot run on macOS; WORKSTREAM.md:472-481, testdata/idle-scale/build.sh:5,25,28-33).

## Harness and measurement protocol (rules 1-4 of the measurement contract)
- Reuse the merged harness (tests/chaos/residency_bench_test.go, documented at tests/chaos/README.md:220-236); plan only its delta. No new container, ledger or settlement design.
- Estimate with derivation: the merged run measured ~2042 s per language on PostgreSQL (issue comment on cleat#4187, 2026-11-26, quoted in the exploration). Six dialect x language cells ~= 3.4 h of pure cell time; ASSUMPTION (no prior MySQL/MSSQL timing exists): per-cell time similar to PostgreSQL. Plus container setup (5-15 min each, arm64 emulation for MSSQL) and retry/debug overhead: plan 6-10 h wall for the campaign. Say in the PR which parts were measured vs assumed.
- Pre-registered sacrifice order at fixed checkpoints (never cut a row to keep schedule for one cell; a late overrun cuts coverage, not rows):
  - Checkpoint T+3h: if the PostgreSQL anchor cells are not green, fix the parameterisation before any dialect cell - the anchors are the known-positive for the whole campaign.
  - Checkpoint T+5h: behind -> drop MySQL to last (its per-tenant database topology is the riskier path) and run SQL Server cells first.
  - Checkpoint T+7h: behind -> drop the on2 confirmation arm first (keep on/off).
  - Checkpoint T+9h: behind -> drop the Python dialect cells to UNMEASURED with the reason (PostgreSQL Python rows are committed; the matrix then states the split), then the queries row (publish UNMEASURED, stating the quantity question). Never drop the history K-spread below K = 0 and 100: the slope across K is the input --resident-replay-per-event needs.
  - A row measured on one dialect is never presented as the full matrix; the raw rows and PR body state the split.
- Gate: the results PR merges only with at least one real measurement cell (both arms on/off end to end, a usable row per the harness's own acceptance criteria). Smoke and dry runs do not count.

## Gates and tests
- A DSN set but unreachable FAILS, it does not skip (swDialects pattern: Fatalf with UNMEASURED: prefix). Per-dialect readiness is checked through the dialect's own driver, not pg_isready.
- Quiet-host gate: read load before and after each cell; cells taken under load are marked NOISY and excluded from any published claim, reported in the PR.
- Known-positive for each new queries source before any row is published: a run with a known number of statements must be counted as that number. State per dialect which quantity is counted.
- Unit self-tests for the dialect SQL selection (the residency_bench_units_test.go pattern); go vet -tags 'chaos bench' green; update tests/chaos/README.md to describe the new file.
- Mutate every new guard: break it, see the right test go red FOR THE STATED REASON (not a compile error), restore, verify the restore by content (git diff against the commit, not the index) and show the unmutated run green after the mutant run. Record mutants/red-before in the PR body per guard.
- Any genuine t.Skip needs a scripts/skip-baseline.txt entry and a scripts/skip-ledger.d/ fragment in the same commit. Prefer Fatal over Skip for missing preconditions, as swDialects does.
- CGO on for any engine result. DSN runs: one dialect's DSN at a time; read skip NAMES, not counts.

## Host hygiene
Shared machine: containers named with your $CLEW_SESSION suffix on ephemeral ports (:0, read the port back); docker rm -f -v on every exit path including failures; check the low-disk marker before heavy work; never run go clean -cache/-modcache or prune; never delete files this task did not create; never print or copy credentials.

## Files
tests/chaos/ (new dialects file, units, README; residency_bench_test.go only to keep its SQL byte-identical), docs/benchmarks/resident-latency/raw/ (raw JSONL).

## PR
Refs #4187 on its own line; Closes nothing.; READY PR; body with summary, measured rows + provenance, verification, Deviations (declare that this child works in tests/chaos/, which the parent contract's Files list omits), Not done; no-changelog: measurement (benchmarks and tests are not shipped per scripts/check-changelog-fragments.py:38-42); trailers contiguous and last; merge by the agent.

## Not done
C# guest and rows, the per-wait breakdown, the note and tuning recommendation, worker default changes, the MySQL/SQL Server wake-path implementation, other issues.
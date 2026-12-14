# Contract: cleat#5018 — scan_rows counts what the executor read; every crossed bar is priced

The base is current `develop`. The PR targets `develop`.

## Files

- `engine/the_change_feed_sweeps_scan_cost_measure_test.go` (build tag `pgfeedmeasure`), its doc/self-test paths, and `docs/benchmarks/change-feed-sweeper-scan.md`.
- **Authorized beyond the first draft of this contract (coordinator, 2026-12-14, after plan review round 3):** a conditional skip in the fixture measured under the `pgfeedmeasure` tag when no DSN is set, and the matching line in `scripts/skip-baseline.txt` with its skip-ledger fragment. The skip must fire before any database connection is opened. This is an explicit authorization, not a Deviation.
- **Not**: `engine/store_change_feed_sweep.go`, any migration, the sweep's semantics, the #4863 decision text.

## Measurement rules

- `scan_rows` must mean rows the executor read, or the doc must say exactly what it counts and the harness must refuse a plan shape whose count it cannot state honestly.
- The fixture forcing a lossy bitmap heap scan runs under the `pgfeedmeasure` tag and skips without a DSN, through the harness's existing skip path only.
- **A per-run scratch database name** for the fixture's real run (the process id or a random suffix), never a fixed fixture name: a helper that drops "the" database by name can delete a database someone else owns on an explicitly configured server.
- **No live-probe mutation.** Do not disable the no-DSN guard after probing whether localhost happens to be free: on this shared host a server can become reachable between the probe and the connection, and the bootstrap path issues `DROP DATABASE IF EXISTS` and creates a database at the configured name. If the guard needs a mutation, use a test double that cannot open a connection at all.
- The self-test (`CLEAT_FEED_MEASURE_SELFTEST_ONLY=1`) stays database-free and green.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- A Postgres container for the real run is created and removed by the harness's own script; leave none behind.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the recheck count against the plan text it claims to parse, and the doc rule against the worked example.

## Other

- **`Closes #5018`** on its own line. READY, not a draft.
- The body carries: the definition chosen and why, the fixture, red-before, the doc rule, Deviations (or "none"), Not done.
- **Time:** 90-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**

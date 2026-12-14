# The no-sleep burst and the by-pass idle cost, measured (cleat#4712)

Refs #4712, #3552 (item 6, PR 1). Measured 2026-12-14. Nothing in the worker changed.

## What was run

- **Harness:** `cmd/cleat-worker/tenant_scale_burst_test.go` (build tag `tenantscale`, same rig and
  `TENANTSCALE|` row format as `tenant_scale_measure_test.go`). It drives `Worker.claimGeneral` the way
  `dispatchLoop` does while `tenantRotation.passIncomplete()` is true: back to back, no sleep, until the
  pass completes. Every tenant is empty, so every tick is empty and every pass completes. This is the idle
  burst and the idle cost, not the cost of a pass that finds work.
- **Databases:** PostgreSQL 17 and SQL Server 2022 (`mcr.microsoft.com/mssql/server:2022-latest`), each one
  fresh Docker container on a Mac laptop (arm64 host, the SQL Server image under amd64 emulation, 10 CPUs and
  11.7 GiB visible to Docker). One worker, one database host, nothing else running against the instance.
  Real shipped migrations, the RLS role on PostgreSQL.
- **Settings:** `--claim-tenants-per-tick` 16 (the default), `--idle-pass-period` 30 s (the default),
  `--poll` 500 ms. N = 1,000 and N = 10,000 registered tenants (the worker lists N + 1).
- **Counters:** PostgreSQL `pg_stat_statements` calls for the suite database (counts BEGIN and COMMIT, and
  includes the probe's own `SELECT 1`, about 1.6% of the burst count at N=10,000). SQL Server
  `Batch Requests/sec` cumulative counter (instance-wide). "Statements" below is that counter's delta.
- **Re-derive:** `TENANTSCALE_N=1000,10000 go test -tags tenantscale ./cmd/cleat-worker/ -run
  'TestTenantScaleBurst(Postgres|SQLServer)' -count=1 -v`, with `CLEAT_TEST_DB`/`CLEAT_TEST_POSTGRES` (and
  `pg_stat_statements` loaded and created in that database) or `CLEAT_TEST_MSSQL`. `TENANTSCALE_SKIP_BURST=1`
  runs only the idle rows.

## 1. The burst

Three warm passes per row; the range is across them.

| | PostgreSQL N=1,000 | PostgreSQL N=10,000 | SQL Server N=1,000 | SQL Server N=10,000 |
|---|---|---|---|---|
| ticks in a pass (no sleep) | 63 | 626 | 63 | 626 |
| wall for one pass | 1.32-1.39 s | 13.6-13.9 s | 1.40-1.49 s | 25.0-35.2 s |
| statements in a pass | ~4,166 | ~41,400 | ~5,240 | ~52,600-53,100 |
| statements per tenant visit | 4.16 | 4.14 | 5.23-5.24 | 5.26-5.31 |
| statements per second, one connection | ~3,000-3,150 | ~2,970-3,050 | ~3,530-3,750 | ~1,510-2,110 |
| one tick, p50 / p95 / max | 18-20 / 27-29 / 39-48 ms | 20 / 27-30 / 50-75 ms | 21-22 / 24-26 / 30-65 ms | 36-46 / 48-92 / 284-361 ms |
| sessions on the database at the peak | 3 | 4-5 | **1,003** | **10,003** |

**Effect on another connection** (a second pool running `SELECT 1` every 20 ms, across all three passes of a
row, against 3 s of the same probe with no burst):

| | baseline p50 / p99 | during p50 / p99 / max |
|---|---|---|
| PostgreSQL N=1,000 | 503 / 1,972 us | 183 / 1,642 / 1,981 us |
| PostgreSQL N=10,000 | 376 / 3,113 us | 203 / 1,459 / 13,972 us |
| SQL Server N=1,000 | 3,091 / 5,203 us | 425 / 3,760 / 4,424 us |
| SQL Server N=10,000 | 3,063 / 13,602 us | 358 / 4,874 / 205,072 us |

The baseline is a 3 s sample taken just after a pass and is slower than the burst on three of four rows, so
it is warm-up noise and not a measure of speed-up. What the table shows is that no row got slower at the
median or p99 while the burst ran. The one tail value worth naming is SQL Server N=10,000, max 205 ms.
Container CPU (`docker stats`, sampled about every 2 s, PostgreSQL only) read a mean of about 43% of one
core across the six samples above 5%: coarse, and not measured for SQL Server.

**Estimate in the issue:** "about 625 back-to-back ticks at N=10,000, roughly 15 s of one connection's
continuous work". **Confirmed** for the count (626 measured) and for PostgreSQL's time (13.6-13.9 s).
**Refined** on SQL Server: 25-35 s here (and 55-74 s of mean pass wall in two later runs of the idle loop
below, so this machine's SQL Server pass time at N=10,000 varies by 2-3x between runs and is not a number to
plan on). At N=1,000 the burst is about 1.4 s, so the issue's "bounded by k per tick" worry is a 1.4 s
event there.

**What was not measured:** the effect of the burst on a database under a real workload, on more than one
worker (their passes are staggered by nothing today, and the second claim round and the start offset are
out of scope), on a database on another host, or on the reaper, heartbeat and scheduler loops themselves.
The probe is `SELECT 1`, a server round trip, not one of those loops' statements. "No row got slower" is
therefore a finding about an idle database, and says nothing about a busy one.

### Found on the way: a session per tenant on SQL Server

The first SQL Server N=10,000 attempt, in a container capped at `MSSQL_MEMORY_LIMIT_MB=3072`, failed at the
3,003rd tenant: `open store for tenant ...: ping tenant pool ...: EOF`, and the server log carried error 701
(`insufficient system memory in resource pool 'internal'`). The store factory keeps a pool per tenant it has
opened, and the rows above show it as one session per tenant (1,002 after the cold pass at N=1,000; 10,002 at
N=10,000). The row's runs used a 9,000 MB cap. The cold first pass at N=10,000 took 70-141 s (it opens those
sessions). This is not the question #4712 asks, and it bounds the SQL Server tenant count a worker can
serve far below the burst question: UNMEASURED what the limit is on a production-sized server, and whether
it is session memory or something else. It is recorded here for whoever owns tenant scale on SQL Server.

## 2. The by-pass idle cost on SQL Server

`idle_rate` runs two cycles of one pass then a 30 s sleep (as `idleSleep` does) and reads the instance-wide
batch counter over the whole window. `quiet_per_s` is the same counter over a window of the same length with
nothing running (0.0-1.5 batches/s). `idle_rate_per_tick_cap` is today's flat cost for comparison: one
`claimGeneral` every 6 x 500 ms = 3 s (the per-tick ladder at its cap, `--idle-pass-period=0`), for 60 s.

| SQL Server | N=1,000 | N=10,000 |
|---|---|---|
| by-pass, batches per second (30 s period) | 147.2 and 163.9 (two runs) | 493.4 (one run; mean pass 74 s) |
| mean wall of one pass in that run | 1.9 s and 5.1 s | 74 s |
| batches per pass / per tenant visit | ~5,170 / 5.2 | ~51,300 / 5.1 |
| per-tick cap, batches per second | 26.3 | 26.2 |
| by-pass over per-tick | 5.6x and 6.2x | 19x |
| the issue's estimate | ~233 vs ~36 | ~2,333 (7 x N / 30) |

The 10,000 row is derived from batches per pass over (pass wall + 30 s), and it moves with the pass wall:
51,300 / (28 + 30) is ~880 per second at the fastest pass the burst rows saw, 51,300 / (74 + 30) is the ~493
that was measured. PostgreSQL, where NOTIFY normally wakes an idle worker so this is the listener-down case:
125.9 per second at N=1,000 and 619.3 at N=10,000 (mean pass 35.7 s), against 21.3 per second per-tick cap.

**Estimates:** the issue's "7 batches per tenant visit" is **refuted**: 5.2 measured on SQL Server (4.1 on
PostgreSQL), so the by-pass rate at N=1,000 is 147-164 per second and not 233. Its "36/s today" is **not
confirmed**: 26.3 measured. Its "about 6x at N=1,000" is **confirmed** (5.6x-6.2x), because both numbers were
lower by about the same factor. Its N=10,000 figure of ~2,333 per second is **refuted as a rate**, and the
reason is structural: the formula assumes the pass takes no time. At N=10,000 a pass takes about as long as the
period (25-74 s against 30 s), so the worker is working about half the time, and the rate is bounded by what
one connection does during the pass (1,500-3,500 per second) times that duty, not by N / period. For the same
reason a period of "N / 5.3 seconds" (about 190 s at N=1,000, about 1,900 s at N=10,000) is the right
arithmetic for holding today's 26 per second: 5,240 / 26.3 is 199 s for a cycle at N=1,000.

An earlier version of the idle loop in this harness slept `period - pass wall` instead of a full period, so
its cycle at N=10,000 was shorter than the worker's real one; that run (1,599 and 1,356 per second) is not
reported above, and the loop was changed before the numbers in this section were taken.

## 3. Recommendation

1. **A minimum gap between continued chunks: not warranted by this measurement.** The burst is a single
   connection doing ~3,000 statements per second for 1.4 s (N=1,000) or 14-35 s (N=10,000), and the second
   connection saw no slowdown at the median or p99 on an idle database. The cost of a gap is real and
   measured by the same numbers: a 20 ms gap per tick roughly doubles the pass (626 ticks x ~20 ms more, on
   top of 14 s on PostgreSQL), and the pass length is first-notice latency for a no-wake dialect. A bound would
   be justified by evidence this task could not produce: harm to a loaded database or to several workers'
   interleaved passes at N >= 1,000.
2. **A period proportional to N: not recommended as a default.** Holding today's cost means a period of about
   N / 5 seconds (190-200 s at N=1,000; about 1,900 s at N=10,000), and the period is the no-wake dialects'
   first-notice latency, so it buys a lower idle rate by making a new run in an idle tenant wait several
   minutes on SQL Server. At N=10,000 the period is not the cost anyway: the pass is. The flag stays what it
   is, an operator's choice.
3. **No follow-up is filed for either bound.** What would change this: a measurement of (1) on a database under
   load, or with several workers at N >= 1,000. If it shows harm, the filer would be the owner of #3552,
   and the proposed shape is a gap, default 0, so a deployment opts in. This note does not propose a
   non-zero default, because the gap's cost is latency and none of the data here shows what the right trade is.
4. **For whoever owns tenant scale on SQL Server:** the session-per-tenant finding above is the first thing
   this measurement turned up that is not an estimate, and it is outside what #4712 asks.

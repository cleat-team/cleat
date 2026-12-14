# The no-sleep burst and the by-pass idle cost, measured (cleat#4712)

Refs #4712, #3552 (item 6, PR 1). Measured 2026-12-14. Nothing in the worker changed.

Every number below is a cell of `idle-pass-burst-and-idle-cost-measured.rows.txt` (this directory), the
raw `TENANTSCALE|` rows of the two runs that produced it: `run=pg-r1` (PostgreSQL) and `run=ms-r1`
(SQL Server), each one invocation of one test, N=1,000 then N=10,000, in one container. Nothing here comes
from any other run. An earlier draft of this note, built on runs whose rows were not kept, was discarded and
re-measured: its harness skipped the sticky claim, counted the probe's own statements as the worker's, and its
probe had no baseline that could be believed. Its figures are not carried.

## What was run

- **Harness:** `cmd/cleat-worker/tenant_scale_burst_test.go` (build tag `tenantscale`). It is **not** the
  dispatch loop. Its tick is `memoryController.Tick`, `ClaimStickyWorkflows`, then `claimGeneral`
  (`setup.go`, the idle path of `dispatchLoop`), repeated back to back while `tenantRotation.passIncomplete()`
  is true, as `dispatchLoop` does in by-pass mode. It runs no heartbeat, reaper, scheduler or metrics loop and
  no real run. Every tenant is empty, so every tick is empty and every pass completes: this is the idle burst
  and the idle cost, not the cost of a pass that finds work.
- **Databases:** PostgreSQL 17 and SQL Server 2022 (`mcr.microsoft.com/mssql/server:2022-latest`, 9,000 MB
  memory cap), each one fresh Docker container on a Mac laptop (arm64 host, the SQL Server image under amd64
  emulation, 10 CPUs and 11.7 GiB visible to Docker). One worker, one database host, the two runs one after the
  other. Real shipped migrations, the RLS role on PostgreSQL.
- **Settings:** `--claim-tenants-per-tick` 16 (the default), `--idle-pass-period` 30 s (the default), `--poll`
  500 ms. N = 1,000 and N = 10,000 registered tenants (the worker lists N + 1).
- **Counters:** PostgreSQL `pg_stat_statements` calls for the scratch database (counts BEGIN and COMMIT).
  SQL Server `Batch Requests/sec`, the cumulative counter (instance-wide, nothing else ran on the instance).
  "Statements" is that counter's delta.
- **Re-derive** (one test per invocation; a SQL Server run took 750 s here, PostgreSQL 530 s, so the 10-minute
  default `-timeout` is too short for either with margin):

      TENANTSCALE_RUN=<label> TENANTSCALE_OUT=<file> TENANTSCALE_N=1000,10000 \
        go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstSQLServer -count=1 -v -timeout 90m

  with `CLEAT_TEST_MSSQL` set, or `-run TestTenantScaleBurstPostgres` with `CLEAT_TEST_DB`/`CLEAT_TEST_POSTGRES`
  set and `pg_stat_statements` loaded and created. `TENANTSCALE_SKIP_BURST=1` runs only the idle rows. The
  SQL Server scratch database is named per invocation (process id and clock), so two invocations on one
  endpoint do not drop each other's database.
- **Not guaranteed:** a harness guard was not mutated; this is a measurement harness, not a test of a
  property. The one control it carries is the probe's known-positive, below.

## 1. The burst

Three warm passes per row; the range is across them. "Statements" are the worker's: the counter's delta minus
one statement per probe call and per session sample (`instrument_statements`). That subtraction is a lower
bound on what the instruments added, because the own-pool probe's `QueueDepth` read is several statements on
PostgreSQL, so the net figures below are an **upper bound** on the worker's statements. The cleaner figures are
the statements per visit in section 2, from a window with no instrument running.

| | PostgreSQL N=1,000 | PostgreSQL N=10,000 | SQL Server N=1,000 | SQL Server N=10,000 |
|---|---|---|---|---|
| ticks in a pass (no sleep) | 63 | 626 | 63 | 626 |
| wall for one pass (warm) | 1.24-1.39 s | 13.6-13.9 s | 1.67-1.90 s | 34.0-38.6 s |
| statements in a pass (net, upper bound) | 4,531-4,551 | 45,242-45,273 | 5,805-5,850 | 60,471-61,230 |
| statements per second (net) | 3,284-3,654 | 3,267-3,316 | 3,073-3,481 | 1,588-1,776 |
| one tick, p50 / p95 / max | 19-21 / 21-27 / 22-59 ms | 21-22 / 23-26 / 35-60 ms | 25-29 / 29-35 / 36-41 ms | 47-50 / 84-107 / 313-394 ms |
| sessions on the database at the peak | 6 | 9 | 1,006 | 9,987-10,009 |
| most requests running at once (sampled every 250 ms, includes the two probes) | 0 | 1 | 0 | 2 |
| cold first pass (opens the tenant pools) | 1.2 s | 12.9 s | 4.6 s | 61.2 s |

**Per connection or aggregate?** These are the **worker's aggregate** statements, and on SQL Server they spread
over about N sessions (one pool per tenant). They are not one connection's rate by measurement. What supports
"one statement stream at a time" is that `claimGeneral` visits tenants one after another, and the sampler never
saw more than 2 requests running (the probes are 2 of them). That is a sample every 250 ms, so a burst of
concurrency between samples is UNMEASURED. Read the rate as "the worker, serially".

**Effect on other work.** Two probes run every 20 ms: `SELECT 1` on a pool of its own, and
`QueueDepth` on the worker's **own store pool** (the pool the other loops share; it is the memory controller's
queue-depth read). A 2 s warm-up is discarded, a 10 s baseline with no burst is taken, then a **known-positive**:
12 concurrent CPU-bound queries on a third pool for 10 s, to show the probes can see contention, then the three
burst passes. Failed calls are counted (`err`, 0 in every window here).

| | window | other pool p50 / p99 / max (us) | own pool p50 / p99 / max (us) |
|---|---|---|---|
| PostgreSQL N=1,000 | baseline | 935 / 2,028 / 2,908 | 3,491 / 6,953 / 14,881 |
| | known-positive | 1,024 / **22,897** / 99,694 | 3,896 / **51,498** / 105,646 |
| | during burst | 171 / 746 / 18,646 | 1,010 / 5,933 / 26,957 |
| PostgreSQL N=10,000 | baseline | 977 / 1,834 / 2,134 | 3,390 / 5,532 / 6,893 |
| | known-positive | 1,024 / **73,377** / 282,710 | 4,179 / **102,782** / 429,865 |
| | during burst | 166 / 1,145 / 12,195 | 950 / 3,663 / 16,292 |
| SQL Server N=1,000 | baseline | 2,623 / 5,062 / 11,698 | 7,957 / 15,346 / 22,246 |
| | known-positive | 4,311 / **11,731** / 17,598 | 26,777 / **49,984** / 56,127 |
| | during burst | 452 / 1,534 / 2,684 | 1,492 / 4,941 / 5,590 |
| SQL Server N=10,000 | baseline | 1,999 / 10,424 / 11,417 | 7,487 / 28,452 / 35,642 |
| | known-positive | 5,049 / **16,398** / 23,551 | 15,780 / **49,365** / 219,010 |
| | during burst | 623 / 5,911 / **202,907** | 2,925 / 19,131 / **223,572** |

What this shows and does not. The known-positive moves the p99 by 1.6x to 40x (smallest on SQL Server at N=10,000, 1.6-1.7x; 7-40x on
PostgreSQL), so the probes can see contention, but on SQL Server at N=10,000 only coarsely. The burst did not raise any p50 or p99 above its baseline.
**But the baseline is not a clean reference:** on every row the burst window is *faster* than the baseline at
the median (for example 171 vs 935 us), which a burst cannot cause. The likely cause is an idle machine paying
wake-up costs between 20 ms probes, which is not measured here. So read the burst rows as **absolute latencies**
(sub-6 ms p99 at N=1,000 on both dialects; 1.1-3.7 ms p99 at N=10,000 on PostgreSQL), not as "no slowdown
relative to baseline", which is UNMEASURED. The one tail value to name is SQL Server at N=10,000: a max of
203 ms on the other pool and 224 ms on the worker's own pool, which is the size of the known-positive's own max
(219 ms) on the same pool, and a p99 of 19 ms on the own pool against 28 ms at baseline.

**What was not measured:** the burst on a database under a real workload, on more than one worker (their
passes are staggered by nothing today), on a database on another host, or against the reaper, heartbeat and
scheduler loops' own statements (the own-pool probe is one read on their pool, not those loops). Container CPU
was sampled with `docker stats` during the runs but cannot be tied to a phase (the known-positive load is in
the same samples), so **no CPU figure is claimed**. The harness also skips everything else a real tick does
(metrics, heartbeat, the wake channel).

**Estimate in the issue:** "about 625 back-to-back ticks at N=10,000, roughly 15 s of one connection's
continuous work". **Confirmed** for the count (626 ticks, measured) and for PostgreSQL's time (13.6-13.9 s).
**Refined** on SQL Server: 34-39 s here, the cold pass 61 s. SQL Server's time moved 2-3x between runs on this
machine in earlier unrecorded runs, so treat 34-39 s as one machine's reading and not a figure to plan on. At
N=1,000 the burst is 1.2-1.9 s.

### Found on the way: a session per tenant on SQL Server, and it is partly the by-pass

The store factory keeps a pool per tenant it has opened. The rows show one session per tenant (1,006 at the
N=1,000 peak, 10,006 after the cold pass at N=10,000). A first attempt in a container capped at 3,072 MB failed
at the 3,003rd tenant (`ping tenant pool ...: EOF`, SQL Server error 701); that attempt was not recorded and is
reported from memory of the session, UNMEASURED beyond that.

Why the sessions stay is a by-pass effect and not outside #4712. Each tenant pool has
`SetConnMaxLifetime(5 * time.Minute)` (`engine/mssql_store.go:517`) and the factory's reaper closes a pool idle
for 15 minutes (`tenantPoolReaperLoop`, `setup.go`). By-pass visits every tenant every cycle, so no pool is idle
for 15 minutes and none is reaped. What the lifetime costs is in section 2: **9,000 logins** in one 154 s idle
window at N=10,000 (`Logins/sec` counter delta), about 58 a second, which the `Batch Requests/sec` counter does
not include. A per-tick worker at N=10,000 revisits a tenant about every 31 minutes (626 ticks x 3 s), so its
idle pools would be reaped and its sessions would be far fewer than 10,000. UNMEASURED: how many, and what a
per-tick worker pays in logins; the per-tick row below is a **warm-pool** figure and a lower bound on today's cost
at N=10,000 on SQL Server.

## 2. The by-pass idle cost

`idle_rate` runs two cycles of one pass then a 30 s sleep (as `idleSleep` does), no probe or sampler running,
and reads the counter over the whole window. `quiet_per_s` is the same counter over a 60 s window with nothing
running (0.0 in every row). `idle_rate_per_tick_cap` is today's flat cost for comparison: one tick every
6 x 500 ms = 3 s (the per-tick ladder at its cap, `--idle-pass-period=0`), 20 ticks, on **warm pools**.

| | PostgreSQL N=1,000 | PostgreSQL N=10,000 | SQL Server N=1,000 | SQL Server N=10,000 |
|---|---|---|---|---|
| by-pass: statements / window | 8,718 / 62.5 s | 86,596 / 86.4 s | 11,004 / 63.3 s | 109,776 / 154.5 s |
| by-pass, per second | 139.5 | 1,002.3 | 173.8 | 710.4 |
| mean wall of one pass in that run | 1.25 s | 13.2 s | 1.65 s | 47.3 s |
| statements per tenant visit (idle window) | 4.36 | 4.33 | 5.50 | 5.49 |
| logins in the window | n/a | n/a | 0 | 9,000 |
| per-tick cap, per second (warm) | 23.9 | 23.9 | 30.0 | 29.0 |
| by-pass over per-tick | 5.8x | 42x | 5.8x | 24x |
| the issue's estimate (7 x N / 30) | 233 | 2,333 | 233 | 2,333 |

The N=10,000 rows depend on the pass wall: the rate is statements per pass over (pass wall + 30 s), and the
SQL Server pass wall at N=10,000 was 47 s here against 34-39 s in the burst rows. That the idle window's pass
is slower than the burst's (and the cold pass slower again) is consistent with the 9,000 logins: the idle window
reconnects most pools, the burst does not. That is a reading, not a separate measurement.

**Estimates:** the issue's "7 batches per tenant visit" is **refuted**: 5.5 on SQL Server, 4.3-4.4 on
PostgreSQL. Its "36/s today" is **not confirmed**: 29-30 on SQL Server (warm), 24 on PostgreSQL. Its "about 6x
at N=1,000" is **confirmed** (5.8x on both). Its N=10,000 figure of ~2,333 per second is **refuted as a rate**,
and the reason is structural: the formula assumes the pass takes no time. At N=10,000 the pass takes 13-47 s
against a 30 s period, so the worker is busy a third to two thirds of the time and the rate is bounded by what
the worker does during a pass (1,600-3,300 per second) times that duty, not by N / period.

## 3. Recommendation

1. **A minimum gap between continued chunks: not warranted by this measurement.** The burst is the worker
   issuing 1,600-3,600 statements per second, serially, for 1.2-1.9 s (N=1,000) or 14 s (PostgreSQL) to 34-39 s
   (SQL Server) at N=10,000, and a second pool and the worker's own pool both stayed at absolute latencies
   below the known-positive's, p99 under 6 ms at N=1,000 and at most 19.1 ms at N=10,000 (with a 203-224 ms max on
   SQL Server at N=10,000, which this measurement cannot attribute). The relative slowdown against a quiet
   baseline is UNMEASURED (the baseline here was slower than the burst). The cost of a gap is real: a 20 ms gap
   per tick adds 626 x 20 ms = 12.5 s to a pass at N=10,000, and the pass length is first-notice latency for a
   no-wake dialect. A bound would be justified by evidence this task could not produce: harm to a loaded
   database or to several workers' interleaved passes at N >= 1,000.
2. **A period proportional to N: not recommended as a default.** To hold today's rate, the cycle (pass wall
   plus sleep) must be statements per pass over the target rate. From the rows above, 5,505 / 30.0 = 183 s at
   SQL Server N=1,000 (sleep about 181 s after a 1.65 s pass), and 54,900 / 29.0 = 1,893 s at N=10,000 (sleep
   about 1,846 s after a 47 s pass); 4,359 / 23.9 = 182 s and 43,300 / 23.9 = 1,812 s on PostgreSQL. These are
   about N / 5.5 seconds of cycle. The cycle is the **first-notice latency** of a no-wake dialect, 3 to 31
   minutes, which is exactly what today's per-tick worker has at those N (31 minutes at N=10,000), so matching
   today's cost matches today's latency and gains nothing. The flag stays what it is, an operator's choice.
3. **No follow-up is filed for either bound.** What would change this: a measurement of (1) on a database
   under load, or with several workers at N >= 1,000, or a baseline taken with a warm machine. If it shows
   harm, the filer would be the owner of #3552, and the proposed shape is a gap, default 0, so a deployment opts
   in. This note does not propose a non-zero default.
4. **For whoever owns tenant scale on SQL Server:** the session-per-tenant finding, and 9,000 logins per
   150 s under by-pass at N=10,000 (58 a second, invisible to the batch counter), are the first things this
   measurement turned up that are not estimates. By-pass is part of why the sessions persist, so a by-pass
   default at large N on SQL Server trades batches for logins and sessions, which is measured here only once.

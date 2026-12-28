# The no-sleep burst and the by-pass idle cost, measured (cleat#4712)

Refs #4712, #3552 (item 6, PR 1). Sections 1-3 were measured 2026-12-14, when nothing in the worker had changed. Section 4
(2026-12-27) records the two flags cleat#4712 then shipped and what was measured for them; sections 1-3 stay as dated.

Every number below is a cell, or a figure derived from cells, of `idle-pass-burst-and-idle-cost-measured.rows.txt`
(this directory): the raw `TENANTSCALE|` rows of every run made, each labelled `run=`. Which run feeds which
section is stated where it is used. Two runs are kept only as history: `ms-r1` and `pg-r1` came from an earlier
revision of the harness and are used for one comparison (the cold pass's wall time, section 1).

**The harness changed between runs, and the rows say which revision made them.** Read this before comparing
two runs:

| run | harness revision | used for |
|---|---|---|
| `pg-r2` | A: a burst window is whole passes for at least 10 s, each control as long as the burst window before it | all PostgreSQL figures |
| `ms-r2` | A | SQL Server idle rows, statement counts, logins per cycle |
| `ms-r3` | B: control length fixed from a refresh pass | history: its N=10,000 windows reopened every pool |
| `ms-r4` | C: windows are exactly 10 s of ticks, fixed control length | history: its N=10,000 burst windows reopened pools |
| `ms-r5` | D (the committed harness): C, after waiting out the connection lifetime and one refresh pass | SQL Server per-connection, paired windows, warm-pool burst |
| `pg-g1`, `pg-p1` | E: D plus `TENANTSCALE_GAPS` and `TENANTSCALE_PER_TENANT` (every burst-block row carries `chunk_gap=`, `gaps_taken=`, `gap_slept_mean_us=`; idle rows carry `per_tenant=`, `effective_period=`) | section 4 |

PostgreSQL has no per-connection lifetime that matters here, so revision A is the same experiment there; the
PostgreSQL paired windows were not re-taken under D. That is a deviation, not an equivalence proof.

## What was run

- **Harness:** `cmd/cleat-worker/tenant_scale_burst_test.go` (build tag `tenantscale`). It is **not** the
  dispatch loop. Its tick is `memoryController.Tick`, `ClaimStickyWorkflows`, then `claimGeneral`
  (`setup.go`, the idle path of `dispatchLoop`), repeated back to back while `tenantRotation.passIncomplete()`
  is true, as `dispatchLoop` does in by-pass mode. It runs no heartbeat, reaper, scheduler or metrics loop and
  no real run. Every tenant is empty, so every tick is empty and every pass completes: this is the idle burst
  and the idle cost, not the cost of a pass that finds work.
- **Databases:** PostgreSQL 17 and SQL Server 2022 (`mcr.microsoft.com/mssql/server:2022-latest`, 9,000 MB
  memory cap), each a fresh Docker container on one Mac laptop (arm64 host, the SQL Server image under amd64
  emulation, 10 CPUs and 11.7 GiB visible to Docker), one container at a time. PostgreSQL ran with
  `max_connections=300` and `pg_stat_statements`. One worker, one database host. Real shipped migrations, the RLS
  role on PostgreSQL. The machine was shared with other work, which is the likely reason the same step varied
  between runs (below).
- **Settings:** `--claim-tenants-per-tick` 16 (the default), `--idle-pass-period` 30 s (the default), `--poll`
  500 ms. N = 1,000 and N = 10,000 registered tenants (the worker lists N + 1). The idle rows use 4 cycles.
- **Counters:** PostgreSQL `pg_stat_statements` calls for the scratch database (counts BEGIN and COMMIT). SQL
  Server `Batch Requests/sec`, the cumulative counter, instance-wide with nothing else on the instance.
  "Statements" is that counter's delta between a pass's start and end. **Counting passes run no probe and no
  sampler**, so the delta is the worker's, plus at most one or two batches from the counter reads at the two
  endpoints. `Logins/sec` is read the same way.
- **Re-derive.** One test per invocation; both databases are made by the invocation and dropped by it, and the
  test sweeps and drops nothing else (PostgreSQL: `testutil.ScratchDatabase`, which fails if its `CREATE
  DATABASE` does; SQL Server: `mssqlHBRigWith(..., false)`, which fails rather than drop an existing database of
  its name). Set only the variable of the dialect under test: the scratch database and the statistics read both
  go through `testutil.PostgresTestDSN`.

      SUF="$$-$(date +%s)"
      # SQL Server (wait for "SQL Server is now ready for client connections" in the logs)
      docker run -d --name cleat4712-ms-$SUF --platform linux/amd64 -e ACCEPT_EULA=Y \
        -e MSSQL_SA_PASSWORD='Cleat4712Pass!' -e MSSQL_MEMORY_LIMIT_MB=9000 \
        -p 127.0.0.1::1433 mcr.microsoft.com/mssql/server:2022-latest
      MP=$(docker port cleat4712-ms-$SUF 1433 | cut -d: -f2)
      export CLEAT_TEST_MSSQL="sqlserver://sa:Cleat4712Pass!@127.0.0.1:$MP?database=master"
      TENANTSCALE_RUN=ms TENANTSCALE_OUT=/tmp/rows.txt TENANTSCALE_N=1000,10000 TENANTSCALE_PASSES=4 \
        go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstSQLServer -count=1 -v -timeout 90m
      docker rm -f -v cleat4712-ms-$SUF

      # PostgreSQL
      docker run -d --name cleat4712-pg-$SUF -e POSTGRES_PASSWORD=cleat4712pass -p 127.0.0.1::5432 \
        postgres:17 -c shared_preload_libraries=pg_stat_statements -c max_connections=300
      PP=$(docker port cleat4712-pg-$SUF 5432 | cut -d: -f2)
      docker exec cleat4712-pg-$SUF psql -U postgres -c 'CREATE EXTENSION IF NOT EXISTS pg_stat_statements'
      export CLEAT_TEST_POSTGRES="postgres://postgres:cleat4712pass@127.0.0.1:$PP/postgres?sslmode=disable"
      TENANTSCALE_RUN=pg TENANTSCALE_OUT=/tmp/rows.txt TENANTSCALE_N=1000,10000 TENANTSCALE_PASSES=4 \
        go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstPostgres -count=1 -v -timeout 90m
      docker rm -f -v cleat4712-pg-$SUF

  `TENANTSCALE_SKIP_IDLE=1` runs only the burst rows; `TENANTSCALE_SKIP_BURST=1` only the idle rows. A full SQL
  Server run took 2,540 s (`ms-r2`), 1,045 s without the idle rows (`ms-r5`); PostgreSQL 1,163 s. The default
  10-minute `-timeout` is too short for any of them.
- **Not guaranteed:** no harness guard was mutated; this is a measurement harness, not a test of a property.
  Its controls are the known-positive window and `logins_in_window`/`pools_warm`, both below.

## 1. The burst

### What one pass does: counts and wall time

Three warm passes per run, nothing else running. The range is across the runs that report it (SQL Server:
`ms-r2` to `ms-r5`, twelve passes per N; PostgreSQL: `pg-r2`, three).

| | PostgreSQL N=1,000 | PostgreSQL N=10,000 | SQL Server N=1,000 | SQL Server N=10,000 |
|---|---|---|---|---|
| ticks in a pass (no sleep) | 63 | 626 | 63 | 626 |
| statements in a pass | 4,355-4,359 | 43,338-43,342 | 5,497-5,502 | 54,773-54,926 |
| statements per tenant visit | 4.35 | 4.33 | 5.49-5.50 | 5.48-5.49 |
| wall for one pass | 1.3-1.4 s | 18.9-19.2 s | 1.5-1.9 s | 32.6-53.2 s |
| statements per second | 3,084-3,302 | 2,257-2,297 | 2,970-3,590 | 1,031-1,682 |
| one tick, p50 | 20-21 ms | 22-23 ms | 23-28 ms | 46-56 ms |
| one tick, max | 22-68 ms | 148-154 ms | 29-90 ms | 219-4,933 ms |
| cold first pass (opens the tenant pools) | 1.0 s | 16.6 s | 9.6-13.5 s | 101-203 s |

Time moves between runs on this machine, and that is measured here and not a guess: the SQL Server cold pass at
N=10,000 took 61 s in `ms-r1` and 203 s, 140 s, 105 s and 101 s in `ms-r2` to `ms-r5`; the PostgreSQL warm pass
at N=10,000 took 13.6-13.9 s in `pg-r1` and 18.9-19.2 s in `pg-r2`. Treat every wall time and rate as one
machine on one afternoon. The statement counts do not move (a spread of 5 at N=1,000 and 150 at N=10,000 over
twelve SQL Server passes), and are what the issue's estimate should be tested against.

### One connection or many

The task asks what **one connection** does back to back. It is answered per dialect, from one more pass with a
per-connection census (`per_connection` rows), and the two dialects differ.

**SQL Server: no connection carries the stream.** `sys.dm_exec_connections.num_reads` is the packets the server
read on each connection. Delta over one pass (`ms-r5`, the same shape in `ms-r2` to `ms-r4`):

| | N=1,000 | N=10,000 |
|---|---|---|
| connections captured with a positive delta at the ending snapshot | 1,002 | 10,002 |
| the busiest one | 588 reads | 6,015 reads |
| the median one | 6 reads | 6 reads |
| all reads / the batch counter's delta | 6,636 / 5,497 | 69,258 / 54,862 |
| the busiest one's share of the captured endpoint deltas | 8.9% | 8.7% |

Each tenant's connection gets about six reads in one pass, in the few milliseconds of that tenant's visit, and then
nothing until the next pass. The busiest connection carries about 9% of the captured deltas: by its size (588 reads
over 63 ticks, 9.3 a tick) it is the worker's own store connection, which every tick uses for the memory
controller's queue-depth read and the sticky claim. That identification is **read from the numbers, not made by
session id**. The census keys a connection by its identity (session id and connect time; SQL Server reuses session
ids) and reports churn: connections that closed before the ending snapshot are not in the ending delta and are not
counted. The `ms-r5` N=10,000 census saw the session count change from 9,218 to 10,005 across the pass, so its
figures are a share of the **captured** endpoint deltas, not of all requests.
Packet reads are not batches (reads exceed the batch delta by 1.2x at N=1,000 and by up to 1.3x at N=10,000, where
a connection reopened during the pass also contributes its login packets), so this is a per-connection proxy for
requests, and the ratio is stated rather than hidden.

**PostgreSQL: one backend at a time, sampled.** The server keeps no per-backend statement count, so this is a
sample: `pg_stat_activity` every 5 ms through one pass. At N=1,000 (221 samples) and at N=10,000 (3,191 samples) a
single backend accounted for all sampled in-use observations, at a share of 1.00 of 168 and of 2,729; 1 and 5
backends were seen at all. So on PostgreSQL the stream is one connection's for the length of the pass, as sampled;
work between the 5 ms observations is **UNMEASURED**.

**The issue's "roughly 15 s of one connection's continuous work" at N=10,000:** the count (626 ticks) is
**confirmed**. On PostgreSQL the connection claim holds as sampled, and the time is 14-19 s across two runs
(**confirmed**). On SQL Server it is **refuted as phrased**: the stream is the worker's, serially, spread over
N connections that each work for a few milliseconds per pass, and the pass takes 33-53 s.

### The effect on other work

Two probes, 20 ms apart, running only inside a window: `SELECT 1` on a pool of its own ("other pool"), and the
memory controller's `QueueDepth` read on the worker's **own store pool** (the pool the other loops share: "own
pool"). Windows alternate **control** (nothing running) and **burst** (ticks back to back for 10 s), starting with
a control and ending with one, 3 s apart, after the same warm-up, three pairs. A burst window is 10 s of ticks and
does not end on a pass boundary (the rotation carries on in the next one). A **known-positive** (12 CPU-bound queries on a
third pool, 10 s, taken alone after the pairs) shows the probes can see contention. A window's `logins_in_window`
and `pools_warm` say whether the pools stayed open.

**The control is not a quiet twin, and the first thing the pairs showed is why.** The probes' median is **lower
during the burst in every pairing on both dialects** (SQL Server `ms-r5` N=1,000: other pool 401 us against 2,293 us;
own pool 1,428 us against 7,757 us). A burst cannot make a probe faster. An idle probe pays something between 20 ms
calls (a sleeping core, a cold connection) that a busy host does not, which was not measured. So **p50 cannot be
compared across the two kinds, and a lower burst p99 is not evidence of "no harm"** either. What can be read is the
**tail**, against the control's own spread from window to window.

Per-window p99, in ms, **warm windows only**; N=10,000 on SQL Server has its first burst window removed because
it was not warm (`ms-r5`, 758 logins in 96 ticks):

| (`ms-r5` for SQL Server, `pg-r2` for PostgreSQL) | other pool, burst | other pool, control | own pool, burst | own pool, control |
|---|---|---|---|---|
| SQL Server N=1,000 | 1.6, 1.7, 2.9 | 4.4, 4.4, 5.9, 4.2 | 3.3, 3.1, 12.6 | 11.2, 11.3, 22.4, 14.0 |
| SQL Server N=10,000 | 9.8, 5.7 | 11.5, 9.2, 9.3, 11.2 | 21.4, 10.8 | 23.3, 25.4, 44.4, 33.6 |
| PostgreSQL N=1,000 | 0.4-2.6 | 1.6-3.0 | 1.6-11.2 | 6.7-12.9 |
| PostgreSQL N=10,000 | 0.7-4.3 | 1.5-4.9 | 2.0-21.6 | 8.5-20.7 |

Across runs, for the same N=1,000 SQL Server windows, the difference between the pooled p99s (burst minus control)
was **+2.6 ms** (other) and **+8.6 ms** (own) in `ms-r2`, and **-3.5 / -10.1 ms** (`ms-r3`), **-3.0 / -8.1**
(`ms-r4`), **-2.4 / -6.7** (`ms-r5`). The sign changed between repeats of one configuration, so the run-to-run
variation is larger than these pooled differences resolve. They are **observed differences between pooled p99s,
not upper bounds**: the probes run faster during a burst (the confound above) and that speed-up is unmeasured, so
a positive difference is confounded too (true slowdown = observed difference + the unmeasured speed-up).

**The per-window values show excursions the pooled figures hide.** In `ms-r2` N=1,000 the own-pool burst windows
were 23.2, 31.5 and 27.0 ms against controls of 10.1, 16.1, 27.0 and 18.3 (31.5 ms is above every control), and its
other-pool burst window of 10.0 ms is above the control maximum of 9.5 ms; adjacent window pairs there differ by
+13.0 ms (seq 2 against seq 1) and +15.5 ms (seq 4 against seq 3). On PostgreSQL N=10,000 (`pg-r2`) an own-pool
burst window is 21.6 ms against a control maximum of 20.7, and an adjacent pair differs by +3.3 ms (21.567 against
18.303 ms).

**The known-positive scale is run-dependent.** In `ms-r4` N=10,000 the known-positive's own-pool p99 (26.5 ms) sat
inside that run's control spread (19.1-32.6 ms), and its other-pool p99 (9.3 ms) inside 7.4-13.5 ms: that run's
probes did not register the known load. `ms-r3` N=10,000 cleared its controls only barely (50.0 against up to
46.3 ms own pool; 13.6 against up to 12.3 ms other pool). `ms-r5` N=10,000 clears them clearly (62.5 against up to
44.4 ms own pool; 18.9 against up to 11.5 ms other pool) and is the yardstick used here; the 26-124 ms cross-run
range mixes runs whose positive control did not register.

**What is therefore measured:** during a back-to-back pass, on one worker and an otherwise idle database, the
absolute burst-window p99 figures in the table above are measured (other pool 0.4-9.8 ms, own pool 1.6-21.6 ms
across the warm windows), and the pooled p99 differences changed sign between repeats. **The causal slowdown on
other work is UNMEASURED**: the burst/probe speed-up is not measured, the per-window excursions above the control
spread (`ms-r2` at 1,000, `pg-r2` at 10,000) are not explained, and at SQL Server N=10,000 the `ms-r4` control
spread could not separate no effect from a known-positive-sized effect. Harm to a loaded database or to several
workers was not measured.

**The SQL Server maxima are not the burst's.** At N=10,000 a probe's max on SQL Server is about 200 ms in the burst
windows (201-204 ms) **and in the control windows** (203-204 ms in three of four, `ms-r5`; 204-212 ms in `ms-r2`), and
once at N=1,000 in a control (202 ms, `ms-r2`). A stall of that size on this instance occurs without any load, so
the 203-224 ms maxima an earlier draft of this note attributed to the burst were this. The known-positive's own max
on the same pool was 204 ms at N=10,000 in `ms-r5` and 23.6 ms in the first run (a window that did not have it): compare
maxima only after seeing whether the control has it.

### Found on the way: a login cohort that reopens on the next visit, and it is the by-pass

The store factory keeps a pool per tenant it has opened, so SQL Server shows one session per tenant (1,002 at
N=1,000, about 10,000 at N=10,000). Each tenant pool has `SetConnMaxLifetime(5 * time.Minute)`
(`engine/mssql_store.go:517`), a lifetime counted from when the connection was **opened**, whether or not it is
used. By-pass visits every tenant every cycle, so no pool is ever idle long enough for the factory's reaper
(15 minutes idle) to close it, and every connection is replaced on reuse after its lifetime: at five minutes plus
the wait to the next visit.

**What that costs is bursty, not a steady rate, and an earlier draft of this note read it wrongly as a rate.** The
connections a cold pass opens expire together, 5 minutes later, so the pass that reaches them reopens all of them:

| | what the pass saw |
|---|---|
| `ms-r5` N=10,000, refresh pass after the connections expired | **9,001 logins in a 96.6 s pass** (a warm pass is 33-38 s) |
| `ms-r2` N=10,000, idle cycle 1 | 10,001 logins, pass 108.5 s; cycles 2, 3, 4: 0, 1, 61 logins, passes 28-42 s |
| `ms-r2` N=1,000, idle cycle 3 | 1,001 logins, pass 21.9 s; cycles 1, 2, 4: 1, 0, 0 logins, passes 2.3-5.7 s |

The `ms-r2` windows contained one cohort each (and the start of the next at N=10,000: 61 logins in cycle 4, the
earliest of it). Logins in the whole window: 10,063 over 333.5 s at N=10,000 (30 a second) and 1,002 over 152.6 s
at N=1,000 (6.6 a second). **Neither is a by-pass rate**; they are a window's worth of one cohort.
**Derived, as an approximate upper-rate model** (every connection replaced once per 5 minutes while a cycle is
shorter than that): N / 300 s, about **33 a second at N=10,000 and 3.3 a second at N=1,000**. Connection expiry is
checked on reuse, so the replacement lands on the first visit after expiry; the recorded cycles show cohort expiry
and reopening (including 61 additional logins in the last N=10,000 cycle), and the **long-run cadence and the size
of successive waves are UNMEASURED** (different pass durations can shift or spread the cohort). A reopening pass is
3 to 13 times slower than a warm one in the recorded cycles (21.9 s against 1.5-1.9 s; 108 s against 33-42 s). The
0 at N=1,000 in an earlier draft's idle window was the same effect, a window that ended before any connection was
five minutes old, and not "by-pass costs no logins at N=1,000".

None of it shows in `Batch Requests/sec`. A per-tick worker at N=10,000 revisits a tenant about every 31 minutes
(626 ticks x 3 s), so its idle pools are reaped and each visit reconnects: its login cost, and how many sessions
it keeps, are **UNMEASURED**, and the per-tick figures in section 2 are warm-pool figures, a lower bound on
today's cost at N=10,000. A first attempt in a container capped at 3,072 MB failed at the 3,003rd tenant
(`ping tenant pool ...: EOF`, SQL Server error 701); that attempt was not recorded and is reported from memory,
**UNMEASURED** beyond that.

**Why the harness spends a refresh pass and a wait.** In `ms-r3` and `ms-r4` the paired burst windows at N=10,000
read `logins_in_window` of 1,016 to 9,017 and 528 to 944, because the window block ran across the instant the cold
cohort expired and the control windows (copied from a slow burst window) pushed the next revisit past it: those
windows measured a login storm. `ms-r5` waits until every cold-pass connection has expired, runs one pass that
reopens them, and then takes ten seconds at a time inside the next five minutes. The first burst window still read
758 logins (a different cohort: the N=1,000 phase's tenants, reopened earlier and expiring then), and was
flagged and dropped above. A window with `pools_warm=false` is not a warm-pool measurement.

**What was not measured:** the burst on a database under a real workload, on more than one worker (their passes are
staggered by nothing today), on a database on another host, or against the reaper, heartbeat and scheduler loops'
own statements (the own-pool probe is one read on their pool, not those loops). Container CPU was sampled with
`docker stats` in earlier runs but cannot be tied to a phase, so **no CPU figure is claimed**. The harness skips
everything else a real tick does (metrics, heartbeat, the wake channel). Only 2 to 3 warm burst windows per
dialect and N have the final harness's warm-pool conditions; the spread above is what that sample supports.

## 2. The by-pass idle cost

`idle_rate` runs four cycles of one pass then a 30 s sleep (as `idleSleep` does), no probe or sampler running, and
reads the counter over the whole window. `quiet_per_s` is the same counter over a 120 s window with nothing running
(0.0 in every row). `idle_rate_per_tick_cap` is today's flat cost for comparison: one tick every 6 x 500 ms = 3 s
(the per-tick ladder at its cap, `--idle-pass-period=0`), 40 ticks, on **warm pools**. From `pg-r2` and `ms-r2`.

| | PostgreSQL N=1,000 | PostgreSQL N=10,000 | SQL Server N=1,000 | SQL Server N=10,000 |
|---|---|---|---|---|
| by-pass: statements / window | 17,444 / 125.4 s | 173,220 / 175.6 s | 22,239 / 152.6 s | 219,746 / 333.5 s |
| by-pass, per second | 139.1 | 986.3 | 145.8 | 658.8 |
| mean wall of one pass in the window | 1.35 s | 13.9 s | 8.1 s | 53.4 s |
| statements per tenant visit (per cycle) | 4.35-4.36 | 4.33 | 5.50-5.63 | 5.47-5.54 |
| per-tick cap, per second (warm) | 23.9 | 23.9 | 31.6 | 28.1 |
| by-pass over per-tick | 5.8x | 41x | 4.6x | 23x |
| the issue's estimate (7 x N / 30) | 233 | 2,333 | 233 | 2,333 |

The SQL Server windows each contain a login-cohort pass (section 1), which lengthens the cycle and lowers the rate
below what warm passes would give: at N=1,000 the same cycle with a 1.7 s pass is 5,500 / 31.7 s = 174 per second
(derived), against the measured 145.8.

**Estimates, each against the rows:**

- **"7 batches per tenant visit": refuted.** 5.5 on SQL Server, 4.3-4.4 on PostgreSQL.
- **"About 230 per second at N=1,000": refuted as a rate.** Measured 145.8 (SQL Server) and 139.1 (PostgreSQL),
  63% and 60% of 233; 174 on SQL Server if every pass were as fast as a warm one. The formula assumes 7 batches
  and a pass of no length.
- **"About 36 per second today" (per-tick): not confirmed.** 28-32 on SQL Server (warm), 24 on PostgreSQL.
- **"About 6x at N=1,000": about right on PostgreSQL (5.8x) and lower on SQL Server (4.6x measured, 5.5x if passes
  were warm).**
- **"About 2,333 per second at N=10,000": refuted as a rate**, and structurally: the formula assumes the pass takes
  no time. At N=10,000 the pass takes 14-53 s against a 30 s period, so the worker is busy a third to two thirds
  of the time and the rate is bounded by what it does during a pass (1,000-3,300 per second) times that duty, not
  by N / period.

## 3. Recommendation

1. **A minimum gap between continued chunks: not warranted by this measurement.** The burst is the worker issuing
   1,000-3,600 statements per second, serially, for 1.3-1.9 s (N=1,000) or 19 s (PostgreSQL) to 33-53 s (SQL Server)
   at N=10,000. On a warm idle database the absolute burst-window p99 was measured: other pool 0.4-9.8 ms, own pool
   1.6-21.6 ms across the warm windows; the pooled p99 differences changed sign between repeats; per-window
   excursions above the control spread occurred (`ms-r2` N=1,000 own pool 31.5 ms against a control maximum of
   27.0; adjacent pairs up to +15.5 ms; `pg-r2` N=10,000 adjacent +3.3 ms); and the burst/probe speed-up confound
   means the causal slowdown is **UNMEASURED**. **Say which statistic:** the p99, not the maxima. The SQL Server
   maxima of about 200 ms occur in control windows too, so they are not the burst's. At SQL Server N=10,000 the
   `ms-r4` control spread did not register a known-positive-sized load (26.5 ms inside 19.1-32.6 ms), so "within
   the control spread" could not separate no effect from such an effect in that run; `ms-r5` (62.5 against up to
   44.4 ms) is the positive control that clears. That is a statement about an idle database and one worker;
   **harm to a loaded database, or to several workers' interleaved passes at N >= 1,000, was not measured.** The
   cost of a gap is real: a 20 ms gap per tick adds 626 x 20 ms = 12.5 s to a pass at N=10,000, and the pass
   length is part of first-notice latency for a no-wake dialect.
2. **A period proportional to N: not recommended as a default, on a warm-model estimate.** To hold today's warm
   per-tick rate, a cycle (pass wall plus sleep) must be statements per pass over that rate. From the rows:
   5,500 / 31.6 = 174 s at SQL Server N=1,000 and 54,850 / 28.1 = 1,952 s at N=10,000; 4,357 / 23.9 = 182 s and
   43,340 / 23.9 = 1,813 s on PostgreSQL. About N / 5.5 seconds of cycle, 3 to 33 minutes. **That cycle is the
   revisit interval, not the latency a run sees:** a run that arrives at a random moment waits half of it on
   average and all of it at worst, and a per-tick worker has the same revisit interval at those N (31 minutes at
   N=10,000, derived above), so matching today's cost matches today's interval and gains nothing on that
   measure. **It rests on the per-tick row's warm pools**, whose cold cost is **UNMEASURED** and is higher than
   its warm cost at N=10,000 (revisits 31 minutes apart reconnect), so the matching cycle there would be shorter
   than stated. The flag stays what it is, an operator's choice.
3. **No bound is proposed by this note.** What would change this: a measurement of (1) on a database under load or
   with several workers at N >= 1,000; the owner chose that measurement (task `cleat-4712-burst-under-load`,
   2026-12-14). If it shows harm, the filer would be the owner of #3552, and the proposed shape is a gap with
   default 0, so a deployment opts in. This note does not propose a non-zero default.
4. **For whoever owns tenant scale on SQL Server:** by-pass reopens every tenant connection after its expiry — the
   5-minute lifetime is checked on reuse, so replacement lands on the first visit after expiry — about N / 300 s
   logins as an approximate upper-rate model (derived: 33 a second at N=10,000), with the **long-run cadence and
   the size of successive waves UNMEASURED**; a reopening pass runs 3 to 13 times slower than a warm one in the
   recorded cycles, none of it in the batch counter; and a session per tenant persists because by-pass keeps every
   pool in use. These are the first things this measurement turned up that are not estimates. A by-pass default at
   large N on SQL Server trades batches for logins and sessions, and the logins are measured here in two runs.

## 4. The shipped bound (cleat#4712, 2026-12-27)

The owner decided on 2026-12-27 to ship an option for each of the two findings in section 3, so the worker now has
`--idle-pass-chunk-gap` and `--idle-pass-period-per-tenant`. **Both default to `0`, which is the behaviour sections 1
and 2 measured**, and neither has any effect on MySQL, on a worker with no store factory, or with
`--claim-across-tenants=false` (a test pins each of those shapes: `TestTheNewFlagsDoNothingWithoutByPass`). Why the
defaults stay `0` is below; the flags are documented in `docs/reference/worker-config.md`.

**What was run.** Harness revision E (table at the top), PostgreSQL 17 (`postgres:17`, `max_connections=300`,
`pg_stat_statements`), a fresh container per session on ephemeral ports, one cell at a time, one worker, the same
machine as sections 1-3 **and heavily loaded by other sessions throughout: the load average read 26 to 114 while these
cells ran** (`uptime`, 2026-12-27 around 20:10 EST). Every wall time and every latency below is therefore a number for
that machine on that evening, and the pass wall at N=10,000 (115-122 s, against 18.9-19.2 s in section 1) is the proof.
Statement counts are the figures that do not move with load. Commands (rows are in
`idle-pass-burst-and-idle-cost-measured.rows.txt`, `run=pg-g1` and `run=pg-p1`):

    # cell A+B (gap), 2026-12-28T01:22Z to 02:01Z, 2,354 s
    TENANTSCALE_N=1000,10000 TENANTSCALE_GAPS=0,20ms TENANTSCALE_SKIP_IDLE=1 TENANTSCALE_RUN=pg-g1 \
      go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstPostgres -count=1 -v -timeout 90m
    # cell C (period), 2026-12-28T02:02Z to 02:27Z, 1,436 s
    TENANTSCALE_N=1000 TENANTSCALE_SKIP_BURST=1 TENANTSCALE_PASSES=2 TENANTSCALE_PER_TENANT=0,189ms TENANTSCALE_RUN=pg-p1 \
      go test -tags tenantscale ./cmd/cleat-worker/ -run TestTenantScaleBurstPostgres -count=1 -v -timeout 90m

### 4.1 The gap (cell A+B, MEASURED)

| | N=1,000, gap 0 | N=1,000, gap 20 ms | N=10,000, gap 0 | N=10,000, gap 20 ms |
|---|---|---|---|---|
| ticks in a whole pass | 63 | 63 | 626 | 626 |
| statements in a whole pass | 4,371-4,383 | 4,403-4,423 | 43,946-43,990 | 44,050-44,214 |
| gaps taken in a whole pass | 0 | 62 | 0 | 625 |
| gap slept, mean | - | 20.9 ms | - | 21.0-21.2 ms |
| wall for one pass | 3.8-4.5 s | 8.2-11.4 s | 115-122 s | 137-169 s |
| statements per second | 969-1,163 | 388-539 | 360-382 | 262-322 |
| one tick, p50 | 57-65 ms | 98-136 ms | 162-174 ms | 167-191 ms |

The first pass of each gapped arm (rep 1) is partial (60 of 63 ticks at N=1,000, 478 of 626 at N=10,000): the rotation
was left part-way by the previous arm's last paired window, and the harness does not realign it. Its statements are
excluded from the range above, and its row says `ticks=`.

- **The gap does what it is derived to do (MEASURED).** It was slept 62 and 625 times in a whole pass, at a mean of
  20.9-21.2 ms for a 20 ms request (the `time.Sleep` overshoot), and it lowers the statement rate: 388-539 against
  969-1,163 a second at N=1,000, and 262-322 against 360-382 at N=10,000. At N=10,000 the load on the machine had
  already slowed the ticks to about 170 ms, so a 20 ms gap is a small share of a tick there and the rate falls by
  17-31%; on the machine of section 1 (a tick of 22 ms) the same gap would roughly halve it (DERIVED: 1/22 ms against 1/42 ms).
- **The cost is the pass length (DERIVED, partly MEASURED).** The derived addition is 625 x 21 ms = 13.1 s at
  N=10,000. The measured whole-pass wall was 137-169 s against 115-122 s there, and 8.2-11.4 s against 3.8-4.5 s at N=1,000 (derived 1.3 s); the surplus is
  the ticks themselves getting slower between the arms (p50 57-65 to 98-136 ms at N=1,000) as other sessions' load moved,
  which this run cannot separate from the gap. Only the derived figure is a property of the flag.
- **Latency of other work under the burst: not shown either way (MEASURED, inconclusive).** Own-pool probe p99, burst
  against control, pooled: N=1,000 62.4 against 39.6 ms ungapped and 41.7 against 27.9 ms gapped; N=10,000 50.3 against
  44.6 ms ungapped and 58.2 against 81.8 ms gapped. The sign changes between arms and the per-window p99 ranges overlap
  (ungapped N=1,000 31.9-87.0 ms in burst windows, 29.9-51.1 in control; gapped 20.5-52.0 and 9.4-43.7), with controls
  alone spreading 9-34 ms across their windows under this load. The known-positive (12 CPU-bound queries) read an own-pool p99 of 351 ms to
  1,048 ms, so the probes can see contention at that size; they cannot see the burst's at this noise. **The pre-registered
  rule** (plan D2: the gapped arm's own-pool p99 under the control spread in every repeat at both N) **is not met**
  (gapped N=1,000 burst windows reach 52.0 ms against a control maximum of 43.7), and the experiment is not the one that
  could meet it anyway: an idle database shows no harm for a gap to remove (section 3, point 1). **The default stays 0.**
  Harm under load or from several workers is still UNMEASURED.
- **A lone busy tenant** is reached through the gaps (`TestALoneBusyTenantIsReachedThroughTheGaps`): a tick that
  finds work ends the pass and makes no wait, so a tenant in the last of three chunks is claimed after exactly two gaps.

### 4.2 The proportional period (cell C, MEASURED at N=1,000; N=10,000 DERIVED)

`--idle-pass-period-per-tenant=189ms` makes the by-pass sleep `max(--idle-pass-period, 189 ms x tenants)`: 189.2 s here,
because the worker lists 1,001 tenants (1,001 x 189 ms). Statements a second at N=1,000, by-pass at a 30 s flat period
against the same pass at the proportional period and against the per-tick cap of section 2 (one tick of 16 tenants every
3 s), over 2 cycles and a quiet window of the same length that read 0 statements:

| | statements a second | cycle | note |
|---|---|---|---|
| flat 30 s period | 106.5 | 40.8 and 42.2 s | 4,419 and 4,427 statements a cycle; the pass took 10.8 and 12.2 s on this loaded machine |
| `--idle-pass-period-per-tenant=189ms` | **22.3** | 200.0 and 195.3 s | 4,419 and 4,391 statements a cycle |
| per-tick cap, `pg-p1` (control for the flat arm) | 22.9 | | 1,460 statements in 20 ticks |
| per-tick cap, `pg-p1` (control for the proportional arm) | 23.5 | | 9,198 statements in 126 ticks |

- **It holds today's idle cost (MEASURED at N=1,000, PostgreSQL): 22.3 a second against a per-tick 22.9-23.5, 0.95-0.97
  of it,** and the flat 30 s arm is 4.5-4.7 times the cap here (5.8 times in section 2, whose pass took 1.3 s, not
  10.8: a longer pass on a loaded machine makes the flat arm's cycle longer and so its rate lower).
- **At N=10,000 it is DERIVED, not measured:** 43,340 statements in a pass over (19 + 1,890 s) is 22.7 a second, against
  a per-tick cap of 23.9. Two 1,890 s cycles plus equal quiet and per-tick windows take over 3 hours and were not run.
- **SQL Server was not run** (the optional cell D): the cells above took 63 minutes on a machine under load and SQL Server's
  emulated image would have been slower; the section 2 figures (4.6x at N=1,000, 23x at N=10,000) stand.
- **It does not fix a lone busy tenant on a dialect with no wake, and the flag says so.** The revisit interval of an idle
  tenant is 189 s at N=1,000 (63 ticks of 16 tenants x 3 s of the per-tick cap: a per-tick worker has the same
  one, section 3 point 2), against 30 s flat. What it does fix is the cost. The default stays `0`: today's cost is matched at
  the price of a revisit interval six times the flat one, which is an operator's trade. A suspended timer due more than 15
  minutes ahead, past the dispatch nudge horizon, is claimed up to one effective period late.
- **"Per-tenant claims flat" is what the option holds, not statements (D8).** Each tick also lists the tenants and claims
  sticky runs, so the total falls more slowly than N grows: (N + 2 x ceil(N/16)) calls a pass, asserted in
  `TestTheProportionalPeriodHoldsPerTenantClaimsFlat` (300 a second at N=1 against 112.6 at N=1,000 at 10 ms a tenant).

### 4.3 Not done

- **"Continue without a sleep only after a tick that found work."** A tick that finds work already resets the streak
  (`recordTick`), and continuing after an empty tick is the burst; inverting it ends a pass at its first empty chunk and
  starves the rest of the list. Not built.
- A non-zero default for either flag (4.1, 4.2); the gap under load or with several workers; N=10,000 and SQL Server for
  the proportional period (above).

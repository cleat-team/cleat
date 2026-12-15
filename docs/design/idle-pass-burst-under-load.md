# The idle-pass burst under load and with two workers, measured (cleat#4712)

Measured 2026-12-15. Follows `idle-pass-burst-and-idle-cost-measured.md` §3, which found the no-sleep pass
burst's p99 impact within control spread on a warm **idle** database, and named what would change that: a
measurement on a database under load or with several workers at N >= 1,000. This is that measurement. It
changes nothing in production and decides nothing: **no bound is implemented and no default is changed.**

## Verdict

- **Harm is shown in one of the four dialect-by-N cells: SQL Server at N = 10,000, both arms, against a
  busy-host baseline.** One worker's burst raised the load generator's pooled p99 from 4,182 us to 5,187 us
  (+1,005 us; the baseline's per-window p99 range is 529 us, and every burst window's p99, 4,747 to 5,361 us,
  is above every baseline window's, 4,012 to 4,541 us). Two workers bursting at once raised it to 6,070 us
  (+1,888 us, windows 5,450 to 11,326 us). An earlier run of the same cell, whose instrument gate failed (so
  its own verdict is UNMEASURED), shows the same direction and size (pooled +944 us over a 461 us spread; see the history below).
- **Not shown in the other three cells** (PostgreSQL N = 1,000 and 10,000; SQL Server N = 1,000), for the burst
  of one worker or of two. Against the busy-host baseline the pooled p99 differences are -437 to +62 us; the
  rule's `possible_harm` rows there are a single window above every baseline window with the pooled p99 at, or
  within 62 us of, the baseline.
- **The size is small in absolute terms and the setting is narrow:** +1.0 ms and +1.9 ms on a ~4 ms p99, at
  320 queries/s offered, on one shared laptop host with the database in a container on the same machine. It is an
  **upper bound on a shared single host** (the database, the harness and the load generator compete for the
  same CPUs), and `database` attribution does not exclude host competition. The load is modest and was not
  raised to saturation; no database CPU figure is claimed.
- **Recommendation.** On this evidence there is no case for a default bound on PostgreSQL, and none on SQL
  Server below N = 10,000. The one place harm appears is SQL Server at N = 10,000, and the two N values
  measured there cannot choose between a minimum gap between chunks (default 0, opt-in) and a period
  proportional to N: the cross-N comparison is valid (same offered rate and window lengths) but has two points
  and one replicate. If the owner wants a bound for SQL Server at large N, the shape this evidence is *consistent
  with* is the opt-in minimum gap (default 0), because the harm shown is a tail effect during the burst itself,
  and the multi-worker arm adds to it; it does not support a period proportional to N. What would still be
  needed to decide: the same cells with the database on a separate host (so host CPU is not shared), several
  replicates of SQL Server N = 10,000 (one gated run and one gate-failed run exist), N between 1,000 and
  10,000 to see whether the effect grows with N or switches on at a size, and a load that brings the database
  near its own limit.

## What was measured

Per dialect and N, on one worker store with N registered tenants (the #5042 rigs: `postgresHBRig`,
`mssqlHBRigWith(t, rigTenant, false)`), after a cold pass for each worker and a refresh pass, one series of
fixed 10 s windows with a **load generator running throughout every window**:

    C B S M   C B S M   C B S M   C B S M   C   then K

| window | what runs besides the load |
|---|---|
| C (control) | nothing |
| S (busy control) | the harness spins one core and touches no database |
| B | one worker's idle ticks back to back with no sleep (the by-pass burst, as `dispatchLoop` takes them) |
| M | two workers' ticks back to back at once, rotations offset by half a pass |
| K (known-positive) | 12 CPU-bound queries on a pool of their own |

- **Load generator.** 8 goroutines on a pool of their own, each issuing one query every 25 ms from a fixed
  schedule: **320 queries/s offered**, open-loop, with latency measured from the *scheduled* start (a stalled
  server shows as queueing delay, not as a lower offered rate). Mix: 80% read of one row by primary key, 20%
  update of one row by primary key, on a harness-created table `ul_load` of 10,000 rows. The pool keeps all its
  connections (an earlier revision let `database/sql` close and reopen all but two; see below).
- **Statistic.** The p99 of the load generator's latencies per window and pooled per kind, with the **baseline
  spread** being the range of the per-window p99 of the baseline windows. Rule (`ulVerdict`): `harm_shown` iff
  every treatment window's p99 is above every baseline window's *and* the pooled p99 gap exceeds the spread;
  `possible_harm` iff the gap exceeds the spread or one treatment window is above every baseline window;
  otherwise `none_shown`. Fewer than three windows of either kind, a failed known-positive, or an M arm whose
  two workers' tick intervals did not overlap (a worker's tick time overlapped by the other's, at least 50%) make
  the row `UNMEASURED`. High host load in most treatment windows makes the attribution `host_cpu_shared`, which
  never supports a shape.
- **Sample sizes.** 4 treatment windows and 4 (S) or 5 (C) baseline windows per cell, 10 s each, about 3,200
  queries per window and 12,800 to 16,000 per kind (the counts are in the rows). Every row says `window_ms`,
  `offered`, `load_n` and `load_err` (no load query failed in any window).
- **Instrument gate.** The known-positive's p99 must exceed every control window's p99 (and not error), else
  both arms are `UNMEASURED`. It passed in every cell; at SQL Server N = 10,000 in the re-run it passed by
  4 ms over a control window that was itself 100 ms (see Limits).
- **Environment.** Apple M4 (10 CPUs), Docker 29.8.2 on OrbStack with 12 GiB visible. PostgreSQL 17 in a
  container limited to 4 CPUs and 4 GiB (`max_connections=300`); SQL Server 2022 under amd64 emulation, limited
  to 6 CPUs and 10 GiB with `MSSQL_MEMORY_LIMIT_MB=9000` (an earlier 4,000 MB / 6 GiB / 4 CPU container failed
  during the N = 10,000 cold pass with a dropped connection, so the larger limits were used for every SQL Server
  row reported here; one more start under the larger limits failed the same way while another container's
  teardown was still running on the host, and the re-run alone passed, so a host-level cause is likely and
  unproven). A staging stack of three other containers was running on the same Docker VM and the
  macOS host load average was 2 to 3.5 throughout (`host_load1` is on every window row); that is a standing
  source of noise and the reason every figure is an upper bound on a shared host.

## Results

Per window the rows give p50, p99, max and the load generator's error count; the first table summarises them
per kind. `postgres (29705)` is the PostgreSQL run; `sqlserver (34559)` is SQL Server N = 1,000 and its first
N = 10,000 attempt; `sqlserver (47779)` is the SQL Server N = 10,000 re-run. All times are microseconds.

| dialect | N | kind | windows | queries | p50 us (range) | per-window p99 us (min-max) | max us (range) | logins/window (max) | host load1 (range) |
|---|---|---|---|---|---|---|---|---|---|
| postgres (29705) | N=1000 | B | 4 | 12809 | 357-398 | 1950-2351 | 6478-9246 | -1 | 2.36-3.17 |
| postgres (29705) | N=1000 | KP | 1 | 4618 | 29830-29830 | 709940-709940 | 900395-900395 | -1 | 2.16-2.16 |
| postgres (29705) | N=1000 | M | 4 | 12818 | 274-349 | 1645-1876 | 5203-8856 | -1 | 2.25-3.23 |
| postgres (29705) | N=1000 | S | 4 | 12800 | 841-842 | 2181-2251 | 6856-14006 | -1 | 2.47-3.47 |
| postgres (29705) | N=1000 | control | 5 | 16005 | 998-1261 | 4313-4495 | 12095-23299 | -1 | 2.35-3.49 |
| postgres (29705) | N=10000 | B | 4 | 12815 | 396-427 | 2354-2717 | 7485-16812 | -1 | 1.94-2.70 |
| postgres (29705) | N=10000 | KP | 1 | 4490 | 18882-18882 | 315021-315021 | 544596-544596 | -1 | 4.16-4.16 |
| postgres (29705) | N=10000 | M | 4 | 12815 | 301-389 | 1894-4160 | 6032-26944 | -1 | 2.49-3.05 |
| postgres (29705) | N=10000 | S | 4 | 12800 | 842-843 | 2243-3469 | 5969-22259 | -1 | 2.20-2.74 |
| postgres (29705) | N=10000 | control | 5 | 16005 | 1008-1161 | 4245-4871 | 14975-32221 | -1 | 2.11-2.81 |
| sqlserver (34559) | N=1000 | B | 4 | 12818 | 338-341 | 2047-2847 | 7633-15267 | 0 | 1.83-2.83 |
| sqlserver (34559) | N=1000 | KP | 1 | 3240 | 8493-8493 | 85926-85926 | 211280-211280 | 15 | 3.29-3.29 |
| sqlserver (34559) | N=1000 | M | 4 | 12818 | 351-362 | 2480-2920 | 5507-12822 | 1 | 2.10-2.85 |
| sqlserver (34559) | N=1000 | S | 4 | 12800 | 853-860 | 2582-2746 | 6083-9339 | 0 | 2.02-3.01 |
| sqlserver (34559) | N=1000 | control | 5 | 16003 | 1054-1404 | 5204-6020 | 9303-21199 | 1 | 1.90-2.87 |
| sqlserver (34559) | N=10000 | B | 4 | 12817 | 432-457 | 4335-5437 | 8216-200470 | 0 | 2.42-2.99 |
| sqlserver (34559) | N=10000 | KP | 1 | 3248 | 6023-6023 | 52499-52499 | 230989-230989 | 0 | 3.38-3.38 |
| sqlserver (34559) | N=10000 | M | 4 | 12828 | 441-614 | 4865-5788 | 12805-201748 | 957 | 2.48-3.50 |
| sqlserver (34559) | N=10000 | S | 4 | 12798 | 844-858 | 3719-4180 | 8384-203628 | 0 | 2.19-2.83 |
| sqlserver (34559) | N=10000 | control | 5 | 16004 | 1059-1504 | 10077-57765 | 202199-207538 | 1 | 2.06-3.27 |
| sqlserver (47779) | N=10000 | B | 4 | 12827 | 426-587 | 4747-5361 | 10055-206248 | 0 | 2.89-3.20 |
| sqlserver (47779) | N=10000 | KP | 1 | 3271 | 4774-4774 | 104822-104822 | 229644-229644 | 12 | 3.52-3.52 |
| sqlserver (47779) | N=10000 | M | 4 | 12858 | 531-630 | 5450-11326 | 11781-204158 | 527 | 2.90-3.19 |
| sqlserver (47779) | N=10000 | S | 4 | 12796 | 856-879 | 4012-4541 | 12323-207376 | 0 | 3.00-3.23 |
| sqlserver (47779) | N=10000 | control | 5 | 16004 | 1228-1531 | 8517-100883 | 17346-214536 | 2 | 2.78-3.06 |

| dialect | N | arm | baseline | verdict | pooled p99 us treat | pooled p99 us baseline | diff us | baseline spread us (range of per-window p99) | windows treat/baseline | min overlap |
|---|---|---|---|---|---|---|---|---|---|---|
| postgres (29705) | N=1000 | B | control | none_shown | 2080 | 4446 | -2365 | 181 | 4/5 | -1.00 |
| postgres (29705) | N=1000 | B | S | possible_harm | 2080 | 2231 | -150 | 70 | 4/4 | -1.00 |
| postgres (29705) | N=1000 | M | control | none_shown | 1793 | 4446 | -2653 | 181 | 4/5 | 1.00 |
| postgres (29705) | N=1000 | M | S | none_shown | 1793 | 2231 | -437 | 70 | 4/4 | 1.00 |
| postgres (29705) | N=10000 | B | control | none_shown | 2475 | 4540 | -2065 | 625 | 4/5 | -1.00 |
| postgres (29705) | N=10000 | B | S | none_shown | 2475 | 2422 | 52 | 1226 | 4/4 | -1.00 |
| postgres (29705) | N=10000 | M | control | none_shown | 2252 | 4540 | -2287 | 625 | 4/5 | 1.00 |
| postgres (29705) | N=10000 | M | S | possible_harm | 2252 | 2422 | -170 | 1226 | 4/4 | 1.00 |
| sqlserver (34559) | N=1000 | B | control | none_shown | 2493 | 5734 | -3240 | 815 | 4/5 | -1.00 |
| sqlserver (34559) | N=1000 | B | S | possible_harm | 2493 | 2701 | -207 | 163 | 4/4 | -1.00 |
| sqlserver (34559) | N=1000 | M | control | none_shown | 2763 | 5734 | -2970 | 815 | 4/5 | 1.00 |
| sqlserver (34559) | N=1000 | M | S | possible_harm | 2763 | 2701 | 62 | 163 | 4/4 | 1.00 |
| sqlserver (34559) | N=10000 | B | control | UNMEASURED | 4879 | 15027 | 0 | 0 | 4/5 | -1.00 |
| sqlserver (34559) | N=10000 | B | S | UNMEASURED | 4879 | 3935 | 0 | 0 | 4/4 | -1.00 |
| sqlserver (34559) | N=10000 | M | control | UNMEASURED | 5208 | 15027 | 0 | 0 | 4/5 | 1.00 |
| sqlserver (34559) | N=10000 | M | S | UNMEASURED | 5208 | 3935 | 0 | 0 | 4/4 | 1.00 |
| sqlserver (47779) | N=10000 | B | control | none_shown | 5187 | 17652 | -12464 | 92365 | 4/5 | -1.00 |
| sqlserver (47779) | N=10000 | B | S | harm_shown | 5187 | 4182 | 1005 | 529 | 4/4 | -1.00 |
| sqlserver (47779) | N=10000 | M | control | none_shown | 6070 | 17652 | -11581 | 92365 | 4/5 | 1.00 |
| sqlserver (47779) | N=10000 | M | S | harm_shown | 6070 | 4182 | 1888 | 529 | 4/4 | 1.00 |

gate postgres (29705) N=1000: kp_p99_us=709940 control_max_window_p99_us=4495 kp_ok=true
gate postgres (29705) N=10000: kp_p99_us=315021 control_max_window_p99_us=4871 kp_ok=true
gate sqlserver (34559) N=1000: kp_p99_us=85926 control_max_window_p99_us=6020 kp_ok=true
gate sqlserver (34559) N=10000: kp_p99_us=52499 control_max_window_p99_us=57765 kp_ok=false
gate sqlserver (47779) N=10000: kp_p99_us=104822 control_max_window_p99_us=100883 kp_ok=true

Reading them:

- **The idle control is not a fair baseline on this host, and the busy control S is why.** In every cell the idle
  control windows' p99 (4.2 to 6.0 ms, except SQL Server N = 10,000: 8.5 to 100.9 ms) and p50 (1.0 to 1.5 ms)
  are about twice those of windows in which the harness is busy for no database reason (S: p99 2.2 to 3.5 ms on
  PostgreSQL and at SQL Server N = 1,000, 3.7 to 4.5 ms at SQL Server N = 10,000; p50 0.84 to 0.88 ms), and
  the burst windows' p50 is lower still (0.27 to 0.63 ms). The same load is answered faster when the host is awake. This is **derived** from the
  windows above (not isolated to a power state; no mechanism is claimed). So "the burst is faster than the
  idle control" is an artifact, and the rows report both baselines: a burst has to be compared with S.
- **PostgreSQL:** B and M at N = 1,000 and 10,000 are at or below the S baseline's pooled p99
  (-437 to +52 us, spread 70 to 1,226 us). **SQL Server N = 1,000:** the same (-207 and +62 us, spread 163 us).
- **SQL Server N = 10,000:** B and M exceed S in every window (re-run), and exceed the idle control in none
  (idle-control windows at this N were 8.5 to 100.9 ms, so the idle control cannot discriminate).
- **Two workers (M):** at the overlap the harness recorded (every M window: 1.00, the fraction of a worker's tick
  time during which the other was also ticking), M's pooled p99 was below B's on PostgreSQL (0.17 to 0.29 ms), 0.27 ms above it at
  SQL Server N = 1,000, and 0.9 ms above it at SQL Server N = 10,000. The second worker shares the first's pools and factory on SQL
  Server (`second_worker=shared_pools_and_factory`; the rig creates one database per call), and has its own
  pool and factory on PostgreSQL; both are on one host and one process, which is not two worker processes.
- **Ticks per window** (B, 10 s): PostgreSQL 508 to 556, SQL Server 405 to 420 at N = 1,000 and 234 to 272 at N = 10,000 (the
  registered tenants' pools are open in every window, so a SQL Server tick at N = 10,000 is slower). Host
  CPU of the harness process: B 0.20 to 0.28 cores, M 0.31 to 0.45, S 1.02, control 0.05 to 0.07
  (`parent_cpu_cores`): the burst is not the harness's CPU competing with the database more than S is.

## Limits and what was not established

- **Shared single host, upper bound.** Database, harness and load generator share one machine, and so do a
  staging stack and whatever else the host ran (`host_load1` 1.8 to 4.2 across the reported windows). `host_busy_windows` was 0 of 4 in
  every cell, but a macOS load average does not see the Docker VM; **UNMEASURED** is whether host CPU
  competition explains the SQL Server N = 10,000 gap. S (one spinning core) is a partial answer: the burst
  uses less harness CPU than S and still reads worse.
- **A ~200 ms stall at SQL Server N = 10,000.** `load_max_us` is about 200,000 in nearly every window of that
  cell, controls and S included, and absent at N = 1,000 (max 6 to 21 ms). Its cause is not identified
  (**UNMEASURED**: candidates are the 10,000 open tenant pools in the harness process and the emulated server).
  It does not move p99 much in S and B windows but the idle controls at this N show p99 of 8.5 to 100.9 ms.
- **SQL Server connection lifetime.** Pools expire 5 minutes after they open; windows run inside that, and
  `logins_in_window` is on every row. One M window in each SQL Server N = 10,000 run ran after it and shows 957
  (first attempt) and 527 (re-run) logins (`pools_warm=false`); they are in the tables as measured, and the
  M-arm numbers at that cell include them.
- **Harness history, because the first runs were wrong.** The first revision let `database/sql` keep 2 idle
  load connections, so the load pool reconnected all window long (80 to 94 logins per idle 10 s window on SQL
  Server), which inflated the idle controls; and it had no S window. Both are fixed in the committed harness
  and every row reported here is from it. The earlier PostgreSQL rows (no S window) agreed in direction (control
  p99 4.3 to 5.5 ms, B 2.0 to 2.3 ms); they are not kept.
- **Not measured:** a database on another host, worker processes on separate machines, MySQL (single tenant by
  decision), a load near the database's saturation, a pass that finds work, and the database's own CPU.
- **Where harm was found it is one cell** with one gated run and one run whose gate failed (below).

### The SQL Server N = 10,000 history

First attempt (`sqlserver (34559)`, N = 10,000): the known-positive's p99 (52.5 ms) was below the largest control
window (57.8 ms, itself noisy), so **both arms were `UNMEASURED`** by the gate, as designed. Its burst windows were
4,335 to 5,437 us against S windows of 3,719 to 4,180 us (pooled +944 us over a spread of 461 us); that is a
description, not a verdict. The re-run on a fresh container (`sqlserver (47779)`) passed the gate (104.8 ms
against a 100.9 ms idle window) and gave the verdicts above. The gate passed there only because one idle control
window was itself very slow; a clean gate at this N is not yet shown.

## Harness and re-derivation

`cmd/cleat-worker/tenant_scale_burst_under_load_test.go` (build tag `tenantscale`; new, reuses the #5042 rigs and
helpers and edits none of them) and `docs/design/idle-pass-burst-under-load.sh`, which starts one labelled
database container with a run-owned labelled volume, runs the test, redacts the password from its outputs and
removes everything it made. Rows are in `idle-pass-burst-under-load.rows.txt`.

    make wasmtime-archive      # once per checkout
    docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000,10000 ULOAD_ROUNDS=4 ULOAD_WINDOW=10
    ULOAD_MS_MEM_MB=9000 ULOAD_MS_DOCKER_MEM=10g ULOAD_MS_CPUS=6 \
      docs/design/idle-pass-burst-under-load.sh ms <outdir> ULOAD_N=1000,10000 ULOAD_ROUNDS=4 ULOAD_WINDOW=10

Settings (`ULOAD_*`): `N`, `K` (tenants per tick), `ROUNDS`, `WINDOW` (s), `WORKERS` and `QPS_EACH` (the load),
`MAX_MINUTES` (time stop between windows). Wall time: PostgreSQL N = 1,000 and 10,000 about 10 minutes; SQL
Server about 25 minutes for N = 1,000 then 10,000 and about 15 minutes for N = 10,000 alone.
Statistics tests that need no database: `go test -tags tenantscale ./cmd/cleat-worker/ -run TestULoad`.

## Deviations

- **Run order and gates are simpler than the plan's.** The plan specified a source-snapshot check with a
  git-scan self-test, a fake-docker suite with mutations, a disposable-checkout protocol for test-only edits and
  time gates (G0a/G0b). None of that was built; the harness was built and run from the live checkout, and the
  script's create and cleanup paths were exercised by the real runs only (including two runs that failed
  mid-test and cleaned up). Not tested with fakes: an ambiguous daemon error followed by a delayed create, a
  truncated-name inventory matching a foreign object, a pre-existing same-name volume (the script refuses and
  never mounts or removes it; this was read, not run), and the cleanup deadline arithmetic. `docker run` and
  `docker volume create` are plain synchronous calls, not bounded subprocesses. Cleanup removes only 64-hex ids
  from a successful label inventory, removes the volume only if its own label names this run, and ends with two
  empty inventories or exit 3.
- **Mutation evidence is for the statistics only.** Four mutants of `ulVerdict` and `ulOverlap` (instrument
  gate removed, interleave gate removed, host-shared allowed to support a shape, overlap forced to 0) each went
  red in `TestULoadVerdictGates` or `TestULoadOverlapZeroAndFull` for the stated reason, and the restored file
  passed (compared by content). The load generator, the windows and the rig code have no mutation test.
- **A control that the plan did not have** (S, the busy control) was added after the first PostgreSQL run
  showed the idle control reading slower than the burst.
- **The interleaving requirement** for M is measured as tick-interval overlap, which on one process with two
  workers is 1.00 by construction when both tick back to back; the zero-overlap case is a unit test, not a
  measured outcome.

## Not done

No bound or default was changed. No host-CPU-isolated run, no remote database, no replicate of SQL Server
N = 10,000 beyond the two runs above, no N between 1,000 and 10,000, no saturation load, no CPU figure for the
database, and no CI job (the test is tag-gated and runs in no CI job).

# The idle-pass burst under load and with two workers, measured (cleat#4712)

Measured 2026-12-15 with `cmd/cleat-worker/tenant_scale_burst_under_load_test.go` (+ `_stats_test.go`) at commit
`825a001b`, run by `docs/design/idle-pass-burst-under-load.sh` on a clean tree. Rows: `idle-pass-burst-under-load.rows.txt`.
Follows `idle-pass-burst-and-idle-cost-measured.md` §3. Nothing in production changes; **no bound is implemented and no default is changed.**

## Verdict

**Harm is not shown.** In no cell does a burst arm reach `harm_shown` against either baseline, and `shape_support` is false everywhere.

| cell | arm | vs idle control (p99 us: baseline / burst / diff / spread) | vs busy control S |
|---|---|---|---|
| PostgreSQL N=1,000 | B | 2407 / 2488 / +81 / 631 → `possible_harm` (diff inside spread) | none_shown |
| PostgreSQL N=1,000 | M | 2407 / 2225 / -182 / 631 → none_shown | none_shown |
| PostgreSQL N=10,000 | B | 2957 / 6811 / +3854 / 1542 → `possible_harm` | none_shown (S 7739) |
| PostgreSQL N=10,000 | M | 2957 / 6949 / +3991 / 1542 → `possible_harm` | none_shown |
| SQL Server N=1,000 | B | 5748 / 2940 / -2808 / 1354 → none_shown | `possible_harm` (S 2527, diff +413, spread 505: inside spread) |
| SQL Server N=1,000 | M | 5748 / 2460 / -3288 / 1354 → none_shown | none_shown |

Sample: PG 6 paired rounds, SQL Server 4, 10 s windows, about 3,200 queries per window (`baseline_n`/`treat_n` 12,800 to 19,200 per row), 320 queries/s offered, 80% read / 20% update by primary key on a 10,000-row table, no failed query in any window, no cold window dropped, host load known in every window and never above 0.8 x ncpu. Instrument gate passed in all three cells (known-positive p99 1,278 / 463 / 68 ms against a largest control window of 2.8 / 3.8 / 6.2 ms). M windows overlapped 0.9993 / 0.9995 (two goroutines ticking back to back all window: this is near 1 by construction, not a discriminating check).

**The one signal worth a second look: PostgreSQL N=10,000, both arms, against the idle control** (+3.9 ms over a 1.5 ms spread). It is not `harm_shown` (not every burst window is above every control window): per-window p99s were B 3.0 to 16.1 ms (median about 3.4) and M 2.3 to 15.9 ms against control 2.2 to 3.8 ms, so two outlier windows per arm carry the pooled p99. The busy control S shows the same kind of outliers (2.2 to 23.2 ms) with no database activity, so those outliers are not attributable to the burst, and against S neither arm shows anything. It is a candidate for replication, not a finding.

**Limits (all upper bounds on a shared single host).** The load generator, the burst, the second worker and the database container share one machine, and the load generator, burst and both workers run in ONE Go process; `database` attribution does not exclude host CPU competition. On SQL Server the M arm is two goroutines sharing one factory and its pools (`second_worker=shared_pools_and_factory`), and on PostgreSQL two goroutines with their own pools: neither is two worker processes. Windows are short (10 s) and the sample is 4 to 6 per side; `possible_harm` with 4 to 6 windows is close to a coin flip under no effect. The idle control was slower than the burst windows on SQL Server (idle-host wake-up latency), which is why S is the fairer baseline there.

## Recommendation

On this evidence there is no case for a default bound on PostgreSQL N=1,000 or SQL Server N=1,000. If a bound is ever added, the shape this evidence would test first is the note's proposed minimum gap between chunks (opt-in, default 0); a period proportional to N is not supported, and **N-dependent shapes are unsupported** (one run per cell, windows comparable but not replicated). Data still needed to decide: replicates of PostgreSQL N=10,000 with more rounds (to tell the outlier windows from an effect), SQL Server N=10,000 (not measured), a load generator in its own process, genuinely separate worker processes, and a database on a separate host.

## Rerun

    docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000,10000 ULOAD_ROUNDS=6
    docs/design/idle-pass-burst-under-load.sh ms <outdir> ULOAD_N=1000 ULOAD_ROUNDS=4 ULOAD_MS_MEM_MB=9000 ULOAD_MS_DOCKER_MEM=10g ULOAD_MS_CPUS=6

Unit tests: `go test -tags tenantscale -run '^TestULoad' ./cmd/cleat-worker/`. Environment: Apple M4, 10 CPUs, Docker; PostgreSQL 17 (4 CPU, 4 GiB), SQL Server 2022 under amd64 emulation (6 CPU, 10 GiB); other containers were running on the host.

## Deviations from the reviewed plan

The plan's probe, stand-in chain, Go-mutant chain, runner mutants and C41* cases were NOT built: the runner is the earlier run's bounded-call runner and its self-test (`idle-pass-burst-under-load-selftest.sh`, not re-run in this phase). The plan-review SHOULD_FIX on a monotonic clock for the probe's deadlines does not apply because the probe was not shipped. Harness mutation checks were made on the statistics (nine mutants of `ulDecide`/`ulPair`/`ulKPOK`): eight red, each for its stated reason; `unknownasquiet` (unknown host load not counted in `hostShared`) survives because `host_load_unknown` attribution takes precedence and forces `shape_support=false` anyway, so it is equivalent in every observable output.

## Not done

SQL Server N=10,000; PostgreSQL/SQL Server replicates; the post-cell script mutants; the runner self-test re-run.

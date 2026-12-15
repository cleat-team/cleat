# The idle-pass burst under load and with two workers, measured (cleat#4712)

Measured 2026-12-15 with `cmd/cleat-worker/tenant_scale_burst_under_load_test.go` (+ `_stats_test.go`), run by
`docs/design/idle-pass-burst-under-load.sh` on a clean tree at commit `4dbebd7a` (each run's first row in
`idle-pass-burst-under-load.rows.txt` records the fingerprint before and after, `dirty=0`, `final=ok`, and the
image ID). Follows `idle-pass-burst-and-idle-cost-measured.md` §3. Nothing in production changes; **no bound is
implemented and no default is changed.**

## Verdict

**Harm is not shown.** In no cell does a burst arm reach `harm_shown` against either baseline, and `shape_support` is
false everywhere. Where a cell is clean (N=1,000, both dialects) the burst arms were not slower than a host that is busy
for no database reason; where it is not clean (PostgreSQL N=10,000) the measurement cannot separate a burst effect from
host load.

| cell | arm | vs idle control (p99 us: baseline / burst / diff / spread) | vs busy control S |
|---|---|---|---|
| PostgreSQL N=1,000 | B | 4443 / 1987 / -2456 / 1189 → none_shown | 2188 / 1987 / -201 / 109 → none_shown |
| PostgreSQL N=1,000 | M | 4443 / 1711 / -2732 / 1189 → none_shown | 2188 / 1711 / -477 / 109 → none_shown |
| PostgreSQL N=10,000 | B | 125636 / 309188 / +183551 / 419972 → `possible_harm` | 8606 / 309188 / +300581 / 34845 → `possible_harm` |
| PostgreSQL N=10,000 | M | 125636 / 8566 / -117070 / 419972 → none_shown | 8606 / 8566 / -39 / 34845 → `possible_harm` |
| SQL Server N=1,000 | B | 4295 / 2566 / -1729 / 756 → none_shown | 2597 / 2566 / -31 / 285 → `possible_harm` |
| SQL Server N=1,000 | M (5 pairs) | 4345 / 2569 / -1776 / 690 → none_shown | 2638 / 2569 / -68 / 205 → none_shown |

Every cell: 6 paired rounds of 10 s windows (SQL Server M: 5, one M window was cold, see below), 3,200 queries per
window, 320 queries/s offered, 80% read / 20% update by primary key on a 10,000-row table, no failed query in any window.
Instrument gate (known-positive p99 against the largest warm control window): PostgreSQL N=1,000 4,183,867 µs against
5,198; PostgreSQL N=10,000 4,380,489 against 422,957; SQL Server N=1,000 202,450 against 4,490. The arm labels: B is one
worker ticking back to back, M two workers ticking back to back at once, S a window with the harness spinning one core
and touching no database.

**What the `possible_harm` rows are.** Each is a row where the pooled gap sits inside the control spread but one burst
window is above every baseline window. Under no effect that happens by chance about half the time with 4 to 6 windows a
side, so these rows carry almost no information.

* **PostgreSQL N=10,000** is dominated by host load, not by the burst. Over this cell the host's 1-minute load average
  rose from 2.3 to 20.7 on a 10-CPU machine (7 of its 26 windows were above 0.8 × ncpu = 8.0: B round 4, B/M/S/control
  round 5, the trailing control and the known-positive). The B pooled p99 of 309 ms is driven by one window (round 4, p99 520 ms, host
  load 9.4); the idle control has a 423 ms window (round 1, load 4.8) and S a 37 ms window with no database activity.
  Those outliers are **not distinguishable from** host noise: the S windows show that the host produces such outliers
  without database activity, which says nothing about whether the B and M outliers have the same cause. And S's own
  spread at this N is 35 ms, so "none_shown against S" is uninformative at that spread. In the quiet part of the series
  (rounds 0 to 3, host load 2 to 5) the per-window p99s were B 1.8 / 11.6 / 4.0 / 2.8 ms, M 1.8 / 2.4 / 2.5 / 2.1 ms and
  control 4.1 / 423 / 3.2 / 3.5 ms. An earlier run of the same cell, with an earlier revision of the harness (its rows are not kept),
  read B and M +3.9 ms above the idle control, also from two outlier windows per arm, and also with S showing outliers. Two runs,
  different outlier windows each time, no run in which every burst window is above every control window: a candidate
  for replication on a quiet host, not a finding.
* **SQL Server N=1,000, B against S**: the burst's pooled p99 is 31 µs below S's, and one B window (3,039 µs) is above S's
  largest (2,764 µs), which is all `possible_harm` means here.
* **The first SQL Server run in this series** failed its instrument gate and is not used: a trailing control window had a
  684 ms p99 (a host stall) above the known-positive's 156 ms, so both arms were `UNMEASURED`, as the gate requires. The
  rows above are the rerun.

**M windows.** The two workers' tick intervals are published per M window (`ticks` rows), and an M window counts only
when at least half of one worker's tick time overlapped a tick of the other (`m_eligible_rule` on each verdict row).
That overlap reads 0.999 in every cell because two goroutines ticking back to back all window overlap by construction:
it is a precondition check, not a discriminating one. A stronger test is a pass boundary in both workers within the
window; `m_pairs_pass_end_both` counts those among the kept M windows: **6 of 6** at PostgreSQL N=1,000, **3 of 6** at
PostgreSQL N=10,000 (a pass is N/k = 625 ticks at k=16 there, so a 10 s window holds 0 or 1 pass boundary per worker) and
**5 of 5** on SQL Server. M at PostgreSQL N=10,000 therefore qualifies from tick overlap in all six windows, with a pass
boundary in both workers in three of them. On SQL Server the M arm is two goroutines on one factory and its per-tenant
pools (`second_worker=shared_pools_and_factory`, carried on every verdict row); on PostgreSQL two goroutines each with a
pool of its own. Neither is two worker processes.

**The idle control is biased towards "no harm".** On both dialects the idle control (nothing running but the load
generator) answers the load slower than the windows that have something running: PostgreSQL N=1,000 control p50 1.19 to
1.25 ms against B 0.37 to 0.40 ms and M 0.27 to 0.35 ms (round 0: control p99 5,198 µs against B 2,116 and M 1,665), SQL
Server control p50 0.96 to 1.06 ms against B 0.33 to 0.36 ms. An idle host wakes slowly. So a burst arm reads better than
the idle control by an amount that is not the burst's doing. That bias favours "no harm" against the idle control. S is
not neutral either: S p50 is 0.84 ms (PostgreSQL N=1,000) and 0.86 ms (SQL Server) against B 0.37 to 0.40 and 0.33 to
0.36 ms, and the burst's p99 already reads below S (-201 µs and -31 µs), so neither baseline holds database warmth
constant, and the rows do not show S to be the fairer one. It bears on how to read the PostgreSQL N=10,000 rows: the +184 ms against the idle
control there compares windows that differ for reasons other than the burst.

**What the instrument could and could not have shown.** `harm_shown` needs every burst window's p99 above every baseline
window's and the pooled gap above the baseline spread, with 6 windows a side. The spread is a decision threshold, not a
guarantee: the smallest effect that could have been shown is **at least the spread, and larger by the warming offset**
above (the burst arms read lower for reasons other than the burst, and an effect has to overcome that offset as well as
clear the spread in the pooled percentile and pass the attribution gates). The spread at N=1,000 is about 0.1 to 0.3 ms
against S (109 µs PostgreSQL, 285 µs SQL Server) and 0.7 to 1.2 ms against the idle control, so an effect well above
those could have been shown, and one below them plus the offset could not be excluded. At PostgreSQL N=10,000 in this run the spread is 35 ms against S and 420 ms against the idle
control, so a 1 to 10 ms effect there could not have been shown at all. The known-positive (a p99 of 0.2 to 4.4 s) shows
only that a gross effect is detected. Windows are 10 s and the sample is 5 to 6 per side.

Coverage limit of the runner: it signals one pid, so a TERM during the `go test -c` compile may leave compiler children
running for a short time. Cleanup of the container and volume is unaffected. The generated `.wasmtime` files are
fingerprinted by content hash; an edit made and reverted entirely inside the compile window is not seen.

## Limits (all upper bounds on a shared single host)

The load generator, the burst, the second worker and the database container share one machine, and the load generator,
the burst and both workers run in ONE Go process; `database` attribution does not exclude host CPU competition. Other
containers were running on the host throughout, and the host load average was not controlled. The PostgreSQL N=10,000
cell shows what that costs. Windows are short (10 s). Host load was recorded for every window and was above 0.8 × ncpu in
no N=1,000 window; it was above it in 7 windows of the PostgreSQL N=10,000 cell (above), which is why that cell's verdict
rows carry non-zero `treat_busy_windows` / `base_busy_windows`.

## Recommendation

On this evidence there is no case for a default bound at N=1,000 on PostgreSQL or SQL Server: the burst arms were not
slower than a busy control by more than the control's own spread (0.1 to 0.3 ms) there. Nothing about N=10,000 can be
concluded: the PostgreSQL cell is noise-limited, and SQL Server N=10,000 was not measured. If a bound is ever added, the
shape the earlier note already proposed (a minimum gap between chunks, opt-in, default 0) is the one to test; nothing here
favours it (`shape_support=false` in every cell), a period proportional to N is not supported, and **N-dependent shapes
are unsupported** (one run per cell, no replicates). Data still needed to decide: PostgreSQL N=10,000 replicated on a
host quiet enough that no window is above 0.8 × ncpu, with more rounds; SQL Server N=10,000; a load generator in its own
process; genuinely separate worker processes; a database on a separate host.

## Rerun

    test ! -e "$ULOAD_DISK_MARKER" && make wasmtime-archive     # once per checkout
    docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000,10000 ULOAD_ROUNDS=6
    docs/design/idle-pass-burst-under-load.sh ms <outdir> ULOAD_N=1000 ULOAD_ROUNDS=6 ULOAD_MS_MEM_MB=9000 ULOAD_MS_DOCKER_MEM=10g ULOAD_MS_CPUS=6

The script refuses to start, before any build or Docker call, while the shared host's low-disk marker
(`$ULOAD_DISK_MARKER`, which defaults to the shared host's low-disk marker path) exists. Unit tests:
`go test -tags tenantscale -run '^TestULoad' ./cmd/cleat-worker/`. No CI job passes the `tenantscale` tag (the whole
measurement suite sits behind it), so neither the harness nor its unit tests are compiled or run by CI; run them with
that command. Runner self-test, with no daemon: `bash docs/design/idle-pass-burst-under-load-selftest.sh`.
Environment: Apple M4, 10 CPUs, Docker; PostgreSQL 17 (4 CPU, 4 GiB), SQL Server 2022 under amd64 emulation (6 CPU,
10 GiB); other containers were running on the host. A SQL Server N=1,000 cell with 6 rounds took about 12 minutes; the
PostgreSQL N=1,000 and 10,000 cells no more than 20 minutes together.

## What the runner and the harness cover

The runner starts one database container from an image resolved to its ID (recorded in the provenance row), with a
daemon-generated anonymous data volume it verifies (this run's label, mounted once, used by no other container) before it
starts the container and before it ever passes `-v` to a removal; compiles the test binary once and fingerprints the
source (HEAD, status, a hash of the content of every build input outside `docs/`, the generated wasmtime directory, and
this script's own blob) before the compile, after it and after the run, treating any unreadable fingerprint as
UNMEASURED (exit 2); shares one deadline between setup, the test, cleanup and the diagnostic readback; defers a TERM
until the docker call in flight has returned; and publishes sanitized rows and log by exclusive create. The self-test
covers each of those through the entry point against a stateful fake `docker`. What is not covered: an edit made and
reverted entirely inside the compile window is not seen; SIGKILL of the runner cannot be handled (the label printed at
the start finds anything left behind); and the self-test uses a fake `docker`, so the real daemon's output formats were
exercised only by the two runs above.

The load generator is open-loop with a fixed arrival horizon: every scheduled slot is counted as offered, a slot still
pending when a worker stops is counted as failed, an in-flight query is cancelled five seconds after the horizon, and a
failed query ranks as the slowest in the percentile. A pair of windows is kept only when both exist and are warm
(SQL Server's per-tenant pools expire five minutes after opening; the one M window that fell on an expiry, round 5,
carried 1,334 logins and was dropped with its baseline, leaving 5 pairs).

## Not done

* **SQL Server N=10,000 was not attempted.** The N=1,000 cell already needs a five-minute wait for the per-tenant pools to
  expire and a cold and a refresh pass over every tenant's pool under amd64 emulation; the same steps at N=10,000 were
  not estimated to fit this task's time limit (derived, not measured: no attempt was made, so there is no failure to
  report).
* Replicates of any cell; more than 6 rounds; windows longer than 10 s.
* A load generator or workers in separate processes, and a database on a separate host.

The self-test and mutation transcript for this revision is `idle-pass-burst-under-load.selftest-transcript.txt` (91 PASS; each of two mutants of the changed code fails the case written for it).

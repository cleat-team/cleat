# The idle-pass burst under load and with two workers, measured (cleat#4712)

The historical cells were measured 2026-12-15 with the `tenant_scale_burst_under_load` tests in
`cmd/cleat-worker/` and the runner at commit `4dbebd7a`, blob `3acc274c`. Each run's provenance in
`idle-pass-burst-under-load.rows.txt` records the image ID, before and after fingerprints, `dirty=0`
and `final=ok`. The experiment follows `idle-pass-burst-and-idle-cost-measured.md` §3.
The PostgreSQL N=1,000 repeat was measured 2026-12-17 from a clean checkout at `deea64cc19f6`,
runner blob `33347fef1ce9`. The later evidence commit adds the repeat's rows without changing that
blob or the build inputs. Since the historical run, the runner gained fast-exit status collection,
group-scoped teardown, cleanup that requires successful label inventory and detached-volume ownership
reads, generated-file content hashing in place of metadata, and inherited `CLEAT_TEST_DB` isolation.

## Verdict

**Harm is not shown.** No comparison reaches `harm_shown`, and `shape_support` is false throughout.
The PostgreSQL N=1,000 repeat produces `possible_harm` for both arms against the busy control.
The historical PostgreSQL N=10,000 outliers also leave attribution unresolved on the shared host.

| cell | arm | vs idle control (p99 us: baseline / burst / diff / spread) | vs busy control S |
|---|---|---|---|
| PostgreSQL N=1,000 | B | 4443 / 1987 / -2456 / 1189 → none_shown | 2188 / 1987 / -201 / 109 → none_shown |
| PostgreSQL N=1,000 | M | 4443 / 1711 / -2732 / 1189 → none_shown | 2188 / 1711 / -477 / 109 → none_shown |
| PostgreSQL N=1,000 repeat | B | 31337 / 11662 / -19675 / 103640 → none_shown | 4058 / 11662 / +7603 / 1187 → `possible_harm` |
| PostgreSQL N=1,000 repeat | M | 31337 / 4825 / -26512 / 103640 → none_shown | 4058 / 4825 / +766 / 1187 → `possible_harm` |
| PostgreSQL N=10,000 | B | 125636 / 309188 / +183551 / 419972 → `possible_harm` | 8606 / 309188 / +300581 / 34845 → `possible_harm` |
| PostgreSQL N=10,000 | M | 125636 / 8566 / -117070 / 419972 → none_shown | 8606 / 8566 / -39 / 34845 → `possible_harm` |
| SQL Server N=1,000 | B | 4295 / 2566 / -1729 / 756 → none_shown | 2597 / 2566 / -31 / 285 → `possible_harm` |
| SQL Server N=1,000 | M (5 pairs) | 4345 / 2569 / -1776 / 690 → none_shown | 2638 / 2569 / -68 / 205 → none_shown |

Every cell: 6 paired rounds of 10 s windows (SQL Server M: 5, one M window was cold, see below), 3,200 queries per
window, 320 queries/s offered, 80% read / 20% update by primary key on a 10,000-row table, no failed query in any window.
Instrument gate (known-positive p99 against the largest warm control window): PostgreSQL N=1,000 4,183,867 µs against
5,198, the repeat 490,953 against 107,549, PostgreSQL N=10,000 4,380,489 against 422,957, and
SQL Server N=1,000 202,450 against 4,490. B runs one worker ticking back to back, M runs two workers
ticking back to back concurrently, and S spins one core without touching the database.

When `harm_shown` is ruled out, either a pooled p99 gap above the paired baseline spread or a treatment
window p99 above the paired baseline maximum yields `possible_harm`. The decision also promotes
`none_shown` to `possible_harm` for treatment errors or when a majority of paired idle baseline windows have
busy or unknown host load. A single window exceeding the baseline maximum is weak evidence with 4 to 6
windows per side, since that outcome can occur by chance about half the time under no effect.

* **PostgreSQL N=1,000 repeat.** The busy-control spread was 1,187 µs, and its maximum window p99 was
  4,739 µs. B exceeds both thresholds (+7,603 µs pooled gap and 40,808 µs maximum). M exceeds the maximum
  threshold (25,093 µs), with a +766 µs pooled gap. Both comparisons keep six warm pairs, and the M tick
  intervals give a minimum overlap of 0.9995. The runner exited 0 with verified cleanup after 6 min 20 s.
  All 26 windows recorded known host load. Round 2's idle control exceeded 8.0 (8.48, p99 107,549 µs),
  while all treatment windows and busy-control windows stayed below the threshold. The harness's
  majority gate passed for each comparison.
* **PostgreSQL N=10,000.** The host's 1-minute load average rose from 2.3 to 20.7 on a 10-CPU machine
  (7 of 26 windows were above 8.0). Against S, B exceeds both thresholds (pooled gap +300,581 µs versus
  34,845 µs spread and maximum window p99 519,497 µs versus 36,936 µs). M exceeds the maximum
  threshold (172,412 µs versus 36,936 µs) with a pooled gap of −39 µs. Both comparisons yield
  `possible_harm`. B's maximum occurred at load 9.4, while the idle control reached 423 ms at load 4.8
  and S reached 37 ms without a burst. These shared-host data leave the causes of the outliers unresolved.
  In the quiet part of the series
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
window; `m_pairs_pass_end_both` counts those among the kept M windows: **6 of 6** in both PostgreSQL N=1,000 cells, **3 of 6** at
PostgreSQL N=10,000 (a pass is N/k = 625 ticks at k=16 there, so a 10 s window holds 0 or 1 pass boundary per worker) and
**5 of 5** on SQL Server. M at PostgreSQL N=10,000 therefore qualifies from tick overlap in all six windows, with a pass
boundary in both workers in three of them. On SQL Server the M arm is two goroutines on one factory and its per-tenant
pools (`second_worker=shared_pools_and_factory`, carried on every verdict row); on PostgreSQL two goroutines each with a
pool of its own. Neither is two worker processes.

**Baseline warmth.** In the historical runs, on both dialects the idle control (nothing running but the load
generator) answers the load slower than the windows that have something running: PostgreSQL N=1,000 control p50 1.19 to
1.25 ms against B 0.37 to 0.40 ms and M 0.27 to 0.35 ms (round 0: control p99 5,198 µs against B 2,116 and M 1,665), SQL
Server control p50 0.96 to 1.06 ms against B 0.33 to 0.36 ms. This warmth difference can bias the idle comparison
towards lower burst latencies. S p50 was 0.84 ms (PostgreSQL N=1,000) and 0.86 ms (SQL Server), above B at
0.37–0.40 ms and 0.33–0.36 ms respectively. Database warmth differs across both comparisons. For PostgreSQL N=10,000, the +184 ms against the idle control compares windows with different host and
database conditions.

**Sensitivity.** With six paired windows per side, `harm_shown` requires every treatment window p99 to
exceed every baseline window p99 and the pooled gap to exceed the baseline spread, subject to the
coverage and attribution gates. A warming offset can make the smallest detectable effect larger
than the spread. The historical N=1,000 spread is 0.1–0.3 ms against S and 0.7–1.2 ms against idle.
The PostgreSQL N=1,000 repeat has spreads of 1.2 ms against S and 104 ms against idle. At historical
PostgreSQL N=10,000 the spreads are 35 ms against S and 420 ms against idle, so a 1–10 ms effect could
not clear either threshold. The known-positive p99 spans 0.2–4.4 s across cells and establishes that the
instrument detects gross effects.
The watchdog supervises each bounded command's process group. Descendants that leave the group are outside
its coverage. The generated `.wasmtime` files are fingerprinted by content hash. An edit made and reverted
entirely inside the compile window is invisible to those fingerprints.

## Limits (all upper bounds on a shared single host)

The load generator, the burst, the second worker and the database container share one machine, and the load generator,
the burst and both workers run in ONE Go process; `database` attribution does not exclude host CPU competition. Other
containers were running during the historical measurements. Each 10 s window records host load. It exceeded 0.8 × ncpu in seven historical
PostgreSQL N=10,000 windows and one idle-control window in the PostgreSQL N=1,000 repeat. See the verdict rows for `treat_busy_windows` and `base_busy_windows`.

## Recommendation

The evidence does not establish a default bound. At PostgreSQL N=1,000, B and M moved from
`none_shown` against S in the historical run to `possible_harm` in the repeat, with different
baseline spreads and window maxima. At N=10,000 the PostgreSQL cell is noise-limited, and SQL Server
was unmeasured. If a bound is considered, the shape proposed in the earlier note (a minimum gap
between chunks, opt-in, default 0) remains a candidate for testing. Every comparison reports
`shape_support=false`, and the data are insufficient to establish effects that vary with N.
Further measurements would need a quieter host, more rounds and load generation, workers and a
database isolated from one another enough to distinguish their effects.

## Rerun

    test ! -e "${ULOAD_DISK_MARKER:?set it to the shared host low-disk marker path}" && make wasmtime-archive
    docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000 ULOAD_ROUNDS=6
    docs/design/idle-pass-burst-under-load.sh pg <outdir> ULOAD_N=1000,10000 ULOAD_ROUNDS=6
    docs/design/idle-pass-burst-under-load.sh ms <outdir> ULOAD_N=1000 ULOAD_ROUNDS=6 ULOAD_MS_MEM_MB=9000 ULOAD_MS_DOCKER_MEM=10g ULOAD_MS_CPUS=6

For archive preparation, set `ULOAD_DISK_MARKER` to the shared host's marker path. See the `MARKER` assignment
in the runner for the rig's default. The runner requires Perl with POSIX and Time::HiRes and refuses to start,
before any build or Docker call, while the shared host's low-disk marker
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
exercised by the real runs described above.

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
* Replicates beyond the PostgreSQL N=1,000 repeat, more than 6 rounds, and windows longer than 10 s.
* A load generator or workers in separate processes, and a database on a separate host.

The restored self-test has 97 PASS and zero FAIL. See `idle-pass-burst-under-load.selftest-transcript.txt`
for exact mutation commands and outcome traces. Restoring the create-ID fallback, ignoring a failed
ownership read, bypassing Perl preflight, releasing before registration, stopping at leader exit and
both preparation-guard mutations each turn their targeted cases red. The old kill-0-gated wait loop
survived ordinary psfail scheduling; widening the first collection gap exposed the false clean
inventory and lost exit 7. The generated-content fingerprint and inherited `CLEAT_TEST_DB` changes
remain unguarded by mutations. The supervisor's unresolved path (`$TMP/unresolved-supervisor` → exit 3)
is also unguarded: no fixture and no mutant cover it, because a deterministic case would fabricate the
flag only a `waitpid` error or a killed supervisor sets; it is declared UNMEASURED.

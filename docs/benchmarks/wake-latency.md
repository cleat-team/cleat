# PostgreSQL wake latency and held-run capacity

> **MEASURED** on one Mac on 2026-12-13 for [cleat#4885](https://github.com/cleat-team/cleat/issues/4885). Not a public performance claim. These observations describe this workload and machine. **DERIVED** identifies arithmetic on inputs, **READ** identifies behavior or defaults from the tree, and **UNMEASURED** identifies an omitted or precondition-failed measurement. [Raw rows](../../testdata/wake-latency/raw.jsonl) retain individual readings and precondition outcomes. Run `python3 testdata/wake-latency/report.py` from the repository root to reproduce the tables.

## Wake interval

Step throughput covers a continuous stream of durable calls. The held-run
and in-process wake studies use different endpoints or workloads from this
HTTP, PostgreSQL, and WASM measurement.
[Step throughput](step-throughput.md), [held runs and concurrency](held-runs-and-concurrency.md),
[idle long-lived runs](idle-long-lived-runs.md).

**READ** The wake endpoint is the first side-effect record after the guest starts
or resumes. It is a proxy for the first instruction and includes the
`SideEffectRecorded` host lookup. The engine advances the durable clock when
it records the effect. The guest reads `NowMs()` immediately afterwards.
During the run, the driver reads that same stamp from `event_history.created_at`
at 1 ms resolution. The final cycle and the start arm use the returned guest
stamp because the terminal finalize deletes history. The driver reads
`GET /api/workflows/<id>` and decodes the JSON inside its result string.
The two readings share a timestamp by construction. A wake stamp later
than the park stamp checks
that the guest obtained a new timestamp. Only the final cycle treats a
history-served wake effect as a replay fault. Earlier cycles are expected to
replay when the worker reclaims a parked run.
[SideEffect](../../cleat/runtime.go#L1452), [recorded clock](../../engine/lifecycle.go#L244),
[terminal finalize](../../migrations/postgres/016_the_change_feed_is_written_by_triggers.sql#L258),
[workflow result field](../../engine/store_types.go#L413).

| Trigger | Interval begins | Worker path |
|---|---|---|
| Signal, held | Signal POST send, with the response bounding acceptance | NOTIFY can trigger an immediate store recheck. The default `NudgeMinInterval` spaces rechecks triggered by nudges at least 50 ms apart for each held wait. A 500 ms poll is the fallback. [Recheck path](../../engine/resident.go#L674) |
| Signal, parked | Same HTTP bracket | Signal makes the lease runnable. A claim loads history and replays the guest to the waiting step. |
| Timer, held | Due time, the park stamp plus the requested sleep | In-memory timer resumes the held guest. |
| Timer, parked | Same due-time calculation, checked against the suspended lease | Local timer nudge, claim, history load and replay. |
| Start | Start POST send, with the response bounding acceptance | NOTIFY prompts dispatch, then claim and WASM instantiation precede the first effect. |

The signal and start latency columns use POST send as the conservative start
of the interval. The HTTP lower bound subtracts response time and can be
negative if the guest wakes before the client gets the response. The driver
checks lease state and assignment or generation across three reads before
sending a signal or reaching the timer deadline. After the park marker, the
first read waits up to the smaller of 2 s and a quarter of the requested wait
for the expected lease. The next reads are scheduled at half the lead and the
full lead after that first read. The lead is 0.8 s for signals and the smaller
of 0.8 s and 60% of the requested wait for timers. It checks generation
again after a nonfinal wake. The settle window reduces the chance of timing a
signal stored before the wait opened. It cannot establish the exact commit
instant.

Parked latencies include replay of earlier cycles, so a single percentile
pools different history lengths. The table includes the first and last
sample, and raw rows retain cycle indices. **READ** The default compaction
threshold is 100 events and its check runs every five minutes. Active runs
can be compacted. The per-cycle reads query the newest markers as they
appear, within the recent history the compactor retains. Cycle polling uses
a persistent PostgreSQL connection, and for timers it pauses until the due
time is near.
[Compaction candidates](../../engine/db.go#L1250), [history retention](../../engine/compaction.go#L474).

## Machine and workload

- **MEASURED configuration** Mac16,12 with Apple M4, arm64, 10 logical cores,
  24 GiB RAM, macOS 27.2.1, Go 1.27.5 and Wasmtime 48.0.10. PostgreSQL 17
  ran in OrbStack, one fresh container per cell without per-container CPU or
  memory limits. The OrbStack VM had 10 CPUs and 12.6 GB RAM. The server
  reported 17.11, with `fsync`, `full_page_writes` and `synchronous_commit`
  on, `max_connections = 100` and `shared_buffers = 128 MiB`. The raw rows include
  the image digest and settings. The driver and worker ran on the host.
  The guest was built as Go WASM. The raw rows record the worker
  binary and guest WASM hashes, the worker's build revision and the harness
  revision used for each cell.
- **READ defaults** One native worker with `--concurrency 10`, `--poll 500ms`,
  `--idle-pass-period 30s`, `--resident-max-runs 1024`, and
  `--resident-memory-percent 20`. The default residency window is 10 s
  in the absence of a per-event replay charge.
  Idle means no competing workflow runs. The eight-second per-cell warm-up
  precedes the measured idle loop. Dispatch NOTIFY can bypass the poll ladder
  on any cycle. Capacity adds an ephemeral loopback pprof listener. The
  explicit ceiling rungs set `--resident-max-runs 32` and
  `--resident-memory-budget-mb 512` respectively.
  [Worker defaults](../../cmd/cleat-worker/config.go), [idle ladder](../../cmd/cleat-worker/setup.go#L3916).
- **MEASURED load definition** The busy driver targets nine in-flight compute
  runs and replaces each on completion. One slot is left for the measured
  workload, with transient refill gaps. The driver calibrates the iteration
  count in each busy cell. The raw rows record solo calibration, start times,
  host load and worker and database CPU. The busy pool polls its lease
  statuses in a single SQL query. Starts of replacement workloads also
  generate NOTIFY traffic that can cause additional held-signal rechecks. This is part of the measured load.
- **MEASURED host load** The shared host's one-minute load gate was 20 on
  10 cores. The default capacity cell began at 19.69 and ended at 8.60.
  The held-signal busy cell began at 3.15 and ended at 16.72. Across all
  accepted cells the start and end readings spanned 2.37 to 19.69. Raw
  rows give each cell's endpoints. Host load includes the benchmark and
  other activity. The driver did not attribute it to individual processes.
- **MEASURED clock check** The database clock sample is bracketed by host
  timestamps. Raw offset intervals include the SQL round trip. Any positive
  database offset can floor the first start stamp, and a database clock
  behind the worker can delay eligibility for a parked timer claim. The
  measurements are uncorrected. [Timer nudge](../../cmd/cleat-worker/dispatch_nudge.go#L19).

## Capacity

**READ** A held wait releases the execution slot during the wait, allowing
the resident set to hold more runs than the worker's execution concurrency.
[Worker concurrency flag](../../cmd/cleat-worker/config.go#L76).

The driver starts held runs at each rung, samples the resident-run gauge and
charged bytes, and starts a short Quick run to check whether the worker can
still claim and execute a new run. Quick records one side effect and returns,
so it never reaches residency admission. Timer rungs use repeated 8 s sleeps. The signal rung
uses repeated 8 s waits without a driver signal. **READ** Timer holds have no
periodic signal-store recheck. Signal holds do, so PostgreSQL commit rates
are reported for the whole observation window and include other database
traffic. The matched 64-run timer and signal rows also record the worker’s
resident recheck counter independently. A dash denotes an older row without
a recorded recheck counter. RSS comes from `ps`, threads from `ps -M`,
goroutine counts from pprof, and connection counts from `pg_stat_activity`
for the worker's database role. **READ** The main worker pool is configured to concurrency plus five.
The SQL count covers every session in the worker role and can include
additional pools. [Connection pool](../../cmd/cleat-worker/main.go#L1291).

**DERIVED** The default ceiling is the lesser of the count ceiling and the
worker-logged memory budget divided by the 24 MiB Go charge, rounded down.
The top rung requests 16 more runs than the derived bound. The explicit
count and memory rungs also request more than their configured bounds and
expect refusals with the corresponding reason. The driver requires the
observed maximum to reach the expected count, with the median near it.
Brief dips are possible as a wait wakes and re-enters residency. Raw
capacity samples preserve the dips and the charged bytes.
[Admission checks](../../engine/resident.go#L494).

## Results

S denotes signal, T timer and ST start. The smoke row and D cells are
instrument checks and controls. Percentiles use nearest rank, so a
40-sample p99 is the largest sample. The first and last readings are
shown in cycle order.

| MEASURED wake cell | n | p50 ms | p99 ms | max ms | HTTP lower p50 ms | HTTP width p50 ms | First / last ms |
|---|---:|---:|---:|---:|---:|---:|---:|
| S-held-idle | 100 | 36.8 | 273.0 | 405.1 | 18.4 | 18.2 | 33.8 / 32.4 |
| S-park-idle | 100 | 56.6 | 71.8 | 81.8 | 38.3 | 18.0 | 55.1 / 63.6 |
| T-held-idle | 100 | 17.0 | 77.0 | 101.0 | — | — | 9.0 / 16.0 |
| T-park-idle | 40 | 71.0 | 106.0 | 106.0 | — | — | 79.0 / 81.0 |
| ST-idle | 100 | 24.8 | 42.4 | 406.4 | 10.1 | 14.5 | 406.4 / 21.5 |
| S-held-busy | 100 | 97.1 | 660.5 | 1263.5 | 63.0 | 26.4 | 132.8 / 111.7 |
| S-park-busy | 100 | 121.2 | 268.5 | 288.5 | 97.2 | 19.9 | 155.3 / 163.9 |
| T-held-busy | 100 | 35.0 | 341.0 | 513.0 | — | — | 20.0 / 13.0 |
| T-park-busy | 40 | 97.0 | 187.0 | 187.0 | — | — | 64.0 / 103.0 |
| ST-busy | 100 | 82.5 | 253.2 | 342.3 | 41.9 | 42.1 | 253.2 / 71.0 |
| smoke | 5 | 58.6 | 61.7 | 61.7 | 38.4 | 18.3 | 60.9 / 58.6 |
| D-res-0 | 20 | 51.6 | 92.0 | 92.0 | 35.0 | 17.2 | 49.8 / 62.0 |
| D-timer-late | 10 | 3096.0 | 3111.0 | 3111.0 | — | — | 3104.0 / 3074.0 |
| D-notify-off-signal | 20 | 203.8 | 226.3 | 226.3 | 183.5 | 17.9 | 193.7 / 226.3 |
| D-notify-off-start | 6 | 17208.7 | 19600.9 | 19600.9 | 17172.3 | 36.4 | 17208.7 / 19600.9 |

| MEASURED capacity cell | Asked | Held min / median / max | RSS min / median / max MiB | Threads median | Goroutines median | DB connections max | DB commits/s | Resident rechecks/s | Probe ms | Refusals |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|
| C-16 | 16 | 16 / 16 / 16 | 97.5 / 325.6 / 326.0 | 49 | 73 | 16 | 20.9 | — | 85.6 | 0 |
| C-64 | 64 | 63 / 64 / 64 | 476.1 / 477.0 / 477.3 | 98 | 121 | 16 | 60.5 | 0.0 | 71.5 | 0 |
| C-128 | 128 | 128 / 128 / 128 | 571.6 / 580.3 / 705.5 | 164 | 185 | 17 | 101.4 | — | 72.2 | 0 |
| C-default-limit | 220 | 194 / 204 / 204 | 170.7 / 197.8 / 966.7 | 241 | 261 | 17 | 137.4 | — | 70.9 | memory=128 |
| C-count-32 | 48 | 32 / 32 / 32 | 40.1 / 368.9 / 370.1 | 69 | 89 | 14 | 80.5 | — | 81.1 | count=48 |
| C-memory-512 | 37 | 20 / 21 / 21 | 321.9 / 324.3 / 325.2 | 58 | 78 | 17 | 60.3 | — | 69.9 | memory=128 |
| C-signal-hold | 64 | 63 / 64 / 64 | 476.6 / 478.3 / 478.5 | 99 | 121 | 17 | 35.8 | 127.7 | 82.5 | 0 |

| MEASURED busy cell | Solo compute run ms | Busy starts | Window s | Worker CPU s/s | PostgreSQL CPU s/s |
|---|---:|---:|---:|---:|---:|
| S-held-busy | 1489.8 | 398 | 102.2 | 7.21 | 0.28 |
| S-park-busy | 1605.7 | 422 | 114.3 | 8.03 | 0.32 |
| T-held-busy | 1607.4 | 365 | 109.0 | 7.32 | 0.22 |
| T-park-busy | 1528.8 | 1667 | 425.1 | 8.22 | 0.25 |
| ST-busy | 1579.3 | 76 | 17.1 | 7.66 | 0.60 |

**MEASURED** The idle start cell had a 406.4 ms first sample, a 24.8 ms
median and a 42.4 ms p99. The first invocation and its startup costs are
included in the maximum. The idle held-signal cell also showed a wide tail,
with a 36.8 ms median, a 273.0 ms p99 and a 405.1 ms maximum. The raw
sequence retains those cases. The HTTP bracket columns show which portion
of the interval the request boundaries can explain.

**MEASURED** With defaults, 220 starts produced a maximum of 204 concurrent
holds. The gauge ranged from 194 to 204, with a median of 204. The worker
charged 5,133,828,096 bytes at the ceiling against a logged 5,153,960,755-byte
budget. The worker completed the Quick probe in 70.9 ms. The 128 memory refusals count admission attempts,
including later wait cycles from the same runs.

**DERIVED** Adding another 25,165,824-byte Go charge would exceed the budget.
**READ** A memory refusal sends the wait down the suspension path.
[Memory refusal](../../engine/resident.go#L503), [sleep suspension](../../engine/durablecalls.go#L1003).

At a 204-held sample, the `ps` columns were PID, RSS in KiB and %CPU:

```text
47972 987184  70.9
```

The same sample returned this `pg_stat_activity` row and pprof header:

```text
idle|17
goroutine profile: total 261
```

**MEASURED** Three successive default-plateau samples from the same PID
showed RSS of 989,936, 308,384 and 174,832 KiB. The held count rose from
203 to 204 between the first two samples. At the last two samples, the
worker held 204 runs with 5,133,828,096 charged bytes. Other rungs also showed
declines, so a single median can
reflect different parts of the observation window depending on when RSS
fell. The cause is **UNMEASURED**. The samples do not distinguish worker
memory release from macOS reclaim or compression. Threads and goroutines
rose with the held count, reaching medians of 241 and 261 at the default
plateau. Its refusal labels and remaining charge identify the residency memory
budget as the binding limit in this run. The sampled connection states and
successful probe provide evidence of continued work.

**MEASURED** At 64 held runs the signal workload recorded 127.7 resident
rechecks per second and the timer workload recorded zero. PostgreSQL commit
rates for the same windows were 35.8 and 60.5 per second, respectively.
Commit counts cover all database activity in unequal-length windows
and cannot identify how many worker rechecks reached PostgreSQL.

## Controls

**MEASURED** With `--resident-max-runs 0`, the 8 s signal waits passed the
parked lease checks on all 20 cycles. Adding 2 s to the parked timer lease
produced a 3,096 ms median relative to its original due time. With
`--notify-channel ""`, held-signal wakes had a 203.8 ms median. Starts under
the same setting had a 17.2 s median after an 18–22 s idle interval before
every sample.
Each completed start resets the poll ladder, so the per-sample idle interval
allows the worker to return to the 30 s pass.

## Reproduce

The first busy parked trials crossed the one-minute host load ceiling of 20.
An earlier capacity attempt also exposed a budget log parser error. The
accepted rows come from the completed cells. The rejected trial file retains
the precondition reasons and partial observations. Render it with
`python3 testdata/wake-latency/report.py testdata/wake-latency/rejected.jsonl`.
[Rejected trials](../../testdata/wake-latency/rejected.jsonl).

Use the Chromium-free [build and run commands](../../testdata/wake-latency/README.md).
The cells create fresh PostgreSQL containers on ephemeral loopback ports.
The committed rows can be rendered without Docker.

## Scope

All follow-up measurements below are **UNMEASURED**.

- **Dedicated host.** Run the [same build and cell loop](../../testdata/wake-latency/README.md)
  on an otherwise idle Mac. Keep the raw output from that campaign separate.
- **Higher signal-hold rungs and the explicit charge limit.** After the README
  build, run the commands below. The 512 MiB rung uses
  `--resident-memory-budget-mb 512` and measures the charged residency budget.

  ```sh
  python3 testdata/wake-latency/run.py --bin "$wake_bin" --role check \
      --cell C-signal-hold --requested 128 --out "$wake_bin/followup.jsonl"
  python3 testdata/wake-latency/run.py --bin "$wake_bin" --role check \
      --cell C-memory-512 --requested 64 --out "$wake_bin/followup.jsonl"
  ```

- **Hard RSS-limit saturation.** An end-to-end command needs a dedicated
  diagnostic cell that sets a low `--memory-hard-limit` and lower
  `--memory-soft-limit`, captures the worker's pressure and claim capacity,
  and expects the new-work probe to be blocked. The current capacity cells
  gate RSS at 4 GiB and require a successful probe. To exercise the
  controller with synthetic hard pressure, run
  `go test ./cmd/cleat-worker -run '^TestController_HardPressure$'` after
  `make wasmtime-archive`.
- **MySQL and SQL Server.** Phase 2 needs backend support in the
  PostgreSQL-only driver and a polling control for each backend.
- **Additional workers and waits beyond the timer nudge horizon.** The driver
  launches one worker and uses fixed wait lengths. These cases need
  worker-count and wait-duration controls before a run command is available.
- **Pool contention and file descriptors.** SQL state snapshots cannot
  capture waits for pool connections. Measuring contention needs
  pool-acquisition timing or counters sampled during the observation window.
  The capacity rows also omit FD counts. A live rung can sample its worker
  with `lsof -a -p "$wake_worker_pid" -d 0-999999 -Ff`, using the worker PID
  from the capacity readings and counting the FD lines.
- **Cause of the RSS drop.** A repeat would need time-aligned process
  allocation and macOS VM accounting alongside the hold samples. The driver
  currently records RSS and residency counters.

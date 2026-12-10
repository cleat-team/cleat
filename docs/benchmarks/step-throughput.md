# Step throughput: one guest's durable-step loop through a stock worker on PostgreSQL 17

> **MEASURED on one machine on 2026-12-10. Not a public performance claim.** Every number here was observed on the machine
> described in [section 3](#3-the-honesty-block), under the load it names, and is MEASURED only there. A number computed from
> measured ones says **DERIVED** and shows its arithmetic. A claim read from the code says **READ** and names the file. Anything
> not run says **UNMEASURED** and gives the command that would measure it.

Tracking issue: cleat#4885. This document and its harness (`testdata/step-throughput/`) change nothing in the engine, the worker,
an SDK or the store. The rows behind every table are in `testdata/step-throughput/raw.jsonl`, and
`python3 testdata/step-throughput/report.py` prints them as tables.

## 1. What this measures, and what it does not

**It measures** one run's serial durable-step rate: one WASM guest recording step after step through a stock `cleat-worker`
against PostgreSQL 17, with the worker at its own defaults. A single run, so a single flush at a time, **below the adaptive
flusher's batch threshold** (500 steps/s; see section 6). It reports steps per second, the per-step distribution as the guest
saw it, worker and database CPU, and what the number is bounded by.

**It does not measure** (these stay with #4885):

- wake latency (p50/p99), parked-run capacity
- any other dialect
- cloud or provisioned hardware: this is one shared laptop
- any engine change
- more than one run at defaults. Concurrent runs are not a bigger version of this figure: three runs at defaults did not finish
  (section 6). Multi-run scaling with batch flushing off was not run (UNMEASURED; section 5.7).

**It is not comparable to [`throughput.md`](throughput.md).** That document says everything in it was measured on "one laptop"
(a different one), that its in-process figures "are **the cost of calling a Go function**", and that it "cannot currently support a
public performance claim". Its item 4 under "What a replacement benchmark has to do" asks for "WASM in the path for at least one
end-to-end case". This document is such a case, on a single machine. Its PostgreSQL table (1,092 events/s for a batch of 1) is a
bare client INSERT with no WASM and no worker, a different quantity from the figure here, and the two should not be set side by
side.

## 2. The workload (READ)

**The step is `h.SideEffect`**, a recorded step that needs no service. A `DurableCall` on a stock worker fails with
`service X.Y not configured: no endpoint registered` (`cmd/cleat-worker/setup.go`, `dbServiceCaller.call`, line 559 at the head
below), unless a service endpoint, a plugin or `--bench-svc-url` answers it, and a benchmark that registered one would be measuring
that service. `SideEffect` is two host calls: `SideEffectRecorded` (a lookup that records nothing on a fresh run) and `SideEffect`,
which records **one `event_history` row** of type `side_effect` holding the value the guest computed (`engine/lifecycle.go`,
`sideEffectStep`). `testdata/eventwritebound` uses it for the same reason.

**What one step writes at the worker's defaults** (`engine/flush.go`, `flushEventUngated`, line 567). With `--max-quota-events`
above zero (default 50,000) the per-step flush is one transaction on one pooled connection, five calls in series (eight round trips over lib/pq; section 4.2 item 6):
`BEGIN`, `SELECT set_config('cleat.tenant_id', …, true)`, `SELECT event_count FROM workflow_instances WHERE id = $1`, the fenced
`INSERT INTO event_history … ` (`insertEventSQL`, line 397), `COMMIT`. The guest does not continue until that returns.

**Every event is then written a second time and the history deleted.** `FinalizeWorkflowSegment` re-writes the segment's events
idempotently (`engine/store_lifecycle.go`, `appendEventsInTx`), and `finalize_workflow_status` (its latest definition is
`migrations/postgres/016_the_change_feed_is_written_by_triggers.sql`) deletes the run's history. Two consequences: the store cannot be
asked for per-step data after a run, so the guest returns its own summary as its result; and end-to-end time is longer than the
step window by the finalize.

**The guest** (`testdata/step-throughput/guest/main.go`) runs `N` sequential `SideEffect` calls, stamps once per step inside the
side-effect function (the analyzer refuses `time.Now()` anywhere else), and returns steps, first and last stamp and the p50/p90/p99/max
of consecutive-stamp gaps. If any step was served from history instead of run, it returns `{"error":"replayed"}` and the harness
classifies the row `unmeasured`. It is built by `cleat build --target go`; the `.wasm` (3.3 MB) is **not committed**, and every row
records its sha256.

**What the guest's clock is.** `time.Now()` in the guest is the engine's durable clock: `clock_time_get` is intercepted
(`engine/wasi_policy.go:76`) and served by `execSession.Now` (`engine/lifecycle.go:388`), which returns the later of the session
clock and the timestamp of the previous recorded event, **in whole milliseconds**. The session clock starts at the workflow's creation
time (`WithWorkflowStartTime(wf.CreatedAt…)`, `cmd/cleat-worker/setup.go:4737`; `Engine.seedNowMs`, `engine/engine.go:1142`). So
stamp 0 is the run's creation, and stamp *k* is the recorded time of step *k−1*'s event. Consequences, all stated where a number
uses them:

- **Per-step numbers have 1 ms resolution.** A p50 of 3 ms means a gap of 3 ms to within a millisecond. Nothing finer is available
  to a guest without an engine change; sub-millisecond per-step latency is UNMEASURED.
- **The window opens at the run's creation, not at the first step.** The first gap therefore contains dispatch and WASM
  instantiation. Measured, the window opened 10–14 ms after the start request (`guest_start_offset_s` in every row), and the first
  gap cannot exceed the run's max gap (22–211 ms), so at most 0.2% of a median window (1.2% in the worst run).
- **The window excludes the last step's own cost**, so the rate is `(steps − 1) / window`.

## 3. The honesty block

| item | value | how known |
|---|---|---|
| Machine | `Mac16,12`, Apple M4, 10 cores, 24 GiB | MEASURED, `sysctl` (in every row) |
| macOS | 27.2.1 | MEASURED, `sw_vers` |
| Go | `go1.27.4 darwin/arm64` | MEASURED, `go version` |
| PostgreSQL | 17.11 (Debian 17.11-1.pgdg13+2), `postgres:17`, digest `postgres@sha256:b8faeff7712663c2773a190181e1246e37e364b887611c04658c28b44e2408fe` | MEASURED, `SELECT version()` and `docker image inspect` |
| Container runtime | **OrbStack** (docker server 29.8.2), aarch64 VM, 10 CPUs, 11.7 GiB | MEASURED, `docker info`. The path from the Mac to PostgreSQL is OrbStack's port forward; native Linux PostgreSQL would differ |
| Container limits | none: no `--memory`, no CPU cap, PostgreSQL at its image defaults | READ, `run.py` |
| wasmtime | 48.0.10 | READ from `scripts/wasmtime-archive.pins`. `cleat-worker --verify-backend` proves the backend links and prints no version |
| Worker | built from the measured commit, CGO on, run as the `cleat_app` role | MEASURED |
| Worker flags | **only** `--db <dsn> --api-addr 127.0.0.1:0` on every headline row | READ, `worker_args` in the rows (the password is in the `--db` argument, so it is visible to `ps` on this machine for the length of an invocation; the container is ephemeral and loopback-only, and passwords are scrubbed from everything the script prints or records, not from the process table) |
| Worker defaults that matter | `--concurrency 10`, `--poll 500ms`, `--compaction-interval 5m`, `--max-quota-events 50000`, `--no-per-step-flush false`, `--batch-flush-disabled false`, `--synchronous-commit-off false`, `--rate-limit 100`/s/IP | READ, `cmd/cleat-worker/config.go` at the head below (lines 76, 89, 137, 398, 403, 410, 309, 644). Batch-flush thresholds: enter 500, exit 250 steps/s (`engine/adaptive_flush.go:99-100`) |
| Compose file | none consulted: no compose file carries a worker block at this head (`git ls-files | grep -i compose` lists only dev, cluster, monitoring and partner files). "The worker's defaults" therefore means no tuning flag | READ |
| Base | `04737cc9e3f4e86e8312aab4640bbfbc8b16706c` | `git merge-base HEAD origin/develop`, in every row |
| Measured commit | `2ad250d7ead5dec52bd8771de6a671cfbf7f1ee2` (the harness; the PR is squash-merged, so this survives only under the PR's refs) for every headline and diagnostic row. **The round-trip rows `R1`, `R2`, `R3` and `R-sco` were recorded later, at `a1e911bc227f31db9188aa46ee2092778e18d0a4`**, after the probe was changed to count its round trips (probe tree `72e07f54…`); the headline's own `run.py` changed after the headline was recorded (driver cleanup and the probe row guard, nothing that times a step) | `git rev-parse HEAD` in every row (`measured_commit`) |
| Content hashes | guest tree `f349162e87285bae9ab347c63b6e33ad271889a0`, probe tree `dfd61f8a2e0719a25388255f098a1ee2cd6ef90a`, `run.py` blob `e98b0524ddddff7c929d94d0a338c95bfa7e6d14`; guest `.wasm` sha256 `0f56b112c45a763558bd63fc0416a17289b035c60f2773a486ee195cb6f98bfc` | check any later tree with `git rev-parse <commit>:testdata/step-throughput/guest` |
| Load | 1-minute load average 1.9–4.0 across the 15 headline runs (median 2.5) on a machine with 10 cores, 4 other containers running (count only) and other tenants' work. This is a shared machine, not a quiet one | MEASURED, `load_before`/`load_after` |
| PostgreSQL's CPU is a different thing from the worker's | the worker is a Mac process (`ps`); PostgreSQL is a process inside the OrbStack VM (cgroup `cpu.stat`) | section 4.2 |

**`L0` and the load rule.** `L0` is the 1-minute load sampled once before the container starts (2.13 for the suite, 2.49 for
H-fresh). A row is `unmeasured` (check P6) if the load before or after it exceeds `max(2.0, 2 × L0)` (4.26 and 4.98). The rule was
written down before any number was seen.

## 4. Results

### 4.1 The headline: 15 runs, three invocations

The headline is **one run at a time, 5,000 `SideEffect` steps per run, 5 measured runs per invocation**, after one discarded
2,000-step warm-up run (it is in `raw.jsonl`; the first run on a fresh worker pays WASM compilation, and its max gap was 214–250 ms
against a median max gap of 25 ms in the 15 measured runs that followed; three of those had 70, 113 and 211 ms). Three invocations, each a fresh database and a fresh worker:

- **H1, H2:** the `--suite` container, back to back, on a warm PostgreSQL server.
- **H-fresh:** its own container, a fresh server, started from a fresh shell with `env -i` and no `CLEW_SESSION`, using only the
  commands in section 7.

| invocation | runs ok / total | median steps/s | min–max |
|---|---|---|---|
| H1 | 5 / 5 | 284.9 | 283.4–291.4 |
| H2 | 5 / 5 | 284.2 | 279.9–287.1 |
| H-fresh | 5 / 5 | 291.6 | 290.5–295.9 |
| **all 15 runs** | **15 / 15** | **287.1** | **279.9–295.9** |

(Medians are over runs with `status: ok`; every headline run was `ok`. `steps/s` is `(steps − 1) / window`.)

| over the 15 runs | min | median | max |
|---|---|---|---|
| window (guest first to last stamp) | 16.90 s | 17.41 s | 17.86 s |
| end to end (start request to the first poll that reads `done`) | 17.91 s | 18.44 s | 18.93 s |
| p50 gap | 3 ms | 3 ms | 3 ms |
| p90 gap | 4 ms | 4 ms | 4 ms |
| p99 gap | 5 ms | 5 ms | 6 ms |
| max gap | 22 ms | 25 ms | 211 ms |
| worker CPU (cores over the window) | 0.197 | 0.244 | 0.258 |
| PostgreSQL container CPU (cores) | 0.436 | 0.448 | 0.459 |
| PostgreSQL container CPU, net of the sampler (DERIVED) | 0.430 | 0.441 | 0.453 |

**One step costs `t = 1 / 287.1 = 3.48 ms` (DERIVED).** The per-step gaps are 1 ms-resolution: p50 3, p90 4, p99 5–6 ms. The max
is a rare event (median 25 ms; the three largest were 70, 113 and 211 ms). The end-to-end time is
about 1.0 s longer than the window (finalize, which re-writes every event; dispatch; poll granularity of 0.1 s).

**Tolerance: ±10%** of the median. *Derivation (DERIVED, the rule written before the runs):* the spread of the three invocation
medians, (max − min) / mean = 2.6%, rounded up to the next 5%, with a minimum of 10%. k = 3. The rule adds a fourth invocation (H3)
if H1 and H2 differ by more than 10%; they differed by 0.3% (284.94 vs 284.18), so H3 was not added. H1 and H2 share a warm server, so
they are not independent samples of server start-up; H-fresh is the only fresh-server sample (291.6, about 2.5% above the other two).
A re-run on this machine should land within 10% of 287 steps/s **if the machine is as quiet**. On other hardware, or with another
container runtime, it is expected to differ, and that is not a regression.

**How the clock and the CPU were read.** The step window runs from the guest's first stamp to its last; the end-to-end clock starts
at the driver's `time.time()` just before `POST …/start` and stops at the first poll that reads `done` (poll spacing 0.1 s, so
`e2e` is good to about 0.1 s). Worker startup, database startup, definition upload and warm-up are outside both. CPU is sampled
every second from just before the start request to `done`, then interpolated to the guest window's endpoints: the worker with
`ps -o time= -p <pid>` (10 ms resolution, cumulative user+sys; `ps` runs outside the worker), PostgreSQL with
`docker exec <container> cat /sys/fs/cgroup/cpu.stat` (`usage_usec`; the `exec` itself runs inside that cgroup, so its cost is in
the raw figure). That cost was measured per invocation on the idle container as an **upper bound** (it includes idle background
work): 6.0–7.1 ms of CPU per sample, about 17 samples per window, so the net figure is lower by about 0.007 cores.

### 4.2 What bounds the number

**Claim: a single run is bound by the serial per-step flush: the guest waits, step after step, on eight round trips to PostgreSQL
(section 4.2 item 6) and a commit. No core is saturated, and the event-history INSERT's execution time as PostgreSQL times it is
about 0.5% of a step. Whether the wait is PostgreSQL computing or PostgreSQL blocked (on its WAL flush, for one) is UNMEASURED, and
the CPU figures below say PostgreSQL is not idle during it: about 1.5 ms of its CPU per 3.5 ms step.** Each piece of evidence below
says what it is and how many samples back it.

1. **No core is saturated, and that does not show the loop is not CPU-bound.** MEASURED, 15 runs: the worker used 0.20–0.26 cores
   and the PostgreSQL container 0.44–0.46 cores of a 10-CPU VM and a 10-core Mac. But the loop is serial, one backend working at a
   time, so a core need not be full for the CPU to be on the critical path. **Per step (DERIVED, median cores × `t` = 3.483 ms):
   PostgreSQL container 0.441 × 3.483 = 1.54 ms of CPU, worker 0.244 × 3.483 = 0.85 ms, together 2.39 ms of the 3.48 ms step
   (69%).** That is about the size of the 2.60 ms residual in item 6, and PostgreSQL's 1.54 ms alone is about 70 times the
   0.02 ms of server-side execution in item 2. Not all of it is on the critical path: the container also runs the walwriter, checkpointer and autovacuum and answers the
   worker's pollers and heartbeats (D1b's top 10 shows 345 calls of a `SELECT l.id, p.def_name, …` query and 173 `audit_events` inserts in one run), and the worker also
   runs the WASM guest and its own housekeeping. **How much of that CPU is on the critical path, and so whether the step is
   CPU-bound on PostgreSQL, on the worker or on neither, is UNMEASURED.** What would measure it: the CPU time of the one backend
   serving the run (`ps -o cputime` on its pid inside the VM before and after a run), and the same for the worker's guest-serving
   threads (section 8).
2. **The INSERT's execution time, as `pg_stat_statements` times it, is about 0.5% of a step.** MEASURED with `pg_stat_statements`
   (D1b, a non-default PostgreSQL setting, used on its own invocation and never on a headline row), 5,000 steps in one run, 17.4 s
   window. These are the five largest rows by `total_exec_time` for the run's database, and **they are not the flush's five calls**:

   | calls | total ms | mean ms | statement | share of the 17.4 s window |
   |---:|---:|---:|---|---:|
   | 5,000 | 85.4 | 0.0171 | `INSERT INTO event_history …` (the per-step write; **inferred** from the larger mean, because both INSERT rows share their first 120 recorded characters) | 0.49% |
   | 5,000 | 51.7 | 0.0103 | `INSERT INTO event_history …` (the same events re-written at finalize, **after** the window closes) | (outside the window) |
   | 5,001 | 14.3 | 0.0029 | `SELECT event_count FROM workflow_instances WHERE id = $1` | 0.08% |
   | 5,758 | 8.1 | 0.0014 | `BEGIN READ WRITE` | 0.05% |
   | 5,758 | 6.3 | 0.0011 | `SELECT set_config(...)` | 0.04% |

   **What the table is, and is not.** The flush's five calls are `BEGIN`, `set_config`, the `SELECT`, the `INSERT` and `COMMIT`. **No
   `COMMIT` row appears in the recorded top 10 of D1 or of D1b** (MEASURED, `pg_stat_statements_top10` in both invocation rows), and
   the table's five rows are the per-step INSERT, the **finalize** INSERT, the `SELECT`, `BEGIN` and `set_config`. Two things this
   view does not time, so the table cannot speak to them: **the commit** (the WAL flush that item 5 implicates), and **planning**
   (`track_planning` is off by default, READ from PostgreSQL's documentation, and lib/pq sends every query that has arguments as an
   unnamed statement that is parsed and planned on each call, item 6). Why `COMMIT` is absent is not measured here; the likely reason
   is that its work happens after the statement's timed span (UNMEASURED). So this is a check that could not have disagreed about the
   commit, and it is not evidence that the commit is cheap.

   **DERIVED:** the four per-step rows (the per-step INSERT, the `SELECT`, `BEGIN`, `set_config`) total 85.4 + 14.3 + 8.1 + 6.3 =
   114.1 ms, 0.66% of the 17.4 s window and about **0.02 ms a step**, excluding the commit and planning. (All five rows sum to 165.8
   ms, but that sum includes the finalize INSERT, which runs after the window, and is not a per-step figure.) One sample, one run.
   The first D1 run (an earlier invocation whose rows are `unmeasured` for load, section 4.4) gave 90.1 and 51.7 ms for the two
   INSERTs.
3. **The step is almost entirely spent inside the flush, waiting on the network.** MEASURED, diagnostic, one run of 20,000 steps
   with a non-stock `--pprof-addr` and `testdata/step-throughput/goroutine_sample.py`: 80 goroutine dumps at 0.2 s intervals; **79
   of the 80 dumps contained a goroutine inside the flush path, and in 74 of those 79 dumps that goroutine's top frame was
   `internal/poll.runtime_pollWait`**
   (blocked reading from a network connection; that the peer is PostgreSQL follows from the flush path, READ, not from the frame). Output: `testdata/step-throughput/goroutine-sample.txt`. A dump stops
   the world briefly, so that run was slower (248 steps/s; its row is `unmeasured` for load) and **is not a headline figure**. This
   says where the guest's step waits. It does not say why PostgreSQL's reply takes that long, nor whether PostgreSQL is computing or blocked while the worker waits.
4. **Dropping the per-step flush removes essentially all of the step's cost.** D3 (`--no-per-step-flush`, a non-default worker
   flag, `no_per_step` profile): window 0.10–0.12 s for 5,000 steps over 4 runs (two `D3`, two `D3b`: 41,314–48,534 steps/s by the
   window formula). That is a window ~150× shorter (DERIVED: 17.4 s / 0.11 s), and **not a throughput claim**: those events are not durable until finalize, and
   the end-to-end time (1.18–1.41 s for 5,000 steps, DERIVED ~3.6–4.2k steps/s including finalize's re-write) is the honest
   figure for that setting. The store check for this profile (`xact_commit` Δ < steps, an upper bound) passed.
5. **Making PostgreSQL's commit not wait for the WAL flush recovers about a quarter of a step.** D2b (server setting
   `synchronous_commit=off` via `ALTER SYSTEM`, **not** the worker's `--synchronous-commit-off`, which only touches finalize
   transactions, `config.go:410`): 388.0 and 387.9 steps/s, i.e. `t = 2.58 ms`, **0.91 ms (26%) less than stock** (DERIVED:
   3.483 − 2.577). Two runs, one invocation, one paired sample: a direction and a rough size, not a rate. A restart preceded it, so
   its PostgreSQL buffers started cold.
6. **A client-only probe with the flush's statements and the flush's round trips reproduces only 0.88 ms of the 3.48 ms.** MEASURED
   and DERIVED, the table below. The flush is five statements but **eight round trips over lib/pq** (READ, `lib/pq` v1.12.3
   `conn.go`; the worker sets no `binary_parameters`): `BEGIN` 1, `set_config($1)` 2, `SELECT … WHERE id = $1` 2, the `INSERT` 2 and
   `COMMIT` 1, because lib/pq sends a query that has arguments as Parse/Describe/Sync, waits, then Bind/Execute/Sync, waits, and a
   query without arguments as one simple query. `st-rtt` (`testdata/step-throughput/rtt/main.go`) issues those same five statements
   with the same argument shapes on one `database/sql` transaction, with lib/pq, with no engine, no WASM and no row-level security,
   1,000 iterations after 50 unrecorded. **It counts the round trips it makes, as writes to the socket, and the count is in every row
   (`round_trips_per_iter`): 1 for `select1`, 2 for `select_param`, 8 for `step_shape`, in all 12 current rows**, and `run.py` marks a
   row `unmeasured` if any loop's count differs from what it declares or `step_shape` is not 8. (An earlier version of this probe had
   its `SELECT` without an argument, so it made **7** round trips while its row said 5; that is measured too, as a mutation of the
   current probe, section 5. Its rows are still in `raw.jsonl`, labelled `H1`, `H2`, `H-fresh` and `D2b`, and are **superseded**:
   `report.py` excludes them from the decomposition.) It ran after three fresh stock containers (`R1`, `R2`, `R3`, probe only, no
   worker), from three places:

   | path (median of the 3 stock invocations) | `select1` (1 round trip) | `step_shape` (8 round trips) | what it includes |
   |---|---:|---:|---|
   | `host_forward`: Mac client → OrbStack forward → PostgreSQL (the path the worker uses) | 0.082 ms | **0.882 ms** | host client, forward and VM boundary, TCP, execution |
   | `container_tcp`: in-VM client, loopback TCP | 0.008 ms | 0.447 ms | no forward |
   | `container_unix`: in-VM client, Unix socket | 0.007 ms | 0.457 ms | no forward, no TCP |

   - **DERIVED:** `S_host = 0.882 ms` is 25% of `t = 3.48 ms`. The residual `t − S_host = 2.60 ms` (75%) is time the real step
     spends that the probe, on the same path with the same statements and the same round trips, does not.
   - **DERIVED:** `S_host − S_tcp = 0.435 ms` is the host-to-container path (OrbStack's port forward and VM boundary). The client
     runs on Mac cores in one row and VM cores in the other, which this probe cannot separate from the forward. `S_tcp − S_unix` is
     −0.011 ms, which is noise: loopback TCP and a Unix socket are not distinguished.
   - Spread: `step_shape` on `host_forward` was 0.882, 0.768 and 1.070 ms in the three rows, and on `container_unix` 0.600, 0.421 and
     0.457 ms; the medians above are of three rows, not a precise figure. The probe's first-100 and last-100 means are in every row.
   - **Same probe with `synchronous_commit=off` (`R-sco`, one container):** `step_shape` fell to 0.585 ms on the host path and
     0.063 ms in the container, so in the probe the commit flush is about 0.30 ms (host path) to 0.38 ms (in the container) of the
     stock figure (DERIVED: 0.882 − 0.585; 0.447 − 0.063). **The engine gained 0.91 ms from the same setting (item 5), 2.4 to 3.1
     times as much.** The two do not reconcile. With the commit flush gone the probe's eight round trips cost 0.063 ms in the
     container, so the container-side round trips themselves are cheap.

**What the evidence does not settle (UNMEASURED).** About 2.6 ms of each step (75%) is spent waiting for PostgreSQL in the real
flush, in ways a probe of the same statements and round trips and the server's own statement timings do not reproduce (server-side
execution is ~0.02 ms a step excluding the commit and planning, item 2; the probe's eight round trips ~0.9 ms, item 6). PostgreSQL's
container used about 1.5 ms of CPU per step (item 1), so it is doing something the timed statements do not show. The engine's INSERT
differs from the probe's: it is fenced, row-level-security scoped, writes a wider row into `event_history` with its indexes, and the
commit that follows carries more WAL. Item 5 points at commit/WAL cost as the larger part (0.91 ms against the probe's 0.30–0.38 ms).
**That is a hypothesis; it is not measured.** What would measure it: WAL bytes and `pg_stat_wal` sync counts per step
(`SELECT pg_current_wal_lsn()` before and after a run; `pg_stat_wal.wal_sync`), a `pg_stat_activity` wait-event sample during the
loop, the CPU time of the serving backend (item 1), `track_planning` on, and the same probe with the engine's actual `insertEventSQL`
against `event_history`.

**So the headline is stated as:** *the per-step durable flush, five serial statements in eight round trips with a `COMMIT` on every
step, bounds a single run at about 287 steps/s on this machine, and the guest waits on PostgreSQL's answers.* It is **not** stated
as "the INSERT": the INSERT's execution as `pg_stat_statements` times it is under 1% of a step. It is also **not** stated as "not
CPU-bound": item 1's CPU per step leaves that open, and the commit and planning are outside item 2's figure.

**The driver is not what bounds the number.** The driver makes one start request and then one status poll per 0.1 s (about 10
requests/s against a default limit of 100/s/IP; `http_429` was 0 on every headline row). The guest window excludes it. It cannot
be the bottleneck of a loop it is not in.

### 4.3 The store check, stated by profile

Every `ok` row passed an independent count from PostgreSQL's own statistics (`pg_stat_database` for the run's database), not from the
guest. The bound it checks depends on the profile, and none of it is a precise count:

- `per_step` (the headline): `xact_commit` Δ ≥ steps. **A weak lower bound**: heartbeats and polls also commit and help it pass.
- `no_per_step` (D3): `tup_inserted` Δ ≥ steps (a lower bound that the events were persisted) and, from the same read,
  `xact_commit` Δ < steps. **A strong upper bound**: background commits only make it harder to pass. It held (Δ 575 over 12,000
  steps for the invocation).

The check waits on the predicate for up to 15 s, because the worker keeps committing while it lives (two equal readings can never
occur), and records every reading. The statistics reach `pg_stat_database` with a delay of an unmeasured size, so the invocation-level
comparison (`p5_inv` in each invocation row) is recorded and not gated.

### 4.4 Rows that are not `ok`, and what they are

All of them are in `raw.jsonl`, none in a statistic above.

- **The first D1 and D2 invocations** (inside the suite, which at that commit ran D5 third) are `unmeasured` for P6: the 1-minute
  load average, raised by D5's three runs spinning on retries, was 4.3–4.8 against a limit of 4.26 when they ran. Their numbers
  (D1: 289.3 steps/s; D2: 394.4 and 387.1) agree with the re-runs D1b and D2b, which were run on their own after waiting for the load
  to fall below 2.5, and **D1b and D2b are the ones quoted** for those two.
- **The first D3 invocation is a different case: its two measured runs are `ok`.** Their load was 4.25 before and after against a
  limit of 4.26, so they passed P6 by 0.01, and only the invocation's *warm-up* (load 4.27 before) was `unmeasured`. The suite summary
  row records `D3 {ok: 2, unmeasured: 0}`. The D3 figures quoted in 4.2 item 4 and 4.3 are therefore **both** invocations' measured
  runs, two `D3` (47,160 and 48,534 steps/s) and two `D3b` (48,534 and 41,314), and the load on the first two was close to the limit.
- **The suite no longer produces that situation.** `run.py` now runs D5 **last**, so the measured invocations never follow it.
  The committed rows were recorded in the old order, which is why they carry the above. The reordered suite was run once, to a
  scratch file and not committed: its rows are committed as
  `testdata/step-throughput/raw-reproduction.jsonl` (print them with `report.py testdata/step-throughput/raw-reproduction.jsonl`).
  **It did not exit 0 either, for the machine's reason this time and not D5's:** the load average rose to 4.6–5.3 (limit 4.62, from
  `L0` = 2.31) while D2 and then D3's second run ran, so D2's two runs and D3's second run are `unmeasured` for P6 and the suite
  exited 2. D5 (now last) behaved as the known-positive again (batch mode, write-failure lines, `P4a` fired). The same run is a
  reproduction check on the headline: **H1 271.4 and H2 266.8 steps/s medians (5 `ok` of 5 each), 5.5% and 7.1% below 287.1,
  inside the ±10% tolerance**, at a load of 2.1–4.6 (the committed headline ran at 1.9–4.0).
- **D5**, the known-positive for the batch-mode check, is `unmeasured` by design (section 6).
- **The goroutine-sample runs and the P6 control** live in `$TMPDIR` only (`--role check` rows, never in this document's statistics).

## 5. Checks on the harness itself

Each check the harness applies to a run has an order that puts causes before consequences (settings, log lines, compaction
counter, replay, step count, window, store, load), and `--self-test` asserts that order and the **reason text** of each, not only the
status. Mutation results, each restored and verified by content:

- **Three self-test mutations** (a classifier fixture's expected reason flipped; P4a moved after P1; the P5 settle changed to wait
  for two equal readings) each made `--self-test` exit 1, naming the case: `P4b reason: got 'P4b' want 'P4a'`;
  `D5-shaped timeout is unmeasured P4a reason: got 'P1' want 'P4a'`; `p5 (a) moving counter passes at the 3rd read: got (True, 10.0)
  want (True, 2.0)`.
- **The probe's round-trip guard, three ways.** (1) The probe's `SELECT` made argument-less (the old shape) and run live with
  `--role check --rtt-only`: all three rows `unmeasured`, `step_shape made 7.00 round trips per iteration, declared 8`, **which also
  measures the old probe's count at 7**; restored and checked with `diff` against a backup and `git diff --quiet HEAD`. The
  unmutated probe then read 1, 2 and 8 on all three paths (`status: ok`). (2) `run.py`'s engine-count check weakened to `< 0`:
  `--self-test` exit 1, `rtt step_shape declared 5, measured 5: got False want True`. (3) its declared-versus-measured check
  disabled: exit 1, three fixtures red (`rtt collapsed step_shape`, `rtt step_shape declared 5, measured 5`, `rtt select_param
  measured 1`). Both restored by content. Not run live: a probe collapsed to one round trip (covered by the fixture only).
- **A guest mutation** (the stamp skipped once 100 had been recorded) made the run `unmeasured` with reasons `['P2', 'P1']` and P2 first:
  *the guest reported a replay*. It went red for the stated reason, not a build failure.
- **The load gate** (`--max-load 0.01`) exited 2 with reason P6.
- **An interrupt** (SIGINT to `run.py` while its worker ran) exited 130, left no container and no worker pid, and the known positive
  (the same container count while it ran) read 1.
- **The `testdata/` fixture guard** (`TestEveryGoFixtureMatchesItsExpectedVerification`) passes with this layout and fails, naming
  `step-throughput`, when a top-level `.go` file is added.

## 6. A limit found while building this: three concurrent runs at defaults do not finish

The headline is a **single run below the batch threshold** and must not be read as "N runs". MEASURED once, D5: three runs of
3,000 steps started together on the same stock worker, stock PostgreSQL 17. None finished in 90 s. The worker log carried
`adaptive flusher entered batch mode rate=522.5` (twice, with an exit between), 20 `retrying event flush` lines whose error is
`pq: cleat.tenant_id is not set -- tenant context required for RLS-scoped query (P0001)`, 15 `event write failed; suspending the run
with a backoff` and 15 `recorded event could not be written; stopping the run at its next host call`. Starting the worker with
`--batch-flush-disabled` avoids the batch path (diagnostic arm, not run here: UNMEASURED at this head). One run is one observation,
not a rate. It is filed as **cleat#4919**; this change fixes nothing.

A single run at ~287 steps/s stays below the 500 steps/s enter threshold by a factor of 1.7 on this machine; faster storage or
network could cross it with a single run, and the harness fails such a row (check P4a, which scans the worker log for these lines
and for batch mode that was already open at the run's start).

## 7. Reproduce

Needs Docker, Go, Python 3.9+, `TMPDIR` set, and a checkout with the prepared wasmtime library. From the repository root, in a
fresh shell:

```
# once per checkout or worktree (if the plain target reports no objcopy, set WASMTIME_ARCHIVE_OBJCOPY to one,
# for example rustup's rust-objcopy)
make wasmtime-archive
mkdir -p "$TMPDIR/st4885/bin"
go build -o "$TMPDIR/st4885/bin/cleat-worker" ./cmd/cleat-worker
go build -o "$TMPDIR/st4885/bin/cleat" ./cmd/cleat
$TMPDIR/st4885/bin/cleat-worker --verify-backend       # prints "verify-backend: OK: wasmtime backend available"

python3 testdata/step-throughput/run.py --self-test    # fixtures only, no Docker
python3 testdata/step-throughput/run.py --role headline --label H-fresh --n 5000 --runs 5    # about 3 minutes
python3 testdata/step-throughput/run.py --suite                                              # the doc's sequence, about 12 minutes
python3 testdata/step-throughput/report.py             # the tables from raw.jsonl
```

Single diagnostics (each in its own container):

```
python3 testdata/step-throughput/run.py --role diagnostic --label D1b --runs 1 --pg-arg shared_preload_libraries=pg_stat_statements
python3 testdata/step-throughput/run.py --role diagnostic --label D2b --runs 2 --pg-arg synchronous_commit=off
python3 testdata/step-throughput/run.py --role diagnostic --label D3b --runs 2 --worker-arg=--no-per-step-flush --no-rtt
```

`--role headline` and `--role diagnostic` refuse (exit 2) unless the harness is committed, because every row records the commit it
measured. **Rows are appended to `$TMPDIR/st4885/raw.jsonl` by default, not to the committed rows**, so a re-run never merges into
them (the committed rows were written with `--out testdata/step-throughput/raw.jsonl`). Print yours with
`python3 testdata/step-throughput/report.py "$TMPDIR/st4885/raw.jsonl"`. `--rtt-only` runs the round-trip probe alone. **Exit
status of `--suite`:** `0` only if every measured invocation passes the load check. On this shared
machine that is not guaranteed, and the verification run above exited **2** (D2 and one D3 run `unmeasured` for P6). A `2` here is the
harness saying that number is not one to quote, **not a harness failure**: read the row's `reasons`. A single headline invocation
(the second command above) exits 0 when its 5 runs are `ok`, which they were in all three headline invocations (DERIVED from the exit
rule and the rows; the exit status itself was not recorded).

**What each command starts, and removes.** One container, `cleat-st4885-pg-<suffix>-<8 hex>` (`<suffix>` is `$CLEW_SESSION`, else
`local`), image `postgres:17`, published on `127.0.0.1:<ephemeral port>`, no memory cap, removed with `docker rm -f -v` on every exit path
(an interrupt included, section 5); one `cleat-worker` process at a time, stopped by its own pid, never by pattern; one `st-rtt`
subprocess at a time. A container whose name has that prefix and that the script did not start makes it refuse (exit 2). Exit status: 0
every measured row `ok`, 1 a row `failed` or the harness failed, 2 a row `unmeasured`.

**Tolerance:** 10% of the median (section 4.1). A re-run that lands outside it on this machine has measured a machine in a different
state, and the rows say which (`load_before`, `load_after`, `other_containers_running`).

## 8. What was not run (UNMEASURED), and the command that would measure it

- **Where the other ~2.6 ms of a step goes, and whether the step is CPU-bound** (section 4.2): the serving backend's CPU time per run,
  WAL bytes and sync counts per step, a wait-event sample, `track_planning`, the probe with the engine's own INSERT. No command is
  committed for these.
- **Multi-run scaling** (3 and 8 concurrent runs with the batch path off): `run.py --role diagnostic --label D4 --worker-arg=--batch-flush-disabled --concurrent 3`
  (and `--concurrent 8`), and read `http_429` before any conclusion. Not run; no earlier figure is quoted.
- **The compaction check's known-positive** (K1): `run.py --role diagnostic --label K1 --worker-arg=--compaction-interval=5s --runs 1`. Not run.
  What is READ: the compaction ticker's first tick comes one interval (5 min) after worker start (`compactionLoop`, `time.NewTicker`), and
  the longest worker uptime in a headline row is 104 s. The check also reads `cleat_compaction_events_deleted_total`, which the worker
  starts at zero, and it read 0 before and after every headline run.
- **A second client cross-check** (`pgbench` inside the container) for the probe. Not run.
- **Wake latency, parked-run capacity, other dialects, cloud hardware, any engine change:** #4885.

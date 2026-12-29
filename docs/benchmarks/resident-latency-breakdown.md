# Per-wait cost breakdown: claim, WASM load, replay, finalize, history load (cleat#4187)

> **MEASURED** on one Mac (Apple M4, 10 cores, macOS 27.2.1) on 2026-12-19, from tree `8419aa8e` — the harness commit the campaign was run
> from, which every raw header's `tree_sha` names. The rows and this note are committed by the commit after it, which changes no measurement
> code. For [cleat#4187](https://github.com/cleat-team/cleat/issues/4187). Not a public performance claim: these observations describe this
> workload, these guests and this machine. **DERIVED** marks arithmetic on measured inputs; **READ** marks a behaviour or a default taken from
> the tree; **UNMEASURED** marks a component that could not be measured, with the reason. Raw rows are in
> [`resident-latency/raw/breakdown-<dialect>-<guest>.jsonl`](resident-latency/raw/), one file per cell, with the same header discipline as the
> `latency-*.jsonl` rows beside them.

## What this answers, and what it does not

The `signal` and `history` rows of the resident-run latency campaign measure the whole wake — signal commit to the guest's next step — and
the whole run. They say how much a wake costs; they do not say what the cost is made of. This note publishes the split, per guest × dialect,
at K prior durable calls: **claim**, **WASM load**, **replay** and **finalize** from the instruments that already exist, plus a store-side
**history-load** proxy. It is the input to every question about what residency buys: holding a run avoids a claim, a module load and a replay,
and those three do not cost the same.

Two components are **UNMEASURED in every cell** and are named with their reason rather than estimated: **instantiation** and the
**worker-path history load**. No residual (end-to-end minus the parts) is published anywhere. A residual labelled measured is the exact
green-that-measures-nothing defect this campaign is written against.

This note records observations. It makes no tuning recommendation and changes no default.

## How each number is produced

One signal run per trial, on each of the harness's three arms (`on`, `off`, `on2`), at K prior calls. Three `/metrics` scrapes and one log
slice per trial; one store-method series of reads per trial while the run is parked or held.

| snapshot | taken | its delta over S0 contains |
|---|---|---|
| S0 | after `parked` has returned a path, after the store proxy and a 150 ms settle, immediately before the signal POST | — |
| S1 | when the post-wake step (`HIT`) reaches the recording service | claim (suspended arm only) and WASM load |
| S2 | when this run's `workflow completed` line appears in the worker log after S0 | replay and finalize |

S2 keys on the **log line**, not on a store read. `FinalizeWorkflowSegment` commits, then its metric is recorded
(`time.Since(queryStart)` at `cmd/cleat-worker/setup.go:5376`), then the line is logged (`:5414`); waiting for the line orders S2 after both
observations. `GET /api/workflows/<id>` (the harness's `done`) is one store query issued before the guest returns and would race the finalize.

| component | number | instrument (exact) | window | gate before it is published |
|---|---|---|---|---|
| claim | ms | `cleat_claim_latency_seconds_sum` / `_count` delta, `workflow_name=""` | S0→S1 | delta == 1 **and** exactly one `claimed workflow` line for this run after S0 |
| WASM load | ms | `cleat_wasm_load_latency_seconds_sum` / `_count` delta, `def_name="chaosscript"` | S0→S1 | delta == 1. A WARM CACHE hit by construction: the same worker ran the same definition earlier in the trial, so the number is a cache revalidation plus a bytes read, not a storage load |
| replay | ms | `cleat_replay_duration_seconds_sum` / `_count` delta, plus the run's own `replay_ms` | S0→S2 | delta == 1 and the two readings agree within 2 ms |
| finalize | ms | `cleat_db_query_latency_seconds_sum` / `_count` delta, `operation="finalize"`, plus `finalize_ms` | S0→S2 | delta == 1 and the two readings agree within 2 ms |
| history load (store proxy) | ms | `WorkflowStore.LoadEventHistory(ctx, runID)` through the dialect's own store factory, median of 5 reads, once `parked` has returned a path | own calls, outside every wake window | the read must return **K+3** events |
| events loaded | count | `len(history)` from that call | at park | the same gate |
| dispatch (not a component) | ms | `cleat_dispatch_latency_seconds` delta | S0→S2 | one observation per claimed run; published as **creation→wake-claim, i.e. the whole wait**, never as a wake cost |
| instantiation | **UNMEASURED** | none reachable | — | see below |
| history load (worker path) | **UNMEASURED** | none existed when measured; `elapsed_ms` since cleat#5172 | — | see below |

`_sum`/`_count` rather than buckets: with a delta of exactly one observation the histogram's mean **is** the observation, with no bucket
interpolation and no quantile. That is also what makes the replay/finalize agreement check able to refuse — a tolerance built on the top
bucket's width could never refuse (the last finite replay boundary is 3600 s, width 1800 s; the database metric's is 10 s, width 5 s, against
observations of milliseconds to seconds; `monitoring/prometheus/metrics.go:927-1014`).

The replay metric and the log line both derive from the same `engineElapsed` (`setup.go:5149`, `:5162-5164`), and the log value is
`Milliseconds()`, truncated, so the legitimate gap is under 1 ms. The tolerance is 2 ms. The finalize metric is a **second clock reading**
(`time.Since(queryStart)` at `:5376`), not `finalizeElapsed` (`:5343`), so whatever ran between the two readings is in it as well: a
preemption over the tolerance loses a trial (the safe direction) and the row prints both numbers.

## The store-side history proxy, and why its gate is the event count

The worker's own history read (`execStore.LoadEventHistory(w.ctx, wf.ID)`, `setup.go:4653`) had **no duration instrument** when these rows were measured; cleat#5172 later added `elapsed_ms`
to its `CLEAT_DEBUG_TIMING` line, and no published row has run with it. Rather than estimate it, the row times the same method on the same rows through the store **the worker
itself would use**:

- **PostgreSQL**: `NewPostgresStoreFactory(cleat_app handle, "public")`, so the read runs through the RLS path the worker's role takes
  (`engine/db.go:356-385`).
- **MySQL**: `NewMySQLStoreFactory(master, baseDSN)` with the database-less DSN. The tenant's tables live in
  `cleat_00000000_0000_0000_0000_000000000000`, not in the cell's own database; an unqualified read against the base database returns zero
  rows with no error (`engine/mysql_store.go:1049-1057,1308`).
- **SQL Server**: `NewMSSQLStoreFactory(workerDSN)` where the connection string names the cell's database. The factory opens its per-tenant
  pool from that string (`engine/mssql_store.go:492-514`); the base server DSN names `master`, where `LoadEventHistory` returns **0 rows
  with no error**.

The proxy's lease is held for the whole cell and released in cleanup: on MySQL and SQL Server the returned closer is a lease, and
`EvictIdle` closes a pool whose lease is not held (`engine/mysql_store.go:1308-1327`).

**The gate is independent of the read.** The scenario is call A, K calls H, call Z, `await_signal`, call B; each durable call records one
`call` event and the wait records one `await_signals` event before the run parks, so at park the history holds exactly **K+3** rows. A read
through a mis-pointed connection returns 0, and "the call succeeded" would have accepted it. This is a labelled proxy: the same method on the
same rows, from the harness's connection and not the worker's, and a median of 5, so not the run's cold-path cost.

## Coverage matrix

Every cell is named; a cell with no raw file was not measured. `M` = measured from the named instrument, `D` = derived, `U` = UNMEASURED with
the reason below.

| guest | dialect | claim | WASM load | replay | finalize | history (store proxy) | instantiation | history (worker path) |
|---|---|---|---|---|---|---|---|---|
| Go | PostgreSQL | M | M | M | M | M | U | U |
| Go | MySQL | M | M | M | M | M | U | U |
| Go | SQL Server | M | M | M | M | M | U | U |
| Python | PostgreSQL | M | M | M | M | M | U | U |
| Python | MySQL | U | U | U | U | U | U | U |
| Python | SQL Server | U | U | U | U | U | U | U |
| C# | PostgreSQL | M | M | M | M | M | U | U |
| C# | MySQL | M | M | M | M | M | U | U |
| C# | SQL Server | M | M | M | M | M | U | U |

**The results gate, stated so a thin campaign cannot ship as this note.** These rows are published only because both halves hold: at least
one full breakdown cell exists (Go × PostgreSQL: claim, WASM load, replay and finalize each from its named instrument) **and** the store-side
history load was measured on all three dialects. An invocation whose live-scrape control fails, or whose store proxy cannot establish K+3 on a
dialect, is UNMEASURED and its results are not published. All seven cells here cleared both halves.

The two Python cells on MySQL and SQL Server are **UNMEASURED by scope**, not by failure: the sibling resident-latency campaign published no
Python row on either dialect either (`resident-latency/raw/` holds `latency-pg-python.jsonl` only), and the pre-registered sacrifice order
(Go, then Python, then C#) put the C# cells first once Python × PostgreSQL was in hand. Their names are here so the matrix says what was not
measured rather than leaving a reader to infer it from a missing file.

On the held arm (`on`, `on2`) three of the components mean something different, and the raw rows say which:

- **claim** is a **DERIVED zero**: no `claimed workflow` line for this run on a held path. The claim histogram's delta is printed raw and is
  **not attributable** — a held run leaves the `--concurrency 1` slot free, so the worker keeps polling and every empty claim call is an
  observation (the metric is deferred around every `claimGeneral` call, `setup.go:10696`). The `claim_count` arrays in the raw rows show it
  moving between 0 and 1 on the held arm.
- **WASM load** is a **measured zero**: the series is present and its delta is 0.
- **replay** is **UNMEASURED by absence**: a held run never left its first execution, and an initial execution records
  `cleat_fresh_duration_seconds`, not `cleat_replay_duration_seconds` (`setup.go:5163-5166`). On a worker that only ever held runs the replay
  series is absent from the page altogether. The held row's `replay_log_ms` is that fresh execution's `replay_ms` — its park-spanning
  `engineElapsed`, hundreds of milliseconds — printed for context only and never as a wake cost.
- **finalize** is measured, at completion, and grows with K (the segment that finishes after the hold carries the wait's history).
- the **store proxy** is published on both arms: on the held arm it is the cost the hold avoided.

## The two UNMEASURED components and their reasons

- **instantiation, every guest, every dialect.** The Go wasip1 branch returns at `engine/backend_wasmtime.go:1219`, inside `if lang == "go"`
  opened at `:1017`; the `TIMING-WASMTIME` print is at `:1288-1296`, reachable only from the non-Go fall-through opened at `:1263`. The
  component path returns even earlier, at `:930` into `ExecuteComponentCGo`, which emits no timing at all. No campaign guest reaches the
  print, and no production edit is allowed for this child.
- **history load on the worker path, every cell.** `execStore.LoadEventHistory(w.ctx, wf.ID)` at `setup.go:4653` had no duration instrument when measured;
  cleat#5172 added `elapsed_ms` to the `DebugTiming` line (`:4682-4684`), and no published row has run with it.

**Replay is not a leaf component, and must not be read as one.** `cleat_replay_duration_seconds` is `time.Since(engineStart)` around the whole
`eng.Replay(...)` call (`setup.go:5149`, `:5164`), and `Engine.Replay` (`engine/replayer.go:14`) compiles, links, instantiates, replays history
and runs the guest to the segment's return. **Replay therefore contains compile+link+instantiate and the post-wake guest step**, and
"instantiation UNMEASURED" is never a partition of the replay number. The replay's intercept in the fit below is where those costs live.

## The measured rows

All numbers are milliseconds, each the **median of the trials that passed that component's own gate** (up to 5, after the discarded first run
of each cell), `CLEAT_BENCH_REPS=1`, `CLEAT_BENCH_POLL=500ms`, `--concurrency 1`; the raw rows carry every trial's per-component window count
beside its mean, and `claim_attribution` states how many trials contributed. **A component whose gate refused some trials is a median of the
rest, not of the whole rep:** a trial whose claim window saw two `cleat_claim_latency_seconds` observations (the idle poll and the real
claim) is refused rather than averaged, and the row's `claim_attribution` then reads "measured on 4 of 5 trials" and its `claim_unmeasured`
names the refusal. In the run published here every measured-arm claim trial passed its gate, so each claim column is a median of 5 and each
`claim_attribution` says so. "store" is the history-load proxy; "events" is what it read (the K+3 gate).

| guest | dialect | K | arm | claim | WASM load | replay | finalize | store history | events |
|---|---|---:|---|---:|---:|---:|---:|---:|---:|
| Go | PostgreSQL | 0 | on | 0.0 | 0.0 | — | 30.2 | 0.7 | 3 |
| Go | PostgreSQL | 0 | off | 4.7 | 1.1 | 31.9 | 20.3 | 0.7 | 3 |
| Go | PostgreSQL | 0 | on2 | 0.0 | 0.0 | — | 32.9 | 0.7 | 3 |
| Go | PostgreSQL | 10 | on | 0.0 | 0.0 | — | 35.3 | 0.8 | 13 |
| Go | PostgreSQL | 10 | off | 4.6 | 0.9 | 24.8 | 19.1 | 0.9 | 13 |
| Go | PostgreSQL | 10 | on2 | 0.0 | 0.0 | — | 28.5 | 0.8 | 13 |
| Go | PostgreSQL | 100 | on | 0.0 | 0.0 | — | 55.7 | 1.1 | 103 |
| Go | PostgreSQL | 100 | off | 4.1 | 1.0 | 40.1 | 21.0 | 1.1 | 103 |
| Go | PostgreSQL | 100 | on2 | 0.0 | 0.0 | — | 48.1 | 1.1 | 103 |
| Go | PostgreSQL | 500 | on | 0.0 | 0.0 | — | 154.5 | 2.6 | 503 |
| Go | PostgreSQL | 500 | off | 3.7 | 1.1 | 46.5 | 20.9 | 2.6 | 503 |
| Go | PostgreSQL | 500 | on2 | 0.0 | 0.0 | — | 160.4 | 2.7 | 503 |
| Go | MySQL | 0 | on | 0.0 | 0.0 | — | 13.4 | 0.7 | 3 |
| Go | MySQL | 0 | off | 9.1 | 1.2 | 45.8 | 10.7 | 0.7 | 3 |
| Go | MySQL | 0 | on2 | 0.0 | 0.0 | — | 14.1 | 0.5 | 3 |
| Go | MySQL | 100 | on | 0.0 | 0.0 | — | 24.7 | 1.1 | 103 |
| Go | MySQL | 100 | off | 5.3 | 1.0 | 38.1 | 7.5 | 0.7 | 103 |
| Go | MySQL | 100 | on2 | 0.0 | 0.0 | — | 20.0 | 1.2 | 103 |
| Go | SQL Server | 0 | on | 0.0 | 0.0 | — | 23.1 | 1.7 | 3 |
| Go | SQL Server | 0 | off | 12.0 | 8.5 | 32.5 | 13.6 | 1.4 | 3 |
| Go | SQL Server | 0 | on2 | 0.0 | 0.0 | — | 20.1 | 1.6 | 3 |
| Go | SQL Server | 100 | on | 0.0 | 0.0 | — | 54.9 | 2.1 | 103 |
| Go | SQL Server | 100 | off | 9.7 | 6.9 | 43.3 | 14.1 | 2.5 | 103 |
| Go | SQL Server | 100 | on2 | 0.0 | 0.0 | — | 53.2 | 2.0 | 103 |
| Python | PostgreSQL | 0 | on | 0.0 | 0.0 | — | 30.1 | 0.8 | 3 |
| Python | PostgreSQL | 0 | off | 4.9 | 1.1 | 37.7 | 17.8 | 0.8 | 3 |
| Python | PostgreSQL | 0 | on2 | 0.0 | 0.0 | — | 32.0 | 0.7 | 3 |
| Python | PostgreSQL | 100 | on | 0.0 | 0.0 | — | 65.0 | 1.2 | 103 |
| Python | PostgreSQL | 100 | off | 5.2 | 1.0 | 36.9 | 17.5 | 1.1 | 103 |
| Python | PostgreSQL | 100 | on2 | 0.0 | 0.0 | — | 57.0 | 1.2 | 103 |
| C# | PostgreSQL | 0 | on | 0.0 | 0.0 | — | 33.9 | 0.7 | 3 |
| C# | PostgreSQL | 0 | off | 5.3 | 1.2 | 41.0 | 24.9 | 0.7 | 3 |
| C# | PostgreSQL | 0 | on2 | 0.0 | 0.0 | — | 31.8 | 0.8 | 3 |
| C# | PostgreSQL | 100 | on | 0.0 | 0.0 | — | 56.8 | 1.1 | 103 |
| C# | PostgreSQL | 100 | off | 5.4 | 1.1 | 41.1 | 23.2 | 1.1 | 103 |
| C# | PostgreSQL | 100 | on2 | 0.0 | 0.0 | — | 58.3 | 1.4 | 103 |
| C# | MySQL | 0 | on | 0.0 | 0.0 | — | 8.2 | 0.6 | 3 |
| C# | MySQL | 0 | off | 9.7 | 1.1 | 51.8 | 10.9 | 0.6 | 3 |
| C# | MySQL | 0 | on2 | 0.0 | 0.0 | — | 14.5 | 0.6 | 3 |
| C# | MySQL | 100 | on | 0.0 | 0.0 | — | 23.9 | 1.2 | 103 |
| C# | MySQL | 100 | off | 7.2 | 0.7 | 48.4 | 11.4 | 0.6 | 103 |
| C# | MySQL | 100 | on2 | 0.0 | 0.0 | — | 21.9 | 0.6 | 103 |
| C# | SQL Server | 0 | on | 0.0 | 0.0 | — | 17.7 | 1.4 | 3 |
| C# | SQL Server | 0 | off | 12.7 | 4.9 | 46.9 | 19.1 | 1.6 | 3 |
| C# | SQL Server | 0 | on2 | 0.0 | 0.0 | — | 18.4 | 2.0 | 3 |
| C# | SQL Server | 100 | on | 0.0 | 0.0 | — | 56.3 | 2.2 | 103 |
| C# | SQL Server | 100 | off | 8.0 | 4.4 | 45.9 | 14.6 | 2.2 | 103 |
| C# | SQL Server | 100 | on2 | 0.0 | 0.0 | — | 50.8 | 2.3 | 103 |

A `—` in replay on an `on`/`on2` row is the held wake's **UNMEASURED by absence** described above, not a failed trial. Every replay figure in
an `off` row is a measured wake replay.


### Go × PostgreSQL, the gate cell

The gate cell runs K = 0, 10, 100, 500 so the replay fit has four event counts (3, 13, 103, 503). On the **suspended arm**:

| K (prior calls) | events in history | replay ms | replay_ms from the run's own line |
|---:|---:|---:|---:|
| 0 | 3 | 31.91 | 31 |
| 10 | 13 | 24.81 | 24 |
| 100 | 103 | 40.11 | 40 |
| 500 | 503 | 46.53 | 46 |

Fit: slope **33.9 µs per event** (n = 4 points; standard error 15.3 µs/event; 95% interval with t(2) = 4.303: **−31.8 to +99.5 µs/event**; R² = 0.71), intercept **30.57 ms**; residuals (ms, in K order) 1.24, -6.20, 6.05, -1.09.

The slope cannot be separated from zero on four points, and an earlier run of this same cell on this branch (`4885a3f8`, its `docs/benchmarks/resident-latency-breakdown.md:211`; same image digest and machine, and the same measurement code per `git diff 4abc29a4 8419aa8e`) gave **63.2 µs/event** (SE 17.1; interval −10.2 to +136.6) with the intercept agreeing closely (30.17 vs 30.57 ms). The fixed cost replicates; the per-event slope is **indicative, not measured to the digit**. Read it with its interval; the follow-up flag `--resident-replay-per-event` (`cmd/cleat-worker/config.go:193`, still UNMEASURED, 0) is not settled by this note.


**DERIVED**: the slope is the marginal replay cost per event in the run's history and the intercept is what replay costs at an empty
history — compile, link, instantiate and the wake's own guest step, which this child cannot separate (see the instantiation row). Compare the
intercept with the 0.44–0.67 s per claim the resident flag's default cites (`cmd/cleat-worker/config.go:193`); it is a different quantity over
a different window and the two are not equated here.

## Reproducing a cell

One cell per invocation. The binary's working directory is `tests/chaos`, so `CLEAT_BENCH_OUT` must be absolute.

    # PostgreSQL × Go, the gate cell (K = 0,10,100,500)
    CLEAT_CRASH_DB='postgres://…' CLEAT_BENCH_IMAGE='postgres@sha256:…' \
    CLEAT_BENCH_ROWS=breakdown CLEAT_BENCH_TRIALS=5 CLEAT_BENCH_REPS=1 CLEAT_BENCH_K=0,10,100,500 \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/breakdown-pg-go.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyOnPostgres$' -count=1 -timeout 90m -v

    # MySQL or SQL Server × Go (K = 0,100)
    CLEAT_TEST_MYSQL='root:<pw>@tcp(127.0.0.1:<port>)/mysql?tls=false&parseTime=true&multiStatements=true' \
    CLEAT_BENCH_DIALECTS=mysql CLEAT_BENCH_IMAGE='mysql@sha256:…' \
    CLEAT_BENCH_ROWS=breakdown CLEAT_BENCH_TRIALS=5 CLEAT_BENCH_REPS=1 CLEAT_BENCH_K=0,100 \
    CLEAT_BENCH_OUT=$PWD/docs/benchmarks/resident-latency/raw/breakdown-mysql-go.jsonl \
      go test -tags 'chaos bench' ./tests/chaos -run '^TestBenchResidencyLatencyAcrossDialects$' -count=1 -timeout 90m -v

    # a Python or C# cell: the same command with CLEAT_CHAOS_GUEST=python|csharp. The Python guest needs componentize-py 0.25.1
    # (python-sdk/componentize-py-requirements.txt); the C# one builds in the pinned .NET SDK container.

The knob set and the row semantics are in `tests/chaos/README.md`, "The per-wait breakdown row".

## Follow-up instrumentation (not built here)

The two UNMEASURED columns are cheap to make measurable without touching what the engine does:

1. Move the existing `t0..t3` `TIMING-WASMTIME` print above the `if lang == "go"` branch (`engine/backend_wasmtime.go:1047` and the `if DebugTiming` print at
   `:1316-1318` on `0e0f4fe9f`, 2026-12-29; the `:1017` and `:1288` this item cited had moved by 30 lines) so instantiation is measured for every core-module guest, and bracket `componentInstantiate` for the component path.
2. **Built in cleat#5172, as `elapsed_ms` on the `loaded history events` line (`logHistoryLoaded`, `cmd/cleat-worker/history_load_timing.go:42-43`, called from `setup.go:4756`; the `setup.go:4683` this item cited had moved) under `CLEAT_DEBUG_TIMING`, not a histogram.** The cell stays
   UNMEASURED until a campaign runs with the flag; the instrument measures the worker-path history load where it happens, rather than proxied.
3. The `CLEAT_DEBUG_TIMING`-gated `TIMING:` lines the engine already writes per durable call are not a substitute for either: they are off
   in every published row because enabling them writes into the same process the rows are measured from.

Until then this note publishes the two columns as UNMEASURED with the reason, and the store proxy beside them as the labelled quantity it is.

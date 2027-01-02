# cleat-worker Configuration Reference

The `cleat-worker` is a production worker daemon that polls the database for
runnable workflow instances, loads WASM modules, replays event history, and
drives execution. It supports PostgreSQL, MySQL, and SQL Server backends.

    cleat-worker [flags]

---

## Core flags

### --db

| Type | Default | Env var |
|------|---------|---------|
| string | `""` (required) | `CLEAT_DATABASE_URL` |

PostgreSQL (or MySQL/SQL Server) connection URL. The worker connects to your
existing database; it does not manage it. Example:

    --db "postgres://user:pass@localhost:5432/cleat?sslmode=disable"
    --db "user:pass@tcp(localhost:3306)/cleat"
    --db "sqlserver://user:pass@localhost:1433?database=cleat"

The MySQL form carries no `mysql://` scheme prefix, and that is deliberate: `go-sql-driver/mysql`
has no concept of a scheme and does not strip one, so a `mysql://` DSN is unusable — in two
different ways, depending on its shape:

- `mysql://user:pass@host:3306/db` is rejected by the driver's own parser, which reads the address
  as a network name and reports `default addr for network 'host:3306' unknown`. It never reaches a
  server, so the message names neither the DSN nor the scheme.
- `mysql://user:pass@tcp(host:3306)/db` parses, with `mysql` read as the username, so the connection
  is attempted as that literal user and refused as one (`Access denied for user 'mysql'@…`).

Neither message names the scheme, which is why the tools refuse such a DSN rather than letting it
through. `cleatctl` rejects a `mysql://`-prefixed DSN before any driver sees it, naming the scheme
and giving the correct form (cleat#2962); `cleat`'s PostgreSQL-only subcommands refuse a MySQL-shaped
DSN too, naming the dialect. Dialect detection still *recognises* a `mysql://` prefix — as a
heuristic for what someone may paste, not as a claim that the DSN connects — so a recognised shape
is not a working one here (cleat#2938).

A MySQL session whose `time_zone` is not UTC introduces a DST-sized blind spot in
`--idempotency-key-retention`'s bound — see `docs/durable-calls.md`'s "Compared against the
store's own clock" section for the exact `time_zone` DSN parameter to pin it, if that precision
matters to your deployment.

---

### --driver

| Type | Default | Description |
|------|---------|-------------|
| string | `"postgres"` | Database driver: `postgres`, `mysql`, or `mssql` |

Selects the database backend. Must match the `--db` URL scheme.

---

### --schema

| Type | Default | Env var |
|------|---------|---------|
| string | `"public"` | -- |

PostgreSQL schema for cleat tables. Sets `search_path` on connections; runs
`CREATE SCHEMA IF NOT EXISTS` on startup.

**Core tables honour this as of [#1287](https://github.com/cleat-team/cleat/issues/1287); two things
still do not.** Before that fix the flag set where the runtime connection *looked* and not where the
migrations *built*, so a non-default value did not degrade — the worker could not finish its core
migrations at all. What it now covers, and what it does not:

| | follows `--schema` |
|---|---|
| core tables, indexes, procedures, `schema_migrations` | yes |
| plugin tables and `plugin_migrations` | yes |
| the `admin` and `cleat` schemas | **no** — those names are fixed, so two pools in one database share them |

So a worker's own tables are isolated. "Multiple isolated worker pools on a single database cluster"
is a stronger claim than that and is **not** yet supported: `admin` and `cleat` are shared, and the
`SECURITY DEFINER` functions in `admin` have not been examined for what they do when two pools use
them. Treat `--schema` as "put this worker's tables somewhere other than public", not as a tenancy
boundary.

---

### --api-addr

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | HTTP API listen address (e.g. `:8080`) |

When set, the worker starts an HTTP server with endpoints for workflow
management, schedules, definitions, signals, promises, health checks, an admin
drain API, and Prometheus metrics (`/metrics`). An embedded Svelte web UI is
served at the root path.

---

### --cors-allowed-origins

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Comma-separated list of exact origins (e.g. `https://app.example.com`) allowed to make cross-origin requests to this worker's HTTP API |

**Off by default.** An empty value disables CORS entirely: no preflight
handling, no `Access-Control-*` response headers, byte-identical behavior to
a worker built without this flag. There is no implicit default-allow
fallback.

When set, each listed origin gets exact-match CORS support: preflight
(`OPTIONS`) requests get the allowed methods and headers back, and ordinary
requests get `Access-Control-Allow-Origin` set to the matched origin.
Origins are matched by **exact string equality** — there is no wildcard
matching, and `*` is never written to a response header, so the unsafe
combination of a wildcard origin with a credentialed request has no code
path that can produce it. A disallowed origin's preflight is refused (403);
a disallowed origin's ordinary request reaches the worker normally (so a
non-browser caller with an unrecognised `Origin` header is never
server-side blocked) but gets no CORS headers, which is what makes the
browser itself withhold the response from that origin's own JavaScript.

**A browser holding a tenant API key is a deployment choice with real
risk.** This worker's auth is a bearer token in the `Authorization`
header — exactly the kind of credential a CORS allowlist exists to let a
browser attach to a cross-origin request. If that token lives in
JavaScript running in a browser, any script able to run on an allowed
origin (a dependency, an XSS, a compromised build step) can read and
exfiltrate it. **The recommended default is the same-origin proxy pattern
(see `#2344`/the fullstack template)**, where the frontend never holds a
cleat API key at all and the proxy injects it server-side. Reach for this
flag only when a same-origin proxy genuinely isn't an option for your
deployment, and treat the origins you list as holders of a real credential.

---

### --health-check-interval

| Type | Default | Description |
|------|---------|-------------|
| duration | `30s` | Interval for background loop health checks |

The worker's internal watchdog checks the health of background loops (polling,
compaction, memory monitoring) at this interval. Set to `0` to disable the
watchdog entirely.

---

## Schema migration

A worker does **not** migrate the database when it starts (cleat#2117). A normal
start verifies the schema and refuses to start if it is behind; migrating is a
deploy step.

### --migrate-only

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Apply the core and plugin migrations and exit |

Exits `0` when the schema is current and non-zero on any failure, having started
nothing else: it exits before the worker registers and before it reads the secrets,
so it needs no master key. Use `--migrate-db` for a DSN with DDL rights (default:
`--db`). Idempotent: a second run on a migrated database changes nothing. Safe if
several run at once, or alongside a `--migrate-on-start` worker: they queue on a
named lock in the database, on every dialect. A plugin migration that fails fails
the run.

**It refuses a stop-first migration while workers are live (cleat#3760).** If a
pending migration carries `-- cleat-stop-first: <reason>` in its leading comment block,
`--migrate-only` reads the worker registry before it changes anything, on every shard
and on the MySQL tenant database, and exits non-zero while any worker has heartbeated
within `--live-worker-window`, naming the workers and the next step. An additive
release is never refused. See
[Stop-first migrations](../operations/upgrading.md#stop-first-migrations-are-refused-while-workers-are-live).

---

### --live-worker-window

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | How recently a worker must have heartbeated to block a stop-first migration |

`--migrate-only` only. A crashed worker's row stops blocking the migration this long
after its last heartbeat. Keep it at least twice the fleet's `--heartbeat`: a shorter
window can miss a live worker. Above 0 and at most `24h`.

---

### --allow-live-workers

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Migrate a stop-first release without checking for live workers |

`--migrate-only` only. Never the default: use it once you know every worker is stopped.

---

### --migrate-on-start

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Let this worker apply pending migrations at startup |

The behaviour every worker had before cleat#2117, kept as an explicit opt-in for a
single node or development, where there is no deploy step. A fleet should use
`--migrate-only`.

**What a normal start does instead.** It reads the migration tracking tables (as the
runtime role, no DDL rights needed) and:

| the schema is | the worker |
|---|---|
| **behind** — a migration this binary ships is not applied | refuses to start; the message says which and how to fix it |
| **equal** | starts |
| **ahead** — migrations applied that this binary does not ship | starts, and logs a warning naming both versions |

Ahead starts because a rolling upgrade migrates to the new version while workers on
the old one are still running or restarting; refusing there would wedge the rollout
on the workers it is replacing. It relies on migrations staying additive within a
release line. That is the schema's rule only: it does not make a rolling upgrade
supported, and for 0.5.0 to 0.6.0 it is not (see
[Upgrading](../operations/upgrading.md#automatic-migration-recommended)).

---

## Concurrency

### --concurrency

| Type | Default | Description |
|------|---------|-------------|
| int | `10` | Maximum workflow executions running at once per worker; a run held through a wait does not count |

Controls how many workflows a single worker process can execute in parallel.
A run held on the worker through a sleep, signal wait or promise wait (`--resident-max-runs`) is not executing, so it does not take a slot: a worker whose slots
were all held still claims other work. When the wait of a held run ends, it waits for a free slot before it runs again, so executing runs stay within
`--concurrency`; at the memory hard limit and while the worker is draining it is instead sent back and replayed, as a held run is.
Used alongside memory-aware dynamic concurrency when `--memory-soft-limit` is
configured.

---

### --max-reclaim-per-tick

| Type | Default | Description |
|------|---------|-------------|
| int | `200` | Maximum stale instances the reaper reclaims per tick (`0` = unbounded) |

The reaper reclaims any instance whose heartbeat predates the **reclaim
window** — derived from `--heartbeat` as `--heartbeat + a 30s tolerated-stall
margin + 2 × the database-call deadline + a fixed SQL Server reconnect
allowance + the retry interval + 1s`, about **47s** at the default 5s
heartbeat (raised from ~14.5s, cleat#3258, to actually cover a real
multi-second database-network stall), or exactly `--reclaim-timeout` when that
is set. (This is *not* the membership lease, `max(2 × --heartbeat, 10s)`, which
answers a different question and is swept separately.) **Any stall that outlasts
that window ages every running instance past it at once**, because they all
heartbeat through the same table — a migration holding `ACCESS EXCLUSIVE` at
worker boot, a database failover, a paused volume. Without a bound, the sweep
after the stall reclaims the entire running set in one statement and every
in-flight workflow replays simultaneously, against a database that has just
finished whatever stalled it.

No data is lost — fencing guarantees that — but it is a self-inflicted
thundering herd at the moment the database can least absorb one. See
[cleat#1320](https://github.com/cleat-team/cleat/issues/1320).

The bound changes the **rate** of recovery, never whether it happens: the sweep
is ordered by heartbeat age, so the longest-stale are reclaimed first and the
rest follow on later ticks. At the default `--concurrency` of 10, `200` is
twenty workers' worth per tick and the reaper ticks at most every 10s, so an
ordinary failure — one worker, or several — is reclaimed in a single tick and
never reaches this limit.

When it does bind, the worker logs at WARN:

    Reaper: hit the per-tick reclaim limit; more instances remain stale
      count=200 limit=200

That line is the only place a whole-set stall is visible: a bounded sweep and a
sweep that happened to find exactly that many look identical in the count alone.

`0` disables the bound and restores the previous behaviour.

---

### --task-queue

| Type | Default | Description |
|------|---------|-------------|
| string | `"default"` | Comma-separated task queues to poll |

A worker can poll multiple queues. Example:

    --task-queue "default,gpu,high-memory"

---

## Timing

### --heartbeat

| Type | Default | Description |
|------|---------|-------------|
| duration | `5s` | Heartbeat interval |

The worker updates its heartbeat in the database at this interval. A run whose
heartbeat predates the **reclaim window** (see `--reclaim-timeout`, and note it
is not the lease below) is treated as abandoned and made available to other
workers.

**Must be below 150s.** `cleat-worker` refuses to start otherwise. A secret
writer (`set-secret`, `reseal-secrets`) counts a worker as live for five minutes
after its last heartbeat, and the worker re-checks its secrets after a gap longer
than `max(2 × --heartbeat, 10s)`. At 150s or more that threshold reaches the
writer's five minutes, so a stalled worker could be written past and resume
without noticing.

---

### --reclaim-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` | How long a run may go without a heartbeat before another worker may claim it (`0` = derive from `--heartbeat`) |

`0` derives it as the window `--max-reclaim-per-tick` documents (about 47s at
the default heartbeat), which is the historical behaviour and changes nothing.
Set it to decouple the two: the heartbeat is how often a **live** worker checks
in, while this is how long a **dead** one's work stays stranded — and a database
outage stops the heartbeat without the worker being dead. Sizing it to a failover
window (tens of seconds for streaming replication, longer for managed Multi-AZ)
buys outage tolerance at the cost of that much extra delay before a crashed
worker's runs are recovered.

Refused if below `2 × --heartbeat`, which would reclaim runs whose workers are
heartbeating normally. It does **not** move the worker-membership lease, which
answers a different question — which workers exist, for shard distribution — and
still follows `--heartbeat`.

---

### --held-reclaim-after

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` | How long a run **held in memory** through a wait (`--resident-max-runs`) may go without a heartbeat before another worker may claim it (`0` = derive, negative = off) |

cleat#4275. A worker that dies while holding a run leaves it `running` and assigned
to the dead worker, so, unlike a suspended run, it is not claimable until the
reaper reclaims it. At `--reclaim-timeout` (about 47s at the default heartbeat) that
is how long it waits, and the wait does not add to the sleep's own time: measured on PostgreSQL at the defaults
with a real `SIGKILL`, a held run's next step ran about 49 to 50s after the first
(three runs on develop, three on the 0.6.0 release tip).

`0` derives the held window as the reclaim window **without its database-stall
allowance**, about 17s at the default heartbeat. That allowance is what keeps a
database stall from reclaiming a running run whose heartbeat the stall delayed,
where a false reclaim repeats an effect. A held run is not executing, and a hold
ends only through a claim check that is a fenced write, so a held run reclaimed by
mistake costs one replay and not a repeated effect.

How it works: the holder marks the run held at the generation it holds (fenced on
its claim) when a hold starts, and clears the marker, again fenced, **before** the
hold's claim check returns and the guest resumes. A marker is read only while it
names the run's current generation, so one that outlives a reclaim does nothing to
the next owner. Only a marked run is reclaimed at this window; every other run is
reclaimed at `--reclaim-timeout` as before.

The reaper still waits a full `--reclaim-timeout` after any database trouble of its
own before it reclaims anything, so a database-wide stall does not reclaim every
held run at once, and `--max-reclaim-per-tick` still bounds a sweep.

Refused below the derived floor. Ignored (no fast path) when it is not shorter than
the reclaim window. A negative value turns the fast path off.

---

### --heartbeat-max-connections

| Type | Default | Description |
|------|---------|-------------|
| int | `3` | Database connections reserved for heartbeat writes |

Opens a small connection pool used only for heartbeat writes, isolated from the
execution pool. cleat#2009: a saturated execution pool (long-held connections
claiming or deferring workflows) can starve a heartbeat on the shared pool, and
a missed heartbeat is what triggers reclaim -- so pool exhaustion under load
looked like a dead worker. Reserving a few connections up front removes the
contention.

Set to `0` to disable the reserved pool and share the execution pool as before.
Negative values are refused at startup.

Counted in the worker's connection budget census (`--connection-budget`) as its
own `heartbeat=N` term.

**Not yet supported on a sharded deployment (`--shards-file`).** A sharded
worker's heartbeat stays on the execution pool regardless of this flag.

**Which runs it covers.** Every tenant's, on PostgreSQL and SQL Server. A worker
that serves other tenants (`--claim-across-tenants`) beats their runs through this
same pool, re-scoped to each tenant per call, so it costs no connection beyond
this flag's ceiling. Before cleat#3571 only the worker's own tenant's runs used
it, and another tenant's beat went through the execution pool. MySQL, whose tenant
is the database a pool was opened on, is single-tenant and has nothing to cover.
It protects against a saturated execution pool; it does nothing for a paused
process or a degraded network path.

A heartbeat that succeeds through this pool still records the worker's database
contact as OK (`recordDBContactOK`), the same signal an idle worker's DB ping
records -- so the DB-health gate cleat#2166 added does not distinguish which
pool answered, only whether the database is reachable.

---

### --poll

| Type | Default | Description |
|------|---------|-------------|
| duration | `500ms` | Poll interval when no work is found |

How long the worker waits between dispatch-loop iterations when no runnable
workflows are found. Without `--claim-across-tenants` (or with `--idle-pass-period 0`, on MySQL, or on a sharded worker) it uses a per-tick progressive backoff up to 6x this value. When claiming across tenants it backs off per completed pass over the tenant list: 1x to 5x this value, then `--idle-pass-period` (see that entry). A run this worker suspended on a timer is claimed when the timer comes due, not at the next backoff tick (cleat#4491); a signal this worker's own API accepts wakes its idle loop the same way, so a suspended signal wait is claimed then on every dialect (cleat#4507). A signal received by another worker, or delivered by a plugin, a webhook or an event trigger, is still claimed at this worker's next tick on MySQL and SQL Server (on PostgreSQL a NOTIFY wakes it).

With `--resident-max-runs` above zero it is also how often a run held through a
store-driven wait (a signal or a promise) checks the store, which bounds how long
a signal, or a promise settlement, can wait on a held run (see
`--resident-max-runs`). A zero or negative value is not
an interval for that purpose and leaves the 500 ms default.

### --max-workflow-duration

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` | Max wall-clock duration per workflow execution |

Maximum wall-clock time a single workflow execution may take (including replay).
Workflows that exceed this duration are cancelled and fail with a timeout error.
Set to `0` (default) to disable the limit.

Example: `--max-workflow-duration 5m`

---

## Sizing a worker by language

What one worker costs depends on the guest language far more than on anything else, and the figures differ by more than an order of magnitude between languages. Every number below is **measured**, says where it comes from, and holds only for the conditions in the last paragraph. The held figures are what `--resident-memory-percent` and `--resident-memory-budget-mb` charge against; the compile figures are what a worker's memory has to cover beside them.

| | Go | Python | C# |
|---|---:|---:|---:|
| **Held run, idle instance** (private memory, Pss, per held instance) | 1.5 MiB | 1.3 MiB | 16.8 MiB |
| **Held run after the guest has handled large objects** (allocated and dropped 256 MiB in 4 MiB chunks) | 19.6 MiB | 9.5 MiB | **32.9 MiB** |
| **What a held run is charged** | its measured linear memory plus 1 MiB for a core module (about 4.75 MiB idle, about 21.5 MiB holding 16 MiB; table figure 24 MiB for a module with more than one memory) | 11 MiB | **34 MiB** |
| **Held runs in the default budget of a 2Gi worker** (20% = 409 MiB, whole runs) | 86 idle, 19 holding 16 MiB (17 at the old 24 MiB figure) | 37 | **12** |
| First distinct component compiled **in the worker** (peak above the level before it) | not measured | +486 to +512 MiB (RSS) | +60 to +118 MiB, of which +60 to +70 is kept (the larger includes the engine's own start-up) |
| Each further distinct component compiled in the worker | not measured | +185 to +268 MiB kept (RSS); up to about 300 MiB (198 to 308 for each of the first four further components, then 44 to 76) in a 2 GiB container | peak +11 to +42 MiB, +9 to +41 MiB kept |
| Same, with **`--component-precompile`** (the worker keeps the artifact, the compile runs in a child) | not measured | +27 MiB | +2.4 MiB |
| Charge of one entry in the compiled-module cache (3.5 times its serialized artifact, cleat#4391) | not applicable (a core module) | 111 to 153 MiB, from serialized artifacts of 31.9 to 43.7 MiB (about 6 to 9 entries per 1 GiB bound) | about 11 to 30 MiB, from artifacts of 3.1 and 8.5 MiB |

**Where each number comes from.** Held, idle: a fit of Pss against the number of held instances, over 1 to 64, three repetitions, R squared 1.0000, 2026-11-22, on the builds with cleat#4386 (C#: 8 MiB GC segments, 48.7 MiB before) and cleat#4387 (Python: dense data segments, 12.1 MiB before). C# after large objects: the paired arm64 SDK fit with GCConserveMemory=9 (see [C# GC measurements](../benchmarks/csharp-gc-options.md)). Earlier Python and C# results after large objects: the stage-0 probe's pattern, re-run on the fixed builds on 2026-11-23, a fit over 4 to 16 held instances, held count read from the held set and equal to N in every row (raw rows: `testdata/heldmem/raw/churn/` on `feature/resident-memory-percent-design`); an independent re-run by a second reviewer gave C# 57.55 MiB (65.1 on the default GC segments), and Python 5.9 MiB with a different guest. Go's 19.6 MiB is the original design measurement of the same pattern, and its idle figure is a fit over held instances of a minimal guest. Compile: the Python figures are the component-memory measurements of 2026-11-23 (one worker process, RSS above the baseline, arm64 Linux) and a 2 GiB container; the C# figures are the container's own `memory.current` for a worker compiling one component at a time in a 2 GiB container, two components of 1.0 and 2.8 MiB with six variants each (one set of code stamped with different metadata, so each is a different cache key with the same compile cost; a fleet of different libraries costs more). Cache charge: `engine/compiled_size_estimate.go`, the measured serialized artifacts of five distinct components (three Python, 31.9 to 43.7 MiB; two C#, 3.1 MiB for a minimal workflow and 8.5 MiB for the conformance one), at the 3.5 times that cleat#4391 charges; before it, the cache charged 4 times the wasm length.

**Rebuild C# workflows to get the lower memory cost.** The SDK defaults to `GCConserveMemory=9` with 8 MiB GC segments (cleat#4440). The smaller heap budget can trigger more frequent collections and affect latency. Set `CleatGcConserveMemoryHex=0` in the workflow project to opt out. A worker charges 34 MiB by language, including old and opted-out C# builds that can still cost about 57 MiB after churn (about 65 MiB with the original GC segments). A workflow holding live data can also exceed the charge. The worker uses `--memory-soft-limit` to check actual process or container headroom before holding a run.

**What a worker needs for compiling, at the same limit.** Measured on a real worker in a container limited to 2Gi, with nine distinct Python components, **one run of each configuration** on one machine. **With `--component-precompile`, which is on by default since 0.6.0**, the compile runs in a short-lived child that returns its memory, and the nine components, 60 held-eligible runs and one more first-time compile all completed with a **peak of 1107 to 1159 MiB** and no kill; six distinct components arriving at once completed in 41 seconds at a peak of 1425 MiB, because **a worker compiles one component at a time**.

**Compiled in the worker instead** (`--component-precompile=false`, or the fallback when a child fails for an ordinary reason), each further distinct Python component **kept 198 to 308 MiB for each of the first four further components and 44 to 76 for each of the next three (mean 175), for good**: the worker reached 1.76 GiB after eight and, before 0.6.0, the container was **killed by the out-of-memory killer** on the ninth (peak 2013 of 2048 MiB), and six distinct components arriving at once reached the limit within 17 seconds and were killed. Since 0.6.0 the worker compiles one component at a time and, **before a compile in its own process, checks the memory the container has left**: it needs between 256 MiB (a small C# workflow) and 800 MiB (a Python-sized component) scaled by the component's size, and below that **the run is released, not failed**, and components already compiled keep running (`--component-compile-min-headroom-mb`, below). With that check, the same cold start of twenty runs on six distinct Python components and a seventh compile, precompile off, completed with no kill at a peak of 1473 MiB (12 runs done, 8 released); with every child forced to fail (a 1 second child timeout) it completed with no kill at 1608 MiB (10 done, 10 released). **That is a degraded mode, not a full-speed one**, and the memory a compile in the worker keeps does not come back, so a refusal usually lasts until the worker is restarted or its limit raised: keep `--component-precompile` on. A child killed by the out-of-memory killer is refused and not compiled in the worker. The forced failure used `--component-precompile-timeout`; a timeout is treated as an ordinary failure, not a kill, so a child that is merely slow, on a heavily loaded node or with `--component-precompile-parallel false`, can reach the fallback without being forced. Fallbacks are counted on `cleat_component_precompile_fallbacks_total{reason}`: a rate there means the flag is not protecting the worker.

**These figures are for the conditions they were measured under, and are floors for a workflow that does real work.** One machine (an arm64 Linux virtual machine; **x86-64 is not measured**); minimal and synthetic guests, not your workflow; **live data is not in any of them**, and a guest that once held 100 MiB keeps it, one for one, since wasm memory never shrinks; a component built before cleat#4386 (C#, 48.7 MiB idle per held run before) or cleat#4387 (Python, 12.1 MiB idle before) costs more per held run than the table says and is charged short, so rebuild your components. `--memory-soft-limit`, which reads the container's real use, is the backstop for all of it.

## Memory Management

### --memory-soft-limit

| Type | Default | Description |
|------|---------|-------------|
| float | `0.80` | Memory soft limit fraction (0.0-1.0) |

When system memory usage exceeds this fraction, the worker scales its concurrency
down; it does not stop claiming. The cap is `round(--concurrency × (1 − p))`, where
`p` rises from 0 at this limit to 1 at `--memory-hard-limit`, and **it is never
below 1 until the hard limit** (cleat#4498): a worker with nothing in flight still
takes one workflow at a time, and a worker with one running takes no second one
(free slots are the cap minus what is in flight). Before cleat#4498 the cap reached
0 as soon as `p` passed 0.5 at `--concurrency 1` (0.75 at 2), and the worker claimed
nothing while idle, with nothing in the log. A worker whose cap is held at 0 or at
the floor logs a WARN saying so (at most one line per 30 s) and an INFO when it lets
go. In-flight workflows keep executing.

**A fraction of what?** Of the worker's memory **limit**, and the usage is that same cgroup's (cleat#4431), **less its inactive file cache** (`memory.stat` `inactive_file`, the kubelet's working set, cleat#4498): the kernel lets a cgroup's page cache grow to its limit and reclaims it there, so the raw counter reads a container that has only read files as full. **With neither a cgroup limit nor `/proc/meminfo` (macOS) the reading is this process's current RSS against the machine's total** (`procrss`, cleat#4196): `/proc/self/statm` on Linux and the `proc_info` syscall on macOS for the RSS, `sysinfo`/`hw.memsize` for the total. That one does see a guest's linear memory, because wasmtime allocates it in this process — but it counts only **this** process, so a machine full of other workloads reads as almost all available and the reading is not machine pressure. On cgroup v2 every cgroup on the worker's own path (from `/proc/self/cgroup`) with a numeric `memory.max` is a candidate, each measured against **its own** `memory.current` (a parent's limit bounds the parent's whole use, siblings included), and **at every reading the one with the least headroom is used**, because that is the level that runs out first and it changes over time; with no limit at any level it is the host's `MemTotal` against the host-wide `MemAvailable` (`/proc/meminfo`), since with no limit the host's memory is what runs out. Before cleat#4431 it read the cgroup mount's root, which is the worker's own cgroup only inside a private cgroup namespace: under `docker run --cgroupns=host`, or a systemd unit with `MemoryMax=`, a 512 MiB container had its fractions taken of the host's memory and the host's usage. The worker logs what it is measuring against once at start-up (`memory monitor`: source, total, used, and both fractions). **The Go heap is the last resort**, reached only when neither the cgroup limit, `/proc/meminfo` nor the process RSS can be read; it does not include a guest's linear memory, so on such a host the worker logs a WARN at start-up saying that these two limits cannot see workflow memory (cleat#4196). **cgroup v1 is not read:** on a v1 host the monitor falls back to `/proc/meminfo`, which is the host's memory, so set a container limit on v2 or size `--concurrency` and the machine's memory together. The residency budget (`--resident-memory-percent`) reads the same limit by the same code.

---

### --memory-hard-limit

| Type | Default | Description |
|------|---------|-------------|
| float | `0.95` | Memory hard limit fraction (0.0-1.0) |

When system memory exceeds this fraction, the worker rejects API-initiated
workflow starts (returns HTTP 503), and its concurrency cap is 0: this is the one
place it claims nothing at all.

---

### --memory-check-interval

| Type | Default | Description |
|------|---------|-------------|
| duration | `2s` | Interval between memory readings |

---

### --memory-sample-retention

| Type | Default | Description |
|------|---------|-------------|
| int | `1000` | Max memory samples per workflow definition |

---

## Residency

A durable sleep that is due soon can be **held on the worker** instead of suspended: the run keeps its instance and wakes in place when the timer fires, with no claim, no instantiation and no replay (cleat#4162, design: `docs/design/resident-suspended-runs.md`). It is **on by default since 0.6.0 (0 in `--resident-max-runs` or `--resident-memory-percent` turns it off)**, and how many runs it holds is a **share of the worker's memory** (`--resident-memory-percent`, 20% by default; cleat#4377), not a fixed count, and a refusal is always the safe answer: the wait suspends exactly as it always has, so a wrong number here can only hold less than it could.

**What is and is not measured, so you can judge the defaults.** The memory of a held instance is measured for *minimal* guests and then after a guest has allocated and dropped 256 MiB in 4 MiB chunks (Go 2.5 MiB, 19.6 MiB after churn; Python 1.3 MiB, 9.5 after; C# about 17 MiB with the current SDK, 32.9 after; and 12.1, 12.1 and 48.7 MiB before cleat#4382 and cleat#4386), not for real workflows. A Go core module is instead charged the linear memory it measured at its wait plus 1 MiB (cleat#4426; see below); a component is charged its figure after that churn, rounded up (**Python 11 MiB, C# 34 MiB**, the last two plus 1 MiB for the store and session; the Python and C# figures were measured on an arm64 Linux VM only, **x86-64 is not measured**). **Older components can cost more at the same charge.** Python builds without dense data segments can cost about 8 MiB more. C# builds without memory conservation cost about 57 MiB after churn, or about 65 MiB with the original segments. Rebuild components and use `--memory-soft-limit` to guard actual usage. **The compiled component is deliberately not charged**: it lives in the worker's code cache (an LRU) whether or not anything is held, so a worker that ran the workflow already carries it, and the measured per-process figure (Python about 500 MiB, C# about 81 MiB) also included the Go and wasmtime baseline; it belongs to `--memory-soft-limit`, not to this budget. **A hold never outlives its code's cache entry**: a held instance keeps its compiled code alive even after the cache evicts it, so when the cache evicts a module or component every held run of it is sent back (it suspends, and the next claim replays it, which recompiles); the worst case stays bounded by the cache, as it is without residency. **The table figures do not include what a guest allocates before it blocks**: measured, a Python or C# guest that touched 64 MiB cost about 64 MiB more, so these are the cost of the runtime and a floor for a guest that does real work (a Go core module's measured charge is the exception: the linear memory it grew before the wait is in the size that is read, so it does include that growth); the default budget (`--resident-max-runs` times the dearest language) can still be exceeded by real guests, and `--memory-soft-limit` is the second guard. A component the build did not stamp as C# is detected as Python and charged as Python. The fixed cost of replaying a run is measured (0.44 to 0.67 s per claim for a minimal guest); the cost per recorded event is **not**. The multiplier, the floor and the cap are a starting point and **not measured**; tuning them on real workflows is cleat#4187. So the defaults are conservative, and with the per-event cost left at 0 every run gets the floor as its window.

**Go, Python and C# guests are held, through durable sleeps, signal waits (`await_signals`) and promise waits (`await_promise`).** Java, Rust and JavaScript have no measured per-instance figure and are refused, and the other waits (children, updates) are not held yet. **A store-driven wait is held only if its own timeout is within the window, so at the defaults only short request/reply waits (timeouts up to about 10 s) are held and long approval waits are not, by design:** a held run checks the store on every `--poll` interval, and polling a wait that lasts minutes to save one replay would cost more than it saves. **How a held store-driven wait wakes:** the run asks the store whether what it waits for has arrived, once straight after it is held (so a write committed just before is found at once) and then every `--poll` (500 ms by default), all inside one hold, so its wall-clock limits are paused for the whole hold and restart once, at the end. The question is `PollSignal` for a signal (a delivery of any awaited name) and `GetPromise` for a promise (a status of `resolved` or `rejected`); both are pure reads that consume and advance nothing, so the call's own read after the wake still records and delivers the outcome. That read is the correctness path on PostgreSQL, MySQL and SQL Server alike (no LISTEN/NOTIFY is needed). **On PostgreSQL the worker's `--notify-channel` listener (`cleat_dispatch` by default) also makes every held store-driven wait recheck at once whenever a NOTIFY arrives:** a delivery, and a promise *resolution*, send one — a promise *rejection* does not, because `RejectPromise` sends no NOTIFY, so a rejected promise reaches a held run at its next `--poll` tick, as every settlement does on MySQL and SQL Server. A held run is `running`, so without this the NOTIFY would find nothing to dispatch and the held run would wait for its next `--poll` tick while a suspended one is redispatched at once when the worker has a free slot (a worker at its `--concurrency` limit looks for work again when a slot is freed or at its next `--poll` tick). The NOTIFY carries no payload, so the nudge wakes every held store-driven wait on the worker and each asks its own store question; each hold is limited to one nudge-triggered read per 50 ms, because that channel carries every dispatch wake-up and not only signals. A lost nudge costs nothing but the interval. **What is claimed:** the bar is the end-to-end time from the signal's commit to the guest's next step, where a hold also saves the replay a suspended run does. **Measured:** on real PostgreSQL a nudged hold woke 9 ms after the delivery against a 3 s recheck interval, and 2.8 s with the nudge disabled; MySQL and SQL Server wake within one `--poll`. **Not measured:** the held-versus-residency-off comparison at p50 and p99 (cleat#4306), so "never later than residency off" is not claimed. Each check is one store read per held run for a promise, or one per awaited name for a signal, bounded by `--resident-max-runs`, and is counted by `cleat_resident_rechecks_total{kind,result}` with `kind` `signals` or `promise` and `result` `found`, `none` or `error`; a check that cannot read the store ends the hold and the run suspends. A signal, or a promise settlement, that lands after the last check and before a held run is sent back (drain, memory pressure) is not lost: the release compares the run's signal and promise sequences with their values at claim and wakes it at once instead of at its deadline. **Measured, locally:** a held signal wait resumed 40 to 48 ms after a real delivery against a 40 ms interval on all three stores, and a held promise wait resumed 44, 42 and 39 to 49 ms after a real resolution on PostgreSQL, MySQL and SQL Server (cleat#4301). **Not measured:** the comparison with residency off on a real worker, the cost under load, and delivery from a second worker process (the tests deliver from a separate goroutine on the same store; the store is the shared medium). A held run is in flight, so a worker that starts to drain sends every held run back first, and at the memory hard limit it sends them back too; nothing is held while the worker is over `--memory-soft-limit`.

### --resident-max-runs

| Type | Default | Description |
|------|---------|-------------|
| int | `1024` | Most runs held in memory through a wait that is due soon, a ceiling on the count; 0 turns residency off |

**On by default since 0.6.0 (cleat#4162). Since cleat#4377 this is a ceiling and not the usual limit:** the memory budget (`--resident-memory-percent`) is what normally decides how many runs a worker holds, and 1024 is the largest count the scheduler was measured at. It was 8, "a conservative guess, not a measured optimum", until then; tuning on real workflows is cleat#4187. **If a worker dies while it holds runs, their wakes are delayed until the runs are reclaimed.** The kill-while-held scenario (`tests/chaos`, `TestChaosSigkillWhileAHeldRunSleepsThenReclaim`) kills a worker mid-hold and shows the run is reclaimed and every effect happens exactly once. The wake is delayed because a held run is still assigned to the dead worker, so only the reaper can take it, while a suspended run is simply claimable at its wake time. **What it costs, measured with a real kill at the defaults and no shortened lease** (effect A, an 8 s sleep, effect B; three runs on PostgreSQL, the surviving worker's reaper already past its start-up grace): **without the held-run fast path** (0.6.0) the run was reclaimed 48 to 49 s after the kill and the second effect came **49 to 50 s** after the first. That is consistent with the reclaim window (about 47 s at the default `--heartbeat`, from the formula in `--heartbeat`'s help) plus a reaper tick, which is derived, not measured. With residency off the second effect came **9.2 to 9.5 s** after the first (measured by cleat-review3 in the test harness, on one loaded machine). **With the held-run fast path (`--held-reclaim-after`, cleat#4275)** the same measurement gave **19 to 20 s** (three runs, A to B 19.2 to 19.8 s after the kill). The test harness's own `TestChaosSigkillWhileAHeldRunSleepsThenReclaim` shortens the dead worker's lease, so its 40 to 41 s figure is not the production delay. **Not measured:** where in the heartbeat and the reaper's tick a kill falls (expect up to about 10 s more, derived), a reaper on a worker that has only just started (it also waits out its start-up grace), and MySQL and SQL Server. **In short: a worker crash during a hold delays the sleeping run's wake to the reaper's reclaim, about 50 s measured without the fast path and about 20 s with it, against about 9 s with residency off; every effect still happens exactly once.** A worker that is draining or cordoned, or at its memory hard limit, already sends every held run back (tested). **Since cleat#3552 the claim of a reclaimed run can come up to `--idle-pass-period` after the reclaim on an idle surviving worker that did not itself reclaim it**, because a reclaim sends no NOTIFY (READ: `ReapStaleInstances`, `notifyTerminal`) and wakes only the dispatch loop of the worker whose reaper reclaimed (cleat#4719, READ: `reapOnce` and `reclaimWakeCh` in `cmd/cleat-worker/setup.go`); the figures above were measured before that change (see `--idle-pass-period`).

A held run keeps its instance and one OS thread (measured: about one thread per held instance, 1053 for 1024 Go instances), so this is also a bound on threads. 1024 is the largest count measured; the thread cost above it was not.

**A held run's limits are paused for the hold and start again when it ends.** The wall-clock limits (`--wasm-wall-clock-ceiling` and `--max-workflow-duration`) are per execution *segment*, and a workflow that suspends and resumes gets a fresh deadline each time. A held wait gets the same: the limits do not run while the run is held, and **they restart at their full duration when it wakes**, as does the execution fence (`--wasm-instance-timeout`, which counts only the guest's own execution). So the held time is charged to none of them, and the work before the wait and the work after it do **not** add up against one limit, which is what suspending and resuming would have given. A limit still binds each segment: work after the wake that is longer than a fresh limit times out, as it would in the next segment of a suspended run.

Measured on real wasmtime (a Go guest through `Engine.Execute`, `TestAHeldRunMeetsItsOwnLimitsAndCancelOnRealWasmtime` and `TestAHeldWaitRestartsTheExecutionsLimitsNotJustExcludesTheHeldTimeOnRealWasmtime`):

| case | residency off | residency on |
|---|---|---|
| 150 ms ceiling, 300 ms wait | suspends in 1 ms | held, completes in about 302 ms |
| work 300 ms, wait 300 ms, work 300 ms under an 800 ms ceiling | suspends at the wait in about 304 ms | **completes in about 904 ms** |
| work 500 ms, wait, work 500 ms under an 800 ms ceiling | suspends at the wait in about 503 ms | completes in about 1.3 s: a restart, not just an exclusion of the held time |
| work 50 ms, wait, work 1000 ms under an 800 ms ceiling | suspends at the wait in about 54 ms | times out in the fresh segment: the limit still binds |
| the run's context cancelled while held | | the run is back as a suspension about 2 ms after the cancel |

**Before this was true, residency could fail a run that suspending would not have** (a hold ran through the ceiling and ended in `execution timed out`; after a hold, the work after the wake had only what was left). Both are gone. A **cancelled context** ends a held run at once, whether or not its limits are paused (the row above). **A terminate, a cancel or a reclaim recorded in the store** bumps the run's generation, and this worker learns that from its heartbeat, which can be up to `--heartbeat` (5 s by default) late; a held run whose timer fires before then **would have woken and acted**, which a suspended run cannot do, because it has no claim to win. Measured on a real worker (Postgres, real wasmtime, an 8 s sleep, the same worker with residency off as the control): with the heartbeat withheld past the timer, a terminated held run reached the call after its sleep, 6 to 7 s after the terminate had committed, where the suspended run stopped in under 300 ms and never reached it. So a held run **checks the store before it goes back to the guest** (it runs the worker's heartbeat tick itself, so "lost" means exactly what it means to the heartbeat), every time a wait ends: if it no longer has the run, or cannot find out, the wait suspends and the run is replayed by whoever holds it next. That re-measures as never reaching the call, for terminate and for cancel, with and without the heartbeat having run. It costs one heartbeat tick per wake (one batched query per tenant that has runs in flight; ticks are serialized). What it does not change: the instance stays in memory until the heartbeat or the timer, whichever is first, so a terminated run's memory is held for up to that long.

**What is still refused, and why.** A wait whose limit has **already ended** is not held (the expiry is on its way), and neither is a wait due within **100 ms** of a deadline that **cannot** be paused, which is a deadline on a context the caller supplied (reason `deadline`); either way the wait suspends as it always did. The 100 ms is from a measurement: a hold ended by a cancel was back as a suspension in a median of 0.3 ms and at most 9 ms (6.8 ms under `-race`) over 120 samples of a minimal guest on a loaded machine, so 100 ms is about ten times the worst. It is not measured for a guest with real defers or a large history.

**What bounds a hold now.** Because the limits are paused, the wall-clock ceiling no longer bounds how long a run is held; `--resident-window-cap` (5 minutes by default) does, and so does `--resident-max-runs`. A worker that is draining, or at its memory hard limit, sends every held run back at once.

**Boot validation.** Every `--resident-*` flag is validated when the worker starts **even when `--resident-max-runs` is 0**: a value that cannot work (a cap below the floor, a negative number, a multiplier of 0) stops the worker with a message naming it. The defaults are all valid, so a worker that sets none of them is unaffected.

---

### --resident-memory-percent

| Type | Default | Description |
|------|---------|-------------|
| float | `20` | The share, in percent, of the worker's memory that held runs may be charged; 0 turns residency off |

**The budget is computed once at start-up and logged**, with where the memory figure came from (cleat#4377). The figure is the worker's memory **limit**, in this order: a cgroup v2 `memory.max`; a cgroup v1 `memory.limit_in_bytes` when it is a real limit (the "unlimited" value near 2^63 is not); else the host's **physical** memory (`/proc/meminfo`, or `hw.memsize` on macOS), **with a warning**, because on a host shared with other workloads a share of physical memory can be most of what they need: set a container limit or lower this. A limit at or above the host's memory is no limit. If none of these can be read the budget is 8 runs of the dearest language and a warning says so; residency is never turned on with an unknown budget.

It is the limit and **not what is free now**, so the budget does not shrink as running runs grow; `--memory-soft-limit` is what reacts to real pressure, and it stops a hold while the worker is over it. **20 is the owner's choice, argued from the soft limit's 80%:** the rest has to hold the worker's own baseline (several hundred MB for a Python or C# component) and the runs that are executing, each of which may use up to the per-store limit.

| Worker memory limit | Budget at 20% |
|---|---|
| 512 MiB | 102 MiB |
| 2 GiB | 410 MiB |
| 8 GiB | 1.6 GiB |

What that buys depends on the language, at the per-run charges below. **A Go core module's charge is a reading; a component's is an estimate by language.** A Go run is charged the guest's linear memory as the engine reads it when the run waits, plus a 1 MiB allowance for the store and session; measured on linux/arm64, held Go runs' Pss rose by 1.2 MiB (idle) to 17.5 MiB (16 MiB held) per run against charges of 4.75 and 21.5 MiB ([results](../benchmarks/resident-measured-charge/README.md); x86-64 and a full worker are not measured), and a core module with more than one memory is charged the table figure. A component guest's real size is not readable by the engine, so a component that allocates more than its charge before it waits adds roughly one for one and is caught by `--memory-soft-limit`, not by this budget. Two gauges show it: `cleat_resident_memory_budget_bytes` and `cleat_resident_memory_charged_bytes`. **When the budget is full a wait is refused with reason `memory` and suspends as it always did; nothing is evicted to make room** (evicting the run that wakes furthest away is a follow-up).

---

### --resident-memory-budget-mb

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Memory the held runs may add up to, in MB; 0 means derive it from `--resident-memory-percent`, and a value above 0 overrides that |

A held Go core module is charged the linear memory it measured at its wait plus 1 MiB (cleat#4426): about 4.75 MiB for an idle guest and about 21.5 MiB for one holding 16 MiB, so a guest whose measured linear memory is **more than 23 MiB** is charged more than the 24 MiB the table gives and one below that less (how much live data that is depends on the guest's heap overhead; the 16 MiB fixture's linear memory is 20.5 MiB); at most the per-store memory limit plus 1 MiB, which can exceed the table's dearest figure. A crafted module that keeps memory outside linear memory (tables, GC objects) is charged less than it uses, and `--memory-soft-limit` is the backstop. A component, or a Go wait that carries no size, is charged a per-language figure: **24 MiB for Go** (the figure a core module no longer gets), rounded up from the 19.6 MiB measured after a guest had allocated and dropped about 256 MiB (a minimal guest is 2.5 MiB); **11 MiB for Python** and **34 MiB for C#**: each its measured per-instance cost after a guest has allocated and dropped 256 MiB in 4 MiB chunks (9.48 and 32.9 MiB; about 1.3 and 17 with no churn) plus 1 MiB for the store and session, rounded up. They were 17 and 66 MiB, from the same kind of measurement before cleat#4382 and cleat#4378 made the instances smaller. C# builds with 8 MiB segments alone used about 57 MiB after large-object churn. The SDK now also enables GC memory conservation. Smaller garbage does not grow an instance (256 MiB dropped as 16 KiB or 1 MiB blocks left C# at 16.8 MiB and Python at 1.3 to 2.4). **Live data is not in these figures and cannot be:** wasm memory never shrinks, so a guest that held 100 MiB once keeps it, one for one; `--memory-soft-limit` is the backstop. The figures are for a component built with those changes; one built before them is charged short (see Residency above).

---

### --resident-window-floor

| Type | Default | Description |
|------|---------|-------------|
| duration | `10s` | The shortest a run may be held for; a wait due within this is always eligible |

**Unmeasured**: a starting point. The design notes that 10x a Go run's tiny replay estimate is shorter than a typical wait, which is why a floor exists at all.

---

### --resident-window-cap

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | The longest a run may be held for; a wait due later than this is never held |

**Unmeasured**: a starting point. A held run is still inside `--wasm-wall-clock-ceiling` (5 minutes by default), which is a context timeout around one execution.

---

### --resident-replay-multiplier

| Type | Default | Description |
|------|---------|-------------|
| float | `10` | A wait is held if it is due within this many times the estimated cost of replaying the run, clamped to the floor and cap |

**Unmeasured**: a starting point.

---

### --resident-replay-fixed

| Type | Default | Description |
|------|---------|-------------|
| duration | `500ms` | The fixed part of the estimated cost of replaying a run |

Measured at 0.44 to 0.67 s per claim for a minimal guest.

---

### --resident-replay-per-event

| Type | Default | Description |
|------|---------|-------------|
| duration | `0s` | The per-recorded-event part of the estimated cost of replaying a run |

**Unmeasured, so 0**: until it is measured the window does not grow with a run's history, and every run's window is the floor.

### Reading the residency metrics

A worker with residency on (`--resident-max-runs` above 0) reports every residency series from the moment it starts, at 0: the gauges `cleat_resident_runs` and `cleat_resident_memory_charged_bytes`, and each series of `cleat_resident_parks_total`, `cleat_resident_refusals_total`, `cleat_resident_rechecks_total`, `cleat_resident_evictions_total`, `cleat_resident_refused_history_events_total` (the history length of each refused run, by the labels of the refusal it belongs to) and `cleat_resident_evicted_history_events_total` (the same for each eviction) that the engine can record (a `kind` that cannot end a given way has no series for that outcome: a sleep and a store-driven wait are held, and a store-driven wait is rechecked). A worker that has held nothing therefore reads 0, and a missing `cleat_resident_*` series means the worker has residency off or is not the version that starts them (before 0.7.0 they appeared on their first measurement). A worker with residency off exports none of them.

`cleat_resident_hold_duration_seconds` is the exception: it is a histogram of how long each held wait was held, by `kind` and `outcome`, and a histogram cannot start at 0 without an observation, so it appears on the first hold. Read a missing one beside `cleat_resident_parks_total`: a parks total of 0 means nothing was held. The queries that gather the data window for [cleat#5049](../design/residency-eviction-decision.md) are in that memo's "Collecting the data window" section. The provisioned dashboard (`monitoring/grafana/dashboard.json`) plots the series in its "Residency (cleat#5049 data window)" row: hold-duration quantiles, held waits by kind and outcome, and history events per refusal and per eviction. No alert rule reads these series, because they are inputs to a data window and no threshold has been set for them.

`cleat_workflows_active` is the exception, because it is labelled by workflow name and a worker cannot know the names before it runs them. Its series for a workflow appears when a run of that workflow first starts, so **a missing series means 0**. Write a query that must return a number as `sum(cleat_workflows_active) or vector(0)`, and per workflow as `sum by (workflow_name) (cleat_workflows_active)`, which returns nothing for a workflow that has not run on that worker.

---

## Authentication

### --require-auth

| Type | Default | Description |
|------|---------|-------------|
| bool | `true` | Require API key authentication for HTTP API |

When enabled, all API routes require a `Authorization: Bearer <key>` header.
Auto-generates an API key on first startup if no keys exist, and **prints it into the log**. That
printed form is not for production: set [`--api-key-file`](#--api-key-file) to have the worker keep
its key in a 0600 file and never print it.

---

### --require-signal-auth

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Require signal authorization for cross-workflow signals |

> **Usable now, but still off by default.** `allowed_signals` has a writer as of
> 2026-09-02 — `PUT /api/workflows/{id}/allowed-signals`, below — so the
> instructions in this section are followable. This block used to say the flag
> was unusable, which was true from 2026-08-05 until that writer landed.
>
> The default stays `false` for a reason that is not about the writer: nothing
> populates `allowed_signals` when a workflow *starts*. Turning the flag on today
> denies every signal to every workflow until an operator makes a second API call
> for each one, so it is a per-deployment decision rather than a safe default. It
> becomes one once a workflow can declare its callers at start time.
> See IMPROVEMENT-PLAN §3.15.

When enabled, a workflow or external caller can only signal a target
workflow if its identity appears in the target's `allowed_signals` list.
Applies to WASM `cleat_signal_workflow`, `SendSignalAndWait`, plugin
`env.SignalWorkflow`, and HTTP API signal delivery.

- Workflow identity = its `defName` (definition name).
- Plugins identify by their plugin name (e.g. `"slack-notify"`).
- External HTTP API callers have no `defName`; add `"*"` (wildcard) to
  `allowed_signals` to permit them.
- An empty `allowed_signals` means deny all (fail-secure).

Set to `true` to enable signal authorization. Every workflow starts with an
empty `allowed_signals`, so grant callers before enabling the flag, not after.

#### Reading and setting `allowed_signals`

```
GET /api/workflows/{id}/allowed-signals
    → 200 {"allowed_signals": ["billing-service"]}

PUT /api/workflows/{id}/allowed-signals
    {"allowed_signals": ["billing-service", "*"]}
    → 200 {"allowed_signals": ["billing-service", "*"]}
```

`PUT` **replaces** the whole list rather than adding to it, so revoking a caller
means sending the list without them and clearing it means sending `[]`. Both
verbs are scoped to the calling tenant: a workflow belonging to another tenant
answers `404`, the same as one that does not exist, so the endpoint cannot be
used to discover which ids are in use.

`GET` always returns an array. An unset list comes back as `[]`, never `null`.

---

### --tenant-resolver

| Type | Default | Description |
|------|---------|-------------|
| string | `"single-tenant"` | Tenant resolution mode |

Modes:

| Mode | Description |
|------|-------------|
| `single-tenant` | No tenant extraction; all workflows use the default tenant |
| `header:<name>` | Extract tenant ID from the named HTTP header (e.g. `header:X-Tenant-ID`) |
| `api-key` | Resolve tenant from the API key used for authentication |

---

## DB Credentials

### --db-credential-provider

| Type | Default | Description |
|------|---------|-------------|
| string | `"env"` | DB credential provider: `env`, `vault`, or `aws-secrets-manager` |

Selects how the worker obtains database credentials. The `env` provider reads
the `--db` connection URL directly. The `vault` and `aws-secrets-manager`
providers fetch credentials from HashiCorp Vault or AWS Secrets Manager
respectively, using the path specified by `--db-credential-path`.

---

### --db-credential-path

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path/name for credential provider |

For the `vault` provider, this is the Vault secret path (e.g.,
`secret/data/cleat/db`). For `aws-secrets-manager`, this is the AWS secret
name or ARN. Ignored when `--db-credential-provider` is `env`.

---

## Encryption at Rest

### --encryption-key-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to file containing base64-encoded AES-256-GCM encryption key |

The file must contain a base64-encoded 32-byte (256-bit) key. When set together
with `--encrypt-sensitive-payloads`, sensitive payload fields in event history
are encrypted using AES-256-GCM before being written to the database.

---

### --encryption-key-file-previous

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to a file containing a PREVIOUS base64-encoded AES-256-GCM key, for rolling key rotation |

Read-only: a payload sealed under this key still opens, but every new seal
uses `--encryption-key-file`. Requires `--encryption-key-file` to also be
set — a worker started with this flag alone refuses to start. There is no
`admin.workers`-style gate for this the way tenant-secret rotation has; see
[`docs/how-to/rotate-payload-encryption-key.md`](../how-to/rotate-payload-encryption-key.md)
for the rollout sequence a rolling rotation needs to stay safe.

---

### --encryption-key-file-version

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Version number for the key in `--encryption-key-file` (default 2) |

cleat#3203. Set directly, or leave unset and use
`--encryption-key-file-version-file` instead — not both. Unset, this keeps
the historical hardcoded default (2), so an existing deployment needs no
change to keep its current behavior.

---

### --encryption-key-file-version-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to a file holding `--encryption-key-file-version`'s value |

cleat#3203. Re-read fresh on every `SIGHUP`-triggered reload (see
[`docs/how-to/rotate-payload-encryption-key.md`](../how-to/rotate-payload-encryption-key.md)'s
SIGHUP section), the same way `--encryption-key-file` itself already is.
Mutually exclusive with `--encryption-key-file-version`.

---

### --encryption-key-file-previous-version

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Version number for the key in `--encryption-key-file-previous` (default 1) |

cleat#3203. Same contract as `--encryption-key-file-version` above, for the
previous-key slot.

---

### --encryption-key-file-previous-version-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to a file holding `--encryption-key-file-previous-version`'s value |

cleat#3203. Same contract as `--encryption-key-file-version-file` above,
for the previous-key slot.

---

### --encrypt-sensitive-payloads

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Encrypt sensitive payload and error columns with AES-256-GCM |

PostgreSQL only -- refused at startup on any other `--driver`. When enabled, the
worker encrypts these columns before writing them:

- `event_history`: `request`, `response`, `error`, `signal_payload`,
  `child_input`, `new_input`, `plugin_input`, `plugin_output`,
  `promise_result`, `promise_error`, and `payload` (including a
  `child_workflow` event's `child_input`/`payload` -- a separate write path
  that did not encrypt until cleat#2328).
- `workflow_instances`: `input`, `result`, `error_msg`, `error_code`,
  `error_op`, `cancellation_reason`, `query_state`.
- `workflow_signals.payload`, `.caller` (the caller: cleat#4514; READ, the write
  site is `encryptTextColumnForStorage` in `engine/store_signals.go`).
- `workflow_promises.result`, `.error_msg`.
- `workflow_update_requests.payload`, `.result`, `.error_msg`, `.caller`
  (cleat#4514; READ, `engine/store_promises.go`).
- `workflow_schedules.input`.
- `idempotency_keys.error_msg`.

Encryption is per-tenant (AES-256-GCM, HKDF-derived key, tenant ID as AAD),
using the key from `--encryption-key-file`, which must also be set
(cleat#2312; the owner's ruling on the issue is tracked there as "3A").

`ListWorkflows`'s `InputContains` and `ErrorContains` filters are refused
outright under this flag (`ErrSearchUnavailableUnderEncryption`), rather than
silently running a substring search against ciphertext and reporting a false
"no results" -- there is no supported way to search these columns while
encryption is on.

`cleatctl reseal-payloads` (key rotation) re-seals `event_history` and,
since cleat#3241, the six tables above -- `workflow_instances`,
`workflow_signals`, `workflow_promises`, `workflow_update_requests`,
`workflow_schedules`, `idempotency_keys` -- and, since cleat#4553, the change
feed's `workflow_changes` -- reported as their own sections in the command's
output.

**A worker started without this flag refuses to start if this database has
ever had it enabled (cleat#2324).** A sealed column carries no envelope or
version prefix (by design -- see `engine/encryption.go`'s doc comment), so a
keyless worker cannot recognise ciphertext by inspecting a row; without this
guard it would read a sealed column as plaintext, silently. The database
remembers "payload encryption was enabled here" the first time any worker
starts with `--encrypt-sensitive-payloads` and a key ring configured
(`payload_encryption_ever_enabled`, defined in the baseline schema), and every worker started
without one checks that marker before doing anything else.

The application role can read and insert the marker. Only the table owner can
reset it, and resetting it is outside the supported configuration surface.
Inserting it clears the PostgreSQL sortable-state projection in the same
transaction. Subsequent publishes keep that projection empty. If the owner
resets the marker directly, projection resumes for new writes only.

### PostgreSQL transaction isolation for sortable state

The worker checks `default_transaction_isolation` on its own PostgreSQL
connection at startup. If the setting is `repeatable read` or `serializable`,
the worker starts and logs one warning about unpinned writes failing with
SQLSTATE `55000`. Deploys declaring a non-empty `sortable_state_keys` set
return HTTP 400 when their connection uses one of those defaults. The worker
runs its query-state writers at READ COMMITTED. The projection trigger checks
the actual writer transaction, including an older worker, an operator session,
or another role with its own isolation override.

---

## Plugins

### --plugin-config

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to a plugin configuration JSON file |

The file contents are expanded with `os.ExpandEnv` before parsing.

#### Keys read by bundled plugins

One JSON object serves every plugin, so these keys are prefixed. They are
`--plugin-config` keys, not worker flags. A malformed value stops the worker
(`plugin.ErrFatalMisconfiguration`) rather than falling back to a default; this
holds for every key in the table, including the webhook one, whose plugin would
otherwise be switched off and leave the worker running with no webhook ingest.

| Key | Type | Default | `0` means | Refusal |
|-----|------|---------|-----------|---------|
| `webhook_ingest_max_sources_per_tenant` | int | `100` | no ceiling | `POST /ingest/sources` answers 429 naming the key and the limit |
| `tenant_history_bytes_ceiling` | int (bytes) | `10737418240` (10 GiB) | no default ceiling | `POST /api/workflows/:name/start` answers 429, or 503 when the size cannot be measured |
| `tenant_history_bytes_cache_seconds` | int, 0 to 86400 | `592` (`600` on SQL Server) | measure on every start | none |
| `tenant_history_bytes_measure_timeout_seconds` | int, 1 to 86400 | `89` (`384` on SQL Server) | not allowed | a scan that takes longer is a 503; one start waits at most 45 s for it (503 with `Retry-After`) |

**Registered webhooks.** The ceiling counts a tenant's live sources
(`webhook_sources` rows with `deleted_at` unset). A create at or over it is
refused before the signing secret is stored, so a refusal leaves nothing behind.
The check and the insert are not atomic: concurrent creates can overshoot by the
number in flight. There is no per-tenant override; the ceiling is the same for
every tenant.

**Stored history bytes.** What is counted, per tenant: the byte length of the
twelve payload columns of every `event_history` row (`request`, `response`,
`error`, `signal_payload`, `child_input`, `new_input`, `plugin_input`,
`plugin_output`, `plugin_error`, `promise_result`, `promise_error`, `payload`),
plus the compacted history that compaction moved out of `event_history`
(`workflow_instances.compaction_state` on MySQL and SQL Server;
`workflow_payloads.compaction_state` on PostgreSQL, for workflows that still have
`event_history` rows). Identifier and metadata columns, workflow input, result and
query state, row, index and TOAST overhead, and other plugins' tables are not
counted. The unit is bytes of stored text, not on-disk size, and it differs by
dialect: PostgreSQL and MySQL count UTF-8 bytes, SQL Server counts UTF-16 bytes (an
ASCII character counts twice, so the same history reaches the ceiling about twice
as soon there).

A workflow **start** is refused when the tenant's measured history is at or over
its ceiling. Workflows already running keep appending. This is a bound on starting
more, not a hard cap: growth between measurements, running workflows, and every
start that does not come through `POST /api/workflows/:name/start` (schedules,
triggers, child workflows, continue-as-new, retries and re-runs) are not stopped,
and on PostgreSQL compacted history whose workflow has no `event_history` rows
left is not counted.

A history ceiling that is in effect and cannot be checked **fails closed**: the
start is refused with 503. This differs from the start-rate quota
(`workflow_starts`), which still fails open. When no ceiling is in effect for a
tenant (the key is `0`, or switched off below) and its `history_bytes` row cannot
be read, the start is allowed with a warning, as the start-rate quota allows it.

*Per-tenant override.* A `tenant_quota` row with `resource = 'history_bytes'`
overrides the key for that tenant, whatever the key is, so `0` plus an enforced
row still enforces that row. `limit_count` is the ceiling in bytes and
`window_seconds` is ignored (the column still requires a positive value):

    cleatctl --db <dsn> quota set --tenant <uuid> --resource history_bytes --limit-count 53687091200 --window-seconds 1 --enforce=true

A row with `enforce` false **exempts** the tenant: it is not measured and not
refused. A sharded worker (`--shards-file`, no `--plugin-db`) sets the row through
`cleatctl`, not the admin API.

*Boot.* With `tenant_history_bytes_ceiling` above `0` the plugin checks once at
startup that `event_history` exists in the plugin database. A `--plugin-db`
database has none. If the key is set explicitly the worker refuses to start; if the
default is in effect it is switched off for that process with an ERROR log (a
`history_bytes` row still applies and, being unmeasurable there, refuses starts
with 503). Set the key to `0` to say that deliberately.

*Cost.* A measurement is one aggregate query over that tenant's rows, cached per
tenant for `tenant_history_bytes_cache_seconds`, shared by concurrent starts, run
with its own deadline (`tenant_history_bytes_measure_timeout_seconds`) so a client
that gives up does not discard it, and limited to two at a time per worker process
so it cannot take more than two of the `--max-plugin-connections` pool. An older
sample is served for up to five times the cache time (at most 3000 s, unless the
cache time is itself longer) while one background refresh runs. After a query
fails, that tenant is not queried again for the longer of the cache time and twice
the timeout. A tenant whose scan takes longer than the timeout is refused with 503
until the operator raises the timeout or exempts the tenant; the 503 body and the ERROR log name
`tenant_history_bytes_measure_timeout_seconds`. A start itself waits for a measurement for at most 45 s, which
is under the 60 s default of `--http-write-timeout` (a write timeout does not cancel the handler, it only drops
the reply, so a longer wait would let a start run and then lose its response). When that wait runs out the start
is refused with 503 and `Retry-After: 45`, and the scan keeps running on its own deadline and caches its result,
so the retry is served from it; this is not counted as a failed measurement and starts no backoff. A worker run with
`--http-write-timeout` below 45 s loses that margin for the difference. A panic inside a measurement is recovered
and treated as a failed one. The two defaults come from timing
a scan of a tenant at the default ceiling (measured 2026-12-31 on a development host, extrapolated
from 100,000 and 300,000 rows of about 1 KB): about 13 s on PostgreSQL, at least 30 s on MySQL
(a floor: the larger sample grew faster than linearly), and 128 s on SQL Server running as an
emulated amd64 image, which is an upper bound and was not measured on native hardware. The defaults
are per dialect for that reason: SQL Server's timeout is 384 s and its cache time 600 s; the other two
dialects use 89 s and 592 s. A scan that is still longer than the timeout on your hardware is
refused with 503 until you raise it. The default ceiling reads `tenant_quota`, and an unreadable
`history_bytes` row therefore refuses the start (503) while the default ceiling is in effect; the
start-rate check's own fail-open rule is unchanged.

*A sharded worker under-counts.* Without `--plugin-db`, a `--shards-file` worker's
plugin database is the admin shard, so other shards' history is not counted and the
ceiling under-enforces. Set the key to `0` there, or accept it.

---

### --max-plugin-connections

| Type | Default | Description |
|------|---------|-------------|
| int | `10` | Maximum database connections across all plugins |

Plugins that need database access share a connection pool capped at this limit.
Set to `0` to let each plugin use the main worker connection pool directly.

---

### --plugin-db

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | PostgreSQL URL for the plugin runtime pool |

An empty value uses the engine database, or the first (admin) shard. A
configured `postgres://` or `postgresql://` URL must include a database name
and requires `--max-plugin-connections > 0`. The worker supports this flag
only with PostgreSQL. At startup it compares PostgreSQL system identifiers
and database OIDs to require a distinct database on the same cluster as the
engine database or admin shard. All shards share this plugin pool.

For every target the worker probes, grant the connecting role
`EXECUTE ON FUNCTION pg_catalog.pg_control_system()` in that database if it
lacks access. This is a startup requirement for the engine or admin shard
as well as the plugin database. It also applies to the migration role when
an override is supplied. Use writable primary endpoints on the same live
cluster. A physical clone can retain the system identifier, and a streaming
standby can pass the identity check and then reject writes.

With `--plugin-db` set, plugin migrations and plugin schema verification
target the plugin database, and nothing plugin-related runs against the engine
database. Engine tables still migrate on the engine database, and
`--migrate-db`, when set, must name the engine database: the worker checks that
on every boot. Without `--plugin-db`, plugin migrations stay in the engine
database as before.

**Initialising a plugin database is a deploy step.** Run `--migrate-only` with
`--plugin-db` and `--plugin-migrate-db` first. A `--migrate-on-start` boot
against a plugin database with no plugin migration history refuses, and applies
later migrations only. Initialising creates schema only: it copies no data from
tables the engine database's plugin registry names, and the first
`--migrate-only` warns when that registry names any. `--uninstall-plugin` is
still refused with `--plugin-db`.

**Runtime prerequisites.** The `--plugin-db` login is `cleat_app` itself: not a
superuser, without BYPASSRLS, owning nothing in the plugin database, and not
inheriting `cleat_sweep` (it must be able to `SET ROLE cleat_sweep`). The URL
must not set `search_path`; the worker pins it to `--schema`. `--schema` must be
a lowercase unquoted name that is not a reserved SQL keyword, and not `admin`,
`cleat`, `information_schema` or `pg_*`. The runtime role may hold no write
privilege on the plugin history or registry, and no `CREATE` on the database or
on the `cleat`, `admin` or configured schema, however it reaches the role
(directly, through `PUBLIC`, an inherited role, or a role it can `SET ROLE` to).
Every boot that serves checks this, so a database whose grants were widened
after initialisation refuses to start. With `--migrate-db` set alongside
`--plugin-db`, its login needs `EXECUTE` on `pg_catalog.pg_control_system()` in
the engine database on every boot, and in a sharded deployment every shard's
login needs the same, because each shard is probed.

**PostgreSQL 16 or later.** The plugin database's cluster must be PostgreSQL 16
or later whatever `--schema` is, because the role checks use its role-membership
semantics. An older cluster is refused: the worker reports "a separate plugin
database needs PostgreSQL 16 or later", and the bootstrap reports the same
requirement as a `version` precondition failure.

**Owner prerequisites.** The `--plugin-migrate-db` login must be a role other
than `cleat_app` that can `SET ROLE cleat_sweep`. With `--schema public` (the
default) it must own the plugin database, because
`public` belongs to `pg_database_owner`. With a custom `--schema`, owning that
schema and every object in it is enough, though a direct `CREATE` on the
database granted to `cleat_app` can then only be revoked by the database owner.
With `--migrate-on-start`, every boot runs the plugin bootstrap even when
nothing is pending, so `--plugin-migrate-db` is required on every such boot.

The feature is not releasable yet (cleat#4879): tenant drop and the operator
tools do not cover the plugin database.

---

### --plugin-migrate-db

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | PostgreSQL URL for the plugin database owner |

Requires `--plugin-db`. Supply a PostgreSQL URL with a database name and
credentials for an owner distinct from the runtime role, which lacks DDL
rights. The worker probes the override with those credentials to verify it
names the same plugin database. Initialisation and every later plugin
migration, including each `--migrate-on-start` boot, need this owner: without
the flag such a boot refuses, because the owner would be `cleat_app`.

Both flags are set explicitly on the command line with no environment
fallback. Command-line credentials can appear in process listings.

---

### --coverage-controller-url

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Base URL of the schedule coverage admission controller |

**Registry-aware mode** (cleat#5142). Empty, the default, leaves the worker
unchanged: none of the checks below run and nothing contacts a controller.
Set, it also reads `CLEAT_COVERAGE_CONTROLLER_URL` when the flag is empty, and
requires `CLEAT_COVERAGE_ENROLLMENT_TOKEN` in the environment (never a flag, so
it stays out of process listings; it is not `CLEAT_INTERNAL_AUTH_KEY`). Plain
`http://` is accepted only to a loopback host; use `https://`, or a TLS
terminator in front of the controller, otherwise. `--driver=mysql` is refused.

Before the worker registers, starts a scheduler, opens a listener or reports
ready, it verifies that `admin.schedule_coverage_state` and
`admin.schedule_coverage_marks` are readable by the runtime role, and that no
core migration is pending on **every** shard, including a secondary whose
shard 0 is current. A failure exits with status 1 naming the shard, the table
and the SQLSTATE or the pending migrations. A sharded worker then sends its
shard names (shard 0 first) to the controller, and a worker with `--plugin-db`
sends its plugin target after the existing plugin identity checks pass. The
worker stays closed until the controller reports a committed mark for every
engine database named, and then reads each mark back from its own database. An
alias the controller cannot resolve, a bad token, or any answer other than a
retryable 502, 503 or 504 exits with status 1; retryable answers and network
errors are retried until `--coverage-enrollment-timeout`.

Marks are permanent. A database that has been marked stays marked if it is
later run unsharded or returned to co-location, and there is no supported way
to clear one. The controller is described in `internal/schedulecoverage`; the
one in this repository is a reference implementation, not a production
profile.

---

### --coverage-engine-alias

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | The controller's alias for this worker's engine database |

Requires `--coverage-controller-url`. An unsharded worker with `--plugin-db`
requires it: it is that worker's engine alias, and the worker enrolls it. An
unsharded worker **without** `--plugin-db` (co-located) may set it together with
`CLEAT_COVERAGE_ADMISSION_TOKEN`, and then it is only the alias the worker asks
the controller to admit it under: nothing is enrolled and no mark is written. The
alias and the token are set together or not at all. A sharded worker's aliases
are the `name` fields of its shards file, so the flag is refused there.

`CLEAT_COVERAGE_ADMISSION_TOKEN` is environment only, like
`CLEAT_COVERAGE_ENROLLMENT_TOKEN`, and is a different credential from it: boot
refuses the two equal, refuses the token with `--shards-file` or `--plugin-db`
(such a worker can never hold positive coverage), and ignores it without
`--coverage-controller-url`. It is the registry's `admission_token_env` value
for that lineage. At boot a co-located worker logs `schedule coverage eligible`
or `schedule coverage withheld` and releases its admission; nothing reads the
result yet, and no listing is marked (cleat#5142 task 5).

---

### --coverage-plugin-alias

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | The controller's alias for this worker's plugin target |

Requires `--coverage-controller-url`. Required with `--plugin-db`, and refused
without it.

---

### --coverage-enrollment-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | How long to retry enrollment before exiting with status 1 |

Applies to each enrollment request separately (a sharded worker with
`--plugin-db` sends two) and only with `--coverage-controller-url`. Each
restart is a new enrollment and adds mark rows, so prefer a supervisor backoff
to a short timeout.

---

## Tenant role provisioning

Set `--tenant-role-provision-db-file` with `--tenant-isolation=role`,
`--api-addr`, and `--enable-admin-api` on a single-database PostgreSQL worker.
The provisioning pool contributes two slots to the worker's fixed connection
budget. The runtime connection remains subject to RLS. For refusal and retry
semantics, see the [admin API runbook](../operations/admin-api.md#creating-a-tenant).

Grant both the runtime and provisioning logins `EXECUTE` on
`pg_catalog.pg_control_system()` so the worker can match database and cluster
identity. Use a provisioning login with `CREATEROLE` or superuser privileges.
Grant the provisioning login the schema usage, table access and policies needed
to find or create orgs, read tenant tombstones, insert and lock tenants, manage
provisional keys, and read `admin.tenant_roles`. Grant it `EXECUTE` on
`admin.create_tenant_role(uuid, text)`. The function's definer must be able to
create the login and schema, grant access to the engine tables, and write the
role registration. Reserve the canonical role and schema names for the worker.
Allocate each tenant UUID to one deployment per PostgreSQL cluster and avoid
manual role or schema changes during provisioning.

The role function uses dynamic password-bearing DDL. Configure PostgreSQL to
suppress statement text, bind arguments and failing DDL context on the
provisioning connection. Use `log_statement=none`,
`log_min_error_statement=panic`, `log_error_verbosity=terse`,
`log_parameter_max_length=0`, `log_parameter_max_length_on_error=0`,
`log_duration=off`, `log_min_duration_statement=-1`, and
`log_min_duration_sample=-1`. Set `log_min_messages=error` or higher to
suppress role names in notices and warnings. Disable transaction sampling and
configure audit extensions and proxies to omit provisioning statements and
arguments.

## Compaction

### --compaction-threshold

| Type | Default | Description |
|------|---------|-------------|
| int | `100` | Number of events before history compaction triggers |

Compaction collapses event history for long-running workflows, retaining only
the compacted state.

---

### --compaction-interval

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | Interval between compaction checks |

---

## Networking

### --services-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to a JSON file declaring services: url, grants, an optional path template and an operations allowlist |

A workflow calls `h.DurableCall("priorauth", "GetCoverage", req)`, and the worker POSTs it to an address the **operator** declared; the workflow never
supplies one. `--service-endpoints` declares the address alone (`name=url,name=url`, no row of its own). This file
declares the address and what may be called there. The two are merged at boot, before `--ambiguity-lookup` and `--idempotency-key-ops` are
validated, and a name in both is refused.

```
cleat-worker --services-file /etc/cleat/services.json
```

```json
{"services": {
  "billing":   {"url": "https://billing.internal", "grants": "open"},
  "priorauth": {"url": "https://priorauth.internal/api", "grants": "required",
                "path_template": "/v1/{operation}", "operations": ["GetCoverage"]}}}
```

| field | |
|---|---|
| `url` | required. `http` or `https`, with a host. **User-info, a query and a fragment are refused**: a URL is logged and hashed. |
| `grants` | required. `"open"` means any tenant on the worker may call the service. `"required"` is **default-deny**: only a tenant the operator has granted the service with `cleatctl service-grant add` may call it; an ungranted tenant and a call with no tenant in context are refused permanently before any request, and a grant-table read failure is transient. A `--service-endpoints` entry is always `open` and this field does not apply to it. The mode is part of the boot hash, so two workers that differ only in a service's `grants` report different hashes. See [`docs/operations/egress-policy.md`](../operations/egress-policy.md#per-tenant-service-grants). |
| `path_template` | optional. Default route: `{url}/call/{service}/{operation}`. With a template: `{url}` + the template with `{operation}` replaced by the escaped operation. It must start with `/`, contain exactly one `{operation}`, no `?`, `#`, `%`, `\`, space or control character, no other brace, and no `.` or `..` segment. **`operations` is then required.** |
| `operations` | optional without a template. An allowlist: each entry within `[a-zA-Z0-9._-]`, not exactly `.` or `..`, no duplicate, not empty. A call to an operation outside it is a permanent error raised **before any request is sent**, in the call, the `--idempotency-key-ops` replay and the `--ambiguity-lookup` lookup. |
| `loopback` | optional, default `false`. Permit the declared host into the **loopback** class (`127.0.0.0/8`, `::1/128`). Without it a file entry resolving to loopback is refused, and the refusal names this field (`loopback: false`). A `--service-endpoints` entry keeps the class-blind exemption and ignores this. |
| `private` | optional, default `false`. Permit the declared host into the **private** class (`10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `fc00::/7`). The two classes are separate: `private: true` does not admit loopback, and neither admits a non-exemptible range such as `169.254.0.0/16`. |
| `ca_file` | optional. Path to a PEM bundle of extra CAs for this service's TLS connections; the system roots plus this bundle are trusted. Read at boot: a file that cannot be read, or that holds no PEM certificate, is a boot error naming the entry. A relative path resolves against the worker process's working directory, not this file's directory. The bundle's **content digest** is what the boot hash carries. |
| `timeout` | optional. A duration (`100ms`, `2s`); the client timeout for calls to this service, and the call uses the smaller of it and the worker's own call timeout. It must be positive and no larger than that call timeout, or the worker refuses it at boot. There is no `0` spelling for "use the worker's timeout": omit the field. |
| `max_response_bytes` | optional, default 1 MiB. The response-body cap for a call, an `--idempotency-key-ops` replay and an `--ambiguity-lookup` lookup to this service. A body over it is a permanent error on a call and "cannot say" on a replay; a lookup cuts silently. Must be positive; this release states no upper bound. |
| `credential_header` | optional. The header name the **operator credential** rides on every request to this service. Operator-named, and `Authorization` is allowed. It must be an RFC 7230 token and must not be one of the headers the worker sets itself (`Idempotency-Key`, `traceparent`, `Content-Length`, `Content-Type`, `Host`, `X-Cleat-Tenant`, `X-Cleat-Run-Id`, `X-Cleat-Workflow`), case-insensitively; both are boot errors. With no source it is a boot error too. READ, `checkServiceHeaderName`. |
| `credential_file` | optional. A path the credential is read from **once at boot**. Exactly one of `credential_file` or `credential_env` is required when `credential_header` is set, and either one is a boot error without a `credential_header`. A file that cannot be read is a boot error naming the path. A relative path resolves against the worker process's working directory, not this file's directory (the same rule as `ca_file`). The value is **never** logged, put in an error, recorded or hashed: the boot hash carries the header name and a presence flag only. READ, `readServiceCredential` and `serviceDeclsCanonical`. |
| `credential_env` | optional. The name of an environment variable the credential is read from once at boot. Same rules as `credential_file`. An unset variable is a boot error naming it. READ, `readServiceCredential`. |
| `secrets` | optional. An allowlist of tenant secret names that this service's request bodies may reference. Absent means no allowlist (today's behaviour). Present means every `${secret:NAME}` in a request body must be listed, or the call is refused **permanently, before any dial**, in both the call and the `--idempotency-key-ops` replay. An entry must be a name the reference grammar can match (letters, digits, `.`, `_`, `-`, 1-128 characters) and must not repeat; an **empty list is accepted and permits nothing**, which is distinct from omitting the field. `--ambiguity-lookup` sends a fixed `{}` body and is not checked. MEASURED, `TestAReferenceOutsideTheServicesSecretsAllowlistIsRefusedBeforeDialling` and neighbours. |

A service name in the file may contain only `[a-zA-Z0-9_-]` (the characters a workflow can name) and no dot.

**What is refused at boot, each naming the entry:** a field this release does not know (`DisallowUnknownFields`; `tenant_auth_header` is
refused by name because the design does not yet say where that header's own secret name is written — see the design's open question, not a later
release's feature), a key spelled with the wrong case, a key that appears twice, a `null` value, data after the object, a file that cannot be read,
is empty or names no service. For the fields above: a non-boolean `loopback`/`private`, a `ca_file` that cannot be read or holds no PEM
certificate, a `timeout` that is not a duration or is zero/negative, a `timeout` above the worker's own call timeout, a `max_response_bytes` that is
zero or negative, and for the credential: a header without exactly one source, a source without a header, a reserved or non-token header name, a
source that cannot be read, and a value that is empty, whitespace-only, or holds a control byte (a trailing newline in a file included — the value
is refused rather than trimmed). A refused credential value is never quoted in the error, because the boot error is logged. The loader's error text
never contains the URL of an entry that carries user-info or a query. The released `--service-endpoints` messages are unchanged.

**`--ambiguity-lookup` and the file.** The lookup operation now goes through the same URL builder as a call, which escapes it. A lookup operation
that the escape would change (`/`, `?`, `#`, `%`, `;`, a space ...) or that is exactly `.` or `..` is refused at boot. For a service with an
`operations` list, every `--ambiguity-lookup` operation and lookup operation, and every `--idempotency-key-ops` operation, must be listed.

**The boot line.** The worker logs one Info line, `service declarations`, with `count`, the sorted names with each entry's `grants`, `loopback`,
`private`, CA digest, `timeout`, `max_response_bytes`, credential header name and `secrets` allowlist, and `hash`: a SHA-256 over a canonical
encoding of the resolved set (sorted by name; url, grants, path template, operations, loopback, private, the `ca_file` path and its content digest,
timeout, `max_response_bytes`, whether the entry came from the flag, the credential header name, whether a credential is present, and the `secrets`
list). **Every worker that serves a tenant must carry identical declarations; compare the hash.** A legacy URL's user-info password is removed
before hashing; a legacy URL's query is hashed as written. **The credential value never enters the hash** — only its header name and a presence
flag — and neither does the `credential_file` path or the `credential_env` variable name.

**The hash changes on upgrade.** The canonical encoding gained these fields, so the boot hash differs from the previous release's for **every
deployment that declares at least one service**, through either flag. (A deployment with no services at all canonicalises to zero bytes before and
after, so its hash is unchanged.) During a rolling restart, old and new workers report different hashes for the same configuration, and that is not a
declaration difference — it is the encoding, and it settles once every worker is on the new release.

**Egress.** A file entry reaches a private address only when it says so: `loopback: true` admits `127.0.0.0/8` and `::1/128`, `private: true` admits
`10/8`, `172.16/12`, `192.168/16`, `100.64/10` and `fc00::/7`, and neither admits a non-exemptible range. A `--service-endpoints` entry keeps the
class-blind exemption by host name, as a documented compatibility exception. See
[a registered service on a private address](../operations/egress-policy.md#a-registered-service-on-a-private-address).

---

### --max-stream-readers

| Type | Default | Description |
|------|---------|-------------|
| int | `1024` | Concurrent live SSE readers of `GET /api/workflows/{id}/stream` this worker may hold (`0` = unlimited) |

A reader costs a goroutine, a held HTTP connection and a bounded chunk buffer.
Over the ceiling the route answers `503` with `Retry-After`.

**Not `--connection-budget`.** That budget bounds database pools, and a reader
**holds** no database connection. It is not free of the database, though: each
reader issues one indexed status read per 15-second heartbeat, so the ceiling
also sets a floor on background query load. The two flags are independent and
sizing one from the other will be wrong in both directions.

See [Streaming tokens to a client](../how-to/stream-tokens-to-a-client.md).

---

### --max-body-size

| Type | Default | Description |
|------|---------|-------------|
| int64 | `1048576` (1 MiB) | Maximum request body size in bytes |

General endpoints use this limit.

**Five endpoints do not, and this flag does not move any of them.** There are
four ceilings in total, and one of them has a flag of its own,
[`--max-definition-body-size`](#--max-definition-body-size):

| limit | endpoints | moved by |
|---|---|---|
| `--max-body-size`, 1 MiB default | everything not listed below | this flag |
| **64 KB**, fixed | `POST /api/workflows/:id/signal`, `POST /api/workflows/:id/cancel`, `POST /api/workflows/:id/update/:name` | nothing |
| **64 MiB** by default | `POST /api/definitions` (WASM upload) | `--max-definition-body-size` |
| **1 KB**, fixed | `POST /api/dead-letters/:id/terminate` | nothing |

This line named only "signal endpoints" until cleat#1332, so cancel was
undocumented — and cancel is the one most likely to be reached in practice,
because its field is a free-text `reason`. It then said "which of the two it
is" until cleat#1338 established that there were four.

**Every one of them answers an oversized body with `413`**, naming the limit
and the knob, so a request that fails does not need this page to explain
itself:

    {"error":"request body too large: the limit is 1048576 bytes, set by --max-body-size"}
    {"error":"request body too large: the limit is 65536 bytes, fixed for the signal, cancel and update endpoints and not changed by --max-body-size"}
    {"error":"request body too large: the limit is 67108864 bytes, set by --max-definition-body-size for the definition upload endpoint and not changed by --max-body-size"}

Seven of the sixteen bounded endpoints used to answer `400 {"error":"invalid
JSON: http: request body too large"}` instead — a status asserting the body was
malformed, on a body that was never read. cleat#1338 made all sixteen agree;
that is a status-code change for those seven, and clients branching on `400`
for an oversized body need to handle `413`.

---

### --max-definition-body-size

| Type | Default | Description |
|------|---------|-------------|
| int64 | `67108864` (64 MiB) | Maximum request body size in bytes for `POST /api/definitions` |

The upload carries the whole workflow component as base64 inside a JSON body
(`wasm_bytes_base64`), so the body is about a third larger than the component.
A built Python component is about 19.5 MB, which is about 26 MB on the wire;
before cleat#4400 this ceiling was a fixed 10 MiB and a Python workflow could
not be uploaded through the API at all. Go, Rust, TypeScript and C# components
are a few MB.

`--max-body-size` does not move this ceiling, and this flag does not move any
other. `cleat deploy` and `cleatctl deploy` write the database directly and
never reach this endpoint.

The worker holds the request in memory while it decodes it. Measured on one
upload through the real handler (cleat#4400): a 19.5 MB component, a 26.0 MB
body, peaked about 93 MB above the heap before the request, and a 30.0 MB
component about 117 MB. Those figures include the test's own copy of the body,
so the server's share is smaller by about one body. Raise this flag with that
multiple in mind on a worker that takes concurrent uploads.

---

### --plugin-max-body-size

| Type | Default | Description |
|------|---------|-------------|
| int64 | `1048576` (1 MiB) | Maximum request body size in bytes for plugin HTTP routes |

Separate from `--max-body-size` above, which bounds only the core API.
Plugin routes got no request-body limit at all until cleat#2232 — thirteen
plugins read `r.Body` directly with `io.ReadAll` or `json.NewDecoder`, and
two of the resulting endpoints are exempt from tenant auth by design
(`POST /slack/interactive`, `POST /ingest/{source_id}`), so an unauthenticated
caller could make the worker allocate an unbounded amount of memory.

Every plugin route is bounded by this flag unless it declares its own,
larger ceiling at registration (`plugin.MaxBody`) — blobstore's
`PUT /blobs/{key...}` does this, sized by its own `max_blob_size` config
(default 10 MiB), since a 1 MiB default would refuse an ordinary blob
upload. An oversized body answers `413`, naming the limit and the knob that
moves it, the same shape `--max-body-size` uses:

    {"error":"request body too large: the limit is 1048576 bytes, set by --plugin-max-body-size unless this route declares a larger one"}

---

### --http-read-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `30s` | HTTP read timeout |

---

### --http-write-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `60s` | HTTP write timeout |

---

### --http-idle-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `120s` | HTTP idle timeout |

---

### --rate-limit

| Type | Default | Description |
|------|---------|-------------|
| float | `100` | Requests/second/IP rate limit (only when `--api-addr` is set) |

---

### --rate-limit-burst

| Type | Default | Description |
|------|---------|-------------|
| int | `200` | Rate limit burst size |

---

### --rate-limit-per-tenant

| Type | Default | Description |
|------|---------|-------------|
| float | `0` | Requests/second per tenant (0 = disabled) |

Per-tenant rate limiting, independent of the per-IP rate limit. Requires
`--require-auth` to be enabled so the worker can identify the tenant from
the API key or header.

---

### --rate-limit-per-tenant-burst

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Burst size for per-tenant rate limit |

Maximum burst size allowed above the per-tenant rate limit. Only meaningful
when `--rate-limit-per-tenant` is set to a non-zero value.

---

### --worker-service-name

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Headless Kubernetes Service (clusterIP: None) selecting this worker's pods |

When set, the worker publishes `<hostname>.<this>` — the per-pod DNS name the
headless Service gives it — in `admin.workers.address`, so another worker can
reach it **by name** rather than by a pod IP that changes on every restart.

This is the address half of the reaper-to-worker veto channel
([cleat#2196](https://github.com/cleat-team/cleat/issues/2196)), and it has to
be set on **every** worker, not only the ones answering: each worker both asks
and may be asked. Empty (the correct value outside Kubernetes, or inside it
without this headless Service) means "my address is not known to be resolvable",
and this worker's runs are reclaimed on the ordinary timeout with no veto
attempted. It is wired into `k8s/deployment.yaml` and the Helm chart by default.

### --internal-addr

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Listen address for `/internal/holds`, reached by other workers only |

Shaped exactly like `--pprof-addr`: its own opt-in address, empty by default,
never served on the ordinary API port and never wired into ingress. When set,
the worker answers `GET /internal/holds/{run_id}?generation=G` from its **own
in-process** map of what it is executing — never by re-querying the database,
because the case this exists for is a worker whose own path to the database has
degraded, where a database query is exactly as blind as the heartbeat the reaper
already does not trust.

Authentication is `CLEAT_INTERNAL_AUTH_KEY`, an **environment variable, not a
flag** (a flag value is visible in `ps`), whose value every worker in the
deployment shares. The secret is read once at startup and used for both halves
of the channel, so a worker needs it set whether it answers this listener or
only asks. `--internal-addr` set without the variable refuses to start rather
than serving a listener that would authenticate no caller.

This is a **narrow, interim** mechanism, symmetric (every worker is both caller
and callee) and tenant-blind (a hold query names a run and a generation, nothing
about a tenant). It is meant to be retired once
[cleat#2169](https://github.com/cleat-team/cleat/issues/2169)'s general
operator-credential design lands — it is deliberately not that.

## The reaper's veto channel

With the two flags above set, `reapOnce` asks the worker named in a stale row
whether it still holds that run before reclaiming it, and a `"yes, and I am
making progress"` defers that row by **one extra reclaim window** — no more.
The database stays the only authority on who holds a run: the channel never
grants ownership, and generation fencing is unchanged.

**The veto is bounded, and it costs liveness in exactly one direction.** A row
stale by one reclaim window is asked; a row stale by **two** is reclaimed
without being asked at all, whatever its holder would have said. So an honest
holder — or a lying one — can delay its own run's reclaim by one window and no
further.

**Every failure to get a definite "yes" is a reclaim.** A worker that is
unreachable is treated exactly as one that is dead: a dial error, a timeout, a
non-200, a malformed answer, or no published address all mean the row is swept
on the ordinary timeout. That is deliberate — the alternative strands a
genuinely dead worker's runs forever — and it is why the channel is an
optimisation over fencing rather than a new source of truth.

One consequence worth knowing when tuning: a worker's row in `admin.workers` is
retained for **longer than the membership lease** (`max(2 × --heartbeat, 10s)`)
— long enough to cover the whole window in which its runs can still be asked
about, since the workers this resolves are precisely the ones whose heartbeats
have stopped. The connection share is unaffected: it is still divided by the
lease.

## WASM

### --wasm-cache-max-entries

| Type | Default | Description |
|------|---------|-------------|
| int | `100` | Max WASM byte cache entries (LRU eviction) |

---

### --wasm-cache-max-mb

| Type | Default | Description |
|------|---------|-------------|
| int | `500` | Max WASM byte cache total size in MB (LRU eviction) |

---

### --wasm-module-cache-max-mb

| Type | Default | Description |
|------|---------|-------------|
| int | `1024` | Max **estimated** size of the compiled-module cache, in MB (LRU eviction) |

**Two different caches, and this is the larger one.** `--wasm-cache-max-mb`
above bounds the WASM *byte* cache — the artifacts as uploaded.
`--wasm-module-cache-max-mb` bounds the compiled *native code* wasmtime
produces from them, which measures 2–3× larger for a release build.

This is the bound to size a deployment against. Its sibling,
`--wasm-module-cache-max-entries`, cannot say what a hundred modules cost —
measured on cleat's own artifacts, a hundred entries was **8.6 MB of
AssemblyScript or 4.6 GB of Python** when this was measured (AssemblyScript has
since been removed from cleat; see the historical row below), a ~500× spread in
what one flag value meant. Both bounds apply: the entry count still bounds map and list overhead
independently of artifact size.

**Estimated, not measured**, and every layer says so. A compiled
`wasmtime.Module` exposes no cheap size, and `Serialize()` would cost a
serialisation plus a transient allocation the size of the module — 46 MB for
the Python component — to learn a number the input length already predicts. So
each entry is costed at **4× the wasm it came from**.

| artifact | wasm | compiled | ratio |
|---|---|---|---|
| widget-store (AssemblyScript, **historical**) | 9.5 KB | 86 KB | 9.1× |
| rust-workflow (release) | 149 KB | 458 KB | 3.1× |
| java-workflow | 299 KB | 694 KB | 2.3× |
| hostcallsjava | 506 KB | 1.04 MB | 2.1× |
| **call_all_plugins (Python)** | **19.3 MB** | **46.0 MB** | 2.4× |
| rust-workflow (debug) | 5.2 MB | 1.1 MB | 0.2× |

Release builds sit in 2.1×–3.1×, and the multiplier is **4** rather than 3 so
that it clears the measured maximum instead of approximating it — an estimate
that *under*-counts would let the cache hold more than this bound says, which
is the one failure it cannot tolerate. The cost is that a typical artifact is
over-counted by about a third, so a given value holds correspondingly fewer
modules than raw arithmetic suggests.

The AssemblyScript row is a historical measurement: cleat no longer supports
that language and the module is not rebuilt for this table. It is kept because
it is the measured example of a tiny module running high.

Both outliers fail safely: tiny modules (that row was one) run high but cost tens
of kilobytes, and debug builds run low so the estimate over-counts them
further. Over-counting shrinks the cache; it cannot overrun the bound.

**Components are costed differently, from 2026-11-23 (cleat#4389).** A Python or C# component
is costed at **3.5× its serialized compiled artifact**, not 4× its wasm. A component's wasm is
mostly a memory snapshot (and, for Python since cleat#4382, zero-filled gaps), none of which
compiles to anything, so its length does not predict what the cache holds. Measured on
2026-11-23 (arm64 Linux, wasmtime 48; entries 2 to 5 of five distinct components compiled into
one engine, RssAnon after `malloc_trim`, two repetitions):

| component | wasm | old charge (4× wasm) | serialized | live per entry | live ÷ serialized | new charge |
|---|---|---|---|---|---|---|
| Python (componentize-py) | 17.6 MiB | 70.5 MiB | 31.9 MiB | 95 MiB | 3.0× | 111.5 MiB |
| Python (plugin-harness fixture) | 18.4 MiB | 73.6 MiB | 43.7 MiB | 111 MiB | 2.5× | 152.9 MiB |
| Python (densified, cleat#4382) | 28.7 MiB | 114.6 MiB | 42.5 MiB | 103 MiB | 2.4× | 148.8 MiB |
| C# (defer_order) | 1.0 MiB | 4.0 MiB | 3.1 MiB | 8.9 MiB | 2.9× | 10.7 MiB |
| C# (conformance) | 2.8 MiB | 11.3 MiB | 8.5 MiB | 16.7 MiB | 2.0× | 29.6 MiB |

The old charge under-counted every component that was not densified (Python by 1.35 to 1.5×,
C# by 1.5 to 2.2×), which is the direction this bound cannot tolerate. The live figures are
noisy (a single entry read from 34 to 147 MiB for one Python component), so the ratio is over
means, not a per-entry guarantee. **The first component an engine compiles costs far more
than any later one** (about 200 MiB live and about 480 MiB at its high-water mark for Python:
the engine and the compile scratch), and no per-entry bound covers that.

**What this means for a deployment:** the default is **1024 MB** (it was 512 MB until cleat#4389;
the owner raised it with the new charge), so a worker holds about **six to seven** distinct
Python components (nine of the smaller ones), where 512 MB at the new charge would have held
three; one more evicts the least recently used and recompiles it (about 1.5 s and a transient
of several hundred MB). That is what holding them costs, now stated. The live cost is about
100 MiB per Python entry, so a full cache is near 650 MiB. **What that costs a 2 GiB worker, measured**
(2026-11-23: a real worker in a container limited to 2 GiB, the chart's limit since cleat#4394, nine distinct Python
components that differ in code and data but share the CPython runtime, the stock flags, one run of each configuration on
one arm64 machine, x86-64 not measured). With `--component-precompile` (the default in 0.6.0) the cache filled, 60
held-eligible runs and a ninth compile all completed at a container peak of **1107 to 1159 MiB** (anonymous memory at
most 776) and no out-of-memory kill. Compiled in the worker instead (`--component-precompile=false`), each further
distinct component **kept 198 to 308 MiB for each of the first four further components and 44 to 76 for each of the next three (mean 175), for good** (anonymous memory after each of eight compiles: 533, 836, 1034, 1277,
1585, 1661, 1716 and 1760 MiB) and the container was **killed on the ninth** (peak 2013 of 2048 MiB). That retained memory
is not what the bound limits: the bound limits what the cache *charges*, so at 2Gi compiling in a child matters more than
this setting does. The bound is not to be raised casually either way. A deployment that runs more than
six or seven distinct Python workflows should raise
`--wasm-module-cache-max-mb`, and should size the container for the live figure above, about
100 MiB per entry plus the first compile's high-water mark.

Observe it with `cleat_wasm_compiled_module_cache_bytes`, beside the entries
gauge.

One module larger than the whole bound is **kept**, not evicted on insert —
otherwise the cache would compile a large artifact, drop it, and recompile it
on every call.

---

### --component-precompile

| Type | Default | Description |
|------|---------|-------------|
| bool | `true` | **ON by default since 0.6.0; `--component-precompile=false` turns it off.** Compile a Component Model component (a Python or C# workflow) in a short-lived child process of this binary, and load the serialized result, one component at a time per worker |

**Why it is the default.** Measured 2026-11-23 on a real worker in a container limited to 2 GiB, the stock flags, nine distinct Python components (one run of each configuration, one arm64 machine, x86-64 not measured; the components differ in code and data but share the CPython runtime, so each is a different cache key with a near-identical compile cost). **Compiling in the worker** retained 198 to 308 MiB for each of the first four further distinct components and 44 to 76 for each of the next three (mean 175) (anonymous memory after each of eight fills: 533, 836, 1034, 1277, 1585, 1661, 1716 and 1760 MiB) and the container was **killed by the out-of-memory killer** when it then compiled a ninth (peak 2013 of 2048 MiB); the same limit with a fresh worker and six distinct components arriving at once was killed within 17 seconds, because six first compiles ran at once. **With this flag** the same nine components, 60 held-eligible runs and a ninth compile all completed, with a container peak of **1159 MiB** and no kill, and the six-at-once start completed in 41 seconds at a peak of 1425 MiB.

**A worker compiles one component at a time**, in the child or in the worker (a fallback below), so a burst of runs of distinct components queues instead of compiling together. Before 0.6.0 only runs of the *same* component waited for each other.

**Core modules (Go, Rust, Java, TypeScript) are bounded the same way, since cleat#5298.** Before, a core module compiled in the worker with no time bound, no memory check and no child, so a tenant-deployed module could hang or out-of-memory-kill the worker on its first compile. The same child, flags, queue and refusal window now cover it, with these differences, which are the only ones:

| What happens | A component | A core module |
|---|---|---|
| the child compiles it | the artifact is loaded | the artifact is loaded into the module cache; a cached module is never compiled again |
| the child is killed (SIGKILL, nearly always the out-of-memory killer) | refused, `reason="child_killed"`, for the refusal window | the same |
| the child runs past `--component-precompile-timeout` | falls back to compiling in the worker | **refused**, `reason="timeout"`, for the refusal window, and **never compiled in the worker**: an in-process compile cannot be stopped, so retrying one is the hang this exists to prevent |
| the child cannot compile the module (it is invalid) | falls back (and the worker's compile fails the same way) | **the module's own compile error**: not retried in the worker, not a fallback, not counted, not refused |
| any other child failure | falls back, counted | falls back, counted on the same metric |
| the fallback, or `--component-precompile=false` | refused below `--component-compile-min-headroom-mb` | the same |

With **`--component-precompile=false`** there is no child for either kind: a core module compiles in the worker with **no time bound** (nothing in-process can give it one), one at a time and refused below the headroom. With `--component-compile-min-headroom-mb=0` as well, a core module compiles exactly as it did before this change: in parallel, unbounded, unchecked. The first compile of each distinct core module now costs a child process start and a serialize/deserialize, and waits its turn behind any other compile in the worker, so a burst of distinct modules compiles one at a time where it used to compile in parallel; a cached module costs none of that. A module that does not compile is never cached, so each run of it starts a child again. The worker names the refusal for what it is: the release log and the error say "core module", and a timeout names `--component-precompile-timeout`.

**What it is for.** The first compile of a Python workflow raises the worker's
resident memory by about 490 MiB, and most of it stays resident for the life of
the process. With this flag the compile happens in a child that exits, which
returns its scratch memory to the OS, and the worker loads the serialized
artifact for about 27 MiB.

**What it does NOT do: it does not lower the compile peak.** The child runs in
the worker's container, under the same memory limit, so the peak is the
worker's own memory *plus* the child's, at once. It lowers the *steady state*
after the compile, not the high-water during it.

Measured 2026-11-23 on one machine (arm64 Linux container on an Apple M4 host, a
19.5 MB Python component, a worker with the stock flags, three runs each, swap
off, **host load averaging 14 to 16 on 10 CPUs, so the times below are not
idle-machine times**). x86-64 is not measured.

| container limit | flag | result | container peak | worker anon after |
|---|---|---|---|---|
| 512 MiB | off | **killed by the kernel's OOM killer, 3 of 3** | at the limit | — |
| 512 MiB | on (`auto`: no parallel) | completes, 3 of 3 | 464 to 512 MiB | 68 MiB |
| 512 MiB | on, `--component-precompile-parallel=true` | the child is OOM-killed; the run is **released, not failed** (status stays `ready`, retried in 5 min), the worker stays up, 3 of 3 (Docker, `memory.oom.group` 0) | 512 MiB | 65 MiB |
| 2 GiB | off | completes | 559 to 601 MiB | 529 to 558 MiB |
| 2 GiB | on (`auto`: parallel) | completes | 661 to 679 MiB | 67 MiB |
| 2 GiB | on, `--component-precompile-parallel=false` | completes | 476 to 511 MiB | 68 MiB |

**512 MiB is a tight configuration, stated as one.** The chart's default is 2 GiB (owner decision, cleat#4393), where the flag has room to spare.

**At 512 MiB it fits, and barely.** The child's own peak is about 384 MiB and
the worker about 68 MiB, so the compile uses roughly 450 MiB of anonymous memory
against a 512 MiB limit. The container's recorded peak reads 512 MiB because it
includes file cache the kernel can reclaim; no run was OOM-killed. A worker
under this limit that is also holding other runs has less room than this test did.

The child compile took 3 to 6 s with parallel compilation and 7 to 30 s without
it, on a loaded host; cleat-77 measured 1.3 s and 5.7 s in the same harness
configuration. The difference was not isolated.

**A child that is killed does not fall back to compiling in the worker, and the run is not failed.**
The child asks the kernel to kill it first when memory runs out (`oom_score_adj`
1000). If it dies of SIGKILL, compiling in the worker would need more memory than
the child did and kill the worker and every run it holds (measured: 531 MiB
worker, container killed), so the compile is *refused*. The guest never ran, so
the run is **released** (it stays `ready`, as for a worker that cannot serve it),
for the refusal window (5 minutes), and may be served by a worker with more
memory. Inside the window this worker starts no further child for that
component, so a released run cannot loop one. The worker logs an ERROR naming the
memory limit, the compile mode and the fix, and counts it on
`cleat_workflow_releases_total{check="component_compile_refused",memory_limit_mib,parallel_compilation}`:
a rate on that check is the alert. Every *other* child failure (cannot start,
times out, exits non-zero, writes an artifact the worker will not accept) is
logged as a WARN and falls back to the in-process compile, **one at a time like any other compile**, and is counted on
`cleat_component_precompile_fallbacks_total{reason}` (`timeout`, `child_exit`, `record`, `artifact`, `deserialize`, `workdir` or `other`; a core module that times out is refused, not counted here, as above).
**A rate on that counter means the flag is not protecting the worker's memory**: each fallback retains what an in-process compile retains (about
up to about 300 MiB (198 to 308 for each of the first four further components, then 44 to 76) per distinct Python component), so a child that fails systematically makes this the same as `--component-precompile=false`. The WARN
carries the error and says where to look: a timeout means `--component-precompile-timeout` (default 5 minutes) or a loaded node, and an exit or an
artifact error means the child could not run or write, so check that the system temp directory is writable and not full, and that the binary has not been replaced
under the running worker (the child is the worker's own binary). A timeout is treated as an ordinary failure and not as a kill, so a merely slow child
reaches this fallback unforced.

**"The worker stays up" is measured on Docker, where `memory.oom.group` is 0**
(an out-of-memory kill takes one process). Where it is 1, the kill takes every
process in the container, the worker included, and nothing in the worker can
protect it: the flag then lowers the steady state only, and the memory limit must
hold the compile peak. Kubernetes sets it to 1 by default on cgroup v2 in recent
versions, and the kubelet's `singleProcessOOMKill` restores per-process kills; that is from
Kubernetes' documentation and was **not measured here**. The worker reads
`/sys/fs/cgroup/memory.oom.group` at start-up with the flag on and warns when it is 1.

**The artifact is native code.** wasmtime documents that loading one is unsafe for
arbitrary input, so the worker loads only a file its own child just wrote, into a
directory it created mode 0700, after checking the size and SHA-256 the child
reported. The child runs with an empty environment (the worker's holds database
credentials), and a worker with `--wasm-instruction-limit` set compiles the
child's artifact with fuel to match: fuel binds the artifact, and a mismatch is
refused, not loaded. The directory is in the system temp directory; if `TMPDIR` is memory-backed (a
Kubernetes `emptyDir` with `medium: Memory`, for instance) the 46 MB artifact is
in the same cgroup as the compile and counts against the limit while it exists.

The child is this binary, found with `os.Executable` and resolved once at start-up.

### --component-compile-min-headroom-mb

| Type | Default | Description |
|------|---------|-------------|
| int (MB) | `800` | The most memory a container must have left for this worker to compile a Component Model component **in its own process**: the need of a Python-sized component. A smaller component needs proportionally less, down to 256 MB. Below the need the run is released, not failed. `0` turns the check off |

**What it is for.** A compile in the worker costs about 500 MiB of scratch while it runs and the worker keeps up to about 300 MiB of it for good (198 to 308 for each of the first four further components, then 44 to 76), for each distinct Python component. Serialising compiles (a worker compiles one component at a time) removes the simultaneous peak and **not that retention**, so a worker that compiles in its own process runs out of memory after about six distinct Python components at a 2 GiB limit, and gets killed with every run it holds. Measured 2026-11-23 in a 2 GiB container: with the check absent, a seventh distinct component compiled in the worker sat at the limit in one run (anonymous memory 1863 of 2048 MiB) and killed the container in another.

**What it does.** Before a compile in the worker (the fallback after a `--component-precompile` child failed for an ordinary reason, and every compile when `--component-precompile=false`) the worker reads the memory the container has left, from the same cgroup v2 reading as `--memory-soft-limit`: the level with the least headroom on the worker's own cgroup path. If that is below this figure it **does not compile**: the run is **released** (it stays `ready`, retried after `--component-precompile-refusal-window`, possibly on another worker), the worker logs an ERROR with the memory left and the memory needed, and counts `cleat_workflow_releases_total{check="component_compile_refused",reason="low_headroom"}` (a killed child is `reason="child_killed"`). **Components already compiled keep running**, so the worker degrades instead of being killed. **This is a degraded mode, not a full-speed one:** a worker under memory pressure that meets a new component refuses it until memory comes back or another worker takes it.

**A refusal usually lasts until a restart or a larger limit.** Memory a worker compiled with in its own process stays with that process (the allocator keeps it, and wasm memory never shrinks), so the memory does not come back by waiting. A refused run is retried after the window and refused again for as long as the container is short; what ends it is restarting the worker, raising its memory limit, or another worker taking the run. Keep `--component-precompile` on, so compiles run in a child that returns its memory, and the question does not arise for the components it compiles.

**What a compile is judged to need depends on the component.** Measured 2026-11-23 on a real worker (arm64 Linux), in a 2 GiB container, with `--component-precompile=false` and one compile at a time. The figures are the container's own `memory.current`: the peak is the highest value above the level before the compile, and what is retained is what was still there 4 seconds after it.

| component | wasm | first compile in the process | each further distinct compile |
|---|---|---|---|
| C# (a small workflow, 6 variants) | 1.0 MiB | peak +118, retained +70 (includes the engine's own start-up) | peak +11 to +23, retained +9 to +23 |
| C# (the conformance guest, 6 variants) | 2.8 MiB | peak +60, retained +60 | peak +33 to +42 (once +3), retained +33 to +41 |
| Python | 17.6 to 19.5 MiB | peak +486 to +512 (RSS) | retained +185 to +268 (RSS); 198 to 308 for each of the first four further components and 44 to 76 after, in the 2 GiB container |

So the need is the component's wasm length times 42 bytes, at least 256 MiB and at most the flag (800 by default): about 800 MiB for a 19.5 MiB Python component, 256 MiB for a small C# one (twice the largest C# peak measured, which is the first compile of a process). It is a fit through two measured languages. The C# variants are one set of code stamped with different metadata, so each is a different cache key with the same compile cost; a fleet of different C# libraries would cost more. The Python figures are the component-memory measurements and the 2 GiB run (anonymous memory after each of eight distinct compiles: 533, 836, 1034, 1277, 1585, 1661, 1716 and 1760 MiB). x86-64 is not measured.

**With no cgroup v2 limit** the reading is the host's available memory (`/proc/meminfo`), which a container limited another way can exceed; the worker warns at start-up and the check then means less. If the memory cannot be read at all the check is off and the worker warns.

### --component-precompile-parallel

| Type | Default | Description |
|------|---------|-------------|
| string | `auto` | `auto`, `true` or `false`: wasmtime's `parallel_compilation` in the precompile child |

`auto` is parallel unless the worker's memory limit (the cgroup limit, else the
host's) is under 1 GiB, where it is off. Off lowers the child's peak (about 384
MiB against about 565 MiB) and lengthens the compile. It does not change what
the worker can load. The worker logs which it chose and why. The 1 GiB threshold is a
judgement, not a measured boundary.

### --component-precompile-refusal-window

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | After a precompile child is OOM-killed compiling a component (or a core module, or a core module's child runs past `--component-precompile-timeout`), how long this worker refuses to start another child for **that component or module** |

A run refused inside the window is released for the rest of it (it stays `ready`) and may be served by a worker with more memory; it is not failed, and the worker does not compile the component itself. A different component has its own window. One attempt per component per window means a released run cannot loop a child that was just killed.

### --component-precompile-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `5m` | Bound on one precompile child (a component or a core module); over it the child is killed. A component is then compiled in the worker; a core module is refused for the refusal window and its run released, because an in-process compile cannot be stopped |

---

### --wasm-memory-max-mb

| Type | Default | Description |
|------|---------|-------------|
| int | `256` | Max WASM linear memory per module in MB |

Corresponds to 4096 WASM pages at 256 MiB (64 KiB per page). It is a **ceiling, not a reservation**: a guest may grow up to it and no
further, and a small workflow pays nothing for a higher number. Enforced by the wasmtime store limiter; set to `0` to use the built-in
default (`DefaultWasmtimeMemoryLimitBytes`, `engine/wasmtime_options.go`). Lowering it limits the memory one workflow can take; raising it
allows workflows with larger memory requirements to execute.

The value applies to every language as given, including a value too small for the guest. A .NET (C#) guest cannot start below 52 MiB
(measured on a hello-world); under that it dies at startup with `.NET runtime failed to initialize`, which names neither the limit nor the cause.

**Changed in cleat#4171 (owner decision, 2026-11-19): the default was 32 MiB and is now 256 MiB.** The 32 came from the old wazero default with
no sizing rationale. Until then, a stock worker ran on 32 MiB and a per-language floor (`languageMemoryFloorBytes`) raised it to 64 MiB for
C# only when the flag was not passed; the default now clears every runtime's minimum, so the floor, and the worker's practice of passing a
limit only when the flag was set, were removed. A worker running many workflows at once can in the worst case use this much for each of them,
so size `--concurrency` and the machine's memory together. `--memory-soft-limit` scales the worker's concurrency down from a fraction of memory (never below 1 until `--memory-hard-limit`, cleat#4498). It sees a guest's memory when the worker reads cgroup v2 `memory.current` (less inactive file cache), `/proc/meminfo` (host-wide, so it also counts everything else on the machine), or this process's current RSS against the machine total (`procrss`, cleat#4196, which is the macOS source: it sees guest memory but counts no other process). It is blind only on its last-resort Go-heap source, and the worker warns at start-up when that is the only source the host offers.

---

### --wasm-instruction-limit

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Max WASM instructions per invocation |

Limits the number of WASM instructions a single workflow invocation can
execute. Set to `0` for no limit. **Enforced via wasmtime fuel**
(`SetConsumeFuel`/`SetFuel`) — see the flag's own help text in
`cmd/cleat-worker/config.go`. This said "a wazero function listener" until
2026-09-06. That mechanism is real but is not what a worker uses: `fuelMeter`
in `engine/runtime.go` charges one unit per *function entry* on the wazero
runtime, which is why wazero cannot fence a compute-bound guest at all — a
tight loop inside one function never enters another.

---

### --wasm-instance-timeout

| Type | Default | Description |
|------|---------|-------------|
| duration | `30s` | Max guest execution time for one WASM invocation |

Bounds the time a guest spends *executing* (a fresh execution or one replay
pass) before it is forcibly interrupted, via wasmtime epoch interruption, which
stops even a tight loop that never calls the host. Time blocked in a host call
is not charged; `--wasm-wall-clock-ceiling` bounds that. `0` (or unset)
uses the default: **the timeout cannot be turned off**, because the engine reads a
value of 0 or less as the default (pinned by `TestAZeroInstanceTimeoutIsTheDefaultNotDisabled`).

**A value above `0` and under `250ms` is refused: the worker prints the
reason and exits non-zero before it serves anything.** Below about 200ms the
hard epoch trap beats the soft kill to a poll, so the defers of a workflow
this timeout stops do not reliably run. Measured: at 100ms the soft kill
reached the guest 0 times in 20 runs, at 150ms 18 of 20, and at 200ms and 240ms
20 of 20 (`ABI.md`, "There is a cliff below about 200 ms"; cleat#3922). 250ms
is the floor because it leaves headroom over that measurement. Earlier releases
accepted any value here, so a deployment that sets this flag low must raise it
before upgrading.

A tenant's own `wasm_instance_timeout_ms` (`cleatctl set-tenant-setting
--wasm-instance-timeout-ms`) is held to the same floor: a value above 0 and
under 250 is refused with the same explanation, and nothing is written. A value
a tenant already has under 250ms is not rewritten and not newly refused, it is
used as it stands (`min(run, tenant, operator)`), so it still reaches the cliff
until an operator raises it; it also does not block changing that tenant's other
settings. To find them:

    SELECT tenant_id, wasm_instance_timeout_ms FROM tenant_settings
    WHERE wasm_instance_timeout_ms > 0 AND wasm_instance_timeout_ms < 250;

(Run it as a role that is not subject to row-level security; on MySQL it is the
control-plane database, on SQL Server `dbo.tenant_settings`.) The table's CHECK
only requires the value to be positive, so a direct SQL write can still store a
low one.

A run's own `wasm_instance_timeout_ms` on the start request (`POST /api/workflows/<name>/start`) is
held to the same floor: a value above 0 and under 250 is a `400`. See "Per-run limit overrides on a
start request" in `docs/reference/workflow-lifecycle.md`.

Not covered, and still reaching the cliff as ABI.md documents: a direct SQL write to
`tenant_settings` or `workflow_instances`, the engine option a library user sets directly, a context
deadline, and the epoch tick.

---

### --wasm-output-buffer-size

| Type | Default | Description |
|------|---------|-------------|
| int | `1048576` (1 MiB) | WASM output buffer size in bytes |

For a **core-module** guest's direct export call, the host places an input area and an output area, each this size, past the end of the guest's
memory and grows the memory to fit (so each such call needs twice this value of headroom under `--wasm-memory-max-mb`); a result larger than the
output area fails with `output overflow`. Python and C# components take the value and do not use it.

**Changed in cleat#4171 (owner decision, 2026-11-19): the default was 32768 (32 KiB) and is now 1 MiB**, the engine's own default
(`DefaultOutBufSize`, `engine/memory.go`) and the figure `ABI.md` states. (An earlier version of this page, until 2026-08-09, said `1048576`
while the flag was `32768`; the flag, the engine and this page now agree, and a test fails if they stop agreeing.)

---

### --wasm-max-string-len

> Changed with cleat#4130: the default is now `2097152` (2 MiB), the same constant as the engine package's `DefaultMaxWasmStringLen`. It was
> `65536` (64 KB) here and 1 MiB in the engine package, and the 64 KB one is what a running worker used. A test pins the two together.

| Type | Default | Description |
|------|---------|-------------|
| int | `2097152` (2 MiB) | Maximum length, in bytes, of any one string a guest hands the host |

Bounds every string a workflow passes to a host call (a request, a child input, a signal or log payload, a fetch body, a side-effect value),
for **every** guest language: Go and Rust core modules and Python and C# components alike. A call over the limit is **refused**, not truncated:
as an error classified invalid-request for a call that can return one, and as a bad-parameter result or a trap for a call that cannot. A
refused call runs nothing on the host and records no event. Raise the flag if a workflow legitimately sends more. The limit is a per-argument
bound on what the host will copy out of guest memory; responses are bounded separately by `--wasm-output-buffer-size`.

---

### --wasm-max-response-bytes

| Type | Default | Description |
|------|---------|-------------|
| int | `2097152` (2 MiB) | Maximum size, in bytes, of one host call's response, for component guests (Python, C#) |

Added with cleat#4132. A component guest used to receive at most 64 KiB of any host call's response (a service reply, a plugin result, a fetched
body), however large the host's was, so a Python or C# workflow could not receive an LLM reply or a document that a Go workflow could. The host now
sizes the buffer to the response up to this ceiling, so a 200-byte reply costs 200 bytes. **Over the ceiling the call fails, visibly:** call-error
code 7 (output truncated), with the prefix that fit as its message; the call has already run and recorded its effect, so it is not retried.

The Go and Rust SDKs size their own buffers, start at 64 KiB and double on each reported truncation, and are **compiled with the same 2 MiB
ceiling** (`_cleatOutBufCeiling` in the generated adapter, `OUT_BUF_CEILING` in `cleat-sdk`). Raising this flag above 2 MiB therefore does not
raise what a Go or Rust workflow can receive until it is rebuilt against a larger constant: no guest-reported length is available to grow to. The
call that truncates cannot be rescued, so the first oversize response on a Go or Rust workflow fails and the buffer is larger for the calls after
it. The value is capped at 16 MiB - 1, which is what a durable-call result word can carry; a larger setting is rejected at startup.

**One response stays small in every language:** an `await_signals` payload is carried in a 16-bit length field of its result word, so it is at most 65,535 bytes whatever this is set to.

This is **not** `--wasm-output-buffer-size`, which sizes the entry-point input and result regions in the module's linear memory.

---

### --wasm-cache-dir

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Directory for disk-backed compiled WASM module cache |

When set, compiled WASM modules are cached to disk, reducing startup latency
on worker restarts. Leave empty to disable disk caching (in-memory only).

---

### --wasm-disk-cache-max-files

| Type | Default | Description |
|------|---------|-------------|
| int | `100` | Max files in the disk-backed compiled WASM module cache |

Controls the maximum number of compiled module files stored on disk. Uses LRU
eviction when the limit is reached. Only meaningful when `--wasm-cache-dir`
is set.

---

## Data Management

### --retention-days

| Type | Default | Description |
|------|---------|-------------|
| int | `30` | READ: default days and implicit ceiling for a **failed** workflow's event history (0 supplies no default or ceiling; tenant values can opt in) -- a **done** workflow's is already gone at finalize, so this flag only does first-hand work for `failed` |

Deletes `event_history` rows for terminal workflows, but in practice that
means `failed` ones: a `done` workflow's history is purged immediately at
finalize (`finalize_workflow_status`'s `done` branch), before this sweep ever
runs, while a `failed` workflow's history is untouched until this flag's
window elapses -- `store.FailWorkflow` never purges it (cleat#1973). The
`workflow_instances` row itself (status, result, error, def_name) is
untouched by this flag either way -- see `--completed-workflow-retention-days`
below to also reclaim that. See `docs/operations/workflow-retention.md` for
the full story, including `terminated` and `dead_lettered`.

---

### --completed-workflow-retention-days

| Type | Default | Description |
|------|---------|-------------|
| int | `0` (disabled) | READ: default days and implicit ceiling for terminal run records (done/failed/terminated/cancelled); 0 supplies no default or ceiling, and tenant values can opt in |

Unlike `--retention-days`, this deletes the workflow's own record, not just
its step-by-step event history: after this runs, a purged workflow no longer
appears in `ListWorkflows` or the admin dashboard, and its outcome (result,
error, status) is gone. Off by default -- an operator opts in after deciding
how long their own audit/compliance requirements need a workflow's outcome
retrievable. `dead_lettered` workflows are never affected by this flag; they
have their own deletion path, `--dead-letter-retention-days`, which cleat#1023
wired and which is also off by default. (This sentence said "currently unwired"
until cleat#1315 noticed it while adding the flags below.) On the Go SDK a
workflow reaches that state only by exhausting a retry policy short enough to
have run on the host (see `cleat.hostRetryBudget`); a long-backoff policy
retries via durable sleep and produces a terminal error the worker's
dead-letter predicate does not match. See
`docs/operations/workflow-retention.md` and IMPROVEMENT-PLAN.md 3.88.

Any remaining `event_history` for a purged workflow is deleted in the same
pass. See `docs/operations/workflow-retention.md` for the full design
(default rationale, FK/cascade behavior per dialect, batching, metrics).

**`cancelled` is in the list, and that is deliberate.** All three dialects spell the same predicate
(`engine/retention_predicates.go`) —

```
WHERE status IN ('done', 'failed', 'terminated', 'cancelled')
```

— and a comment beside it gives the reason: an operator who has opted into collecting terminated
runs expects to collect cancelled ones too, since both are imposed by a person on a run that did not
finish on its own. The description above said `(done/failed/terminated)` until 2026-09-25, omitting
`cancelled`; the predicate, not the description, is authoritative.

---

### --dead-letter-retention-days

| Type | Default | Description |
|------|---------|-------------|
| int | `0` (disabled) | READ: default days and implicit ceiling for dead-lettered run records and children; 0 supplies no default or ceiling, and tenant values can opt in |

**A dead-lettered run has its own lifecycle and its own knob, deliberately.** It is the run an
operator most wants to inspect afterwards, so it is not swept up with completed work:
`--completed-workflow-retention-days` never touches a dead-lettered run, and this flag never touches
one that is not dead-lettered. Off by default, on the same reasoning as
`--completed-workflow-retention-days` above — it deletes the record itself, not just the history.

**Retention here is about the row, not about membership.** A dead-lettered run leaves the dead-letter
queue through a redrive verb — `POST /api/dead-letters/:id/retry` or `.../reprocess` — or through
`POST /api/dead-letters/:id/terminate`; this flag is what eventually removes the record of a run
nobody acted on. See `docs/operations/workflow-retention.md`, and
`docs/reference/workflow-lifecycle.md` → *Outcomes* for what each exit commits to.

---

### --version-gc-interval

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` (disabled) | Interval between automatic workflow-version garbage collection sweeps |

**This is the switch, and it is off.** Version GC permanently deletes workflow
*definitions*. An in-flight instance whose version has been collected cannot
find the WASM binary to replay against — the module cache is keyed by
`def_name:def_version`, so the failure lands on a running workflow rather than
at the point of deletion. That is materially more destructive than clearing
compaction state, which is why `--retention-days` ships on at 30 and this ships
off, on the same reasoning `--completed-workflow-retention-days` records above.

With this unset, GC still runs when a person invokes it — `cleatctl versions gc`
or `POST /api/versions/gc` — and those take their own policy overrides. Before
cleat#1315 those two were the *only* surfaces and neither could change the
policy.

Unlike `retentionLoop`, this loop is **tick-first**: it does not sweep before
its first tick. Retention pre-runs because a deploy cadence under its 24-hour
period would disable it entirely (cleat#1002); that argument does not transfer
to an opt-in destructive sweep, where a pre-run would make every worker restart
delete definitions immediately and turn a rolling deploy into a burst of sweeps.

Every pass logs `version gc swept` with the policy it used, **including passes
that remove nothing** — so "ran and found nothing" and "disabled" are
distinguishable in the log.

**Which tenants it reaches.** With this set, a worker run with
`--claim-across-tenants` collects old versions of **every tenant it serves**, each
through that tenant's own store and under that tenant's row-level security, with
the same policy (cleat#3708). Before that only the worker's own tenant's
definitions were collected, so every other tenant kept every old version. A
version with a running instance is kept whichever tenant it belongs to. The
other tenants' passes log one extra line, `version gc swept other tenants`, when
they removed something. Three limits worth knowing:

- **The definition statements behind a pass are scoped to the store's own tenant in the SQL
  itself (cleat#3729), not only by row-level security.** The collection groups
  definitions by workflow name, so this is what keeps two tenants' same-named workflows
  apart on a connection the policy does not apply to (a superuser, or a role with
  `BYPASSRLS`; an operator's `--db` DSN commonly is one). Before #3729 such a connection
  saw every tenant's definitions in every pass, and one pass could delete another
  tenant's versions while keeping its own: on a release that predates it, do not set
  `--version-gc-interval` on a worker whose connection bypasses the policy. SQL Server
  has no such principal, and already carried the predicates.
- MySQL is single-tenant and a sharded store cannot list tenants, so for both this
  is unchanged: the worker's own tenant only.
- `POST /api/versions/gc` and `cleatctl versions gc` stay scoped to the tenant that
  made the call. A request made as one tenant must not delete another's definitions.

---

### --version-gc-min-versions

| Type | Default | Description |
|------|---------|-------------|
| int | `3` | Minimum recent versions retained per workflow, regardless of age or activity |

Applies to the scheduled sweep. `cleatctl versions gc --min-versions=N` and
`POST /api/versions/gc?min_versions=N` override it per invocation.

**`0` is refused** on both manual surfaces. `engine.GarbageCollectVersions`
treats a non-positive value as *unset* and substitutes the default, so accepting
0 would run under a policy of 3 while reporting success.

---

### --version-gc-max-age

| Type | Default | Description |
|------|---------|-------------|
| duration | `720h` (30 days) | Age at which a **deprecated** version becomes eligible for collection |

A version that is not deprecated is never collected, whatever its age.
`cleatctl versions gc --max-age=DURATION` and
`POST /api/versions/gc?max_age=DURATION` override it per invocation.

Go duration syntax, so `720h` rather than `30d` — and a bare number is refused:
`--max-age=7` is seven *nanoseconds* to Go, not seven days.

---

### --redact-patterns-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to file with custom redaction patterns (one per line) |

When set, the worker reads patterns from the specified file and redacts the
value of any field whose name contains one of them, in addition to the built-in
matching. Each line is one pattern: a plain substring (not a regular
expression), matched case-insensitively anywhere in the field name. Blank lines
and lines starting with `#` are ignored. Unlike the built-in `token`, which is
read as a whole word, a custom pattern matches inside any word of the key, so
`key` redacts `monkey`; name the fragment you mean. Leave empty to use only the
built-in defaults.

---

### --max-retries

| Type | Default | Description |
|------|---------|-------------|
| int | `100` | Maximum retry attempts for DurableCallWithRetry operations |

---

### --disable-checksum-verification

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Disable event history checksum verification on replay |

By default, the worker verifies event history checksums during replay to
detect corruption. Set to `true` to skip verification (e.g., for performance
during bulk replay operations).

---

## Resource Quotas

Resource limits. Set to `0` for unlimited.

The first three are per workflow instance. `--max-quota-schedules` is per
tenant, because a cron schedule outlives the run that created it -- counting
schedules against that run would let a workflow create its limit, exit, and be
started again.

### --max-quota-events

| Type | Default | Description |
|------|---------|-------------|
| int | `50000` | Max events one run may write before the engine continues it as new (0 disables the bound) |

Bounds how much history a single **run** may write. Exceeding it is a
**rollover, not a failure**: the durable call is refused before it is
dispatched, so no side effect happens; the guest sees an error and unwinds
through its entry-point wrapper, draining its defers as it would for an
explicit `ContinueAsNew`; and the executor records a `continue_as_new`
suspension. The next run starts with a reset event count and makes the refused
call for real.

`--retention-days` bounds history for *terminal* runs. A runaway is not
terminal, so that sweep never reaches it — this is the only bound that does.

Setting `0` disables the bound and restores the pre-cleat#1829 behaviour, in
which one looping workflow can fill `event_history` with nothing to stop it.

> This section said the default was `0` and that "the workflow is terminated
> with a quota error". Both were wrong, and the second was wrong in the
> direction that argues against ever setting the flag: an operator reading it
> would conclude a runaway gets killed. `engine/callerrors.go`'s
> `eventCapCallError` says the opposite — "a refusal, not a failure" — and
> `engine/durablecalls.go` auto-triggers `ContinueAsNew`. The default changed in
> cleat#1829 and this reference did not follow it, because nothing compares a
> flag's default against this file.

---

### --max-quota-children

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Max child workflows per workflow (0 = unlimited) |

Limits the number of child workflows a single parent workflow can spawn.
When exceeded, further child start attempts fail with a quota error.

**Deliberately unbounded by default**, unlike `--max-quota-events`. Exceeding
this one *fails* the workflow rather than rolling it over, so any default would
turn working deployments into failing ones at whatever number was chosen, and
there is no usage data to choose from. cleat#1829.

---

### --max-quota-concurrency-keys

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Max concurrency keys per workflow (0 = unlimited) |

Limits the number of distinct concurrency keys a single workflow can register.
When exceeded, further key registrations fail with a quota error.

**Deliberately unbounded by default**, for the same reason as
`--max-quota-children`: exceeding it fails the workflow. cleat#1829.

---

### --max-quota-schedules

| Type | Default | Description |
|------|---------|-------------|
| int | `0` | Max cron schedules per tenant (0 = unlimited) |

Limits how many cron schedules a tenant may hold, counted across every workflow
in that tenant rather than per run -- see the note at the top of this section.
When exceeded, `ScheduleCron` fails with a quota error naming the current count
and the limit; the workflow itself keeps running.

Only reached through the `ScheduleCron` host call. Schedules created with
`cleat schedule create` or through the admin API are counted against the quota
but are not refused by it.

---

### --max-priority-magnitude

| Type | Default | Description |
|------|---------|-------------|
| int | `1000` | Bound on a caller-supplied workflow `priority`, in either direction (0 disables the bound) |

`priority` arrives in the start request body, is stored as a bare
`INTEGER NOT NULL DEFAULT 0`, and the dispatch claim orders
`priority ASC, created_at` -- **lower runs sooner**. Nothing narrowed the value,
so the whole int32 range was reachable by any caller who could start a workflow.

Within one tenant that lets a caller put one run permanently in front of its own
queue. With [`--claim-across-tenants`](#--claim-across-tenants) the same ordering
is **global**, so `priority: -2147483648` takes the front of every tenant's work
indefinitely -- a caller deciding the order for a database they share.

A request outside `-N..N` is **refused with 400**, not clamped. Zero already
means "the default", so there is no value a clamp could substitute that means
"the number you asked for was not available"; the refusal says what the bound is.
This matches the per-run limit overrides decoded a few fields away, which refuse
a negative rather than treating it as absent.

**The bound is symmetric on purpose.** A negative priority is a supported way to
put work ahead of the default without renumbering everything already at `0`, and
cleat#1051 exists because a hand-rolled parser made negative values
unexpressible. A floor of zero would close this hole by removing that feature,
so the bound constrains *magnitude* rather than sign.

Set `0` to remove the bound and restore the full int32 range.

## Multi-Tenancy

### --claim-across-tenants

| Type | Default | Description |
|------|---------|-------------|
| bool | `true` | Execute work for every tenant, not only this worker's own |

A worker holds one store, scoped to one tenant. With this off, its dispatch
loop claims through that store, and the claim only ever returns rows for that
one tenant -- enforced by row-level security on PostgreSQL and SQL Server, and
by an explicit `tenant_id` predicate on MySQL -- which means a non-default
tenant's workflows never execute.

**This defaults to `true`**, and did not always. The only mechanism used to be
`admin.claim_workflows`, whose owner needs `BYPASSRLS` — a privilege only a
superuser can grant, and one managed PostgreSQL cannot grant at all. Turning
that on had to be a deliberate act, so it was off.

[The per-tenant mechanism](#how-cross-tenant-work-is-served) asks nothing of the
deployment: it reads the tenant list from `admin.tenants`, which carries no
row-level security, and then does the per-tenant work under each tenant's own
RLS context. Nothing is exempt from a policy and nothing has to be granted — at
which point leaving a non-default tenant's work unexecuted by default stopped
being caution and became a surprise.

**With one tenant this costs one query per tick** — the tenant list. It also
makes the idle backoff count passes over the list (see `--idle-pass-period`).
Set it to `false` to hold a worker to its own tenant.

Their **schedules** are the other half, and this flag covers both. The firing
loop reads due schedules tenant by tenant, each read under that tenant's own RLS
context, and fires each schedule through a store scoped to the schedule's own
tenant -- so a non-default tenant's cron fires, and the run it starts is recorded
under that tenant.

With this set, nothing is ever read across tenants: the claim itself is made
under the claimed tenant's context, and each claimed workflow executes against
a store scoped to its **own** tenant. Event history, state, child workflows and
schedules are tenant-scoped throughout.

**Where rotation is not available**, the worker keeps claiming its own tenant
and says so (see the warning below): on **MySQL**, whose store cannot enumerate
tenants, and on a **sharded** worker (`--shards-file`), for the same reason. The
flag is accepted there and does nothing.

**It needs no grant for either half.** The table below is what the *retired*
widened query required; the mechanism that replaced it requires none of it —
not for the claim and not for the due-schedule read. It is kept because a
deployment may still carry those grants, and because `admin.in_flight_workflow_ids`
(`migrations/postgres/001_schema.sql`'s `ALTER FUNCTION ... OWNER TO
cleat_dispatcher`, the plugin sweep) still uses the same `cleat_dispatcher` role.

| dialect | what the deployment must do |
|---------|-----------------------------|
| PostgreSQL | **Nothing, for either half.** A fresh deployment needs neither migration: rotation reads the tenant list from `admin.tenants` (which carries no row-level security) and then does the per-tenant work under each tenant's own RLS context, granting nothing special. A deployment that already applied `023_cross_tenant_claim.sql` (creating `cleat_dispatcher`, `NOLOGIN BYPASSRLS`) keeps it, because `admin.in_flight_workflow_ids` (`migrations/postgres/001_schema.sql`'s `ALTER FUNCTION ... OWNER TO cleat_dispatcher`, the plugin sweep) still uses that role -- but the role is no longer required for the claim or the due-schedule read, and `024_cross_tenant_schedules.sql` is not required at all. |
| SQL Server | **Nothing, for either half.** Rotation reads the tenant list from `admin.tenants` and then does the per-tenant work under each tenant's own session context, so it runs against the shipped `dbo.fn_tenant_filter`, which does not consult `cleat_admin`. Measured on SQL Server 2022 by `cmd/cleat-worker/a_rotating_claim_serves_every_tenant_test.go` (cleat#3446), connecting as `sa` (mapped to `dbo`), with the shipped predicate: every live tenant's runs were claimed once, a suspended tenant's were not, and no claim left its tenant. That the policy applies to that principal is a separate measurement, made directly by a subtest added in cleat#3452 (a tenant-B run is invisible under tenant A's session context and visible under B's); the claim results alone do not show it, because the SQL Server claim carries its own `tenant_id` predicate. That used to need `migrations/mssql/optional/cross_tenant_claim.sql` plus membership of `cleat_admin` (cleat#1541, before cleat#1926); it needs neither now, and [the optional migration](#why-sql-servers-opt-in-exists-and-what-it-still-does) is not a prerequisite. What this does not cover: a least-privilege application login's ordinary object grants (`SELECT`, DML, `EXEC`), which the test did not exercise. |
| MySQL | **Not available: the worker claims its own tenant only.** `MySQLStore` cannot enumerate tenants (it does not implement `engine.TenantLister`), so rotation is unavailable on any MySQL worker, and the worker logs the warning below once and claims its own tenant. `MySQLStoreFactory` also gives each tenant its own physical database (`cleat_` plus the tenant id with its dashes turned into underscores), so there is no predicate to drop -- the other tenants' rows are not filtered out, they are in another database. This row used to say that a MySQL deployment pointed at a *single shared* database works; it does not, for the first reason, whatever the topology. Pinned by `TestARotatingClaimOnMySQLFallsBackToTheWorkersOwnTenant`. |

If the flag is set but the store cannot claim across tenants -- MySQL, a sharded
worker, or no per-tenant store factory -- the worker logs one warning naming the
reason and keeps claiming its own tenant. It does not stop claiming, and it does
not fail to start: on a mixed fleet the flag says what the operator wants while
the store says what is actually possible, and those can disagree.

A worker that cannot rotate is therefore narrowed rather than stopped. No grant
is involved on PostgreSQL or SQL Server, so a missing grant is no longer a
reason for it.

### How cross-tenant work is served

Not a flag — there is one mechanism, and this is what it does.

Both loops use the same two-phase method: read the tenant list from
`admin.tenants`, then do the per-tenant work through a store scoped to that
tenant.

**The dispatch claim** polls tenants in turn, each getting a bounded first-round
request, running the **same** single-statement `FOR UPDATE SKIP LOCKED` claim
the single-tenant path runs, under that tenant's own context. Isolation is the
row-level-security policy on PostgreSQL, and an explicit `tenant_id` predicate
in the statement on SQL Server (which the policy backs up).

**The due-schedule read covers every tenant on every tick**, and that difference
is deliberate. Work that waits a tick is work that waits a tick; a cron schedule
that waits a tick has *fired late*, and with enough tenants a minutely schedule
quietly becomes an every-few-minutes one. The schedule loop runs on a 15-second
ticker against cron whose finest granularity is a minute, which is what makes a
full pass affordable — roughly a second of a fifteen-second tick at a thousand
tenants. At tens of thousands on one worker the answer is more workers with
fewer tenants each, not a shorter pass.

It needs **no database-side grant**, because `admin.tenants` carries no
row-level security and `cleat_app` already holds `SELECT` on it. Every read of
`workflow_instances` and `workflow_schedules` still happens under some tenant's
own RLS context.

That is what makes multi-tenant dispatch possible on **managed PostgreSQL**.
`BYPASSRLS` can only be granted by a true superuser, and RDS, Cloud SQL and
Azure do not have one — AWS documents the RDS master role as
`LOGIN NOSUPERUSER INHERIT CREATEDB CREATEROLE`.

It is also **fair**. The mechanism it replaced ordered
`priority ASC, created_at` across every tenant at once, so the tenant holding
the oldest rows won every slot until its backlog drained. Now the worker gives
each tenant in the rotation window its first-round turn, stopping early if the
batch fills. If capacity remains, the worker makes at most one extra request to
each tenant that filled its first-round share.

> **Retired: `--claim-strategy`.** It selected between this and
> `admin.claim_workflows`, the older single widened query behind a `BYPASSRLS`
> role. That existed to keep the old mechanism reachable while this one proved
> itself. The flag is gone, and so is the path it selected. `admin.claim_workflows`
> itself was dropped from the PostgreSQL schema (cleat#3444); `admin.get_due_schedules`
> is still defined and nothing calls it. Re-derive:
> `git grep -c 'admin\.claim_workflows' -- migrations/postgres/001_schema.sql` prints
> nothing, and `git grep -n 'admin\.get_due_schedules' -- '*.go' ':!*_test.go'` finds
> only comments.

### --claim-tenants-per-tick

| Type | Default | Description |
|------|---------|-------------|
| int | `16` | The most tenants one dispatch tick will poll when claiming across tenants |

The rotating claim makes one enumeration and up to *k* first-round claims per
tick. A productive tick can add up to *k* extra claims. An empty tick stays
within the first-round bound.

The worker-local cursor resumes after the last first-round visit, so the
worker reaches the rest of the tenants on later ticks.

The default sits above the batch sizes a dispatch tick usually asks for, so in
the common case the limit fills before the ceiling is reached and the ceiling
costs nothing. `0` uses the default.

### --idle-pass-period

| Type | Default | Description |
|------|---------|-------------|
| duration | `30s` | How long an idle worker that claims across tenants sleeps after a completed empty pass over every tenant it claims for |

`--idle-pass-period` applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant.

An idle worker sleeps only after a completed empty pass over every tenant it
claims for. That is every tenant, the worker's own included, and a deployment
with one tenant (READ: `listTenantsToServe` returns `ListTenantIDs`, every
non-suspended tenant, and a one-tenant tick completes a pass). A pass that is not finished goes straight on to the next
`--claim-tenants-per-tick` tenants with no sleep, unless `--idle-pass-chunk-gap` is
set. The first five completed empty
passes sleep 1x to 5x `--poll`; from the sixth on the sleep is this period.
Before cleat#3552 the worker slept after every chunk of tenants, so one pass
over many tenants took minutes of sleeping and a lone busy tenant was starved.

`0` restores the per-tick backoff (up to 6x `--poll`). A negative value is
refused at startup. A period at or below `--poll` makes an idle worker sweep
every tenant almost continuously.

How it behaves (DERIVED from `recordTick` and the dispatch loop's idle branch):

- A tick that finds work restarts the pass. While any tenant gets work at least
  once per pass, the worker never completes a pass and sweeps every tenant
  back to back. That is what serves a lone busy tenant.
- A wake (a PostgreSQL NOTIFY, a finished child, a timer this worker suspended)
  resets the backoff to its first step, so it costs up to SIX passes, not one:
  a whole pass, a sleep of 1x `--poll`, another pass, and so on through the
  5x `--poll` step, then a sixth pass before the worker sleeps the period. At
  the defaults that is about 6 x N / `--claim-tenants-per-tick` ticks within
  about 7.5 s of sleeping, plus the passes' own time (DERIVED from the idle
  branch of `dispatchLoop`, which sets `idleTicks = 0` on every wake; the T2
  test `TestTheIdleBackoffCountsPassesInTheLoop` pins six passes of three ticks
  twice over). On PostgreSQL every run that finishes a step anywhere in the
  cluster sends a NOTIFY on the shared channel and wakes every idle worker, so
  in a cluster with steady activity an idle worker may never reach the period
  sleep and sweeps every tenant every few seconds (DERIVED, NOT measured).
- The dispatch loop's health check allows `period/6 + --poll` per interval in
  this mode, so a wedged dispatch loop is reported after about one period plus
  6x `--poll` (33 s at the defaults), not 3 s (READ: `dispatchHealthInterval`).
- The dispatch tick also drives the memory controller (READ: `dispatchLoop`).
  A worker below its `--concurrency` limit that finds nothing new to claim
  ticks once per period in this mode. On it, sending held runs back at the
  memory hard limit can happen up to one period late, and the memory,
  concurrency-limit, queue-depth and wasm-cache gauges can be up to one period
  old. A worker at its `--concurrency` limit waits for a slot at `--poll` and is
  not affected.
- After a worker dies, a surviving worker claims the reclaimed runs at its next
  tick. The worker whose reaper reclaimed them is woken at once (cleat#4719, READ:
  `reapOnce` sends `reclaimWakeCh`, which the idle wait in `dispatchLoop` reads).
  Any other idle worker in this mode can take up to one period after the
  reclaim, because a reclaim sends no NOTIFY and wakes no other worker's loop (READ:
  `ReapStaleInstances`, `notifyTerminal`).
- A cordon (`POST /api/admin/drain`) only sets a flag and wakes nothing. An idle
  worker that holds runs sends them back at its next tick, so
  `GET /api/admin/drain` can report `complete` up to one period later than
  before (READ: `handleDrainStart`, and the drain branch at the top of
  `dispatchLoop`). SIGTERM is not affected: `gracefulShutdown` sends held runs
  back itself.
- On PostgreSQL, a worker on a connection that bypasses the row policies notices
  a second tenant created after it started, and stops, within up to one period
  once idle (READ: `checkRuntimeTenantIsolation`). See
  `docs/explanation/postgresql-schema.md`.

**What a long period costs.** On SQL Server, and on PostgreSQL when the listener
is down or disabled, a new run in an idle tenant waits up to one period. On
PostgreSQL with the listener up the same wait applies to a notification the
listener lost, to a timer due in a tenant another worker suspended, and to a
restart. MEASURED on cleat#3552 (comments 7331705118 and 7343331803, the later
one winning where they differ), first notice of a new run in an idle tenant at
N=200: PostgreSQL without a wake, mean 16.1 s, worst 29.8 s, from ONE run; SQL
Server, mean 16.4 s, worst 29.4 s over 3 repeats, all-trials figures, most idle
trials under host load above 4 (4 clean trials of 24); against `develop`'s 38.4 s
and 38.5 s.

The idle cost grows as N divided by the period (DERIVED, not measured): about
130 statements per second at N=1,000 and 30 s on PostgreSQL, against a flat 21.8;
on SQL Server 7 batches per tenant visit x N / period, so about 46 batches per
second at N=200 in the steady state (about 1.3x the flat 36) and about 230 at
N=1,000 (about 6x). A deployment that wants the flat cost sets a longer period,
or sets `--idle-pass-period-per-tenant` so the period grows with the tenant count.

### --idle-pass-chunk-gap

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` | The least time an idle worker waits between two chunks of one unfinished pass over the tenants it claims for |

`--idle-pass-chunk-gap` applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant.

With the default `0` a pass over N tenants is about N / `--claim-tenants-per-tick`
chunks, one straight after the other: 63 at N=1,000 and 626 at N=10,000 with the
default 16 (cited from the measurement in
`docs/design/idle-pass-burst-and-idle-cost-measured.md`: 1,000 to 3,600
statements a second for 1.3 to 1.9 s a pass at N=1,000, 19 s on PostgreSQL to
33 to 53 s on SQL Server at N=10,000, on an idle database; harm to a loaded
database or to several workers was not measured). A positive gap waits that long
between two chunks of the same pass. Only a pass that is not finished waits: a pass of one
chunk (N at most `--claim-tenants-per-tick`) never does, and a tick that finds work
ends the pass and goes on at once, so a lone busy tenant is reached after at most
(chunks - 1) gaps.

The cost is the pass length: a pass takes (chunks - 1) x the gap longer, which is
how late a new run in a tenant late in the rotation is first reached, on every
dialect this applies to, with a wake or without one. At 20 ms that is 12.5 s more
per pass at N=10,000 (DERIVED: 625 x 20 ms, read from the code, not measured). A
wake (NOTIFY, a finished child, a timer, a signal, a reclaim) ends only the gap it
lands in and resets the backoff: it names no tenant, so the pass carries on from
the rotation cursor and takes the gaps it has left. A wake therefore does not
skip the pass-length cost; it only avoids waiting out one gap. The value must be below `--idle-pass-period`, which must be positive (the
dispatch loop's health interval is computed from the period); a negative value is
refused at startup. The default stays `0`: the measurement found no harm on an
idle database for the gap to remove (cleat#4712).

### --idle-pass-period-per-tenant

| Type | Default | Description |
|------|---------|-------------|
| duration | `0` | Makes the sleep after a completed empty pass grow with the tenant count |

`--idle-pass-period-per-tenant` applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant.

From the sixth completed empty pass the worker sleeps the longer of
`--idle-pass-period` and this value x the number of tenants it saw in its last
tick. `0`, the default, is the flat `--idle-pass-period`. The flat period is
the floor, so one tenant is never polled more often than today.
`189ms` is the shape 1 s / 5.3 per tenant: 189 s at N=1,000 and 1,890 s at
N=10,000. It holds **per-tenant claims** per second flat as tenants are added;
the per-tick tenant listing and sticky claim are not scaled, so total statements
fall more slowly than N grows (DERIVED: (N + 2 x ceil(N/16)) per pass).

The cost is the same number as the benefit: the revisit interval of an idle
tenant becomes this value x N, which is the interval a per-tick worker has at
those N. On a dialect with no wake a new run in an idle tenant can wait up to the
whole sleep, and a suspended timer due more than 15 minutes out (past the
dispatch nudge horizon) is claimed up to that late. A wake still ends the sleep.
The dispatch loop's health interval follows the period. It needs a positive
`--idle-pass-period`; a negative value is refused at startup. The default stays
`0`, because matching today's idle cost does not also fix a lone busy tenant on a
dialect with no wake (cleat#4712).

### Why SQL Server's opt-in exists, and what it still does

**The worker does not need this.** Rotation (above) runs against the shipped
predicate, so applying `migrations/mssql/optional/cross_tenant_claim.sql` is not
a step of enabling `--claim-across-tenants`. What it still does is make a member
of `cleat_admin` exempt from the tenant filter, for an operator connection that
should read across tenants -- `cleatctl`'s RLS check reports such a login as
`exempt` once the optional migration has been applied, and as subject to the
policy, with a note that membership grants nothing, before. It records which
predicate is installed in `admin.rls_predicate_form` (`plain` or `admin`); that
marker is read by `cleatctl`, not by the worker.

The bypass is a disjunction inside the row-level-security predicate:

```sql
WHERE @tenant_id = CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER)
   OR IS_ROLEMEMBER(N'cleat_admin') = 1
```

It is free for a query that supplies its own tenant and expensive for one that
relies on RLS to supply it, because the disjunction is what stops the optimiser
pushing a bare equality into an index seek. Measured on SQL Server 2022, 200 000
rows over 200 tenants:

| predicate | query carries `tenant_id = ?` | plan | logical reads |
|---|---|---|---|
| plain (shipped) | yes | Index Seek | 33 |
| plain (shipped) | **no** | Index Seek | 33 |
| with the bypass | yes | Index Seek | 33 |
| with the bypass | **no** | **Index Scan** | **5760** |

So the cost lands on the statements that cannot name a tenant --
`HeartbeatBatchFenced`, which scans by design because one worker legitimately
holds instances across many tenants -- and on any future statement that
forgets to. (Claiming itself no longer scans cross-tenant: #1926 replaced the
old `ClaimWorkflowsAcrossTenants` with unconditional per-tenant rotation, each
claim scoped to one tenant.) Applying the opt-in accepts the scan cost on
every tenant-scoped table, which is why it is a deliberate act rather than the
default.

**Reversing it:** the file this section used to name for that,
`075_the_admin_bypass_is_opt_in.sql`, no longer exists -- `migrations/mssql/`
holds only `001`-`003` since the SQL Server migration compaction -- and the
optional file's own header still cites it. No tested reversal script ships
today, and the file's own text is wrong about it (cleat#3453). Do not improvise one against a production
database: the policies carry BLOCK predicates as well as the filter one, and
recreating the function without them silently drops cross-tenant write
protection.

**The worker says which mode it is in at startup**, before either loop ticks, so
you do not have to infer it from silence:

```
INFO  cross-tenant workflow claim is available by tenant rotation; no database grant is required
INFO  cross-tenant due-schedule read is available by tenant rotation; no database grant is required
```

or, if this worker cannot rotate at all (no per-tenant store factory, or a
store that cannot enumerate tenants):

```
WARN  claim-across-tenants is set but this worker cannot serve other tenants;
      it will claim and fire cron for its own tenant only
      reason=<why the store can't rotate>
```

**There is no longer a state where one loop is available and the other is
not.** #1926 replaced the two migration-gated widened queries (023's claim,
024's schedule read) with one rotation mechanism that both loops share, so one
`rotatingClaimAvailability` check now answers for both -- which is why the WARN
names neither 023 nor 024 and points at nothing to apply. A deployment that
never ran either migration is unaffected either way.

It is a report, not a gate -- refusing to start would contradict the degradation
above, and would turn a store that cannot rotate into an outage for the
worker's own tenant, which was never affected.

**It does not check `BYPASSRLS`.** This paragraph used to describe a PostgreSQL
check for a lost `BYPASSRLS` grant on `cleat_dispatcher` -- that check belonged
to the widened `admin.claim_workflows` query #1926 retired, and went with it:
`reportCrossTenantCapability` (`cmd/cleat-worker/setup.go`) calls only
`rotatingClaimAvailability`, which asks nothing about role attributes. Confirm
with `grep -rn CheckCrossTenantCapability --include='*.go' .` -- the only
non-test hit is `setup.go`'s own comment recording that the function was
retired with #1926; it is not defined anywhere in `engine/`.

---

## Multi-Instance

### --shards-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to shards JSON config for multi-shard operation |

**EXPERIMENTAL in 0.6.0** (owner decision D80, 2026-11-13). Sharding is not a supported configuration of this
release; it has known gaps (cleat#3606, cleat#3684, cleat#3724, cleat#3725), listed with the rest of its limits in
[Database sharding](../sharding.md).

JSON format:

```json
[
  {"name": "shard-0", "conn_str": "postgres://...", "tenants": ["tenant-a"]},
  {"name": "shard-1", "conn_str": "postgres://...", "tenants": ["tenant-b"]}
]
```

**The first entry is the admin shard.** A sharded worker uses the first shard's database for plugin migrations
and administration (`db = shardDBs[0]`, `cmd/cleat-worker/main.go`), so an entry's place in the file is not
cosmetic. Today, on that shard:

- plugin migrations run, and plugin tables (event subscriptions, webhook sources and the like) live;
- API keys and tenants are resolved: the worker's key and tenant store is built on that database;
- the plugin-name registry and the override records of a deploy's plugin check are read and written
  (see [Deploying workflows](../how-to/deploy-workflows.md)).

`--migrate-only` and `--migrate-on-start` migrate **every** shard's core schema (cleat#3718), and the plugin
tables only on the admin shard. Before cleat#3718 they migrated the first shard alone and exited 0. Every
shard's migration chain is checked before any is changed, and a shard that cannot be migrated fails the run
naming it. `--migrate-db` names the first shard's migration connection only; the others are migrated through their
own `conn_str`. A normal start checks **every** shard's migration chain and refuses, naming the shard, when one belongs to
another release (the rule for the main database, cleat#3405); it verifies that the schema is not behind for the first shard
only.

Do not reorder the entries of a running deployment: the worker would start administering a different database.
`cleatctl --db` names one database; for anything that reads the plugin registry, give it the admin shard's
connection string.

**A sharded worker answers `501` to tenant provisioning, tenant drop, suspend and resume, and to a library
install, by design for now.** Provisioning, drop, suspend and resume go through the tenant provisioner, which
a sharded worker does not have: the rotating claim that serves many tenants is unavailable on it, so a tenant
created there would never run anything. A library install needs a store that can install, and a sharded store
cannot. Serving many tenants on a sharded worker is not part of 0.6.0; cleat#3606 tracks the whole limit (suspend
and resume, and with them the library install) and stays open for after it.

What does work across shards: a workflow definition is written to every shard, and a library bundle can be
published to every shard with `cleatctl library publish --replicate-to`
([Publishing to a sharded deployment](../how-to/deploy-workflows.md#publishing-to-a-sharded-deployment)).

---

## Utility Flags

### --generate-api-key

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Generate a new API key for the given tenant UUID and exit |

Standalone mode: creates an API key, prints it, and exits immediately without
starting the worker.

Example:

    cleat-worker --db "postgres://..." --generate-api-key "00000000-0000-0000-0000-000000000000"

### --api-key-file

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | Path to the tenant API key: read when the file exists, created mode 0600 when it does not, and never printed |

The worker owns its tenant API key. With this flag, at startup:

- **The file exists** → the worker reads it once and logs the path, never the value. It does not
  authenticate with the key itself: the file is written for the applications that read the same
  path. The worker does check that the key still resolves on its connection, and logs an error
  naming the path and how to recover if it does not (revoked, expired, or a restored database).
- **The file is absent** → the worker generates a key for its own (default) tenant, registers it,
  and writes it to the path mode `0600`. The value is never printed; the log says only that a key
  was created and where. If registering fails, the worker exits without leaving a file.
- **The file is readable by group or other** (any bit in `0077`) → startup is **refused**, naming
  the path and the mode. `0600` or stricter (`0400`) is accepted.

The key is for the worker's **own tenant**, which is the default tenant: there is no `--tenant-id`.
The flag needs `--api-addr` and `--require-auth` (on by default), because the key exists to
authenticate that API; without them the worker warns that the flag has no effect and creates
nothing. The file's shape is still checked in that case, so an unreadable or group-readable file
is refused even when the key would not be used.

**Ownership matters as much as the mode.** The file must be owned by the user the worker runs as,
with no group or other bit. `0600` on a file another user owns is still unreadable to the worker.
On Kubernetes, a Secret mounted with `defaultMode:` is root-owned, so under the Helm chart's
defaults (`runAsUser: 1000`) the worker cannot read it; and the `0440` + `fsGroup` pattern this
repo documents for [`CLEAT_SECRET_MASTER_KEY_FILE`](../how-to/use-secrets.md#file-permissions) is
refused by this check, because a group bit is exactly what it refuses. A shape that produces the
required ownership is an initContainer that copies the Secret into an `emptyDir` as the worker's
uid:

```yaml
initContainers:
  - name: api-key
    image: <the worker image>
    command: ["install", "-m", "0400", "-o", "1000", "-g", "1000", "/secret/api-key", "/run/cleat/api-key"]
    volumeMounts:
      - {name: api-key-secret, mountPath: /secret, readOnly: true}
      - {name: api-key, mountPath: /run/cleat}
```

That ownership and `defaultMode`/`fsGroup` behaviour is read from Kubernetes' and Docker's
documentation, not measured against a cluster; check it with
`kubectl exec <pod> -- stat -c '%u %a' /run/cleat/api-key` (want `1000 400`) before relying on it.
The same rule catches the more common shapes: a bind-mounted file is owned by whoever created it
on the host, and a fresh named Docker volume is mounted root-owned while the worker image runs as
the unprivileged `cleat` user.

Other properties, each of which an operator will otherwise learn the hard way:

- **The directory must already exist and be writable by the worker.** The worker creates the file,
  not the directory; a missing or unwritable directory is refused at startup, naming it, before any
  database work. That ordering is deliberate: the worker registers the key before it writes the
  file, so failing later would mint a live key whose value is recorded nowhere, once per boot.
- **The file is the only copy of the key.** The database stores only its SHA-256. Persist the path
  on a volume, and treat losing the file as losing the key: generate a new one with
  `--generate-api-key` and write it to the path, or delete the file and restart so the worker
  creates and registers one.
- **One writer.** Two workers starting against the same absent path race; the loser exits asking
  for a restart, which then finds the file and uses it.
- **The file is read once, at startup.** Nothing re-reads it on `SIGHUP` (only the payload and
  secret key rings reload: see [use-secrets.md](../how-to/use-secrets.md)). The consumers that read the same
  path, such as the fullstack proxy's `CLEAT_API_KEY_FILE`, also read it at startup, so rotating
  the key means *replace the file and restart the worker and its consumers*.

**What the liveness check proves, and what it does not.** At startup with an existing file the
worker asks the database the same question its auth middleware asks of a bearer token: does this
key resolve to a live key for this tenant? It hashes the value with surrounding whitespace trimmed
(what `$(cat <path>)` and the proxy present), so a file written with `echo` verifies the same way it
authenticates. A failure is logged as an error naming the path, because every app reading the same
file would otherwise get `401` with nothing in the worker's log to explain it. It cannot prove the
key works for *your* app; it proves the key resolves on this worker's connection, for this tenant.
The operator's own check is one command:

    curl -H "Authorization: Bearer $(cat <path>)" http://<worker>:8080/api/workflows

## Observability / OpenTelemetry

### --otel-endpoint

| Type | Default | Description |
|------|---------|-------------|
| string | `""` | OTLP HTTP endpoint for trace export (e.g., `localhost:4318`) |

When set, the worker exports OpenTelemetry traces to the specified OTLP HTTP
endpoint. Leave empty to disable trace export (default).

### --otel-disabled

| Type | Default | Description |
|------|---------|-------------|
| bool | `false` | Disable OpenTelemetry trace export |

Force-disables trace export even when `--otel-endpoint` is set. Useful for
temporarily suppressing trace export without changing the endpoint configuration.

<!-- BEGIN GENERATED FLAG TABLE: scripts/gen-worker-config-table.sh writes this block from flag.VisitAll; do not edit by hand -->
## Every flag (generated)

This table is generated from the flags `cleat-worker` registers. Edit the flag's usage string in
`cmd/cleat-worker/config.go` and run `scripts/gen-worker-config-table.sh`; do not edit the table.
The sections above carry the full description of each flag that has one.

| Flag | Type | Default | Usage |
|------|------|---------|-------|
| `--allow-live-workers` | bool | `false` | --migrate-only only. Migrate a stop-first release without checking for live workers. Never the default: use it once you know every worker is stopped, for instance a crashed worker's row you do not want to wait out. cleat#3760 |
| `--ambiguity-lookup` | string | `""` | Comma-separated service.operation=service.lookup_operation pairs. When a crash leaves a --write-ahead-intent-ops call's outcome unrecorded, the worker asks the named lookup operation on the SAME service, under the same idempotency key, instead of surfacing [AMBIGUOUS] to every replay forever: a 200 settles the step with the lookup's response, a 404 settles it as a retryable failure (the call never arrived), and anything else (including a timeout) falls back to today's [AMBIGUOUS]. The named operation must also be declared in --write-ahead-intent-ops -- a lookup for an operation that never records a pending intent would be a mechanism wired to nothing, and the worker refuses to start rather than ship one. |
| `--api-addr` | string | `""` | HTTP API listen address (e.g., :8080) |
| `--api-key-file` | string | `""` | Path to the tenant API key: read when the file exists, created mode 0600 when it does not, and never printed. A file readable by group or other is refused at startup. Applies to the worker's own (default) tenant and needs --api-addr. |
| `--batch-flush-disabled` | bool | `false` | Disable adaptive batch flushing (always use direct per-step flush). Batch flushing exists on PostgreSQL only; other drivers always flush directly |
| `--batch-flush-enter-rate` | int | `500` | Steps/sec threshold to enter adaptive batch mode |
| `--batch-flush-exit-rate` | int | `250` | Steps/sec threshold to exit batch mode (hysteresis, must be &lt; enter-rate) |
| `--batch-flush-max-connections` | int | `50` | Max DB connections for adaptive flusher's dedicated pool |
| `--batch-flush-max-size` | int | `200` | Max events per batch flush transaction |
| `--batch-flush-max-wait-ms` | int | `8` | Max milliseconds to wait accumulating events in batch mode |
| `--bench-svc-url` | string | `""` | Base URL for bench-svc HTTP service (e.g., http://localhost:8080). When set, unknown service calls are forwarded to this endpoint. |
| `--child-binding-override` | string | `""` | Override child binding policy: 'latest' to always use latest child versions (for debugging). Also read from CLEAT_CHILD_BINDING_OVERRIDE env var. |
| `--claim-across-tenants` | bool | `true` | Execute work for every tenant, not only this worker's own. DEFAULTS ON: the dispatch loop rotates through admin.tenants -- which carries no row-level security -- and then claims and reads due schedules under each tenant's OWN RLS context. Nothing is exempt from a policy and nothing has to be granted, on PostgreSQL or SQL Server. MySQL and sharded (--shards-file) workers cannot enumerate tenants: they warn once at startup and claim their own tenant only. It was off by default because the only mechanism used to be a widened admin.claim_workflows query, whose owner needed BYPASSRLS: a privilege only a superuser can grant, and one managed PostgreSQL cannot grant at all. Turning that on had to be a deliberate act. That mechanism, and the --claim-strategy flag that selected it, were retired in #1926 once the per-tenant rotation proved itself: rotation asks nothing of the deployment, so leaving a non-default tenant's work unexecuted by default stopped being caution and became a surprise. WITH ONE TENANT THIS COSTS ONE QUERY PER TICK -- the tenant list. It also makes the idle backoff count passes over the list (see --idle-pass-period). Set false to run this worker against its own tenant only. A worker reports on both loops at startup whether it can rotate, so a worker that cannot says so rather than running silently single-tenant. |
| `--claim-tenants-per-tick` | int | `16` | The most tenants one dispatch tick will poll when claiming across tenants. Unserved tenants are not skipped -- the rotation cursor resumes past them on the next tick -- so this bounds queries per tick rather than which tenants get served. 0 uses the default. |
| `--cluster-connection-budget` | int | `0` | Total database connections ALL workers together may open (0 = unset, no sharing). Separate from --connection-budget, which bounds one worker: this is the number the cluster divides, and each worker takes an equal share of it -- budget/live-workers, floor 1. Requires the worker registry, so workers must reach the same database. Every worker registers whether or not this is set (the registry also carries the secret keys each can open); only a worker that has a budget counts toward the division. Set both to mean "no worker above X, and no more than Y between them": the effective budget is the smaller. A worker shrinks its share the moment another joins, and waits before growing when one leaves, because a crashed worker's connections outlive its heartbeat. cleat#1487 |
| `--compaction-interval` | duration | `5m0s` | Interval between compaction checks |
| `--compaction-threshold` | int | `100` | Number of events before history compaction triggers |
| `--completed-workflow-retention-days` | int | `0` | Days to retain workflow_instances rows for terminal workflows (done/failed/terminated/cancelled) before permanently deleting them, along with any remaining event_history. 0 (default) disables this -- unlike --retention-days, this deletes the workflow record itself (status, result, error, def_name), not just its step-by-step history, so it is opt-in rather than on by default. dead_lettered workflows are never touched by this flag. |
| `--component-compile-min-headroom-mb` | int | `800` | The most memory, in MB, a container must have left for this worker to compile a Component Model component or a core module IN ITS OWN PROCESS (the need of a Python-sized component; a smaller component, and any core module of ordinary size, needs proportionally less, down to 256 MB): the fallback after a --component-precompile child failed, and every compile when --component-precompile=false. Below it the run is released, not failed (retried after --component-precompile-refusal-window, possibly on another worker), components already compiled keep running, and the worker logs an ERROR and counts cleat_workflow_releases_total{check="component_compile_refused",reason="low_headroom"}. The default, 800, is about 500 MiB of scratch plus about 300 MiB a Python compile keeps (measured 2026-11-23); the memory a compile keeps does not come back without a restart, so a refusal usually lasts until a restart or a larger limit. 0 turns the check off. With no cgroup v2 limit it reads the host's available memory and says so. |
| `--component-precompile` | bool | `true` | ON by default since 0.6.0; --component-precompile=false turns it off. Compile a Component Model component (a Python or C# workflow) OR A CORE MODULE (a Go, Rust, Java or TypeScript workflow) in a short-lived child process of this binary and load the serialized result, instead of compiling in the worker. A core module used to compile in the worker with no time or memory bound; it is now bounded the same way (cleat#5298). Lowers the worker's resident memory after a compile (the compile's ~490 MiB Python scratch goes back to the OS when the child exits, where compiling in the worker keeps for good 198 to 308 MiB for each of the first four further distinct Python components and 44 to 76 for each of the next three (mean 175)); it does NOT lower the compile peak, because the child shares this container's memory limit. A worker compiles ONE component or core module at a time, in the child or in-process. A child killed by the out-of-memory killer is refused, not retried in-process; any other child failure falls back to compiling in-process (counted on cleat_component_precompile_fallbacks_total), and an in-process compile is refused when the container has less than --component-compile-min-headroom-mb left. A child that runs past --component-precompile-timeout is a fallback for a component and a REFUSAL for a core module, because an in-process compile cannot be stopped. A core module the child cannot compile is that module's own compile error, not a fallback. --component-precompile=false: no child for either kind; a core module then compiles in this process with NO time bound, one at a time and behind the headroom check (unless --component-compile-min-headroom-mb is 0, when it compiles with no check and no queue, as before). |
| `--component-precompile-parallel` | string | `"auto"` | wasmtime parallel_compilation in the --component-precompile CHILD (components and core modules): auto, true or false. auto (default) is parallel unless this worker's memory limit is under 1 GiB, where it is off: off roughly halves the child's memory high-water for several times its compile time. It does not change what the worker can load |
| `--component-precompile-refusal-window` | duration | `5m0s` | How long, after a --component-precompile child is OOM-killed compiling a component, this worker refuses to start another child for THAT component or core module (a core module whose child ran past --component-precompile-timeout is refused the same way). A run refused in the window is released for the rest of it and may be served by a worker with more memory; it is not failed, and the worker does not compile the component or module itself, which would need more memory than the child did, or cannot be stopped |
| `--component-precompile-timeout` | duration | `5m0s` | Bound on one --component-precompile child, for a Component Model component or a core module; a child over it is killed. A component is then compiled in-process; a core module is refused for --component-precompile-refusal-window and the run is released, because an in-process compile cannot be stopped |
| `--concurrency` | int | `10` | Max workflow executions running at once. A run held on the worker through a wait (--resident-max-runs) does not count; when its wait ends it waits for a free slot before it runs again (cleat#4684) |
| `--concurrency-key-expiry-window` | duration | `5m0s` | How far ahead cleat_concurrency_keys_expiring_soon looks. A key inside this window is one the sweep owes shortly; a rising count is the leading indicator of a sweep falling behind. |
| `--connection-budget` | int | `0` | Total database connections this worker may open across ALL its pools (0 = unset, no check). The census includes core, plugin, adaptive flusher, shard, migration, heartbeat, tenant role provisioning and per-tenant pools where configured. When set, the worker logs the breakdown at startup and refuses to start if its fixed pools alone exceed it. cleat#1486 |
| `--cors-allowed-origins` | string | `""` | Comma-separated list of exact origins (e.g. https://app.example.com) allowed to make cross-origin requests to this worker's HTTP API. Empty (default) disables CORS entirely -- no preflight handling, no Access-Control-* response headers. Never "*"; origins are matched by exact string equality. See docs/reference/worker-config.md before enabling this on a deployment that is not behind the recommended same-origin proxy (#2344) |
| `--coverage-controller-url` | string | `""` | Registry-aware mode (cleat#5142): the base URL of the schedule coverage admission controller. Empty (the default; env CLEAT_COVERAGE_CONTROLLER_URL when the flag is empty) leaves the worker unchanged. When set, the worker verifies the coverage evidence schema and that no core migration is pending on every shard, then enrolls its resolved shard set (and plugin target) and stays closed until the controller reports every mark committed. Needs CLEAT_COVERAGE_ENROLLMENT_TOKEN (and, for a co-located worker, CLEAT_COVERAGE_ADMISSION_TOKEN with --coverage-engine-alias). Plain http is accepted only to a loopback host. PostgreSQL and SQL Server only. |
| `--coverage-engine-alias` | string | `""` | The controller's alias for this worker's engine database. Required with --plugin-db on an unsharded worker; on an unsharded worker without --plugin-db it is the admission alias and needs CLEAT_COVERAGE_ADMISSION_TOKEN (nothing is enrolled); a sharded worker's aliases are its shards-file names. Requires --coverage-controller-url. |
| `--coverage-enrollment-timeout` | duration | `5m0s` | How long the worker keeps retrying ONE enrollment request before exiting with status 1; a sharded and split boot sends two requests (shards, then plugin), so it can wait up to twice this. Each restart is a new enrollment. Only used with --coverage-controller-url. |
| `--coverage-plugin-alias` | string | `""` | The controller's alias for this worker's plugin target. Required with --plugin-db when --coverage-controller-url is set; refused without --plugin-db. |
| `--create-org` | string | `""` | Create an org with the given name, print its UUID, and exit (PostgreSQL and SQL Server; MySQL is single-tenant) |
| `--create-tenant` | string | `""` | Create a tenant with the given name, print its UUID, and exit (PostgreSQL and SQL Server; MySQL is single-tenant). Requires --org |
| `--db` | string | `""` | Database connection URL (required). For Postgres: postgres://... For MySQL: user:pass@tcp(host:port)/dbname?parseTime=true For MSSQL: sqlserver://user:pass@host:port?database=dbname |
| `--db-credential-path` | string | `""` | Path/name for credential provider (vault path or AWS secret name) |
| `--db-credential-provider` | string | `"env"` | DB credential provider: env, vault, or aws-secrets-manager |
| `--dead-letter-retention-days` | int | `0` | Days to retain dead-lettered workflow_instances rows before permanently deleting them, along with their event_history, signals and promises. 0 (default) disables this. Separate from --completed-workflow-retention-days, which never touches dead-lettered workflows: a dead-lettered run is the one an operator most wants to inspect afterwards, so it has its own lifecycle and its own knob rather than being swept up with completed work. |
| `--disable-checksum-verification` | bool | `false` | Disable event history checksum verification on replay (default: enabled) |
| `--driver` | string | `"postgres"` | Database driver: postgres, mysql, or mssql |
| `--egress-allowlist` | string | `""` | Hosts THIS DEPLOYMENT may reach, comma-separated. Empty (the default) permits every PUBLIC host -- the loopback, link-local and RFC1918 floor still applies, so "all public" really is all public. Egress needs BOTH permissions: a destination is reachable only when the operator permits it and the requesting tenant permits it (cleatctl egress-allow). Either saying no is a refusal, and the refusal names which. A tenant can only ever narrow within this list. It is the ONLY policy for egress that has no tenant at all -- plugin background sweeps, and auth-exempt routes such as the OAuth callback, which says in its own code that the state parameter identifies the tenant so there is none to scope by. Entry forms: an exact host, or a leading dot for any host ending in it, which excludes the apex. cleat#1565 |
| `--enable-admin-api` | bool | `false` | Enable the /api/admin/* routes: drain, retention sweep, force-complete, force-fail, re-replay and step resolve. Off by default, and while off every one answers 404. force-complete, force-fail, re-replay and resolve act on the CALLER's tenant only, or on the tenant named in the /api/admin/tenants/&lt;id&gt;/instances/... form, which requires an operator credential. drain, the retention sweep and the capability advertisement act on the WORKER and require an operator credential: a tenant key is refused with 403, and reads only the five public facts from /api/admin/health (cleat#5297). With --require-auth=false there is no credential to check and they are open. See docs/operations/admin-api.md. |
| `--enable-workflow-fetch` | bool | `false` | Serve cleat_fetch, the guest's direct outbound HTTP call. Off by default, and while off every cleat_fetch fails with an error that names this flag. Turning it on grants workflows the ability to ATTEMPT an outbound request from this worker; it grants no destination. The request goes through the same egress guard as DurableCall("http", "fetch"): the floor (loopback, link-local, RFC1918) is always refused, --egress-allowlist narrows what this deployment may reach, and the requesting tenant's own list (cleatctl egress-allow) must permit the host -- an empty tenant list permits nothing. See docs/operations/egress-policy.md. cleat#3377 |
| `--encrypt-sensitive-payloads` | bool | `false` | Enable encryption of sensitive event payload fields |
| `--encryption-key-file` | string | `""` | Path to file containing base64-encoded AES-256-GCM encryption key (32 bytes after decode). Every new payload seal uses this key. |
| `--encryption-key-file-previous` | string | `""` | Path to a PREVIOUS base64-encoded AES-256-GCM encryption key file, for a rolling key rotation (cleat#1992). Read-only: a payload sealed under this key still opens, but nothing new is ever sealed with it. Requires --encryption-key-file. There is no admin.workers-style gate for this the way tenant-secret rotation has -- a worker still on the old key alone cannot read a row a worker already on the new key wrote, until it restarts with this flag. See docs/how-to/rotate-payload-encryption-key.md. |
| `--encryption-key-file-previous-version` | string | `""` | Version number for the key in --encryption-key-file-previous (default 1, matching this flag's long-standing hardcoded value). Set directly or via --encryption-key-file-previous-version-file; not both. |
| `--encryption-key-file-previous-version-file` | string | `""` | Path to a file containing --encryption-key-file-previous-version's value, re-read on every SIGHUP-triggered reload (cleat#3203). Mutually exclusive with --encryption-key-file-previous-version. |
| `--encryption-key-file-retired` | string | `""` | Path to a manifest of RETIRED payload keys, one '&lt;version&gt; &lt;key-file&gt;' per line (relative key paths resolve against the manifest's directory; '#' comments allowed; must list at least one key). Open-only: each still opens what it sealed and nothing is ever sealed with it. Keep every key that sealed rows still inside domain_retention_days, and every key under which audit-log rows must stay readable (they are never re-sealed): a missing retired key is a read failure, not a rotation. Requires --encryption-key-file. The manifest is re-read on SIGHUP, but the flag itself is fixed at start. See docs/how-to/rotate-payload-encryption-key.md. |
| `--encryption-key-file-version` | string | `""` | Version number for the key in --encryption-key-file (default 2, matching this flag's long-standing hardcoded value). Set directly or via --encryption-key-file-version-file; not both. |
| `--encryption-key-file-version-file` | string | `""` | Path to a file containing --encryption-key-file-version's value, re-read on every SIGHUP-triggered reload (cleat#3203). Mutually exclusive with --encryption-key-file-version. |
| `--flush-retry-window` | duration | `0s` | How long a failed event flush keeps retrying before the step is reported as unpersisted. 0 (the default) uses the historical 750ms, which is the sleep budget the batch path already had -- so the default changes the batch path not at all and gives the DIRECT path, which made one attempt and no retry, the same budget. Raise it to ride out a database failover: set it to your failover budget (tens of seconds for streaming replication, minutes for managed Multi-AZ). RAISING IT ABOVE --reclaim-timeout BUYS NOTHING BY ITSELF, because an outage that long also stops this worker's heartbeat, so its runs are reclaimable the moment the database returns and the retry that finally succeeds loses its fence -- raise both together. It also bounds how long one unpersisted step can stall a workflow, including during shutdown, and errors the engine does not recognise are retried, so a permanent one costs the whole window. |
| `--generate-api-key` | string | `""` | Generate a new API key for the given tenant UUID and exit |
| `--health-check-interval` | duration | `30s` | Interval for background loop health checks (0 disables watchdog) |
| `--heartbeat` | duration | `5s` | How often a worker proves it is alive. This ALSO sets two expiry windows unless --reclaim-timeout overrides the first: a run is reclaimable after heartbeat + a 30s tolerated-stall margin + 2x the database-call deadline + a fixed SQL Server reconnect allowance + the retry interval + 1s of slack (about 47s at the default -- raised from ~14.5s, cleat#3258, to actually cover a real multi-second database-network stall rather than only one up to one heartbeat interval long), and a worker's membership lease expires on a related shape. Raising --heartbeat to survive a longer database outage therefore also delays how quickly a genuinely dead worker's runs are picked up -- use --reclaim-timeout to separate those. It must stay below 150s: past that a stalled worker can be invisible to a secret writer and not know it (cleat#2167), so the worker refuses to start. |
| `--heartbeat-max-connections` | int | `3` | Maximum database connections reserved for heartbeat writes, isolated from the execution pool so a burst of long-held connections cannot queue a heartbeat behind them (0 = no separate pool, share the execution pool as before). cleat#2009 investigation. On a sharded deployment (--shards-file), this is a PER-SHARD ceiling: each shard gets its own reserved heartbeat pool of this size (cleat#2195). |
| `--held-reclaim-after` | duration | `0s` | How long a HELD run (cleat#4162, --resident-max-runs) may go without a heartbeat before another worker may claim it, which is shorter than --reclaim-timeout because a held run is not executing: its wake is guarded by a fenced claim check, so a falsely reclaimed one costs a replay and not a repeated effect (cleat#4275). 0 (the default) derives it as the reclaim window without its database-stall allowance, about 17s at the default heartbeat; a negative value turns the fast path off, so a held run is reclaimed at --reclaim-timeout like any other. Refused below that derived floor, and ignored (no fast path) when it is not shorter than the reclaim window. The reaper still waits out the full reclaim window after any database trouble of its own, so a database stall does not reclaim every held run at once. |
| `--host-retry-budget` | duration | `1m0s` | CEILING on how much worst-case backoff a retry policy may carry and still be run on the host, inside one segment, holding the worker slot. A policy above this is refused (callErrorCode 6, RetryPolicyTooLong); the guest then runs it itself, suspending between attempts, which releases the slot. A tenant may set a LOWER value in tenant_settings and it is clamped to this; it can never raise it. This is ALSO the boundary at which a backoff survives a worker loss: on the host path the wait is worker-local and a crash discards its remainder (decided, cleat#1111), while the guest's own loop backs off with a durable sleep and resumes. Moving this flag moves policies between those two behaviours as well as between holding a slot and suspending. Keep it well below --wasm-wall-clock-ceiling: that ceiling covers the whole invocation, so a budget near it lets one retry policy consume everything the workflow had. 0 uses the built-in default. |
| `--http-idle-timeout` | duration | `2m0s` | HTTP idle timeout |
| `--http-read-timeout` | duration | `30s` | HTTP read timeout |
| `--http-write-timeout` | duration | `1m0s` | HTTP write timeout |
| `--idempotency-key-ops` | string | `""` | Comma-separated service.operation pairs whose service accepts an idempotency key and guarantees a repeated key returns the original outcome (cleat#2897, decision (c) on cleat#1984). This is the DEFAULT path for such a service: when a crash leaves a --write-ahead-intent-ops call's outcome unrecorded, the worker re-dispatches the SAME call under its ORIGINAL idempotency key instead of surfacing [AMBIGUOUS] -- the service's own key table resolves it. A 409 is read as "a request under this key is still being processed" and retried a few times before falling back to [AMBIGUOUS]; see --ambiguity-lookup for the alternative for a service that can answer "what happened to this key" but does not itself deduplicate a repeated one. An operation here must also be declared in --write-ahead-intent-ops, and must NOT also appear in --ambiguity-lookup -- the two are different capabilities a service either has or does not, and the worker refuses to start on either violation rather than leave the precedence between them unstated. |
| `--idempotency-key-retention` | duration | `24h0m0s` | How long after a call's original dispatch --idempotency-key-ops will still re-send it under the original key. Beyond the service's own key-retention window a resend is a NEW call, not a dedupe candidate -- set this to (or below) whatever window the services named in --idempotency-key-ops actually guarantee (Stripe: 24h; Adyen: &gt;=7 days; check your provider). Default matches Stripe's, the shorter of the two this flag's design issue surveyed, because a bound that is too long is unsafe and one that is too short only costs an occasional avoidable [AMBIGUOUS]. |
| `--idle-pass-chunk-gap` | duration | `0s` | The least time an idle worker waits between two chunks of one pass over the tenants it claims for, when the pass is not finished (--claim-tenants-per-tick tenants a chunk). 0 (the default) goes straight on, so a pass over N tenants is about N/--claim-tenants-per-tick back-to-back chunks (63 at N=1,000 and 626 at N=10,000 with the default 16), which measured 1.3-1.9 s and 19-53 s of continuous queries on an idle database. A positive value spaces them out. The cost is the pass length: a pass takes (chunks-1) x this longer, which is how late a run in a tenant late in the rotation is first reached (625 x 20ms = 12.5 s at N=10,000), on every dialect, a wake or none. A NOTIFY, timer, signal or reclaim wake ends only the gap it lands in: it names no tenant, so the pass carries on from where it was and takes its remaining gaps. A pass of one chunk never waits. Must be below --idle-pass-period, which must be positive; a negative value stops the worker at startup. It applies to PostgreSQL and SQL Server and has no effect on MySQL, which is single-tenant and claims only its own tenant (cleat#4712) |
| `--idle-pass-period` | duration | `30s` | How long an idle worker that claims across tenants sleeps after a completed empty pass over every tenant it claims for (its own tenant included, and a deployment with one tenant too). A pass that is not finished goes straight on to the next --claim-tenants-per-tick tenants with no sleep unless --idle-pass-chunk-gap is set. The first five completed empty passes sleep 1x..5x --poll; from the sixth on the sleep is this period. 0 restores the per-tick backoff (up to 6x --poll). A negative value stops the worker at startup. A period at or below --poll makes an idle worker sweep every tenant almost continuously. --idle-pass-period applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant. The cost: on SQL Server, and on PostgreSQL when its NOTIFY listener is down or disabled, a new run in an idle tenant waits up to one period (cleat#3552) |
| `--idle-pass-period-per-tenant` | duration | `0s` | Makes the sleep after a completed empty pass grow with the tenant count: from the sixth such pass the worker sleeps the longer of --idle-pass-period and this duration x the number of tenants it saw in its last pass. 0 (the default) is the flat --idle-pass-period. 189ms is the shape 1s/5.3 per tenant: 189 s at N=1,000 and 1,890 s at N=10,000. It holds the per-tenant claims an idle worker issues each second flat as tenants are added (per-tick calls to list the tenants and claim sticky runs are not scaled, so total statements fall more slowly). The cost is the same number as the revisit interval: on a dialect with no wake a new run in an idle tenant can wait up to the whole sleep (up to this duration x N), and a suspended timer due more than 15 minutes out is claimed up to that late. Needs a positive --idle-pass-period; a negative value stops the worker at startup. It applies to PostgreSQL and SQL Server and has no effect on MySQL, which is single-tenant and claims only its own tenant (cleat#4712) |
| `--internal-addr` | string | `""` | Worker-to-worker internal HTTP listen address (e.g., :7070). Serves /internal/holds for cleat#2196's reaper veto channel. Empty disables it (default). Requires CLEAT_INTERNAL_AUTH_KEY to be set, and is refused otherwise. |
| `--list-plugins` | bool | `false` | Print the plugins linked into this binary and exit. A plugin registers via init(), so this reports the import block in main.go -- see IMPROVEMENT-PLAN.md 3.315. |
| `--live-worker-window` | duration | `5m0s` | --migrate-only only. How recently a worker must have heartbeated to count as live when a pending migration is marked stop-first. A crashed worker's row stops blocking the migration this long after its last heartbeat. Keep it at least twice the fleet's --heartbeat (a shorter window can miss a live worker); above 0 and at most 24h. The default is the window the secret-key gate already uses for "could this worker still be serving". cleat#3760 |
| `--log-level` | string | `"info"` | Log level: debug, info, warn, error |
| `--max-body-size` | int64 | `1048576` | Maximum request body size in bytes (default 1 MiB) |
| `--max-definition-body-size` | int64 | `67108864` | Maximum request body size in bytes for POST /api/definitions, which carries a whole workflow component as base64 inside JSON (about a third larger than the component). Separate from --max-body-size. A Python component is about 19.5 MB, so it is about 26 MB on the wire (default 64 MiB) |
| `--max-plugin-connections` | int | `10` | Maximum database connections across all plugins (0 = no separate pool) |
| `--max-priority-magnitude` | int | `1000` | Bound on a caller-supplied workflow `priority`, in either direction: a start request outside -N..N is refused with 400. SYMMETRIC because a negative priority is a supported way to put work ahead of the default 0 without renumbering (cleat#1051), so a floor of zero would remove a feature rather than close a hole. The hole is that the column is a bare INTEGER ordered `priority ASC`, so under --claim-across-tenants an unbounded value takes the front of EVERY tenant's queue. 0 disables the bound and restores the full int32 range. |
| `--max-queued` | int | `0` | Max queued (ready and due to be claimed) workflows before rejecting new starts (0 = unlimited) |
| `--max-quota-children` | int | `0` | Max child workflows per workflow (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829. |
| `--max-quota-concurrency-keys` | int | `0` | Max concurrency keys per workflow (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829. |
| `--max-quota-events` | int | `50000` | Max events one workflow run may write before the engine continues it as new. This is a ROLLOVER, not a failure: the call is refused before dispatch, so no side effect happens, defers drain, and the run continues as a fresh one. 0 disables the bound, which leaves a looping workflow free to fill event_history -- --retention-days only sweeps TERMINAL runs, and a runaway is not terminal. The default is a starting point rather than a measurement; see cleat#1829. |
| `--max-quota-schedules` | int | `0` | Max cron schedules per tenant (0 = unlimited). Deliberately unbounded: unlike --max-quota-events, exceeding this FAILS the workflow rather than rolling it over, so a default would break working deployments at whatever number was chosen, and nobody has usage data to choose from. cleat#1829. |
| `--max-reclaim-per-tick` | int | `200` | Max stale instances the reaper reclaims per tick, PER TENANT STORE: the worker's own tenant and each other tenant are counted separately, so the worst case is (1 + other tenants) x this per tick (0 = unbounded; see --help for why bounding matters) |
| `--max-retries` | int | `100` | Maximum retry attempts for DurableCallWithRetry |
| `--max-stream-poll-readers` | int | `1024` | How many readers of GET /api/workflows/{id}/stream this worker may hold at once that are following a run from event_history rather than from the in-memory tail (0 = unlimited). That is every reader of a run this worker is NOT executing, which behind a load balancer with N workers is roughly (N-1)/N of them. A SEPARATE number from --max-stream-readers because the resource is different: these readers hold no chunk buffer and instead issue a steady query rate -- four round trips per interval on PostgreSQL, of which one carries data. Over the ceiling the route answers 503 with Retry-After. cleat#1639 |
| `--max-stream-readers` | int | `1024` | How many live SSE readers of GET /api/workflows/{id}/stream this worker may hold at once (0 = unlimited). A reader costs a goroutine, a held HTTP connection and a bounded chunk buffer. It HOLDS no database connection, so this is separate from --connection-budget, which bounds database pools -- but each reader does poll the run's status once per 15s heartbeat. Over the ceiling the route answers 503 with Retry-After. cleat#1572 |
| `--max-workflow-duration` | duration | `0s` | CEILING on wall-clock duration for ONE workflow execution segment (0 = no limit); a workflow that suspends and resumes gets a fresh deadline each time. Workflows exceeding it are cancelled and fail with a timeout error. A tenant may set a LOWER value in tenant_settings, and a single run a lower one still at start; neither can raise it. With 0 here the operator sets no bound, so a tenant's value stands alone -- which is how a deployment that never set this flag can still give one tenant a deadline. cleat#1117. |
| `--memory-check-interval` | duration | `2s` | Interval between memory readings |
| `--memory-hard-limit` | float | `0.95` | Memory hard limit fraction 0.0-1.0 (reject API workflows and claim nothing) |
| `--memory-sample-retention` | int | `1000` | Max samples per workflow definition |
| `--memory-soft-limit` | float | `0.8` | Memory soft limit fraction 0.0-1.0 (scale concurrency down toward 1; it claims nothing only at --memory-hard-limit) |
| `--metrics-sweep-interval` | duration | `1m0s` | Interval between database sweeps that publish the gauges nothing else feeds: stuck workflows, event-history size and row count, and active concurrency keys. 0 disables the sweep. |
| `--migrate-db` | string | `""` | Database URL used only for schema migrations, which need DDL rights (default: --db). Set this when --db is an unprivileged role such as cleat_app. |
| `--migrate-on-start` | bool | `false` | Let this worker apply pending migrations at startup, as every worker did before cleat#2117. Off by default: a normal start VERIFIES the schema and refuses to start, with the remediation in the message, if a migration this binary ships is not applied (a schema AHEAD of the binary starts, with a warning: a rolling upgrade migrates to N+1 while N workers are still running). For a single-node install or development, where there is no deploy step; a fleet should use --migrate-only instead. cleat#2117 |
| `--migrate-only` | bool | `false` | Apply the core and plugin schema migrations and EXIT: 0 on success, non-zero on any failure, nothing else started. This is the deploy step -- a Kubernetes Job or Helm hook, a systemd ExecStartPre or one-shot unit, a compose service the workers depend on. Use --migrate-db for a DSN with DDL rights (default: --db). Idempotent: a second run on a migrated database changes nothing. Safe to run while another --migrate-only or a --migrate-on-start worker migrates the same database: they queue on a named lock on every dialect. Exits BEFORE the worker registers or reads the secrets, so it needs no master key. Plugin migrations follow the same rule, and a plugin migration that fails fails the run. With --shards-file the core migrations run on EVERY shard, plugin migrations on the first (the admin shard), and a shard that cannot be migrated fails the run, naming it. If a pending migration is marked stop-first (a "-- cleat-stop-first:" line in its leading comment block), it REFUSES, before changing anything, while any worker has heartbeated within --live-worker-window, naming them; --allow-live-workers overrides. An additive release is never refused. cleat#2117, cleat#3718, cleat#3760 |
| `--migration-lock-timeout` | duration | `30s` | How long a migration statement waits for a lock before failing. A migration needing ACCESS EXCLUSIVE (ALTER TABLE, CREATE INDEX without CONCURRENTLY, DROP) otherwise waits forever behind any conflicting lock -- an idle-in-transaction session is enough -- and queues every later reader behind itself. It is worse than a slow boot: every worker migrates at boot, a worker stuck in migrations is not heartbeating, so its runs go stale and the reaper collects them while the database is mid-DDL. 0 disables the bound and restores the historical behaviour of waiting indefinitely, which is a real choice for a first migration onto a large busy table. PostgreSQL only: the other dialects have no pinned migration session to set it on, and setting it on a pooled handle would leak the bound into application traffic. See cleat#1775. |
| `--migrations-dir` | string | `""` | Directory to read SQL migrations from (a dialect subdirectory -- postgres, mysql or mssql -- must exist inside it), overriding the migrations embedded in this binary. Empty (the default) uses the embedded copy, which is what makes migrating work regardless of the worker's own working directory. Set this only to run migrations newer than the binary, or a locally modified copy. See cleat#1968. |
| `--no-per-step-flush` | bool | `false` | Skip per-step event flush; rely on batch finalization for persistence (higher throughput, weaker crash safety) |
| `--notify-channel` | string | `"cleat_dispatch"` | PostgreSQL NOTIFY channel for dispatch wake-up (empty disables) |
| `--org` | string | `""` | Org UUID for --create-tenant (required). Create one first with --create-org |
| `--otel-disabled` | bool | `false` | Disable OpenTelemetry trace export |
| `--otel-endpoint` | string | `""` | OTLP HTTP endpoint for trace export (e.g., localhost:4318) |
| `--plugin-config` | string | `""` | path to plugin config JSON file |
| `--plugin-db` | string | `""` | Plugin runtime database as a postgres:// or postgresql:// URL with a database name. Must be distinct on the same cluster as --db or the admin shard, and requires --max-plugin-connections &gt; 0. Empty uses the engine/admin database. Startup checks require EXECUTE on pg_catalog.pg_control_system() in each target database. Credentials can appear in process listings. No environment fallback. Not releasable yet (cleat#4879). --migrate-only initialises it. The login must be cleat_app itself; --schema must be a lowercase name. |
| `--plugin-egress-allow-private` | string | `""` | Hosts a PLUGIN may reach even though they resolve into private address space, comma-separated. Empty (the default) means none, and the floor refuses every private address as before. This exists for a plugin endpoint the operator runs on purpose -- a self-hosted model server is the motivating case, since plugins/llm's ollama provider defaults to http://localhost:11434 and was otherwise unreachable with no way to permit it. It applies to PLUGIN egress only. A workflow's own fetches and the embedded runner are unaffected: a guest is code cleat did not write, and nothing it supplies should reach a private address whatever is configured here. It CANNOT reach link-local (169.254.0.0/16, fe80::/10), the unspecified, multicast or reserved ranges. Naming a host in one of those is accepted at startup and still refused at call time, saying which range and why -- the cloud metadata endpoint is what this whole policy exists to refuse. Entry forms: an exact host as it appears in the endpoint URL. Matching is on the HOST, so "localhost" and "127.0.0.1" are different entries. cleat#1627 |
| `--plugin-max-body-size` | int64 | `1048576` | Maximum request body size in bytes for plugin HTTP routes, unless a route declares a larger ceiling of its own (e.g. blobstore's PUT, sized by max_blob_size). Separate from --max-body-size, which bounds only the core API. cleat#2232 (default 1 MiB) |
| `--plugin-migrate-db` | string | `""` | Migration owner's postgres:// or postgresql:// URL with the same database name as --plugin-db. Use an owner distinct from the runtime role, which lacks DDL rights. Empty defaults to the runtime connection; requires --plugin-db when set. Startup probes the override using its own credentials. Initialisation and every later plugin migration, including each --migrate-on-start boot, need an owner distinct from cleat_app that can SET ROLE cleat_sweep; without this flag such a boot refuses. Credentials can appear in process listings. No environment fallback. |
| `--poll` | duration | `500ms` | Poll interval when no work. Also how often a run held through a store-driven wait (a signal or a promise; --resident-max-runs) checks the store, which is what bounds how long a signal, or a promise settlement, can wait on a held run |
| `--pprof-addr` | string | `""` | Go pprof HTTP listen address (e.g., :6060) |
| `--query-state-search-window` | int | `5000` | With --encrypt-sensitive-payloads on a single PostgreSQL store, state filters and order_by=state.&lt;key&gt; examine the tenant's most recent N runs under the other filters. State ordering uses that same window in either direction and pages by offset. The response reports how many runs it examined and whether older runs remain. 0 turns it off and the request is refused. Ignored without local sealing. |
| `--rate-limit` | float | `100` | Requests/second/IP rate limit (only when --api-addr is set) |
| `--rate-limit-burst` | int | `200` | Rate limit burst size |
| `--rate-limit-per-tenant` | float | `0` | Requests/second per tenant (0 = disabled; requires --require-auth) |
| `--rate-limit-per-tenant-burst` | int | `0` | Burst size for per-tenant rate limit |
| `--reclaim-timeout` | duration | `0s` | How long a run may go without a heartbeat before another worker may claim it. 0 (the default) derives it from --heartbeat (about 47s at the 5s default; see --heartbeat's own help for the formula), which is the historical behaviour and changes nothing. Set it to decouple the two: the heartbeat is how often a live worker checks in, this is how long a DEAD one's work stays stranded, and a database outage stops the heartbeat without the worker being dead. Sizing it to a failover window (tens of seconds for streaming replication, longer for managed Multi-AZ) buys outage tolerance at the cost of that much extra delay before a crashed worker's runs are recovered. Refused if below the derived default for the current --heartbeat, which would reap runs whose workers are heartbeating normally. Does NOT move the worker-membership lease, which is a different question -- which workers exist, for shard distribution -- and still follows --heartbeat. |
| `--redact-patterns-file` | string | `""` | Path to file with custom redaction patterns (one per line) |
| `--require-auth` | bool | `true` | Require API key authentication on --api-addr. Also selects the refusing arm of -rls-check=auto, whether or not --api-addr is set |
| `--require-host-match` | bool | `false` | Refuse a request whose Host header does not belong to the authenticated tenant, per the tenant_domains table (cleat#1568). Per-tenant URLs are not safe without it: otherwise one tenant's API key works against another tenant's hostname. The worker REFUSES TO START with this set and no domains configured, because that configuration refuses every authenticated request. |
| `--require-signal-auth` | bool | `false` | Require signal authorization: checks caller identity against target's allowed_signals (set it with PUT /api/workflows/{id}/allowed-signals). Off by default: workflows start with an empty list, so enabling this denies every signal until callers are granted |
| `--resident-max-runs` | int | `1024` | ON by default since 0.6.0 (cleat#4162); 0 turns it off. The most runs held at once, a CEILING on the count: the memory budget (--resident-memory-percent) is what normally limits it, and 1024 is the largest count the scheduler was measured at (1053 threads for 1024 parked Go instances), which a share of a large worker is otherwise unbounded above (cleat#4377). It was 8, a conservative guess, until then. Tuning it on real workflows is cleat#4187. IF A WORKER DIES WHILE IT HOLDS RUNS, THEIR WAKES ARE DELAYED until the runs are reclaimed: measured with a real kill at the defaults and no shortened lease (PostgreSQL, three runs, an 8 s sleep between two effects) the second effect came 49 to 50 s after the first without the held-run fast path (as in 0.6.0), against 9.2 to 9.5 s with residency off (cleat-review3, in the test harness, on one loaded machine), and about 19 to 20 s with the fast path, --held-reclaim-after (cleat#4275); a held run is still assigned to the dead worker until the reaper takes it, which the fast path does at that shorter window. Every effect still happens exactly once. Most runs this worker holds in memory through a wait that is due soon, instead of suspending them. 0 turns residency off. A held run keeps its instance and one OS thread, so keep this small. Only Go, Python and C# guests are held (not Java, Rust or JavaScript), and only durable sleeps, signal waits (await_signals) and promise waits (await_promise) so far. A store-driven wait is held only if its own timeout is within the window, so at the defaults only short request/reply waits (timeouts up to about 10s) are held and long approval waits are NOT, by design: polling those to save one replay would cost more than it saves. A held store-driven wait checks the store every --poll, and on PostgreSQL the worker's --notify-channel listener also makes every held wait recheck at once on each NOTIFY (a delivery or a promise RESOLUTION sends one; a rejection does not, because RejectPromise sends no NOTIFY, so it reaches a held run at its next --poll like every settlement on MySQL and SQL Server; that channel carries every dispatch wake-up, so each hold is limited to one such recheck per 50ms), so a signal, or a resolved promise, reaches a held run in milliseconds there and within one --poll on MySQL and SQL Server, which have no NOTIFY. A held run's wall-clock limits (--wasm-wall-clock-ceiling, --max-workflow-duration) and its execution fence (--wasm-instance-timeout) are PAUSED for the hold and START AGAIN when it ends, exactly as a suspended run's next segment gets fresh ones: the work after the wake has a full segment, and the held time is charged to none of them. A held run is sent back, and not resumed, when its wait ends and the store no longer has it assigned to this worker (terminated, cancelled or reclaimed while it was held), or when that cannot be established: it checks before it goes back to the guest, because the heartbeat that would otherwise tell it can be up to --heartbeat late, and a run that wakes first could act after it was terminated. Not held: a wait whose limit has already ended, or one due within 100 ms of a deadline that cannot be paused (a caller's own context), which suspends as it always did. Every --resident-* flag is validated at boot even when this is 0: a value that cannot work stops the worker. |
| `--resident-memory-budget-mb` | int | `0` | Memory in MB the held runs may add up to, charged per held run: a Go core module is charged the linear memory it measured at its wait plus 1 MiB (cleat#4426; about 4.75 MiB for an idle guest), and a component, or a wait that carries no size, a per-language table figure (Python 11 MiB, C# 34 MiB, Go 24 MiB: each the figure measured after a guest had allocated and dropped 256 MiB in 4 MiB chunks, plus 1 MiB for Python and C#, rounded up, based on Python builds with dense data segments (cleat#4387) and C# builds with 8 MiB GC segments and GCConserveMemory=9 (cleat#4440)). Older or opted-out components can cost more at the same charge. The table figures are the cost of the runtime and NOT of what a guest allocates before it blocks, which adds roughly one for one; a Go core module's measured charge is different, because the linear memory it grew before the wait is in the size that is read. Neither includes the compiled component, which the worker's code cache holds whether or not anything is held (--memory-soft-limit guards that). A held run never outlives its code's cache entry: when the cache evicts a module or component, every held run of it is sent back. Java, Rust and JavaScript are not held. 0 (the default) = derive it: --resident-memory-percent of the worker's memory (see that flag); a value above 0 here overrides the percentage. It is a derived bound, NOT unlimited, and not a cap on what real guests allocate. --memory-soft-limit is a second guard: nothing is held while the worker is over it. |
| `--resident-memory-percent` | float | `20` | The share, in percent, of this worker's memory that held runs may be charged, computed ONCE at start-up and logged with where the memory figure came from (cleat#4377). The memory is the cgroup limit when there is one (cgroup v2 memory.max, or cgroup v1 memory.limit_in_bytes when that is a real limit), else the host's PHYSICAL memory with a warning (/proc/meminfo, or hw.memsize on macOS): on a host shared with other workloads that can be most of what they need, so set a container limit or lower this. It is the LIMIT and not what is free now, so the budget does not shrink as running runs grow; --memory-soft-limit is what reacts to real pressure. If neither can be read the budget falls back to 8 runs of the dearest language and a warning is logged. 20 leaves room under --memory-soft-limit (80%) for the worker's own baseline, which for a component is several hundred MB, and for the runs that are executing, each of which may use up to the per-store limit. 0 turns residency off. Overridden by --resident-memory-budget-mb when that is above 0. A Go core module's charge is READ from its linear memory at the wait (a module with more than one memory keeps the table figure); the 1 MiB for its store and session is an allowance, and a component's charge is an ESTIMATE by language, so a component that allocates more than its charge is caught by --memory-soft-limit and not by this. |
| `--resident-replay-fixed` | duration | `500ms` | The fixed part of the estimated cost of replaying a run (measured 0.44 to 0.67 s per claim for a minimal guest). |
| `--resident-replay-multiplier` | float | `10` | A wait is held if it is due within this many times the estimated cost of replaying the run, clamped to the floor and cap. UNMEASURED: a starting point; with the default per-event cost of 0 the window is the floor for every run. |
| `--resident-replay-per-event` | duration | `0s` | The per-recorded-event part of the estimated cost of replaying a run. UNMEASURED, so 0: until it is measured the window does not grow with a run's history. |
| `--resident-window-cap` | duration | `5m0s` | The longest a run may be held for: a wait due later than this is never held. Also bounded by --wasm-wall-clock-ceiling. UNMEASURED: a starting point. |
| `--resident-window-floor` | duration | `10s` | The shortest a run may be held for: a wait due within this is always eligible. UNMEASURED: a starting point. |
| `--retention-days` | int | `30` | Days after which the compaction state of completed/failed workflows is cleared, and a failed workflow's event history is deleted (0 disables). A done workflow's event history is already gone by the time this runs, at finalize -- this arm only does first-hand work for 'failed'. Events of 'terminated' and 'dead_lettered' runs are bounded only by --completed-workflow-retention-days and --dead-letter-retention-days, both off by default. See cleat#1016, cleat#2038. |
| `--retention-interval` | duration | `24h0m0s` | Interval between retention sweeps |
| `--rls-check` | string | `"auto"` | Row-level security enforcement check on startup. "auto" (the default) REFUSES to start on a connection that bypasses RLS, because --require-auth defaults true; it only warns if --require-auth=false. "require" always refuses, "off" skips the warning. Whatever it says, a connection that bypasses RLS and would serve more than one tenant (more than one row in admin.tenants, suspended ones counted) refuses to start, and POST /api/admin/tenants will not create a second tenant on one (cleat#3772). PostgreSQL only. |
| `--schema` | string | `"public"` | PostgreSQL schema for cleat tables (default "public"). Sets search_path on connections; CREATE SCHEMA IF NOT EXISTS on startup. |
| `--schema-check-interval` | duration | `5m0s` | Interval between runtime schema-version checks feeding /readyz's schema_behind reason (cleat#2264) |
| `--service-endpoints` | string | `""` | Comma-separated name=url pairs mapping a service to the base URL that serves it, e.g. "billing=https://billing.internal,crm=https://crm.internal". A workflow's h.DurableCall("billing", "charge", ...) is POSTed to {url}/call/billing/charge with the caller's traceparent and a replay-stable Idempotency-Key. Registering a service here needs no plugin and no worker rebuild. Keyed by SERVICE, not service.operation: the operation is a route on the service. Every outbound call goes through the egress guard, so the host must also satisfy --egress-allowlist and the non-overridable floor. A malformed entry stops the worker at boot. |
| `--services-file` | string | `""` | Path to a JSON file declaring services: {"services":{"&lt;name&gt;":{"url":"https://...","grants":"required","path_template":"/v1/{operation}","operations":["GetCoverage"]}}}. Merged with --service-endpoints; a name in both is refused. url and grants are required (grants: "open" or "required"; "required" is default-deny and needs `cleatctl service-grant add`); path_template needs operations; an operation outside operations is refused before any request is sent. An unknown field is a boot error. An entry reaches loopback or private (RFC1918-and-like) space only when it sets "loopback":true or "private":true; both default false, so a file entry is narrower than the class-blind exemption of a --service-endpoints entry. It may also set ca_file, timeout and max_response_bytes. Every error stops the worker at boot. |
| `--shards-file` | string | `""` | Path to shards JSON config for multi-shard operation |
| `--shutdown-grace` | duration | `20s` | How long SIGTERM/SIGINT waits for in-flight runs to finish before the worker cancels them. During the wait the worker stops claiming, keeps heartbeating, and reports /readyz 503 (draining); a run that ends in time is finalized normally, and any run cut off at the end is RELEASED for another worker to replay (at-least-once), never recorded as failed (cleat#2285). Keep it below the orchestrator's kill deadline (the chart sets terminationGracePeriodSeconds above it); a second signal cancels immediately. |
| `--stall-threshold` | duration | `5m0s` | How long a running workflow may go without progress before it counts toward cleat_workflows_stuck. Independent of the reaper's reclaim timeout, which is --reclaim-timeout or, unset, a multiple of --heartbeat: this one is an alerting threshold, not a recovery one. |
| `--stream-poll-interval` | duration | `250ms` | Base gap between two reads of a followed run's chunks from event_history. This is latency the reader SEES, so it trades directly against query rate. It is a base, not a period: a read that finds nothing backs off to at most 2s and any chunk resets it, so an idle run costs a fraction of this rate. Only reached for readers on a worker not executing the run. cleat#1639 |
| `--synchronous-commit-off` | bool | `false` | SET LOCAL synchronous_commit = off in finalize transactions (higher throughput, weaker durability) |
| `--task-queue` | string | `"default"` | Comma-separated task queues to poll (e.g. "default,gpu,high-memory") |
| `--tenant-display-name` | string | `""` | Display name for --create-tenant (defaults to the name) |
| `--tenant-isolation` | string | `"rls"` | How tenant isolation is enforced for plugin host functions: 'rls' (default) sets cleat.tenant_id per transaction on the shared owner pool; 'role' opens a connection per tenant authenticating as that tenant's PostgreSQL login role. 'role' requires --tenant-role-secret-file and PostgreSQL. |
| `--tenant-pool-max-conns` | int | `25` | Max open connections per tenant pool. It governs THREE things, and the help text has twice claimed one of them: * PostgreSQL with --tenant-isolation=role: plugin.TenantPools, which authenticates as a PostgreSQL login role (cleat#1307). * SQL Server, always: MSSQLStoreFactory pools per tenant because RLS reads SESSION_CONTEXT, set per CONNECTION, so a shared pool cannot scope a tenant. * MySQL, always: MySQLStoreFactory gives each tenant its own database. An earlier text said MySQL/MSSQL, a later one said `PostgreSQL only` and called the first the opposite of the implementation. Both were half right, which is how the connection census came to report the per-tenant term as zero on the two dialects that always have it. A pool with no traffic drains to nothing: every one is built with a 5-minute ConnMaxLifetime, so this is a ceiling for a tenant EXECUTING work, not a resting cost. |
| `--tenant-resolver` | string | `"single-tenant"` | Tenant resolution mode: 'single-tenant' (default), 'header:&lt;name&gt;' (header-based), 'api-key' (from API key) |
| `--tenant-role-provision-db-file` | string | `""` | Path to a file containing a privileged PostgreSQL URL for role-mode HTTP tenant creation. Requires the admin API and the same database as --db. No fallback. |
| `--tenant-role-secret-file` | string | `""` | Path to a file holding the key that derives tenant role passwords, base64-encoded (at least 32 bytes after decode). Required by --tenant-isolation=role. Each tenant's password is HMAC-SHA256(key, tenant_id), so nothing per-tenant is stored and any worker can open a tenant pool without reading a credential. |
| `--uninstall-dry-run` | bool | `false` | With --uninstall-plugin, report what would be reversed and exit without executing any Down SQL. |
| `--uninstall-plugin` | string | `""` | Reverse a plugin's applied migrations by running its Down SQL, newest first, and exit. Refuses rather than partly reversing if an applied version declares no Down, or if another loaded plugin declares one of the same tables. Pair with --uninstall-dry-run first. |
| `--unservable-release-backoff` | duration | `5s` | How long a run waits before it can be claimed again after a worker released it because that worker could not serve it -- its loaded plugins do not satisfy the workflow's plugin_deps, or its WASM binary disagrees with the def row. Both are WORKER-LOCAL facts, so another worker may serve the run; before cleat#1710 either one destroyed it. ReleaseWorkflow writes next_wake_at on the ROW, so this throttles the whole pool rather than one worker: a run nothing can serve costs one claim-and-release per interval cluster-wide and stays visible as 'ready' rather than failing -- for a bounded number of consecutive plugin_check releases, after which the run fails naming the unmet plugins (cleat#4857), and likewise for a bounded number of consecutive capability_check releases, after which it fails naming the required capabilities no claiming worker served (cleat#4946). Lower it to shorten the window in which a rolling deploy delays a run a sibling could already take. cleat#1710 |
| `--verify-backend` | bool | `false` | Report whether this binary has the wasmtime backend and exit (0 = yes, 1 = no). Intended as a build-time gate: see the Dockerfile. |
| `--version-gc-interval` | duration | `0s` | Interval between automatic workflow-version garbage collection sweeps. 0 (default) disables the sweep entirely -- GC then runs only when invoked through 'cleatctl versions gc' or POST /api/versions/gc. Opt-in because GC deletes workflow definitions permanently, and an in-flight instance whose version has been collected cannot replay. |
| `--version-gc-max-age` | duration | `720h0m0s` | Maximum age of a DEPRECATED version before it becomes eligible for GC. A version that is not deprecated is never collected whatever its age. |
| `--version-gc-min-versions` | int | `3` | Minimum number of recent versions to retain per workflow during GC, regardless of age or activity. Applies to the scheduled sweep; 'cleatctl versions gc' and POST /api/versions/gc take their own overrides. |
| `--wasm-cache-dir` | string | `""` | Directory for disk-backed compiled WASM module cache (empty disables) |
| `--wasm-cache-max-entries` | int | `100` | Max WASM byte cache entries (LRU eviction) |
| `--wasm-cache-max-mb` | int | `500` | Max WASM byte cache total size in MB (LRU eviction) |
| `--wasm-cumulative-allocation-max-mb` | int | `0` | Max cumulative WASM linear memory across all concurrent executions in MB (default 0 = unlimited) |
| `--wasm-defer-budget` | duration | `5s` | Max wall-clock time for the cleanup pass the host runs on a workflow it killed -- the defers of a workflow stopped by --wasm-instance-timeout, --wasm-instruction-limit, or an unrecoverable guest runtime failure. This is EXTRA execution granted to a workflow the fence already stopped, so the worst case a runaway workflow can occupy a worker is --wasm-instance-timeout, plus the 100ms the soft kill gives the guest to unwind (cleat#3922), plus this. 0 uses the built-in default. |
| `--wasm-disk-cache-max-files` | int | `100` | Max files in the disk-backed compiled WASM module cache (LRU eviction) |
| `--wasm-instance-timeout` | duration | `30s` | Max GUEST EXECUTION time for a single WASM invocation (one fresh execution or one replay pass) before it is forcibly interrupted. Enforced via wasmtime epoch interruption, which bounds even a WASM module stuck in a tight loop that never calls back into the host. Time the guest spends blocked in a host call -- a service call, a plugin call, a retry backoff -- is NOT charged against it; use --wasm-wall-clock-ceiling to bound that. 0 (or unset) uses the default; the timeout cannot be turned off, because the engine reads a value of 0 or less as the default (cleat#4172). A value above 0 and under 250ms is REFUSED at startup: below about 200ms the hard trap beats the soft kill to a poll, so the defers of a killed workflow do not reliably run (ABI.md, "There is a cliff below about 200 ms"). |
| `--wasm-instruction-limit` | int | `0` | Max WASM instructions per invocation (0 = no limit). Enforced via wasmtime fuel (SetConsumeFuel/SetFuel). |
| `--wasm-max-response-bytes` | int | `2097152` | Maximum size in bytes of one host call's response for component guests, i.e. Python and C# (default 2 MiB). Over it the call fails with output-truncated. The Go and Rust SDKs size their own buffers and are compiled with the same 2 MiB ceiling. Not --wasm-output-buffer-size, which sizes the entry-point input and result. |
| `--wasm-max-string-len` | int | `2097152` | Maximum WASM string parameter length in bytes, for every guest language (default 2 MiB) |
| `--wasm-memory-max-mb` | int | `256` | Max WASM linear memory per module in MB. A ceiling, not a reservation: a guest may grow up to it and no further, and a small workflow pays nothing for a higher number. The default comes from the engine (256 MB). 0 = the engine's default |
| `--wasm-module-cache-max-entries` | int | `100` | Max COMPILED-MODULE cache entries (LRU eviction). Distinct from --wasm-cache-max-entries, which bounds the WASM BYTE cache: this one bounds compiled native code. It bounds map and list overhead independently of artifact size, which is why it survives alongside --wasm-module-cache-max-mb rather than being replaced by it. Observe with cleat_wasm_compiled_module_cache_entries. |
| `--wasm-module-cache-max-mb` | int | `1024` | Max ESTIMATED size of the compiled-module cache, in MB (LRU eviction). THIS is the bound to size a deployment against: the entry count could not say what a hundred modules cost, and measured on cleat's own artifacts a hundred is 8.6 MB of AssemblyScript or 4.6 GB of Python -- a ~500x spread in what one flag value means. ESTIMATED, not measured: a compiled wasmtime Module exposes no cheap size, so each entry is costed at 4x the wasm it came from -- above the 3.1x maximum measured for a release build, because an estimate that UNDER-counts would let the cache hold more than this bound says. The outliers are tiny AssemblyScript artifacts (high ratio, negligible bytes) and debug builds (low ratio, so the estimate over-counts and the cache merely holds fewer). Over-counting shrinks the cache; it cannot overrun this bound. See engine.CompiledSizeEstimateMultiplier for the measurements. A COMPONENT (Python, C#) is costed differently: at 3.5x its serialized compiled artifact, because most of a component's wasm is a memory snapshot rather than code, so its length does not predict the cost (a Python component counts about 150 MB). See engine.CompiledComponentSizeEstimate. Observe with cleat_wasm_compiled_module_cache_bytes. cleat#1907. |
| `--wasm-output-buffer-size` | int | `1048576` | WASM output buffer size in bytes: the size of the input area and of the output area for a core-module guest's direct export call (default 1 MiB, from the engine). Python and C# components do not use it |
| `--wasm-wall-clock-ceiling` | duration | `5m0s` | Max WALL-CLOCK time for a single WASM invocation, including time spent waiting inside host calls. This is the bound that stops a workflow blocked on an unresponsive service from holding a worker slot indefinitely; --wasm-instance-timeout bounds the guest's own execution and does not cover waiting. Must be &gt;= --wasm-instance-timeout to mean anything. 0 falls back to --wasm-instance-timeout, which is the pre-3.90 behaviour of one value doing both jobs. |
| `--worker-service-name` | string | `""` | Headless Kubernetes Service name selecting this worker's pods, for DNS-based worker-to-worker addressing (empty disables; see cleat#2196) |
| `--workflow-fetch-max-response-bytes` | int64 | `1048576` | Largest response body cleat_fetch will return. A larger response fails the call with an error that names this cap, rather than being cut. Only read when --enable-workflow-fetch is set. cleat#3377 |
| `--write-ahead-intent-ops` | string | `""` | Comma-separated service.operation pairs that must use write-ahead call intent: the engine commits a pending event before dispatching, so a crash mid-call is reported as ambiguous on replay instead of silently repeating the side effect. Costs one extra synchronous round trip per call, so declare only operations that are not safe to repeat (a card charge, not a GET). Independent of --no-per-step-flush, which does not defer these writes. |
<!-- END GENERATED FLAG TABLE -->

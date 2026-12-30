# Tuning cleat-worker

This guide provides specific guidance on tuning critical worker parameters.
For a reference listing of all flags, see `docs/reference/worker-config.md`.

## Concurrency (`--concurrency`)

Controls how many workflow instances a single worker executes simultaneously. A run held through a wait (`--resident-max-runs`) is not executing and does not count; when its wait ends it waits for a free slot.

### Formula

```
concurrency = (target_throughput_rps × avg_workflow_duration_s)
```

### Workload profiles

| Profile | Concurrency | Rationale |
|---------|-------------|-----------|
| IO-bound (external API calls) | 20–50 | Most time spent waiting on external services; high concurrency hides latency |
| CPU-bound (WASM computation) | GOMAXPROCS × 2 | WASM execution is CPU-bound; oversubscribing beyond 2× cores adds scheduling overhead |
| Bursty (batch processing) | 10–20 | Higher values cause thundering-herd on database; moderate concurrency with poll backoff |
| Low-latency (sub-second workflows) | 5–10 | Fast workflows don't need high concurrency; more workers is better than more concurrency per worker |

### Warning signs

- **DB connection pool exhaustion**: if you see `too many clients` errors, reduce `--concurrency` or add PgBouncer. Each concurrent workflow uses one DB connection.
- **High CPU with idle workflows**: CPU is spent on WASM rather than waiting — reduce concurrency.
- **Workflows stuck in `running` state**: workers can't keep up — increase concurrency or add more workers.

### Memory interaction

`--concurrency` interacts with `--memory-soft-limit`. Above the soft limit the worker
scales its concurrency down toward 1 as memory approaches `--memory-hard-limit`, and
it never goes below 1 until the hard limit, where it claims nothing. So a worker run
at `--concurrency 1` or `2` still makes progress under pressure, one workflow at a
time (cleat#4498). When the cap is held at its floor the worker logs a WARN.

## Heartbeat (`--heartbeat`) and reclaim (`--reclaim-timeout`)

`--heartbeat` controls how often a worker proves it is alive by updating its
liveness row. `--reclaim-timeout` controls how long a run may go without one of
those before another worker may claim it.

**They used to be one knob and are now two.** The reclaim window was derived as
`max(2 x --heartbeat, 10s)`, so the only way to a longer window was a sparser
heartbeat. `--reclaim-timeout` defaults to `0`, which keeps exactly that
derivation — setting nothing changes nothing.

### Why you might want them apart

A database failover stops the heartbeat **without the worker being dead**. The
heartbeat is written to the same database the workflow's events are, so an
outage silences every worker at once, and at the default every run in the fleet
is reclaimable ten seconds in. Buying tolerance for that by raising
`--heartbeat` also makes heartbeats sparse, so a genuinely crashed worker's runs
stay stranded just as long — paying for an occasional outage with every crash.

```bash
# a 5-minute reclaim window while still checking in every 5 seconds
cleat-worker --heartbeat 5s --reclaim-timeout 5m
```

A value below `2 x --heartbeat` is **refused**, not clamped: it would reclaim
runs from workers that are alive and checking in normally.

### The derived window, if you leave `--reclaim-timeout` at 0

| `--heartbeat` | Reclaim window | Reaper poll | DB write rate |
|---|---|---|---|
| 2 s | **10 s** | 10 s | High |
| 5 s (default) | 10 s | 10 s | Moderate |
| 15 s | 30 s | 15 s | Low |
| 30 s | 60 s | 30 s | Very low |

**The 10-second floor is why the first two rows are the same.** Every heartbeat
of 5 s or below produces an identical 10 s reclaim window — `max(2 x hb, 10s)`.
Going below 5 s buys no reclaim speed at all; it only adds write load. This
table previously said a 2 s heartbeat gave ~4 s recovery, which the floor makes
impossible.

Re-derive rather than trusting the table:

```
max(2 x --heartbeat, 10s)     # cmd/cleat-worker/setup.go, Worker.reclaimAfter
```

### Recommendations

| Deployment | Heartbeat | Reclaim | Reason |
|---|---|---|---|
| Single worker | 15–30 s | leave at 0 | No other worker can reclaim, so the window is irrelevant |
| Multi-worker (stable) | 5–10 s | leave at 0 | Balanced |
| Kubernetes (preemptible) | 5 s | leave at 0 | Nodes vanish suddenly; **do not go below 5 s** — the floor means it changes nothing |
| Managed DB with failover | 5 s | `2–5 m` | Survive the failover without making crash recovery slower |
| Development | 30 s+ | leave at 0 | Minimizes DB writes while debugging |

## Event flush retry (`--flush-retry-window`)

An event flush that fails does not give up immediately — it retries with
exponential backoff until this window elapses, and only then is the step
reported as unpersisted.

`--flush-retry-window` defaults to `0`, meaning **750 ms**. That is not a new
number: the batch flush path has always retried five times at 50 ms doubling,
which is 50+100+200+400 = 750 ms of sleeping. Setting nothing leaves the batch
path exactly as it was.

### What changed at the default

The **direct** flush path — the one every step of a low-rate workflow takes —
made one attempt and no retry. The same event at a higher step rate went through
the batch path and got five. That asymmetry was not a decision; it was where the
retry happened to be written. Both paths now share the window.

### Sizing it for a failover

```bash
# ride out a managed-database failover, and keep the runs while doing so
cleat-worker --flush-retry-window 5m --reclaim-timeout 5m
```

**Raise `--reclaim-timeout` with it.** An outage long enough to need a long
retry also stops this worker's heartbeat, which is written to the same database
— so the moment the database returns, every run in the fleet is past its stale
window, the reaper takes them, and the retry that finally succeeds loses its
fence. A `--flush-retry-window` above the reclaim window buys nothing on its
own, and the worker says so at startup:

```
WARN --flush-retry-window 5m0s outlasts the reclaim window (10s): ...
```

The exception is a deployment where nothing else reaps — a single worker — in
which case the advice is safe to ignore. It is advice rather than a refusal for
exactly that case.

### What it costs

| | |
|---|---|
| A step whose flush fails permanently | stalls for the whole window |
| Errors the engine does not recognise | **are retried** — `errIsRetryable` defaults to true, so a permanent unknown error costs the full window |
| Shutdown | an in-flight retry can delay it by up to the window |
| A lost fence | **not** retried — it is another worker holding the claim, which no later attempt changes |
| A cancelled context | not retried |

Those exemptions are why the default is 750 ms rather than something failover-sized:
the retry sits on the engine's hottest write path, and only an operator who knows
their failover budget should be paying for one.

### Recommendations

| Deployment | `--flush-retry-window` | `--reclaim-timeout` |
|---|---|---|
| Local / development | leave at 0 | leave at 0 |
| Multi-worker, self-managed DB | leave at 0 | leave at 0 |
| Streaming replication failover | `30–60 s` | match it |
| Managed DB with Multi-AZ failover | `2–5 m` | match it |
| Single worker, long outages expected | `2–5 m` | leave at 0 (nothing else reaps) |

## Poll interval (`--poll`)

Controls how long the worker waits between dispatch-loop iterations when no
runnable workflows are found. Without `--claim-across-tenants` (or with
`--idle-pass-period 0`, on MySQL, or on a sharded worker) it uses a per-tick
progressive backoff up to 6× the configured value. When claiming across tenants
it backs off per completed pass over the tenant list: 1× to 5× the value, then
`--idle-pass-period` (30 s by default). A run this worker suspended on a timer is claimed when the timer comes due,
not at the next backoff tick (cleat#4491). A signal this worker's own API accepts wakes its
idle loop the same way, so a suspended signal wait is claimed then on every dialect
(cleat#4507); a signal received by another worker, or delivered by a plugin, a webhook or an
event trigger, is still claimed at this worker's next tick on MySQL and SQL Server (on
PostgreSQL a NOTIFY wakes it).

`--idle-pass-period` applies to PostgreSQL and SQL Server. It has no effect on
MySQL, which is single-tenant and claims only its own tenant. It covers every
tenant the worker claims for, its own included, and a deployment with one tenant.
On SQL Server, and on PostgreSQL when the listener is down or disabled, a new run
in an idle tenant waits up to one period (MEASURED on cleat#3552, N=200: mean
16 s, worst 30 s, against 38 s before; the PostgreSQL figures are from ONE run
and most SQL Server idle trials ran under host load above 4, see the
`--idle-pass-period` entry in `docs/reference/worker-config.md` for the
caveats and the issue comments they come from). A wake (a PostgreSQL NOTIFY)
costs up to six passes, not one: it resets the backoff to its first step. The idle cost grows as N divided by the
period (DERIVED); a deployment that wants a flat cost sets a longer period, or
`--idle-pass-period-per-tenant` (for example `189ms`, 189 s at 1,000 tenants), which
holds the idle per-tenant claim rate flat at the price of a revisit interval of that
value times the tenant count (MEASURED at N=1,000 on PostgreSQL, cleat#4712:
22.3 statements a second against 106.5 at the flat 30 s period and a per-tick
22.9-23.5, see `docs/design/idle-pass-burst-and-idle-cost-measured.md` section 4).
`--idle-pass-chunk-gap` spaces the chunks of one pass instead, at the price of a
longer pass. Both default to 0. In
this mode the dispatch tick, which also drives the memory controller and its
gauges, runs once per period on a worker below its `--concurrency` limit that
finds nothing to claim. See `docs/reference/worker-config.md`.

### Tradeoff

| Poll interval | New-work latency | DB load when idle |
|---------------|-----------------|-------------------|
| 100 ms | ~100 ms | Moderate |
| 500 ms (default) | ~500 ms | Low |
| 2 s | ~2 s | Very low |
| 5 s | ~5 s | Minimal |

The latency column is for a worker that is finding work, or that runs the
per-tick backoff (`--idle-pass-period 0`, MySQL, or a worker that does not claim
across tenants). A worker claiming across tenants on PostgreSQL or SQL Server that
has been idle for a while notices new work within up to `--idle-pass-period`
(or `--idle-pass-period-per-tenant` x tenants, when set and larger) unless a NOTIFY or a timer it set wakes it.

### Recommendations

| Workload pattern | Poll interval | Reason |
|-----------------|---------------|--------|
| Steady stream | 500 ms–1 s | Work is always available; poll is rarely exercised |
| Bursty (batch jobs) | 100–250 ms | Want low latency when a batch arrives |
| Low-volume (few workflows/hour) | 2–5 s | DB load matters more than latency |
| Event-driven (API starts) | 1–5 s | Most workflows are started via API, not polled |

## Memory limits

Three memory controls work together:

| Flag | What it does |
|------|-------------|
| `--wasm-memory-max-mb` | Per-WASM-module linear memory cap. A workflow exceeding this is killed. Leave it unset for a C# guest: unset, C# gets 64 MiB (a .NET runtime needs 52 MiB to start); setting it applies that value to every language, so the `32` in the examples below would stop a C# guest from starting. |
| `--memory-soft-limit` | When system memory exceeds this fraction (0.0–1.0), scale concurrency down toward 1 (never below 1 until the hard limit). |
| `--memory-hard-limit` | When system memory exceeds this fraction, reject API workflow starts (HTTP 503) and claim nothing. |

### Sizing

```
total_wasm_memory ≈ concurrent_workflows × wasm_memory_max_mb × 1.2 (overhead factor)
```

Example: 10 concurrent workflows × 256 MB per module × 1.2 = ~3 GB WASM memory.
Add ~256 MB for the Go runtime and caches → ~3.3 GB total, **as a worst case**: `--wasm-memory-max-mb` is a
ceiling and not a reservation, so a workflow uses only what it allocates, and most use far less. The default
was 32 MB until cleat#4171 (then the same example came to ~640 MB). If the machine cannot hold the worst case,
lower the flag or `--concurrency`; do not size to the ceiling unless every workflow may really grow to it.

### Recommendations

| Machine size | Concurrency | wasm-memory-max-mb | memory-soft-limit |
|-------------|-------------|-------------------|-------------------|
| 1 GB | 5 | 32 | 0.70 |
| 2 GB | 10 | 32 | 0.75 |
| 4 GB | 20 | 64 | 0.75 |
| 8 GB | 40 | 64 | 0.80 |

### In Kubernetes: the Helm chart's defaults

The chart ships requests 500m CPU / 2Gi and limits 2 CPU / 2Gi (the memory request equals the limit by the owner's decision: a worker reserves its memory; the default 2 replicas need 4 GiB of allocatable memory free), and an autoscaler on CPU only (cleat#4393). They are
chosen to work out of the box, not to be tight; set `resources` to shrink them for a workload you have measured, and
**set both `requests` and `limits`** for each of cpu and memory: Helm merges your values over the chart's, so a limit
set alone below the default request leaves a request above its limit, which Kubernetes rejects. The chart refuses that at
render time and names what to set. The raw manifests `k8s/deployment.yaml` and `k8s/migrate-job.yaml` carry the same values.
What a worker uses on arm64 Linux. Measurements are from cleat#4377 and cleat#4389 (2026-11-22/23), with the later C# churn measurement linked below.

| | |
|---|---|
| idle worker, no workflows | about 35 MiB resident |
| process baseline after one guest has compiled and run | Go about 207 MiB, C# about 112 MiB, **Python about 565 MiB** |
| the first compile of a distinct Python component | peaks about 475 to 525 MiB **above** the baseline, once per component per worker |
| each held run (residency), idle instance | Go about 1.5 MiB; Python 1.3 MiB (12 before cleat#4382); C# 17 MiB (49 before cleat#4378). **After a guest has churned large objects:** Python about 9.5 MiB, C# about 33 with a rebuild using the current SDK ([arm64 measurement](../benchmarks/csharp-gc-options.md)). The table charges Python 11 MiB, C# 34 MiB and Go 24 MiB |
| a cached compiled component | about 100 MiB (Python), 10 to 17 MiB (C#) |

Under a cgroup limit the Python compile was killed at 512 MiB and completed at 768 MiB and above, so the old 512Mi
default could not run a Python workflow at all; and at a 0.5 CPU limit it took 11.4 s against 1.2 to 2.4 s
unconstrained. Two things scale with the limit: the worker starts scaling its concurrency down at `--memory-soft-limit` of the
container limit (1.6 GiB of 2Gi at the default 0.80; never below 1 until the hard limit, cleat#4498), and the residency budget defaults to 20% of the container limit
(`--resident-memory-percent`), 410 MiB at 2Gi, about a fifth of it. When the limit cannot be read it falls back to 8 held runs x the dearest
per-run charge (272 MiB, because C# is charged 34 MiB). Older or opted-out C# components can still cost about 57 MiB after large-object churn. The worker charges by language and checks actual memory with `--memory-soft-limit`.

**Why the autoscaler does not scale on memory by default.** The HPA's memory metric is a percentage of the *request*,
and per-pod memory does not fall as replicas are added: it is dominated by the compiled-module cache, held runs
and allocator retention, which grow by design. With the old 128Mi request an 80% target was 102 MiB, below a warmed
Go worker's 207 MiB, so the HPA computed `ceil(2 x 162/80)` = 5 replicas (207 MiB is 162% of a 128Mi request) and kept climbing to `maxReplicas`. (From
the HPA's documented formula and the measured baselines; not from a cluster run.) Set `autoscaling.targetMemory` if
you want it anyway, against a request you have sized for it.

## WASM cache sizing

Compiled WASM modules are cached in memory (LRU eviction). Disk cache is optional
(`--wasm-cache-dir`).

### Estimating cache size

```
cache_entries ≈ number_of_workflow_definitions × 3 (versions)
cache_memory_mb ≈ cache_entries × 2 MB (avg WASM module size)
```

Example: 5 workflow definitions × 3 versions × 2 MB = ~30 MB cache. Set
`--wasm-cache-max-entries` to 15 and `--wasm-cache-max-mb` to 50 to leave headroom.

### Disk cache

When `--wasm-cache-dir` is set, compiled modules persist across worker restarts.
This eliminates cold-start compilation latency (typically 100–500 ms per module).
Recommended for production.

Set `--wasm-disk-cache-max-files` to 2× `--wasm-cache-max-entries` to allow for
version churn.

## Rate limiting (`--rate-limit`, `--rate-limit-burst`)

IP-based token-bucket rate limiter on the HTTP API.

### Estimating limits

```
requests_per_second ≈ expected_active_users × 2 (workflow starts + queries per user per second)
burst = rps × 2 (handle brief spikes)
```

### Recommendations

| Environment | Rate limit | Burst | Reason |
|-------------|-----------|-------|--------|
| Development | 1000 | 2000 | No meaningful limit |
| Staging | 100 | 200 | Simulate production constraints |
| Production (internal) | 500 | 1000 | Trusted clients behind VPN |
| Production (public) | 50 | 100 | Untrusted clients; add API-key-based limiting |

## Quick-start profiles

### Development (low resource)

```bash
cleat-worker \
  --db "$CLEAT_DATABASE_URL" \
  --concurrency 2 \
  --heartbeat 30s \
  --poll 2s \
  --wasm-memory-max-mb 32 \
  --memory-soft-limit 0.90 \
  --rate-limit 1000
```

### Production (reliable)

```bash
cleat-worker \
  --db "$CLEAT_DATABASE_URL" \
  --concurrency 10 \
  --heartbeat 5s \
  --poll 500ms \
  --wasm-memory-max-mb 32 \
  --memory-soft-limit 0.80 \
  --memory-hard-limit 0.95 \
  --wasm-cache-dir /var/cache/cleat/wasm \
  --rate-limit 100
```

### High-throughput (optimized for speed)

```bash
cleat-worker \
  --db "$CLEAT_DATABASE_URL" \
  --concurrency 40 \
  --heartbeat 3s \
  --poll 100ms \
  --wasm-memory-max-mb 64 \
  --memory-soft-limit 0.75 \
  --memory-hard-limit 0.90 \
  --wasm-cache-dir /var/cache/cleat/wasm \
  --wasm-cache-max-entries 200 \
  --wasm-cache-max-mb 1000 \
  --retention-days 7
```

### Previewing a retention sweep

Retention deletes event history and, when the opt-in arms are enabled, the
workflow records themselves. Neither is recoverable. Before running a sweep —
especially one with an `older_than` override, which can scope far wider than the
configured window — ask what it would remove:

```
POST /api/admin/retention/sweep        (needs --enable-admin-api and an admin-scoped operator key)
{"older_than": "720h", "dry_run": true}
```

The response has the same shape as a real sweep, with `"dry_run": true` added, so
a preview and the sweep that follows it can be diffed directly. Disabled arms
appear in `skipped` exactly as they do in a real sweep, so a zero is never
ambiguous between "that arm is off" and "nothing matched".

**The counts are best effort, not a guarantee.** They are read at one instant
from a live database: by the time you run the sweep, workflows will have
completed and rows will have aged past the cutoff. Treat the numbers as the right
order of magnitude — enough to catch a mistyped window, which is what the preview
is for — and not as a list of rows that will be deleted. Expect a preview and the
sweep that follows it to differ by whatever the workload did in between.

A preview takes no locks and writes nothing, so it is safe to run against a busy
worker. It also does not advance the retention last-run metric, so checking a
preview does not look like a retention pass to your dashboards.

## Database connection pool

**A worker opens several independent pools, not one.** `concurrency + 5` is the
core pool alone, and sizing from it under-provisions a default worker by a
factor of five.

Per pool, with the gate each sits behind (cleat#1470):

| pool | size | default | opened when |
|---|---|---|---|
| core | `--concurrency + 5` | **15** | always |
| plugin | `--max-plugin-connections` | **10** | that flag `> 0` |
| adaptive flusher | `--batch-flush-max-connections` | **50** | on PostgreSQL only, and unless `--batch-flush-disabled` *or* `--no-per-step-flush`. MySQL and SQL Server workers have no batch writer and open no such pool (cleat#2348) |
| heartbeat | `--heartbeat-max-connections` | **3** | that flag `> 0`, and not on a sharded deployment |
| shard | 15 **per shard** | — | only when sharding is configured |
| migrate | 2 | — | only with `--migrate-db`, and only at boot |
| tenant | `--tenant-pool-max-conns` **per tenant** | 25 × *T*<sub>active</sub> | **always** on SQL Server and MySQL; on PostgreSQL only with `--tenant-isolation=role` |
| tenant-role-provision | 2 | — | `--tenant-role-provision-db-file` set, with `--tenant-isolation=role` on a single-database PostgreSQL worker |

*T*<sub>active</sub>, not *T*: every per-tenant pool is built with a five-minute
`ConnMaxLifetime`, so a tenant that is not executing anything holds no
connections. This term is a ceiling for tenants working at once, which
`--concurrency` already bounds — not a cost per tenant the worker has ever seen.

`only with --tenant-isolation=role` was wrong here for the same reason the
worker's own connection census was: that mode is PostgreSQL-only, while
`MSSQLStoreFactory` and `MySQLStoreFactory` pool per tenant by construction —
SQL Server because its RLS reads a per-connection `SESSION_CONTEXT`, MySQL
because each tenant has its own database.

```
default single-node worker, no sharding, no --migrate-db:
    15 (core) + 10 (plugin) + 50 (flusher) + 3 (heartbeat) = 78
```

**The adaptive flusher's 50 is default-on and is two thirds of that — on PostgreSQL.**
Both of its gates — `--batch-flush-disabled` and `--no-per-step-flush` — default to
`false`, so it reads like an opt-in feature and is not one. (A MySQL or SQL Server
worker builds no flusher at all: its SQL is PostgreSQL's, cleat#2348.) If you size for
`concurrency + 5` you will be short by 63 per worker, and the symptom is
connection exhaustion under load.

**The heartbeat pool is small on purpose.** cleat#2009: a saturated core pool
(long-held connections claiming or deferring workflows) can starve a heartbeat
write, and a missed heartbeat is what triggers reclaim -- so pool exhaustion
under load looked like a dead worker. Three reserved connections cost little
against PgBouncer's `default_pool_size` and remove that failure mode; set
`--heartbeat-max-connections 0` to opt back out and share the core pool as
before.

The pool serves every tenant's runs, not only the worker's own: another tenant's
beat uses it re-scoped to that tenant, so serving more tenants does not add
connections to this term (cleat#3571).

**The tenant pool is unbounded in tenant count, and reaped.** A worker opens a
pool per tenant it touches, from either of two sources — `--tenant-isolation=role`
on PostgreSQL, and the store factory itself on MySQL and SQL Server — so there
is no fixed total to quote. Budget for the tenants a worker will actually serve.

A background loop (`tenant_pool_reaper`, every five minutes) closes pools
nothing has used for fifteen minutes, so the count follows the tenants a worker
is serving rather than the tenants it has ever seen. Fifteen minutes is three
times the pools' own `ConnMaxLifetime`, so by the time one is closed its
connections have already gone and what is reclaimed is the pool object and its
goroutine.

> The reaper is **housekeeping, not a budget**. A timer can only shrink an
> overshoot after the fact; between two ticks the pool count is whatever demand
> made it. The bound lives at admission — see cleat#1470.

The store factory's pools are additionally **leased**: a pool a running
workflow still holds is never closed, however idle the clock says it is
(cleat#1928). A workflow can sit inside one activity for an hour without
touching the database, so idleness alone does not mean "unused".

The worker logs this whole budget at startup (`database connection budget`),
and refuses to start when `--connection-budget` cannot cover the fixed pools.

If you run multiple workers, multiply by the worker count. Use PgBouncer in
transaction mode between workers and PostgreSQL to reduce the total connection
count.

### PgBouncer configuration

```ini
[databases]
cleat = host=db-host dbname=cleat

[pgbouncer]
pool_mode = transaction
max_client_conn = 200
default_pool_size = 25
```

> **Migrations must not go through a transaction-mode pooler.** `pool_mode =
> transaction` hands each transaction whichever server backend is free, so
> session state does not persist across statements — and the migration path
> depends on exactly that:
>
> | session-scoped thing | where |
> |---|---|
> | `pg_advisory_lock`, serialising migrations across workers | `migration/runner.go:209`, `plugin/migration.go:177` |
> | `SET search_path = <schema>, pg_temp`, held across the plugin run | `plugin/migration.go:202` |
>
> The lock is taken on one backend and the unlock may land on another, so the
> serialisation is silently absent — at **every worker boot**, on the path that
> applies schema changes, which is the one place two workers must not proceed
> at once. Nothing errors; the lock simply does not lock.
>
> **Use `--migrate-db`, which already exists for this shape of problem.** Point
> `--db` at PgBouncer and `--migrate-db` at a direct connection:
>
> ```bash
> cleat-worker \
>     --db "postgres://cleat@pgbouncer:6432/cleat" \
>     --migrate-db "postgres://cleat@postgres:5432/cleat"
> ```
>
> Steady-state traffic keeps its pooling; the migration connection gets the
> session it requires. (`--migrate-db` was added for privilege separation — an
> unprivileged `--db` role with a DDL-capable migration role — and serves both
> purposes.)
>
> `session` pooling does not have this problem, and `statement` pooling is worse.
> Verify with `git grep -n pg_advisory -- migration/ plugin/` before assuming
> this note is still current; cleat#1310.

Then connect workers to PgBouncer:

```bash
cleat-worker --db "postgres://user:pass@pgbouncer:6432/cleat"
```

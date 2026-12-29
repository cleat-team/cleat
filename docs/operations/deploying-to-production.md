# Deploying cleat to production

This guide covers configuration, monitoring, backups, scaling, health checks,
and graceful shutdown for running cleat in production.

> **Before a tenant's workflows can fetch anything**, egress must be permitted
> by both the operator and the tenant — see
> [egress-policy.md](egress-policy.md). An unconfigured tenant reaches nothing,
> which is deliberate.

> **Which image to run.** Release tags (`vX.Y.Z`) are the deployable ones;
> `develop-*` tags are published on every merge and carry no compatibility
> promise. See [container-images.md](container-images.md).

## Migrate the schema first

A worker does not migrate the database when it starts: a normal start verifies the
schema and refuses to start if it is behind. Run `cleat-worker --migrate-only --db
"$CLEAT_DATABASE_URL" [--migrate-db ...]` once, as part of the deploy, before the
workers start. It is idempotent and safe to run concurrently. See
[Upgrading](upgrading.md#migration-is-a-deploy-step) for how each deployment shape
does it; `--migrate-on-start` is the opt-in for a single node.

In a Docker Compose stack the order is the one-shot `migrate` service, then the worker with
[`--api-key-file`](../reference/worker-config.md#--api-key-file) (no separate key-minting step), then
the applications that read the same key file — see
[Running under Docker Compose](../how-to/deploy-workflows.md#running-under-docker-compose-migrate-then-the-worker-then-the-key).

## Configuration

### Database URL

The worker connects to PostgreSQL via a connection string. Set it via the
`--db` flag or the `CLEAT_DATABASE_URL` environment variable:

```bash
export CLEAT_DATABASE_URL="postgres://user:pass@db-host:5432/cleat?sslmode=require"
cleat-worker
```

For production, always use `sslmode=require` (or `verify-full` with a CA
certificate). Never disable SSL in production.

### Tenant isolation

There is no `--namespace` flag on `cleat deploy` or `cleat-worker` — a prior
version of this doc showed one, and it exits 2 with "flag provided but not
defined" (cleat#1970). Environment and tenant separation is via `tenant_id`,
not a namespace: `cleat deploy` takes the tenant from the global `--tenant`
flag (must precede the subcommand) or `CLEAT_TENANT_ID`, and `cleat-worker`
resolves the tenant per request via `--tenant-resolver`. See
[multi-tenancy.md](../reference/multi-tenancy.md) for the resolution modes
and what actually enforces the boundary (row-level security, not a separate
table set).

```bash
cleat --tenant "$STAGING_TENANT_ID" deploy --db "$CLEAT_DATABASE_URL" --name place_order ./out/order.wasm
cleat-worker --db "$CLEAT_DATABASE_URL" --tenant-resolver=header:X-Tenant-ID
```

**A deploy registers a definition for exactly the one tenant named above, not
for every tenant.** `workflow_defs` is keyed `(tenant_id, name, version)` — there
is no way to register a definition visible to every tenant, and that is not a
limitation to work around: *"workflow defs are scoped to a tenant. there isn't
a way to have a workflow accessible to all tenants. i don't think that's
useful."* (cleat#2717). So **onboarding a new tenant includes a deploy step**
for every workflow it needs to run — running `cleat deploy` once, for one
tenant, does not make that workflow available to a tenant created afterward.

The failure this produces if you forget is **late and quiet, in two different
ways depending on how the run would have started**. A direct start surfaces it
immediately but unhelpfully: creating the tenant succeeds, and nothing about
it fails, so the gap is invisible until that tenant's first run 404s with
"workflow definition not found" — by which point it is easy to mistake for an
unrelated problem. A *scheduled* run is noisier in the log but no more visible
in practice: the scheduler logs a WARN, `"Scheduler: definition not found"`,
naming the schedule and the missing definition, and does not advance the
schedule's due time — so it does not fire until the definition is deployed,
and logs that same WARN on every scheduler tick until then. Nothing surfaces
to an operator not reading worker logs at that level.

An application that creates tenants at runtime (a signup flow, for example)
needs to run the same `cleat deploy` its operator ran once, again, for each
new tenant's id, before that tenant's first run.

### Worker concurrency

Control how many workflow instances a worker processes simultaneously:

```bash
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 20
```

Set `--concurrency` based on available CPU and the workload's I/O profile. A
good starting point is 2-4x the number of CPU cores. Monitor CPU and database
connection usage to tune this value.

### Heartbeat interval

```bash
cleat-worker --db "$CLEAT_DATABASE_URL" --heartbeat 10s
```

The heartbeat interval controls how often the worker updates `heartbeat_at` in
`workflow_instances`. If a worker crashes, its claimed instances become
reclaimable after the heartbeat stops updating. Lower values mean faster
recovery but more database writes.

### Poll interval

```bash
cleat-worker --db "$CLEAT_DATABASE_URL" --poll 250ms
```

Controls how often the worker polls for new work when the queue is empty.
Lower values reduce latency for new workflows but increase database load.

## Managed PostgreSQL

RDS, Aurora, Cloud SQL and Azure Database for PostgreSQL are supported, and the
migration set applies on all of them as of this change. It did not before: 8 of
72 migrations failed against a role with no superuser, and the first failure was
`005_app_role.sql`, so cleat could not be **installed** on a managed instance at
all.

**What is different there, and it is not configuration.** None of these
platforms gives you a PostgreSQL superuser. AWS documents the RDS master role as

```sql
CREATE ROLE postgres WITH LOGIN NOSUPERUSER INHERIT CREATEDB CREATEROLE
  NOREPLICATION VALID UNTIL 'infinity'
```

and `rds_superuser`, `cloudsqlsuperuser` and `azure_pg_admin` are
highest-privileged roles rather than superusers. `TestTheMigrationSetAppliesWithoutASuperuser` builds a role of exactly that shape and applies the whole set
through it on every run, but on a cluster where `cleat_dispatcher` already exists, as it does after any earlier test that created it as a superuser, so it does not exercise the role-absent path. That path is covered by `TestTheMigrationSetAppliesWhereCleatDispatcherWasNeverCreated`, which runs only where `CLEAT_TEST_POSTGRES_ROLELESS` names a cluster nothing has migrated; no CI gate sets it (cleat#4683).

### One capability is genuinely unavailable

`BYPASSRLS` can only be granted by a true superuser:

```
ERROR:  permission denied to create role
DETAIL:  Only roles with the BYPASSRLS attribute may create roles with the
         BYPASSRLS attribute.
```

So the baseline (`migrations/postgres/001_schema.sql`) cannot create
`cleat_dispatcher`. It **says so with a NOTICE and continues** rather than
aborting the run, and the functions that role would own keep the migrating role
as their owner. The worker does not depend on that role to claim work or read
due schedules: rotation needs no exemption, so `--claim-across-tenants` works
without it, and the worker's startup log says
`no database grant is required`. What the missing role does take away is only
the cross-tenant visibility of `admin.in_flight_workflow_ids` (the plugin
sweep), which still uses it. The NOTICE's advice to use `--claim-strategy=rotate`
is out of date: that flag was removed and rotation is the only mechanism.

| capability | on managed PostgreSQL |
|---|---|
| single-tenant dispatch | works, unchanged |
| cross-tenant claim | **works** — each tenant's work is claimed under that tenant's own RLS context, and no exemption is involved |
| a non-default tenant's cron | **works** the same way: due schedules are read per tenant, under that tenant's own RLS context |

**Multi-tenancy on a managed instance is therefore complete**, and the default
configuration is the one that works there. Until the due-schedule read gained a
grant-free equivalent this table had a fourth row saying a non-default tenant's
cron did not fire — a deployment could execute every tenant's workflows and fire
only its own tenant's schedules. If you are reading an older copy of this page,
that is the row that changed.

### Row-level security is unaffected

Three migrations backfill columns on RLS-forced tables and relied on the
migrating connection being a superuser. They now drop `FORCE ROW LEVEL SECURITY`
for the length of the backfill and restore it — which returns the **table
owner's** exemption and nothing else, leaving every other role constrained
throughout. Each migration runs in its own transaction, so a failure rolls the
exemption back with everything else, and the test above asserts that no table is
left with RLS enabled but not forced.

The migration that adds `query_state_version` (PostgreSQL `013`) does the same for its backfill, so the migrating role must own `workflow_payloads`, as it must to run the
`ALTER TABLE … ADD COLUMN` in the same file. The `ALTER TABLE` holds an exclusive lock on `workflow_payloads` until the migration commits, so every read and write of that
table waits for the length of the backfill: measured 2026-12-01 on PostgreSQL 16, **62 ms for 10,001 runs holding state and 764 ms for 100,001**, about 8 seconds a million
runs by extrapolation. On SQL Server the same backfill runs once per tenant in `admin.tenants`, plus the default tenant, with that tenant's session context; a run in a
tenant with no `admin.tenants` row keeps version 0 until its next write.

## Monitoring

### Prometheus metrics

Start the worker with `--api-addr` to expose a `/metrics` endpoint:

```bash
cleat-worker --db "$CLEAT_DATABASE_URL" --api-addr :8080
```

Prometheus metrics are available at `http://localhost:8080/metrics`.

Available metrics include:

| Metric | Type | Description |
|--------|------|-------------|
| `cleat_workflows_started_total` | Counter | Total workflows started |
| `cleat_workflows_completed_total` | Counter | Total workflows completed successfully |
| `cleat_workflows_failed_total` | Counter | Total workflows that failed |
| `cleat_workflows_running` | Gauge | Currently running workflows |
| `cleat_workflow_duration_seconds` | Histogram | Workflow execution duration |
| `cleat_calls_total` | Counter | Total DurableCall invocations |
| `cleat_call_duration_seconds` | Histogram | DurableCall duration |
| `cleat_heartbeats_total` | Counter | Total heartbeat updates |

### Grafana dashboards

Recommended dashboard panels:

1. **Workflow throughput** -- started vs completed vs failed (rate per minute)
2. **Workflow duration** -- p50/p90/p99 histograms
3. **Active workflows** -- current running count by workflow type
4. **Call latency** -- external service call duration distribution
5. **Worker pool** -- concurrency utilization across workers
6. **Stale assignments** -- instances with expired heartbeats (potential crashes)

### Key database queries for monitoring

```sql
-- Workflow counts by status
SELECT status, COUNT(*) FROM workflow_instances GROUP BY status;

-- Stale assignments (potential worker crashes)
SELECT id, def_name, assigned_to, heartbeat_at
FROM workflow_instances
WHERE status = 'running'
  AND heartbeat_at < NOW() - INTERVAL '30 seconds';

-- Workflow duration distribution
SELECT
    def_name,
    AVG(EXTRACT(EPOCH FROM (completed_at - created_at))) AS avg_duration_seconds
FROM workflow_instances
WHERE status = 'done'
GROUP BY def_name;
```

## Backups

Workflow state is stored entirely in PostgreSQL. Standard PostgreSQL backup
procedures apply.

### pg_dump

```bash
# Full database backup
pg_dump "postgres://user:pass@localhost/cleat?sslmode=require" \
    -f cleat-backup-$(date +%Y%m%d).sql

# Restore
psql "postgres://user:pass@localhost/cleat?sslmode=require" \
    -f cleat-backup-20250101.sql
```

### Backup considerations

- **WASM blobs** are stored in `workflow_defs.wasm_bytes` (BYTEA column). They
  are included in standard `pg_dump`.
- **Event history** can grow large. Consider archiving completed workflow
  instances separately.
- **Point-in-time recovery (PITR)** is recommended for production. Configure
  WAL archiving and use `pg_basebackup` for continuous archiving.

### Table sizes

Monitor table sizes to plan for history compaction (automatic compaction is on
the roadmap):

```sql
SELECT
    relname AS table_name,
    pg_size_pretty(pg_total_relation_size(relid)) AS total_size
FROM pg_catalog.pg_statio_user_tables
WHERE relname IN ('workflow_instances', 'event_history', 'workflow_defs', 'workflow_signals')
ORDER BY pg_total_relation_size(relid) DESC;
```

## Scaling

### Horizontal scaling

Workers are stateless and horizontally scalable. Multiple `cleat-worker`
instances can run concurrently against the same database:

```bash
# Worker 1
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 10

# Worker 2 (different machine)
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 10
```

`SELECT ... FOR UPDATE SKIP LOCKED` ensures each workflow instance is claimed by
exactly one worker. No coordination between workers is needed.

### Vertical scaling

Increase `--concurrency` on a single worker to handle more workflows per
machine. Monitor:

- **CPU usage** -- WASM execution is CPU-bound for compute-heavy workflows
- **Database connections** -- each worker uses one database connection per
  concurrent workflow plus overhead
- **Memory** -- WASM modules are cached in memory (keyed by `def_name:def_version`)

### Connection pooling

Use PgBouncer or similar connection pooler between workers and PostgreSQL:

```
cleat-worker --db "postgres://user:pass@pgbouncer:6432/cleat?sslmode=require"
```

This reduces the number of database connections needed when running many
workers.

### WASM module caching

WASM modules are cached in memory to avoid repeated database loads. The cache
is keyed by `def_name:def_version`. Performance considerations:

- **Cold start** -- first invocation of a workflow version loads WASM from
  database (typically 1-5 MB) into memory
- **Warm executions** -- subsequent invocations use the cached module
- **Cache eviction** -- currently unbounded; monitor worker memory usage

## Health checks

### Worker health endpoint

When `--api-addr` is set, the worker exposes a health check endpoint:

```bash
curl http://localhost:8080/health
```

Response (healthy):

```json
{
    "status": "ok",
    "workflows_running": 5,
    "last_heartbeat": "2025-01-01T12:00:00Z",
    "database_connected": true
}
```

Use this endpoint for:

- **Load balancer health checks** -- ensure the worker is accepting work
- **Container orchestrator probes** (Kubernetes liveness/readiness probes)
- **Monitoring alerts** -- alert if `/health` returns non-200

### Database connectivity check

The health endpoint verifies database connectivity by running a lightweight
query. If the database connection is lost, the worker will:

1. Return `status: "degraded"` from the health endpoint
2. Attempt reconnection with exponential backoff
3. Continue serving the web UI and API (read-only mode)

### Graceful shutdown

The worker handles SIGINT and SIGTERM for graceful shutdown:

```bash
cleat-worker --db "$CLEAT_DATABASE_URL"

# In another terminal:
kill -TERM <worker_pid>
```

On receiving the signal, the worker:

1. Stops accepting new work (no longer claims instances from the database)
2. Waits for all in-flight workflow executions to complete (with an internal
   timeout)
3. Releases claimed instances by clearing `assigned_to` and updating
   `heartbeat_at` to a past timestamp (so other workers can reclaim them)
4. Exits

For containerized deployments, ensure your orchestrator sends SIGTERM and
provides adequate termination grace period (at least 30 seconds for workflows
with heartbeats).

## Capacity planning

### Estimating worker count

```
workers = (workflows_per_second * avg_duration_seconds) / concurrency_per_worker
```

Example: if you process 10 workflows/second, each taking 5 seconds, with
`--concurrency 20`:

```
workers = (10 * 5) / 20 = 2.5 => 3 workers
```

### Database sizing

- **event_history** is the largest table. Each DurableCall creates one row.
  Estimate: 500 bytes per call event.
- **workflow_instances** grows with the number of active workflows. Each row is
  approximately 1 KB plus the JSON `input` and `result` fields.
- **workflow_defs** stores WASM blobs (typically 1-5 MB each). Only one row per
  deployed version.

## Production checklist

Before going live:

- [ ] Database SSL is configured (`sslmode=require` or `verify-full`)
- [ ] Database backups are configured (pg_dump or PITR)
- [ ] Prometheus metrics endpoint is enabled (`--api-addr`)
- [ ] Grafana dashboards are set up for workflow throughput and latency
- [ ] Health check endpoint is integrated with load balancer / orchestrator
- [ ] Graceful shutdown timeout is adequate for workflow execution duration
- [ ] Connection pooling is configured (PgBouncer or equivalent)
- [ ] Namespaces are configured for environment isolation
- [ ] Worker `--concurrency` is tuned for the workload
- [ ] Alerting is configured for stale heartbeats and failed workflows
- [ ] Indexes are in place (see [schema documentation](../reference/database-backends.md#82-index-strategy))
- [ ] Event history growth is monitored (plan for archival strategy)

# PostgreSQL Schema

Cleat's default deployment uses PostgreSQL as its only infrastructure dependency.
PostgreSQL serves as the blob store, state store, work queue, and timer service.

> **Database tier (the default implementation).** This page describes the PostgreSQL schema.
> [MySQL and SQL Server](../reference/database-backends.md) serve the same contract using their own schemas.

## Schema File

The canonical schema is `migrations/postgres/`. Apply every file, in
lexical order, against a PostgreSQL 16+ database before deploying workflows:

```bash
for f in migrations/postgres/*.sql; do psql -U postgres -d cleat -f "$f"; done
```

### PostgreSQL 16 is required, not merely recommended

The schema's `GRANT cleat_sweep ... WITH INHERIT FALSE` (`migrations/postgres/001_schema.sql`,
originally added by migration `077_a_plugin_policy_can_use_its_index.sql`) uses
syntax that does not exist before PostgreSQL 16:

```sql
GRANT cleat_sweep TO <role> WITH INHERIT FALSE
```

`WITH INHERIT FALSE` is the whole isolation boundary for the cross-tenant sweep,
not a stylistic choice. A plugin table's tenant policy is indexable because the
bypass lives in a *separate* policy attached to `cleat_sweep`; membership that
**inherited** would make every member match that policy's `USING (true)` and see
every tenant's rows. Membership that is assumable but not inherited is what lets
a sweep enter the role deliberately while nothing enters it by accident
(cleat#1490).

Earlier versions of cleat ran on older servers. The claim was `16+` before this
too, but as a statement about what CI tested rather than a requirement — see
`tiers.yaml`, `dialect_versions`.

**On a server older than 16 the migration runner refuses before applying
anything**, naming the version it found and the reason:

> cleat requires PostgreSQL 16 or later and this server is 15.19 (Debian ...).
>   Migration 077 grants the cross-tenant sweep role WITH INHERIT FALSE, ...
>   Nothing has been applied. ...

(Quoted rather than fenced deliberately: it is the error a migration run
returns, not a command to type. A fenced block whose first line begins
`cleat ` reads as an invocation, and `TestEveryDocumentedSubcommandExists`
rightly rejects it — a reader following it literally would try to run
`cleat requires`.)

That last sentence is accurate rather than reassuring: each migration file runs
inside a transaction, so before the check existed a 15 server failed *inside*
077 with `syntax error at or near "INHERIT"` and rolled the file back whole. A
database in that state has the migrations up to 076 and nothing from 077 — no
partial policies and no `cleat_sweep` role. The check does not prevent a
corrupted schema; it replaces a Postgres error with a sentence you can act on.


All files are idempotent, so re-running them is safe.

Apply **all** of them, not just `001_schema.sql`. `003_procedures.sql`
creates `finalize_workflow_status`, which the engine calls on every workflow
completion with no fallback — a database without it cannot finish a single
workflow.

> This document previously named a root `schema.sql` as canonical. That file
> was a second, hand-maintained copy that had drifted into a strict subset of
> the migrations: no stored procedures, no row-level security policies, and
> no `admin.tenants`. It has been deleted rather than repaired, so there is
> now exactly one source. See `engine/schema_bootstrap_test.go`, which builds
> a database from these files and asserts the engine's requirements hold.

## Core Tables

### workflow_defs

Stores compiled WASM blobs, versioned by workflow name. Each deploy creates a
new version.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_defs (
    name TEXT NOT NULL,
    version INTEGER NOT NULL,
    wasm_bytes BYTEA,
    entry_points TEXT[] NOT NULL DEFAULT '{}',
    min_version INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    max_history_length INTEGER NOT NULL DEFAULT 0,
    dag_spec JSONB,
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    task_queue TEXT NOT NULL DEFAULT 'default',
    abi_version INTEGER NOT NULL DEFAULT 1,
    plugin_deps JSONB NOT NULL DEFAULT '{}',
    entry_point_schemas JSONB,
    gc_eligible BOOLEAN NOT NULL DEFAULT false,
    disabled_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    exposure TEXT NOT NULL DEFAULT 'auth' CHECK (exposure IN ('public', 'auth', 'internal')),
    input_validation_disabled BOOLEAN NOT NULL DEFAULT false,
    library TEXT,
    sortable_state_keys TEXT[] COLLATE "C",
    max_memory_mb INTEGER NOT NULL DEFAULT 0 CONSTRAINT workflow_defs_max_memory_mb_nonnegative CHECK (max_memory_mb >= 0),
    PRIMARY KEY (tenant_id, name, version),
    CHECK ((library IS NULL) <> (wasm_bytes IS NULL)),
    FOREIGN KEY (library, name, version) REFERENCES library.members (library, name, version) ON DELETE RESTRICT
);
```

**Selected columns.** The `CREATE TABLE` block above is the complete list and is
checked against a live database by `TestTheSchemaDocDescribesTheDatabaseWeShip`
(cleat#1093). This table is a curated subset: it exists for the per-column prose,
which cannot be generated, and a column's absence here means nobody has written
that prose yet — not that the column does not exist.

| Column | Type | Description |
|--------|------|-------------|
| `name` | TEXT | Workflow name (part of composite PK) |
| `version` | INTEGER | Monotonically increasing version number |
| `wasm_bytes` | BYTEA | Compiled WASM module binary. NULL exactly when `library` is set: a row has its own bytes or a library reference, never both and never neither (a CHECK) |
| `library` | TEXT | NULL for an ordinary deploy. Set when the row was installed from a published library: the bytes then live in `library.members`, keyed by this row's `(library, name, version)` (see Workflow libraries below) |
| `entry_points` | TEXT[] | Exported entry point names (e.g., `{"place_order","cancel_order"}`) |
| `min_version` | INTEGER | Minimum compatible version for replay |
| `max_history_length` | INTEGER | Max events before compaction triggers (0 = default) |
| `dag_spec` | JSONB | DAG structure for visualization (optional) |
| `entry_point_schemas` | JSONB | Per-entry-point JSON Schema (params, result), keyed by export name; NULL for a pre-cleat#1980 build or a language with no emitter yet |
| `created_at` | TIMESTAMPTZ | Deployment timestamp |
| `exposure` | TEXT | One of `public`, `auth` (default), `internal` -- cleat#1986. Enforced, not just documented: a `CHECK` constraint refuses any other value. Written at deploy from `cleatctl deploy --exposure`, and the default applied when the caller passes none (slice 2a). A Go workflow may also declare its class in SOURCE with `//cleat:exposure`, which `cleat build` validates -- an unknown class, or two files declaring different ones, fails the build -- and stamps into the module's metadata (slice 2c-i). All three deploy paths read that stamp and apply the **tighten-only rule** (slice 2c-ii): the stored class is the stricter of the declared and the requested, a request to loosen is refused by name, and a class that does not parse in the metadata is refused rather than read as "no declaration". `public` is refused as the RESOLVED class, so an artifact whose source declares it is caught too. |
| `input_validation_disabled` | BOOLEAN | cleat#1981: opts this version out of start-input validation against `entry_point_schemas`, even when a schema exists. Set only at deploy time (`cleatctl deploy workflow --no-validate-input`); there is no per-request override. |

**Indexes**:

- `idx_defs_active` on `(name, version DESC)` -- speeds up latest-version
  lookups for deployment.

### Workflow libraries

A library is a set of immutable, versioned workflow members that the cleat operator
publishes once and a tenant installs **by reference** (cleat#3540). The tenant's
`workflow_defs` row keeps its own key and all of its metadata; only the bytes live in
`library.members`. PostgreSQL and SQL Server only: MySQL has no `library` schema, and
its migrations stop before this one.

| Table | Schema | Purpose |
|-------|--------|---------|
| `library.members` | `library` | One published workflow build: primary key `(library, name, version)`, its bytes, and its stored `wasm_sha256` and `wasm_length` (both checked against the bytes on every insert), plus the metadata an install copies |
| `library.bundles` | `library` | A published release of a library: `(library, bundle_version)` |
| `library.bundle_members` | `library` | Which members a bundle contains; a member unchanged between two bundles is listed by both |
| `tenant_library_installs` | application schema | Which bundle of a library a tenant has installed; an explicit upgrade updates `bundle_version` and rewrites `installed_at` in place, so `installed_at` is when the current bundle was installed |

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE tenant_library_installs (
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    library TEXT NOT NULL,
    bundle_version TEXT NOT NULL,
    installed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    installed_by TEXT,
    PRIMARY KEY (tenant_id, library)
);
```

Two properties are enforced by the database, not by a route:

- **Only the operator publishes.** `library` is its own schema, so nothing grants the
  application role write access to it by default. The application role has `USAGE` and
  `SELECT`; a separate `NOLOGIN` role, `cleat_library_publisher`, has `INSERT` and
  `DELETE`, and nobody has `UPDATE`, so a member cannot change once published.
- **A member in use cannot be deleted.** The foreign key from `workflow_defs` to
  `library.members` is `ON DELETE RESTRICT`, and it holds across tenants even though
  row-level security hides other tenants' rows from the deleting session. That key is
  created `NOT VALID`, so `pg_constraint.convalidated` is false for it and that is not a
  gap: validating it scans `workflow_defs` under `FORCE ROW LEVEL SECURITY`, which fails
  for a migrating role that is not a superuser, every row that existed when it was added
  has `library` NULL (which a foreign key never checks), and every later insert, update
  and delete is checked.

`tenant_library_installs` has `tenant_id` and a row-level security policy like every
tenant table, and `admin.drop_tenant` removes it. The `library` tables have no
`tenant_id` and are shared by every tenant, so any tenant may install any published
library.

On SQL Server the same tables exist, with one difference worth knowing: the index that
backs the foreign key is **not** filtered, because with a filtered index every
`DELETE FROM library.members` fails to compile (Msg 8624).

### workflow_instances

The identity row of a workflow run. It holds the columns that belong to the run
itself, and almost nothing else: the state a run moves through lives on two
tables that share its `id`.

| Table | Holds |
|-------|-------|
| `workflow_instances` | `id`, `tenant_id`, `parent_close_policy`, `event_count`, `history_swept_at` |
| `workflow_leases` | who holds the run and when it wakes: `status`, `assigned_to`, `generation`, `heartbeat_at`, `next_wake_at`, `task_queue`, `priority`, the claim counters, the run limits, `parent_workflow_id`, `continued_from` |
| `workflow_payloads` | what the run read and wrote: `input`, `result`, `query_state`, `compaction_state`, the error columns, `trace_id`, `def_name`, `def_version`, `completed_at` |

Every foreign key to a run points at `workflow_instances(id)`, so a run's two
other rows go with it by `ON DELETE CASCADE`. The definition a run executes is
recorded on `workflow_payloads`, and the foreign key to `workflow_defs` is there
too, so a definition cannot be deleted while a run still uses it.

This is the shape a fresh 0.5.0 database is built with. A database from 0.4.0 has
the older, wide table and is refused rather than converted; see
`docs/operations/upgrading.md`.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_instances (
    id TEXT NOT NULL,
    parent_close_policy TEXT DEFAULT 'ABANDON',
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    event_count BIGINT NOT NULL DEFAULT 0,
    history_swept_at TIMESTAMPTZ,
    PRIMARY KEY (id)
);
```

**Selected columns.** The `CREATE TABLE` block above is the complete list and is
checked against a live database by `TestTheSchemaDocDescribesTheDatabaseWeShip`
(cleat#1093). This table is a curated subset: it exists for the per-column prose,
which cannot be generated, and a column's absence here means nobody has written
that prose yet — not that the column does not exist.

| Column | Type | Description |
|--------|------|-------------|
| `id` | TEXT | Unique workflow instance ID (UUID) |
| `def_name` | TEXT | References `workflow_defs.name` |
| `def_version` | INTEGER | References `workflow_defs.version` |
| `status` | TEXT | One of `ready`, `running`, `done`, `failed`, `dead_lettered`, `terminated`, `cancelled`, `terminating`. No `CHECK` constraint; see [Workflow lifecycle](../reference/workflow-lifecycle.md#the-statuses) — note there is no `completed` and no `suspended`. |
| `input` | JSONB | Workflow input arguments |
| `assigned_to` | TEXT | Worker ID currently claiming this instance |
| `heartbeat_at` | TIMESTAMPTZ | Last heartbeat from the claiming worker |
| `next_wake_at` | TIMESTAMPTZ | When to retry (sleep/suspend/resume deadline) |
| `result` | JSONB | Workflow result (if completed) |
| `error_msg` | TEXT | Error message (if failed) |
| `parent_workflow_id` | TEXT | Parent workflow for child workflows |
| `query_state` | JSONB | Queryable workflow state |
| `tenant_id` | UUID | The owning tenant. **This is how tenancy is stored** — there is no `namespace` column and never has been; the doc claimed one until cleat#1093. Row-level security policies key off this, and it is part of the foreign key into `workflow_defs`. |
| `sticky_worker_id` | TEXT | Preferred worker for cache locality |
| `trace_id` | TEXT | OpenTelemetry trace ID for observability |
| `parent_workflow_id` | TEXT | Exposed as `parent_workflow_id` on the API's workflow object since cleat#1103. The run that spawned this one; `NULL` for a run nobody spawned, and inherited through `ContinueAsNew` so a continuation of a child is still that parent's child. `GetChildCount` and `enforceParentClosePolicy` key off this column. **Not** `continued_from` below, which names the opposite relation — that row states the distinction from the other side. Written since children existed and readable by no client until #1103: the column was in no `GetWorkflowByID` SELECT on any dialect. |
| `continued_from` | TEXT | Exposed as `continued_from` on the API's workflow object, and followed by `GET /api/workflows/:id/terminal`. The run that continued into this one. `NULL` unless `ContinueAsNew` created this row, and `NULL` on every row written before the column existed (the migration that added it is folded into `migrations/postgres/001_schema.sql`). **Not** `parent_workflow_id`: a continuation is not a child, and `GetChildCount` and `enforceParentClosePolicy` both key off that column — see cleat#826 and the migration header. |
| `reclaim_count` | BIGINT | Exposed as `reclaim_count` on the API's workflow object. How many times `ReapStaleInstances` has taken this workflow back from a worker that stopped heartbeating. **Not a bound** — nothing compares it to a limit, deliberately: what reaches it is infrastructure (host OOM, node failure, deploy, SIGKILL) rather than workload, since a runaway guest is interrupted by the worker's own limits and fails terminally instead. **Not `generation`**, which counts *claims* — the ordinary suspend/resume path drives that column, and a workflow that completed successfully without ever being reclaimed has been measured at generation 12. `0` on every row written before migration 052; nothing is backfilled. See cleat#1008. |
| `completed_by` | TEXT | The worker that performed the terminal write, recorded at the moment the lease is surrendered. `assigned_to` is a LEASE and every terminal write clears it while fencing on it, so it is blank on every finished run and cannot answer "which worker ran this" after the fact. NULL for a run that reached a terminal state without ever being claimed, and for every row written before migration 074 — nothing is backfilled. A run terminated through its DEFER PHASE names the worker that ran the defer phase, not the body: that transition clears the lease deliberately, to fence the old owner out. See cleat#1118. |

**Indexes**:

- `idx_instances_claimable` on `(status, next_wake_at)` WHERE
  `status IN ('ready', 'terminating')` -- accelerates the worker poll loop.
  This is the most critical index for worker throughput. It was
  `idx_instances_ready`, filtered on `status = 'ready'` alone, until migration
  040: the claim now also picks up workflows running their defer phase
  (`docs/reference/workflow-lifecycle.md`), and a partial index is only usable
  when the query's predicate implies its filter.
- `idx_instances_heartbeat` on `(assigned_to)` WHERE `status = 'running'` --
  serves `HeartbeatBatchFenced`'s per-worker lookup. Carried `heartbeat_at`
  too until the heartbeat-index change (cleat#3245, folded into migrations/postgres/001_schema.sql by
  #3358); that column was never read by any query this
  index serves, and dropping it is one half of what makes a heartbeat
  UPDATE eligible to be HOT (see `idx_instances_stale` below, and
  cleat#3245/#3272/#3274 -- dropping only this one does nothing by itself).
- `idx_instances_stale` on `(status)` WHERE `status = 'running'` -- the
  reaper's `WHERE status='running' AND heartbeat_at < ...` predicate is a
  heap scan plus an in-memory sort as of the heartbeat-index change (cleat#3245), not an index range
  scan: `heartbeat_at` was deliberately dropped from this index too, as the
  other half of the same HOT-eligibility fix, trading a bounded,
  periodic reaper-sweep cost (tens of milliseconds, scales with the
  concurrently-running population, measured on cleat#3272) for every
  heartbeat avoiding two B-tree updates and a full-tuple WAL record.
- `idx_instances_sticky` on `(sticky_worker_id)` WHERE `sticky_worker_id IS NOT
  NULL` -- sticky worker fast path.

### event_history

Ordered list of every cleat call, sleep, signal, defer, and child workflow
event. This is the core of the replay mechanism.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE event_history (
    workflow_id TEXT NOT NULL,
    step INTEGER NOT NULL,
    service TEXT,
    operation TEXT,
    request TEXT,
    response TEXT,
    error TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    event_type TEXT NOT NULL DEFAULT 'call',
    duration_ms BIGINT,
    signal_names TEXT,
    timeout_ms BIGINT,
    signal_name TEXT,
    signal_payload TEXT,
    defer_description TEXT,
    defer_id TEXT,
    child_name TEXT,
    child_input TEXT,
    run_id TEXT,
    new_input TEXT,
    plugin_name TEXT,
    plugin_func TEXT,
    plugin_input TEXT,
    plugin_output TEXT,
    plugin_error TEXT,
    promise_name TEXT,
    promise_id TEXT,
    promise_result TEXT,
    promise_error TEXT,
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    payload JSONB,
    payload_encoding SMALLINT,
    checksum TEXT,
    thread_id TEXT NOT NULL DEFAULT 'main',
    local_step INTEGER NOT NULL DEFAULT 0,
    global_seq BIGINT NOT NULL DEFAULT 0,
    intent_at TIMESTAMPTZ,
    PRIMARY KEY (workflow_id, step)
);
```

The `event_type` column classifies each event. Supported types include:
`call`, `sleep`, `await_signals`, `signal_received`, `defer`,
`child_workflow`, `await_child`, `continue_as_new`, `heartbeat`,
`plugin_call`, `create_promise`, `await_promise`, `plugin_call_stream_chunk`,
`run_detached`, and others.

Events are appended in sequential order. During replay, the engine walks
events by `step` number, returning cached responses for completed calls and
executing real calls for the first uncompleted step.

### workflow_signals

External signals delivered to running workflows.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_signals (
    workflow_id TEXT NOT NULL,
    signal_name TEXT NOT NULL,
    payload JSONB NOT NULL DEFAULT '{}',
    delivered_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    id BIGSERIAL,
    caller TEXT,   -- cleat#4514: the caller document's text, sealed like payload; NULL = no caller
    PRIMARY KEY (id),
    FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE
);

CREATE INDEX idx_workflow_signals_queue
    ON workflow_signals (workflow_id, signal_name);
```

`caller` (cleat#4514) holds the authenticated caller as the TEXT of a JSON document (`{"sub":"..."}`), written at admission
by `DeliverSignalReceiptWithCaller` and sealed like `payload` when sensitive-payload encryption is on; NULL means no
caller, which is every row written before migration 018 and every plain `DeliverSignal`. `PollSignal` returns it as
`SignalDelivery.Caller`, and `engine/signaller.go`'s `deliverIfWaiting` copies it onto the `signal_received` history event
before the delivery is consumed (so the event, not the deleted row, is what a replay reads). MEASURED by
`engine/caller_poll_test.go`'s `TestPollCallerSignalRowReachesTheEvent` on a real PostgreSQL store. READ:
`engine/store_signals.go`, `engine/signaller.go`.

**The key is a surrogate id, not `(workflow_id, signal_name)`, and that is the
whole of the table's semantics.** A signal is a *delivery*, and a name is not an
identity: sending `approve` twice before the workflow consumes it produces two
rows, and a workflow that accumulates — a counter, one approval per reviewer, a
batch of items — receives both. The table was keyed on the name until 2026-09-05,
when the surrogate key above (now `migrations/postgres/001_schema.sql`) replaced
it, which made the second delivery overwrite the first with no error.

So the table is a FIFO queue per `(workflow_id, signal_name)`, ordered by `id`.
`delivered_at` cannot serve as the order: two deliveries in the same microsecond
tie, and the tie has to break identically on every read or a replay can see a
different signal than the original run did.

The engine checks for signals during `AwaitSignals` and `PollSignal`. Reading is
non-consuming; the await path removes the delivery in a separate call *after*
recording the `signal_received` event, so a crash in between re-delivers rather
than losing the signal. Signal delivery is recorded in `event_history` as
`signal_received` events for deterministic replay, and it is that record, not
the row, that makes a consumed signal replayable.

### Additional Tables

#### workflow_schedules

Cron-based recurring workflow execution. Created via `cleat schedule add` or
the REST API.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_schedules (
    name TEXT NOT NULL,
    def_name TEXT NOT NULL,
    entry_point TEXT NOT NULL DEFAULT '',
    cron_expression TEXT NOT NULL,
    input JSONB NOT NULL DEFAULT '{}',
    next_run_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_run_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    timezone TEXT NOT NULL DEFAULT 'UTC',
    misfire_policy TEXT NOT NULL DEFAULT 'catch_up',
    catch_up_limit INTEGER NOT NULL DEFAULT 60,
    overlap_policy TEXT NOT NULL DEFAULT 'allow',
    last_run_id TEXT,
    idempotency_key TEXT,
    request_digest TEXT,
    disabled_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, name)
);

CREATE UNIQUE INDEX uq_workflow_schedules_idempotency_key
    ON workflow_schedules (tenant_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;
```

**`enabled` is gone, and `disabled_at` is not a rename of it.** Migration 089 replaced the boolean
with the entity contract's timestamp (cleat#1702), and the polarity inverted on the way:
`enabled = true` meant live, `disabled_at IS NULL` means live. A read written against the old
column does not fail to compile against the new one if it goes through a generic "is this live?"
helper — it silently answers backwards, which is the hazard the contract exists to remove. The
scheduler's due-schedule scan and `admin.get_due_schedules()` both filter on `disabled_at IS NULL`,
and `idx_schedules_tenant_due` is partial on the same predicate (three columns on MySQL, which has
no partial indexes). Values backfilled by the conversion are an **upper bound**: the boolean
recorded that a schedule was disabled and never when.

**This is also the accepted API break.** `GET /api/schedules` no longer returns `"enabled": bool`;
it returns `"disabled_at"`, omitted entirely for a live schedule. `POST /api/schedules/{name}/enable`
and `/disable` are unchanged — they are the uniform surface the contract asks for, and they now
clear and stamp the timestamp respectively. Re-disabling keeps the original instant rather than
moving it.

`idempotency_key` and `request_digest` are what let `POST /api/schedules` tell a retry from a
genuine name collision (cleat#1495). They live on the schedule row rather than in
`idempotency_keys` because that table's `workflow_id` is `NOT NULL` and a schedule has no workflow
id — and because retention there is built for a run: cleat#1258 deletes a key with the workflow it
names and cleat#1264 expires it on `expires_at`, neither of which has an answer for a long-lived
schedule. On the row, the key lives exactly as long as the thing it created.

**The index is partial, and on SQL Server that is required rather than tidy.** A unique index there
treats NULLs as equal, so an unfiltered one would permit at most *one* keyless schedule per tenant
and refuse every create from a caller that never sent a key. PostgreSQL and MySQL do not collide
NULLs and would be correct either way; the filter is written on all three so the constraint means
the same thing everywhere. See `migrations/postgres/072`.

#### workflow_promises

Inter-workflow promise coordination (for cross-workflow data passing).

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_promises (
    workflow_id TEXT NOT NULL,
    promise_id TEXT NOT NULL,
    promise_name TEXT NOT NULL,
    priority INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'pending',
    result JSONB,
    error_msg TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at TIMESTAMPTZ,
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    PRIMARY KEY (workflow_id, promise_id),
    FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE
);
```

#### concurrency_keys

Per-key concurrency control for a key with **no registered queue behind it**: one row per
key, so exactly one workflow holds it at a time. It is a mutex, and the primary key is what
makes it one.

A key that names a live row in `queues` takes the semaphore path below instead, and this
table is not involved.

A row is held for as long as its workflow is non-terminal (cleat#1965), not until `expires_at`
passes -- a terminal commit deletes it immediately (`ReleaseWorkflowConcurrencyKeys`), and
`ReapExpiredConcurrencyKeys` sweeps any that survive a run going terminal without it, e.g. a
failed release. `expires_at` is a long (about a week) safety backstop for whatever that sweep
misses, not the release path: a parked run (sleeping, or waiting on a signal with no deadline)
sends no heartbeat and has no wake time to renew a shorter TTL from, so binding validity to
elapsed time at all made a long-lived run eventually stop counting against its own limit while
still alive. See `claimedKeyTTL`'s doc comment (`engine/concurrency_key_holder.go`) for the full
reasoning, including why renewal-on-activity was rejected.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE concurrency_keys (
    key_hash BYTEA NOT NULL,
    key_text TEXT NOT NULL,
    workflow_id TEXT NOT NULL,
    acquired_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    PRIMARY KEY (key_hash),
    FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE
);
```

#### queues

A **declared** concurrency limit, registered by an operator with `cleatctl queue create`.
A workflow joins it by setting its `concurrency_key` to the queue's name; at most
`concurrency_limit` of them are claimed at once and the rest **wait**, then are claimed as
slots free. Work past the limit is deferred, never rejected.

Registration is explicit, not implicit-on-first-use: a name exists before anything starts
against it, so capacity is never conjured by whichever run happened to start first.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE queues (
    tenant_id            UUID NOT NULL REFERENCES admin.tenants(tenant_id) ON DELETE CASCADE,
    name                 TEXT NOT NULL,
    concurrency_limit    INTEGER NOT NULL,
    rate_limit           INTEGER,
    rate_period_seconds  INTEGER,
    worker_concurrency   INTEGER,
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    disabled_at          TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, name)
);
```

`disabled_at` follows the [entity contract](../reference/entity-lifecycle.md), and retiring a
queue **does not stop its work** — every claim joins this table with
`AND q.disabled_at IS NULL`, so a disabled queue reads as unregistered and its key falls back
to the `concurrency_keys` mutex, N=1 rather than 0. That page explains why that is the right
direction.

`rate_limit` / `rate_period_seconds` are an independent admission control, set together or left
both NULL (unlimited) — a queue can be concurrency-limited, rate-limited, both, or neither. See
`queue_rate_tokens` below for the counter this pair drives.

`worker_concurrency` is a third, independent control (cleat#1917): a PER-WORKER cap, NULL meaning
none. Unlike `concurrency_limit`, which bounds the queue's total across every worker,
`worker_concurrency` bounds how many of the queue's holders ONE worker process may own at once —
DBOS parity, and a per-tenant cap rather than hardware protection: a worker serving two tenants,
each capped at 1 on a queue of the same name, may run one of each at the same time. When set, it
must be between 1 and the queue's own `concurrency_limit` (a cap above the global limit could
never bind). See `queue_holders.worker_id` below for what it counts.

#### queue_holders

One row per admitted holder — the semaphore `concurrency_keys` cannot be, since its primary
key admits only one row per key. Transient, and shaped like `concurrency_keys` rather than
like `queues`: a terminal commit frees the slot, held for as long as the run is non-terminal
rather than until `expires_at` passes (cleat#1965) -- see `concurrency_keys` above for the full
reasoning, which applies here identically.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE queue_holders (
    tenant_id    UUID NOT NULL,
    queue_name   TEXT NOT NULL,
    workflow_id  TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
    expires_at   TIMESTAMPTZ NOT NULL,
    worker_id    TEXT,
    PRIMARY KEY (tenant_id, queue_name, workflow_id)
);
```

Counting holders cannot be decided by one statement's snapshot — two concurrent claims would
each read one slot free and both insert — so the claim locks the `queues` row for the key
(in sorted name order, against deadlock across multi-key claims) and counts under that lock.

`worker_id` (cleat#1917) is the claiming worker's id, nullable because a holder written before
this column existed carries none — such a row counts toward no worker's cap until its run goes
terminal and it is released. A holder's count is per `worker_id`, and includes a PARKED run
(`assigned_to = NULL, status = 'ready'`, `ReleaseWorkflow`) — a sleeping workflow still occupies
its slot, matching DBOS's own parity fixture, for as long as it stays non-terminal (cleat#1965),
not merely until `expires_at` passes. When a parked run wakes and a different worker claims it,
this column MOVES to that worker (an `UPDATE`, not a new row) and that worker's cap applies from
then on.

#### queue_rate_tokens

One row per admission through a rate-limited queue, holding `expires_at` rather than an
admission timestamp: "how many admissions fall inside the trailing window right now" and
"which rows have aged out and can be reaped" are the same question asked twice, and
`expires_at` answers both with one comparison against `now()`.

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE queue_rate_tokens (
    tenant_id    UUID NOT NULL REFERENCES admin.tenants(tenant_id) ON DELETE CASCADE,
    queue_name   TEXT NOT NULL,
    workflow_id  TEXT NOT NULL,
    expires_at   TIMESTAMPTZ NOT NULL
);
```

Unlike `queue_holders`, `workflow_id` carries no foreign key here: a rate token's relevance ends
`rate_period_seconds` after admission, which is unrelated to how long completed workflow rows are
retained. A foreign key to `workflow_instances` would let a short retention window silently delete
rate-limiting evidence out from under an in-progress window, undercounting admissions and letting
a burst through the limiter should have caught. `workflow_id` is carried for diagnostics only.

#### workflow_update_requests

Update handler requests (in-flight workflow mutations).

```sql
-- ILLUSTRATION: table shape managed by the migrations.
CREATE TABLE workflow_update_requests (
    workflow_id TEXT NOT NULL,
    request_id TEXT NOT NULL,   -- the row's identity; update_name is NOT unique
    update_name TEXT NOT NULL,
    tenant_id UUID NOT NULL DEFAULT '00000000-0000-0000-0000-000000000000',
    priority INTEGER NOT NULL DEFAULT 0,
    payload JSONB NOT NULL DEFAULT '{}',
    promise_id TEXT,
    status TEXT NOT NULL DEFAULT 'pending',
    result JSONB,
    error_msg TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at TIMESTAMPTZ,
    caller TEXT,   -- cleat#4514: the caller document's text, sealed like payload; NULL = no caller
    PRIMARY KEY (workflow_id, request_id),
    FOREIGN KEY (workflow_id) REFERENCES workflow_instances(id) ON DELETE CASCADE
);
```

`caller` (cleat#4514) holds the authenticated caller as the TEXT of a JSON document, written at admission by
`CreateUpdateRequestWithCaller` and sealed like `payload` when sensitive-payload encryption is on; NULL means no caller.
`GetPendingUpdateRequests` returns it as `UpdateRequestInfo.Caller`, and `engine/updater.go` copies it onto the
`update_received` history event before the handler runs. MEASURED by `engine/caller_poll_test.go`'s
`TestPollCallerUpdateRowReachesTheEvent` on a real PostgreSQL store. READ: `engine/store_promises.go`, `engine/updater.go`.

The key was `(workflow_id, update_name)` until cleat#1416. Because completion is
an `UPDATE … SET status = 'completed'` rather than a delete, that key consumed a
name for the life of the workflow — a workflow could accept each update name
exactly once. `request_id` is generated by the engine and is what
`CompleteUpdateRequest` addresses; `update_name` is now a label that several
rows of one workflow may share.

## Key Indexes Summary

| Index | Table | Purpose | Uniqueness |
|-------|-------|---------|------------|
| `idx_leases_claimable` | `workflow_leases` | Worker poll loop: find runnable instances (`ready` and `terminating`) | Non-unique, partial |
| `idx_leases_heartbeat` | `workflow_leases` | Heartbeat monitoring | Non-unique, partial |
| `idx_leases_stale` | `workflow_leases` | Reaper: stale heartbeat detection | Non-unique, partial |
| `idx_leases_sticky` | `workflow_leases` | Sticky worker fast path | Non-unique, partial |
| `idx_leases_concurrency_key` | `workflow_leases` | Claim path: skip a run whose concurrency key is held | Non-unique, partial |
| `idx_defs_active` | `workflow_defs` | Latest-version lookup | Non-unique |
| `idx_defs_library` | `workflow_defs` | The foreign key to `library.members`: finds the rows that reference a member when it is deleted | Non-unique, partial (`library IS NOT NULL`) |
| `idx_promises_status` | `workflow_promises` | Promise resolution lookup | Non-unique |
| `idx_concurrency_keys_workflow` | `concurrency_keys` | Key-to-workflow lookup | Non-unique |
| `idx_update_requests_pending` | `workflow_update_requests` | Pending update lookup | Non-unique |

## Migration Strategy

### Current State

Migrations are **automated, and applied as a deploy step**. Every migration ships
inside the `cleat-worker` binary (an embedded `migrations.FS`; cleat#1968) and is
applied by `cleat-worker --migrate-only`, which exits when it is done. A normal
worker start **does not migrate**: it verifies the schema and refuses if the
binary ships a migration the database has not applied (cleat#2117).
`--migrate-on-start` is the opt-in for a single node with no deploy step.

> Corrected 2026-10-03 (cleat#2995). This read *"Schema migrations are currently
> **manual**. There is no automated migration tool. Changes are applied by
> running `migrations/postgres/*.sql`"* — which **contradicted the Future Plans
> bullet directly below it**, the one saying auto-migration *"shipped, and then
> made a deploy step (cleat#2117)"*. It also named the one method that does not
> work: a `psql -f migrations/postgres/*.sql` loop builds the tables but never
> writes `schema_migrations`, so a worker started against the result reports the
> database as never migrated. And unlike the embedded copy, it needs a checkout.

### Future Plans

- **Auto-migration** at worker startup: shipped, and then made a deploy step
  (cleat#2117). `cleat-worker --migrate-only` applies pending migrations and exits;
  a normal start verifies the schema and refuses if it is behind; `--migrate-on-start`
  is the opt-in for a single node. See `docs/operations/upgrading.md`.
- **Versioned migrations**: each migration will be a numbered SQL file in a
  `migrations/` directory with an up/down pair.
- **Plugin migrations**: plugins implementing `plugin.HasMigrations` can
  register their own migrations, which are applied during plugin initialization
  in dependency order.

## Connection Management

The worker uses Go's `database/sql` connection pool:

```go
db.SetMaxOpenConns(concurrency + 5)   // Allow headroom for heartbeats, etc.
db.SetMaxIdleConns(5)
db.SetConnMaxLifetime(5 * time.Minute)
```

This is the **core** pool only. A worker also opens a plugin pool
(`--max-plugin-connections`, default 10) and an adaptive-flusher pool
(`--batch-flush-max-connections`, default 50 and **default-on**, PostgreSQL only), plus a
per-shard pool when sharding is configured and a pool per tenant under
`--tenant-isolation=role`. A default single-node worker opens 75, not 15 —
`docs/operations/tuning.md` has the table and the gates. cleat#1470.

### Sharded Deployments

For multi-tenant deployments, the worker supports sharded databases. Each
shard has its own connection string and tenant assignment. The sharded store
dispatches workflow operations to the correct shard by tenant ID. See
`engine/sharded_store.go` and `cmd/cleat-worker/main.go` for
implementation details.

---

## Cross-Database Type Mappings

> Corrected 2026-08-09: this section and the tables below said "SQL Server
> 2017+" in 8 places (`grep -c 2017 docs/explanation/postgresql-schema.md`
> before the fix). `tiers.yaml`'s `dialect_versions` states `mssql: ">=2022"`
> -- tested against the digest pinned in `tier1-gate.yml`. There is no CI
> matrix over database versions for any dialect; each is pinned to exactly
> one, so 2022+ is a claim about what is verified, not a floor below which
> things are known to break.

The project now supports three database backends: PostgreSQL 16+, MySQL 8.0+, and
SQL Server 2022+. This section documents how types and SQL patterns map between
them.

### Data Type Mapping

| PostgreSQL | MySQL 8.0+ | SQL Server 2022+ | Notes |
|---|---|---|---|
| `UUID` | `CHAR(36)` | `UNIQUEIDENTIFIER` | UUIDs generated in Go via `uuid.New()`. PostgreSQL can also use `gen_random_uuid()`; MSSQL can use `NEWID()`. |
| `TEXT` (PK or small column) | `VARCHAR(255)` | `NVARCHAR(64)` / `NVARCHAR(255)` | MySQL requires `VARCHAR` (not `TEXT`) for primary keys. MSSQL uses `NVARCHAR(64)` for UUID IDs, `NVARCHAR(255)` for names. |
| `TEXT` (data column) | `TEXT` | `NVARCHAR(MAX)` | |
| `JSONB` | `JSON` | `NVARCHAR(MAX)` + `ISJSON` check | MySQL `JSON` is not binary-optimized like PostgreSQL `JSONB`. MSSQL enforces JSON via `CHECK (ISJSON(col) = 1)` constraints. |
| `BYTEA` | `LONGBLOB` | `VARBINARY(MAX)` | |
| `BYTEA` (hash/fixed-size) | `VARBINARY(64)` | `VARBINARY(32)` | SHA-256 hash keys use `BYTEA` in PG, `VARBINARY(64)` in MySQL, `VARBINARY(32)` in MSSQL. |
| `TIMESTAMPTZ` | `TIMESTAMP(6)` | `DATETIMEOFFSET` | MySQL stores UTC without timezone awareness. PostgreSQL and MSSQL preserve timezone offset. |
| `BOOLEAN` | `TINYINT(1)` | `BIT` | MySQL uses `0`/`1` integers; MSSQL uses `0`/`1` bits. |
| `TEXT[]` | `JSON` (array) | `NVARCHAR(MAX)` (JSON array) | No native array type in MySQL or MSSQL. Stored as JSON arrays (e.g., `'["place_order","cancel_order"]'`). |
| `INTEGER` | `INTEGER` | `INT` | Identical semantics across all three. |
| `BIGINT` | `BIGINT` | `BIGINT` | Identical semantics across all three. |
| `DOUBLE PRECISION` | `DOUBLE` | `FLOAT(53)` | Not currently used in migration files, but listed for completeness. |
| `SERIAL` | `INT AUTO_INCREMENT` | `INT IDENTITY(1,1)` | Not currently used — all primary keys are application-generated UUIDs or composite keys. |
| `BIGSERIAL` | `BIGINT AUTO_INCREMENT` | `BIGINT IDENTITY(1,1)` | Not currently used — all primary keys are application-generated UUIDs or composite keys. |

### Default Value Differences

| PostgreSQL | MySQL 8.0+ | SQL Server 2022+ |
|---|---|---|
| `now()` | `NOW(6)` | `SYSUTCDATETIME()` |
| `gen_random_uuid()` | Go-side `uuid.New().String()` | `NEWID()` or Go-side |
| `now() + INTERVAL '7 days'` | `NOW(6) + INTERVAL 7 DAY` | `DATEADD(DAY, 7, SYSUTCDATETIME())` |
| `'{}'::jsonb` | `('{}')` | `'{}'` with `ISJSON` constraints |
| `'{}'::text[]` | `('[]')` | `'[]'` |

### Key SQL Translation Table

| Operation | PostgreSQL | MySQL 8.0+ | SQL Server 2022+ |
|---|---|---|---|
| Claim (skip locked) | `SELECT ... FOR UPDATE SKIP LOCKED` | `SELECT ... FOR UPDATE SKIP LOCKED` | `UPDATE ... SET ... OUTPUT INSERTED.* WHERE id IN (SELECT id FROM ... WITH (READPAST, UPDLOCK, ROWLOCK) ... OFFSET 0 ROWS FETCH NEXT N ROWS ONLY)` |
| Upsert (no-op on conflict) | `INSERT ... ON CONFLICT DO NOTHING` | `INSERT IGNORE` | `INSERT ... SELECT ... WHERE NOT EXISTS (SELECT 1 FROM ...)` |
| Upsert (update on conflict) | `INSERT ... ON CONFLICT DO UPDATE SET ...` | `INSERT ... ON DUPLICATE KEY UPDATE ...` | `MERGE target AS t USING source AS s ON ... WHEN MATCHED THEN UPDATE ... WHEN NOT MATCHED THEN INSERT ...` |
| Return inserted/updated ID | `RETURNING id` | App-generated UUID (two-step: SELECT...FOR UPDATE then UPDATE) [1] | `OUTPUT INSERTED.id` |
| Case-insensitive match | `ILIKE` | `LOWER(col) LIKE LOWER(?)` | `LOWER(col) LIKE LOWER(?)` |
| JSON field access | `col->>'field'` | `JSON_EXTRACT(col, '$.field')` | `JSON_VALUE(col, '$.field')` |
| Hash function | `digest('sha256', ...)` (pgcrypto extension) | Go-side `sha256.Sum256()` | `HASHBYTES('SHA2_256', ...)` (native) or Go-side |
| UUID generation | `gen_random_uuid()` | Go-side `uuid.New()` | `NEWID()` or Go-side |
| Pagination | `LIMIT ? OFFSET ?` | `LIMIT ? OFFSET ?` | `OFFSET ? ROWS FETCH NEXT ? ROWS ONLY` |
| Create if not exists | `CREATE TABLE IF NOT EXISTS` | `CREATE TABLE IF NOT EXISTS` | `IF NOT EXISTS (SELECT 1 FROM sys.objects WHERE ...) CREATE TABLE` |
| Add column if not exists | `ALTER TABLE ... ADD COLUMN IF NOT EXISTS` | `ALTER TABLE ... ADD COLUMN` (with manual check) | `IF NOT EXISTS (SELECT 1 FROM sys.columns WHERE ...) ALTER TABLE ... ADD` |
| Drop index if exists | `DROP INDEX IF EXISTS` | `DROP INDEX ... ON ...` (no IF EXISTS) | `IF EXISTS (SELECT 1 FROM sys.indexes WHERE ...) DROP INDEX` |
| Drop column if exists | `ALTER TABLE ... DROP COLUMN IF EXISTS` | Manual existence check | `IF EXISTS (SELECT 1 FROM sys.columns WHERE ...) ALTER TABLE ... DROP COLUMN` |
| Make column NOT NULL | `ALTER TABLE ... ALTER COLUMN ... SET NOT NULL` | `ALTER TABLE ... MODIFY COLUMN ... NOT NULL` | `ALTER TABLE ... ALTER COLUMN ... NOT NULL` |
| Duplicate key detection | `ON CONFLICT` (no separate check) | Error code 1062 check in Go (`isDuplicateKeyError`) | Error code 2627 check in Go |

**Footnotes**:

1. MySQL does not support `UPDATE ... RETURNING`. The claim pattern uses a two-step
   approach: (a) `SELECT id ... FOR UPDATE SKIP LOCKED`, then (b) `UPDATE ... WHERE id IN (...)`.
   See `engine/mysql_store.go`.

### Index Differences

| Feature | PostgreSQL 16+ | MySQL 8.0+ | SQL Server 2022+ |
|---|---|---|---|
| Partial indexes (WHERE clause) | Yes | **No** — partial indexes are omitted; application code adds the filter to queries | Yes — filtered indexes with deterministic predicates only |
| Covering indexes (INCLUDE) | Yes (11+) | **No** — columns must be in the index key | Yes |
| JSON indexes | GIN index on `JSONB` column | Generated column + index (can't index `JSON` directly) | Computed column + index (can't index `NVARCHAR(MAX)` JSON directly) |
| DESC in index | Supported | Ignored (direction does not affect B-tree in InnoDB) | Supported |
| Unique constraints on nullable columns | Multiple NULLs allowed | Multiple NULLs allowed (InnoDB) | Only one NULL allowed (historically; `CREATE UNIQUE INDEX ... WHERE col IS NOT NULL` can work around) |

**Index Migration Notes**:

- PostgreSQL partial indexes (e.g., `WHERE status = 'ready'`) are **omitted** in
  MySQL. The application layer (`mysql_store.go`) adds the filter condition
  directly in queries.
- Indexes on `UUID`/`CHAR(36)` columns use the full column width in MySQL
  (no prefix length needed for `CHAR`).
- MSSQL filtered indexes cannot use non-deterministic functions like
  `SYSUTCDATETIME()` in the predicate. Expiration-cleanup queries use a regular
  index and filter at query time instead.

### Row-Level Security Comparison

| Aspect | PostgreSQL | MySQL 8.0+ | SQL Server 2022+ |
|---|---|---|---|
| Mechanism | `CREATE POLICY ... FOR ALL USING (tenant_id = current_setting('cleat.tenant_id')::uuid)` | Not available — application-layer `WHERE tenant_id = ?` on every query | `CREATE SECURITY POLICY ... ADD FILTER PREDICATE dbo.fn_tenant_filter() ON dbo.<table>` |
| Session context | `current_setting('cleat.tenant_id', true)` | N/A | `SESSION_CONTEXT(N'tenant_id')` |
| Predicate function | Inline policy expression | N/A | Inline TVF returning `1` when `SESSION_CONTEXT` matches |
| Bypass | Superuser — unconditionally, and `FORCE ROW LEVEL SECURITY` does not close it (that closes the separate *table owner* exemption; see the `cleat_app` role) | N/A | **None by default.** Since migration 075 the shipped `fn_tenant_filter` is `@tenant_id = CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER)` and names no role at all; sysadmin gets no exemption either. An `IS_ROLEMEMBER(N'cleat_admin')` form exists and must be opted into. |
| Fail-closed | **On reads.** NULL context returns no rows | Yes (queries without tenant filter return no rows for other tenants) | **On reads.** Unset context returns no rows — and accepts a write, see below |
| Block predicates | Not implemented (filter only) | N/A | **Not implemented (filter only).** `grep -c 'BLOCK PREDICATE' migrations/mssql/*.sql` → 0, against `ADD FILTER PREDICATE` in 8 files. |

**Both dialects are filter-only, and the consequence is on the WRITE side.** A
filter predicate makes a row invisible; it does not refuse one. So on SQL Server a
connection whose `SESSION_CONTEXT` is unset can `INSERT` a row carrying any
`tenant_id`, the write succeeds, and the row is then invisible to every
subsequent read — *including the connection that wrote it*, and including the
blanket `DELETE` that would otherwise remove it. Measured 2026-09-16 on a
database built from the shipped migrations:

```
physical=1 visible=0   -- sys.dm_db_partition_stats vs SELECT COUNT(*)
```

That matters twice over. It is a write-side isolation gap wherever a connection
reaches the database without tenant context — the engine's own pools re-apply it
on every recycle (`tenantSessionConn.ResetSession`), and a plain `sql.Open` pool
does not. And it is a *diagnostic* trap: an invisible row is indistinguishable
from a deleted one, so "the row was not there" has a second cause with nobody to
blame for it. See cleat#982.

The row this table used to carry here said SQL Server had block predicates and
"prevents INSERT/UPDATE of wrong-tenant rows". It never shipped one; the cell
also misspelled the statement (`ADD BLOCK PRECATE`), which is the tell that the
line was written rather than run.

### Checking Type Equivalents in Migrations

Each backend maintains a parallel set of migration files in:

```
migrations/postgres/     -- Canonical PostgreSQL DDL
migrations/mysql/        -- MySQL 8.0+ port (with MySQL differences documented in comments)
migrations/mssql/        -- SQL Server 2022+ / Azure SQL port (T-SQL)
```

Each MySQL migration file includes a comment block at the top documenting all
MySQL-specific deviations from the PostgreSQL original. For example, from
`migrations/mysql/001_initial_schema.sql`:

```sql
-- MySQL differences from PostgreSQL:
--   - TEXT columns used as primary keys are VARCHAR(255)
--   - JSONB becomes JSON
--   - BYTEA becomes LONGBLOB
--   - TIMESTAMPTZ becomes TIMESTAMP(6) (stored as UTC, no timezone)
--   - BOOLEAN becomes TINYINT(1)
--   - Partial indexes (WHERE clause) are omitted
--   - TEXT[] becomes JSON (stored as JSON array)
```

The Go store implementations that translate queries for each backend are at:

- `engine/store.go` — common interface and shared logic
- `engine/mysql_store.go` — MySQL query translations
- `engine/mssql_store.go` — MSSQL query translations


## Which role to connect as

**Do not point `--db` at a superuser.** Tenant isolation depends on it.

Every tenant-scoped table has row-level security enabled and `FORCE`d
(`001_schema.sql`), and the **plain** workflow listing and count are scoped by
those policies alone — that is where a connection exempt from them shows it,
because a plain list returns every tenant's rows. `GetWorkflowByID`
(`engine/db.go`) and the published-state filter also name their tenant in the
SQL, so they do not depend on the policy for that boundary. PostgreSQL never
applies row-level security to a superuser, and there is no setting that changes
that: a superuser connection returns every tenant's data from the plain listing
and count, and is exempt from the policies everywhere else too.

The schema baseline creates the role to use instead: `cleat_app`, which owns
nothing, has no DDL rights, and is `NOSUPERUSER NOBYPASSRLS`. Ownership matters
as much as superuser here — an owner is exempt from its own policies unless
`FORCE` is set, so a role that owns nothing is subject to them unconditionally,
rather than depending on a flag a later change could clear.

The role is created `NOLOGIN` and without a password: a credential does not
belong in a file that is committed, mounted into containers, and re-applied by
every worker at boot. Give it one at deploy time:

```sql
ALTER ROLE cleat_app LOGIN PASSWORD '...';
```

`deploy/postgres/900-app-role.sh` does this for `docker-compose.cluster.yml`
from `CLEAT_APP_PASSWORD`, and refuses to proceed if that variable is unset —
so a missing password fails the deployment rather than quietly leaving the
cluster on a superuser connection.

Migrations still need DDL rights, so workers take two DSNs:

```
--db=postgres://cleat_app:...@host:5432/cleat        # runtime, unprivileged
--migrate-db=postgres://owner:...@host:5432/cleat    # schema only
```

`--migrate-db` defaults to `--db`, so a deployment that has not been split
keeps working as before.

### The startup check

On PostgreSQL the worker verifies at boot that its runtime connection really is
subject to the policies, and reports every reason it is not — superuser,
`BYPASSRLS`, row-level security switched off on a table that has policies, or
ownership without `FORCE`. It also reports a database with no policies at all,
which would otherwise pass every other check while isolating nothing.

`--rls-check` controls what happens next:

| Value | Behaviour |
|---|---|
| `auto` (default) | Refuse to start when `--require-auth` is set; warn otherwise |
| `require` | Always refuse to start |
| `off` | Skip the warning |

`auto` refuses because `--require-auth` defaults to true; it only warns on a worker started with
`--require-auth=false`, and `off` stays silent. **Neither lifts the refusal that applies whenever the
database holds more than one tenant** (cleat#3772, owner decision D82): a worker whose connection is
not subject to the policies (any reason the check reports) will not start if `admin.tenants` has more
than one row, suspended tenants counted and dropped ones not. With one tenant there is nothing to keep
apart, so the single-tenant laptop configuration in the tutorial still starts. A worker on that
connection also refuses `POST /api/admin/tenants` for a second tenant (409, with the same message),
since that route creates the tenant inside the process that would then serve it; use a worker
connected as `cleat_app`. `cleat-worker --create-tenant` is an administrative command with an owner
DSN as its documented input and is **not** refused: it creates the tenant and prints a warning (exit status
unchanged) that workers already serving this database on a bypassing role are serving more than one
tenant until they restart, and the next start on that DSN is what refuses. **A second tenant that appears after startup now stops a running worker** (cleat#3773): at the top of every dispatch tick, before capacity gating and before any claim path is chosen, a worker that recorded at startup that its connection bypasses the policies counts the tenants and, if there is more than one, logs the same refusal message and exits. **The count is the startup one** — every row of `admin.tenants`, suspended tenants included — because suspension stops *starts*, not reads, and on a bypassing connection a suspended tenant's rows are still readable; a smaller predicate here would be a database a restarted worker refuses and a running one keeps serving. It runs where it cannot be skipped: the claim path is only reached with free capacity and not at all under `--claim-across-tenants=false`. The cost is one count query per tick, paid only on a connection that bypasses the policies; a worker on a role subject to them issues nothing. Two limits. The window is bounded by the tick rather than instant — up to about 500 ms while the worker is finding work, about 3 s once it has backed off idle on the per-tick backoff, and up to `--idle-pass-period` (30 s by default) once an idle worker that claims across tenants has completed its passes (cleat#3552) — so a request naming another tenant inside it is not covered. And the bypass verdict is the one the **startup** check recorded, not one re-read on each tick, so a role that gains `BYPASSRLS` while the worker is running is not noticed; the opposite direction is safe, because a worker that started on a bypassing role and then had the attribute revoked still stops (fail-closed). Direct SQL, `--create-tenant` and any other path that adds a row to `admin.tenants` are all covered the same way. PostgreSQL only: SQL Server's policy applies to every principal, and
MySQL is tenant-per-database and single-tenant. On a connection that bypasses the policies, the
statements that read a workflow definition are scoped to the store's tenant in the SQL itself
(cleat#3740), as they are on SQL Server and MySQL, so two tenants that hold the same workflow
name and version do not read each other's. Before that, those reads relied on the policies
alone and, on such a connection, answered from whichever tenant's row came first: a run could
execute another tenant's module.

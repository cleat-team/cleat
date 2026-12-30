# Audit log: the hash chain and how to verify it

READ (`plugins/auditlog/middleware.go`): the `audit-log` plugin records retained API requests in `audit_events`: who, what,
when, from where, and the status returned. Since cleat#2047 each tenant's rows also form a
**hash chain**, so an edit to a row, or a row removed from the middle or the end, can be
detected afterwards. Since cleat#4543 each tenant has **two** chains, one for HTTP requests
and one for a workflow's own events: see [The chain](#the-chain).

This page says what that does and does not establish. Read the second half before you
describe the log to an auditor.

## What is recorded

READ (`plugins/auditlog/middleware.go`): requests reaching the middleware are recorded except eligible
successful reads (see *Read logging* below) and **the infrastructure probes**: `/healthz`, `/livez`, `/readyz` and
`/metrics` (the paths answered without authentication, so kubelets, load balancers and scrapers can poll them). They
would be most of the log, and each row costs a chain append. The list is fixed and not configurable, and it is the
same list that is exempt from authentication. `GET /api/admin/health` needs a credential and is recorded.

`method`, `path`, `status_code`, `user_id` (on a request row, who authenticated the request: `key:<key id>`
for a tenant API key, `operator:<key id>` for an operator key, the signed-in user's email for an OAuth
session, and empty on a route that needs no credential; on a `record_event` row, the calling workflow's id.
See *Attribution* below), `ip_address`, `user_agent`, `duration_ms` and `timestamp`, plus the chain columns
`seq`, `prev_hash` and `row_hash`. `metadata` was always `{}` before cleat#2534; see
*Recording from a workflow* below for the first thing that writes anything else there (sealed under `--encrypt-sensitive-payloads`, cleat#4550). Two HTTP routes
also write a document there: the operator route `POST /api/admin/tenants/{tenant}/recovery-key`,
`GET /api/workflows/changes` (see the [change feed](change-feed.md)), which does so for a tenant's own request,
and the two request routes `POST /api/workflows/{id}/signal` and `POST /api/workflows/{id}/update/{name}`,
which note the request id their history event can be joined on (see *Attribution* below).

## Read logging: the level and the operator's floor

**READ (`plugins/auditlog/middleware.go`):** after the handler, a request is skipped only
when it is not an operator request, has a tenant and a subject set by an authentication
step (`auth.SubjectFromContext`), uses `GET` or `HEAD`, answers 2xx or 3xx, and resolves
to `writes_only`. Operators, writes (including read-like `POST`s), refusals and
unauthenticated requests reaching this middleware are recorded, including requests
that only name a tenant through a header. Core-auth refusals write no row because
they occur before plugin middleware. The `501` refusal with reason
`role_provisioning_unsupported` for an authorized operator's
`POST /api/admin/tenants` under `--tenant-isolation=role` also occurs before plugin
middleware and writes no access audit row. Configured role provisioning reaches
the audit middleware. A committed create is attributed to its tenant, while a
configured failure has no tenant target. See *Attribution* below.

**A `writes_only` tenant's successful reads are not in the log.** READ (the same
post-handler decision): skipped requests spend no queue slot and discard metadata
noted by the handler. No skipped-read counter is exposed: the plugin environment
only offers the events-lost hook, which is not a policy-skip metric.

**READ (authentication context accessors): known limit.** The subject and tenant
checks do not prove both were established by the same authentication step. Hosts
combining optional authentication, a header tenant resolver and a session subject
must account for that composition; the default required-auth key path sets both.
READ (`responseWriter`): the first write or flush fixes the status, so an error
after a successful flush is still treated as a successful read. READ (`Middleware`):
a handler panic exits before enqueue; this middleware adds no panic recovery.

- **READ (`engine/tenant_policy.go`, `plugins/auditlog/read_level.go`):** the levels are
  `all` and `writes_only`. An unset tenant value resolves to `all`. The effective level
  is the more logging of the tenant's value and the operator's floor (`all` is higher).
  `writes_only` enables the successful-read exception above.
- **READ (`migrations/postgres/022_a_tenant_policy_and_the_operator_bounds_exist_and_read_as_unset.sql`,
  MySQL migration 019, SQL Server migration 028):** `tenant_policy_bounds` holds one
  database-wide floor, seeded `writes_only`, with a CHECK allowing only these two levels.
  PostgreSQL and SQL Server deny direct application-role writes; MySQL table privileges
  are the operator's responsibility (its migration adds no privilege restriction).
- **READ (`cmd/cleatctl/setpolicybounds.go`):** an operator using the database DSN sets it
  with `cleatctl set-policy-bounds --audit-read-floor all` (or `writes_only`). This command
  prints the resulting bounds. It does not rewrite tenant values.
- **READ (`cmd/cleat-worker/api_tenant_policy.go`):** the tenant's `audit_read_logging` is
  available through `GET/PUT /api/tenant/policy`. A write below the freshly read floor
  returns HTTP 400 naming the floor (`audit_read_logging is below audit_read_floor all`),
  without changing the row; it is refused rather than clamped.
- **READ (`plugin.Environment.ReadAuditLevels`, `cmd/cleat-worker/plugin_read_levels.go`,
  `plugins/auditlog/read_level.go`):** the host reads through the requested tenant's store.
  No reader, a read error or an unknown value resolves to `all`. Errors cache `all` for
  both the tenant and the shared floor, temporarily raising other cached tenants to `all`.
  Configuration is not a fallback for the floor.
- **UNMEASURED (design section 5.4):** the chosen cache TTL is 30 seconds, a proposal rather
  than a performance measurement. READ (`read_level.go`): a policy change takes effect
  within one TTL. Tenant entries and one shared floor expire at that TTL; a miss refreshes both and each lookup combines them.
  Lookup cost and the effect on `buffer_full` remain UNMEASURED; measuring them
  needs a middleware benchmark. Entries are retained for the process lifetime, one per tenant
  looked up (READ: `readLevelCache.tenants`); an unbounded tenant set grows without bound.
- **READ (`engine/tenant_policy.go`, `cmd/cleat-worker/plugin_read_levels.go`):** sharded
  stores have no bounds reader, so they resolve to `all` and cannot enforce this floor
  through resolution yet. **READ (`engine/mysql_store.go`):** MySQL uses a database per
  tenant. The operator must set identical floors in **each tenant database** the worker
  serves, using each database's DSN. The plugin's base database is not their floor source.
  The shared cache assumes one consistent operator floor across those databases.

## What is not recorded: the worker's own maintenance

The log records two things: an API request, and a workflow's own `record_event` call. **The loops a worker runs
on its own schedule are neither, and write no audit event**, for any tenant: the stale-run reaper, the heartbeat,
the concurrency-key reaper, defer-phase expiry, compaction, memory-sample cleanup, the metrics sweep, the rotating
claim and cron, and **retention**. Their record is the worker's log and its metrics.

This is deliberate. These loops visit every tenant on every tick, so a row each would be most of the chain, and
every row costs an append under the tenant's head lock that the request path shares. It is the same reason the
infrastructure probes are exempt.

**Retention is the one to read twice.** READ (`cmd/cleat-worker/retention_policy.go`):
workflow sweeps use per-tenant windows and write no audit event; the tenant gets no
record through a tenant-facing API that a sweep ran or what it removed. An
operator-readable cutoff record exists and is not tamper-evident; see
[What a sweep records](../operations/workflow-retention.md#what-a-sweep-records).

The audit log's *own* retention is different and is recorded: it moves the floor in the chain head, described under
*Retention* below.

How this was established, so it can be checked again. On 2026-11-12, at `05367f68`, the real-database tests for
each of those loops were run on PostgreSQL 17 and SQL Server 2022 with every statement logged, and no statement
touched `audit_events` or `audit_chain_heads`; the same instruments did see the audit plugin's own writes (13
statements on PostgreSQL, 83 trace events on SQL Server). Not run: a whole worker process with its timers, and the
trial-expiry loop. The structural reason, which does not depend on that run, is that one package writes these
tables:

    git grep -n 'INSERT INTO audit_events' -- '*.go' ':!*_test.go'    # plugins/auditlog/chain_store.go only

## Recording from a workflow

A workflow can append to its own tenant's chain directly, with the `record_event` host
function `plugins/auditlog/host_functions.go` registers:

    { "event_type": "tenant.suspended", "details": {"reason": "trial_expired"}, "event_id": "suspend-once" }
    -> { "recorded": true }

`details` is optional and, when given, must be a JSON **object** (not a string, number, array
or bare `true`/`false`) -- the same shape `metadata` has held since the chain existed, and a
consumer reading the column back is entitled to keep assuming that. `null` is treated as
omitted. `event_type` is required and has no fixed vocabulary; pick short, stable, dotted
names (`tenant.suspended`, not a sentence) -- see *Field reuse* below for why. `event_id` is
optional -- `record_event` is deduplicated **by default** (see *The AtLeastOnce residual*
below), and `event_id` overrides the default key with a caller-chosen one.

This call is **synchronous**, not queued: unlike an HTTP request's audit row (see *Delivery*
below), it does not return until the row has committed. It uses the same transaction **shape** a
queued HTTP append does (`chain_store.go`'s `appendChained`), but on the **domain** chain's head
lock -- a different lock from the one an access append takes, so a domain append does not queue
behind HTTP traffic. The two still interleave safely with no second append path. READ
(`lockHeadSQL`, `chain_store.go`); MEASURED on PostgreSQL by
`TestADomainHeadLockDoesNotBlockAnAccessAppend`, which holds the domain head's lock in one
transaction and appends to the access chain from another; UNMEASURED on MySQL and SQL Server
locally (the test is dialect-gated and runs in CI).

**Field reuse.** A workflow-sourced row has no HTTP request to describe, so it reuses the
request-shaped columns rather than adding new ones: `method` is always the fixed string
`workflow:record_event`, `path` holds `event_type`, `user_id` holds the calling workflow's id,
and `status_code`, `duration_ms`, `ip_address` and `user_agent` are all present but empty/zero
(`Valid: true` with no meaningful value, not `NULL`) -- the same shape they would have for any
row, just uninformative here. `details` becomes `metadata`.

**Under `--encrypt-sensitive-payloads`, `details` are sealed (cleat#4550).** `metadata` is then
`{"cleat_sealed_details":"payload-v1","ct":"<base64>"}` -- ordinary JSON, two strings -- and the
chain hashes that ciphertext, so the chain verifies and no key is needed to verify it. An explicit
`{}` is sealed; omitted or `null` details are not (the row keeps `{}`), and neither is `event_type`
(in `path`: keep PHI out of it), `user_id`, `run_id` or the timestamp. Rows written before the flag
was on stay plaintext and are read as before. The seal never falls back to plaintext: with the flag
on and no cipher, the call fails and writes no row. The key `cleat_sealed_details` is **reserved**:
`record_event` refuses `details` carrying it, in any letter case, with or without the flag. Because
the chain hashes the ciphertext, a sealed row can never be re-sealed under a new key; archive every
retired payload key file for the domain retention period
(see [rotating the payload key](../how-to/rotate-payload-encryption-key.md), step 6).

Since cleat#4543 such a row also has `stream = 'domain'` and puts the call context's **run id**
in the `run_id` column; `user_id` still holds the workflow's id. A run's id equals its
workflow's id in this engine today, so the two columns carry the same value -- they are separate
columns because they answer different questions when the engine ever makes them distinct. READ:
`recordEvent`, `plugins/auditlog/host_functions.go`; `plugin.CallContext`.

**The marker is not merely conventional -- it has to be syntactically impossible as an HTTP
method.** This plugin's own middleware records every non-infrastructure request's `r.Method`
verbatim, including a failed one, so an all-caps word like `PLUGIN_CALL` (the first version of
this marker, before cleat-review's #2616 finding) IS a request a caller can send: RFC 9110's
method grammar has no notion of "looks like a verb", and any caller whose request reaches this
server could plant a row carrying it. `workflow:record_event` contains `:`, which is not a
valid token character, so Go's HTTP server refuses the request line with `400` before any
handler -- including this middleware -- ever runs. `method=` on `GET /audit/events` and in an
export can therefore select workflow-sourced rows apart from request ones with the same
confidence the chain gives everything else: nothing reachable over HTTP can forge one.

**The AtLeastOnce residual, and why it is closed by default now (cleat#2618).** Every plugin
host function in cleat (`send_message`, and `record_event`) is called, and only THEN recorded
to the workflow's own durable event history (`engine/plugins.go`'s
`freshPluginCallInternal`) -- there is no write-ahead-intent path for this call shape, only for
the separate `ServiceCaller` route (`engine.DurableCallIdempotencyKey`,
`engine/idempotency.go`). So a worker killed after `record_event`'s transaction commits but
before the engine's own history record for that call lands would, on resume, call it again
with the same input. For most host functions that is a quiet, rare, accepted gap. For a
hash-chained audit log it is not quiet: the chain would faithfully record **two**
correctly-linked rows for one event, the opposite of the failure mode this whole page is about
detecting.

Originally (cleat#2616) there was no per-call id a plugin function could build to catch this
with `appendOnce`'s existing `errAlreadyRecorded` path (used today by the async queue's own
retry) -- `plugin.CallContext` carried no step number. **cleat#2618 closed that**:
`CallContext.RunID` and `CallContext.Step` are now populated at every `PluginCall` dispatch
from the run id and the engine's guest step, which is the recorded event's step
with operator audit rows, and a pending child await superseded past them, not counted (cleat#4535, cleat#4728; `engine/plugin_call_context.go`), stable across exactly the crash-and-retry this residual
describes. So **by default, with no input required**, `record_event` derives the row's id from
`(tenant, workflow, RunID, Step)` -- the same shape `DurableCallIdempotencyKey` uses for the
`ServiceCaller` path -- and a retry lands on `errAlreadyRecorded` instead of a second row.

The one case this does not cover: a `CallContext` built directly rather than by the engine's
`PluginCall` dispatch (`cleattest`, a plugin's own unit test, an embedder that predates #2618)
leaves `RunID` empty, and `record_event` falls back to no dedup at all -- the plain AtLeastOnce
behaviour every other plugin host function still has today.

**`event_id`: an explicit override, for a caller that wants its own key.** A caller does not
need the engine's step number at all if it already knows, from its own logic, which of its OWN
calls are "the same event" -- useful when the same logical event could be triggered from
different steps (a retry loop inside the workflow itself, not a crash) or when a key stable
across a workflow definition's own step renumbering is wanted. Scoped to the calling tenant and
workflow the same way the default key is: two different workflow instances, or two different
tenants, using the same `event_id` string produce different rows, never a collision, and a
workflow that reuses an `event_id` on purpose only suppresses its OWN later event, which it
could already do by not calling `record_event` at all. `event_id` takes priority over the
default step-based key when both are available.

Text that cannot be stored or reproduced is replaced, not dropped: a `User-Agent` is bytes an
attacker chooses, and PostgreSQL refuses invalid UTF-8 and NUL bytes. Both are replaced with
U+FFFD before the row is hashed and before it is stored, so the two agree. Before this change
such a request was not recorded at all.

A value too long for its column is cut, with the marker `...[truncated]`, before it is hashed
and stored, for the same reason: a 1,000-character path used to fail the insert on MySQL and
SQL Server, and the request was simply not in the log. The limits are the same on every
dialect, so one request makes the same row everywhere: `method` 255 characters, `path` 700
characters and 800 UTF-16 code units (SQL Server cannot index more), and `user_id`,
`ip_address` and `user_agent` 4,096 characters. The MySQL `timestamp` column is `DATETIME(6)`
holding UTC, not `TIMESTAMP(6)`, which stops at 2038.

## Delivery: when the database is slow, or down

A request does not write its audit row itself. When the request finishes, the middleware fixes the
event's `id` and `timestamp` and hands it to a bounded in-memory queue; a small pool of workers appends
queued events to their tenants' chains. That keeps a slow audit table from slowing the API, and it has a
cost this page states rather than hides.

- **A full queue makes the request wait, briefly, and then gives the event up.** The wait is
  `audit_enqueue_wait_ms` (default 1,000, at most 30,000). It is paid only while the queue is full, and it is
  the most the audit log can ever add to a request, however long the database is down.
- **A failed append is retried** with jittered backoff (100 ms doubling to 5 s) until
  `audit_retry_deadline_ms` (default 60,000): no new attempt starts after it. A retry first looks for its own
  event by `id` under the tenant's head lock, so an append that committed but whose acknowledgement was lost is
  recorded once and never twice.
- **An event that is given up on is counted and logged, not dropped.** The reasons are `buffer_full` (no room
  within the wait), `insert_failed` (the database refused it for the whole retry deadline), `shutdown` (the
  process stopped while it was still queued; shutdown drains the queue for up to `audit_shutdown_drain_ms`,
  default 10,000, and counts what is left) and `shutdown_inflight` (see below). Each is an `AUDIT EVENT LOST`
  Error log naming the tenant, method, path, status and the last error (at most one line per reason per second,
  carrying how many more were lost in between), and the host is told through `Environment.EventsLost`. While
  any loss is recent the plugin reports unhealthy (`plugin.HasHealth`), which shows on `/healthz` as
  `degraded` for five minutes.
- **The event's `timestamp` is when the request finished**, not when it was appended.

**The bounds are bounds on starting work, not on a call already in the database driver.** The PostgreSQL and
SQL Server drivers do not honour a cancelled context while the database is unresponsive, so an attempt that
began before a stall can stay inside the driver for as long as the stall lasts, past `audit_retry_deadline_ms`
and past the shutdown drain. The process does not wait for it. The shutdown drain is a timer: when it runs out,
whatever is still queued is counted as `shutdown`, and the events inside a driver call that has not returned
are counted as `shutdown_inflight` and shutdown returns, because the host stops waiting for plugins after 30
seconds and exits (`audit_shutdown_drain_ms` is capped at 25,000 for that reason). A `shutdown_inflight` event
may still commit when the call returns, so that count is an upper bound: an overcount is better than silence. A request that is waiting for room in a full queue when the drain runs out is released at once and its event counted as `shutdown`, so shutdown is bounded by the drain and not by the drain plus `audit_enqueue_wait_ms`.

**Chain order is not timestamp order.** With several workers and retries, an event can be appended seconds
after its request finished, so `seq` order and `timestamp` order can disagree. The chain is ordered by `seq`:
verification, export and retention all read it that way (retention removes a prefix by `seq`, so a row whose
timestamp is older than a later row's is not removed before it), and none assumes timestamps increase.
`GET /audit/events` answered in timestamp order until cleat#4543 and answers in `seq` order now.

**Consequence for anything that selects by time.** `from` and `to`, on `GET /audit/export` and on
`GET /audit/events`, select by the row's timestamp, which is the time of the request. An event that was
retried can be committed after a window was read: it has the earlier timestamp and the later `seq`. A poller
that reads the window that closed a minute ago can therefore be missing a row that a read a minute later
contains, and in an export a row can fall outside a window while its chain neighbours are inside (the export
carries the gap in `seq`, as it always has for a range). Collect incrementally by `seq` (the export cursor,
or `--expect-after` anchors), not by time. A time-based poller that must not miss rows should lag its window
by more than `audit_retry_deadline_ms` plus `audit_enqueue_wait_ms` (61 seconds by default), and a stall the
driver does not cancel can make an event later than that.

**What this does not do: survive the process.** The queue is memory. A process that is killed loses the
events it held, and nothing counts them, because nothing was running to count. A durable spool would close
that; it is not built. `audit_workers`, `audit_buffer_size`, `audit_enqueue_wait_ms`,
`audit_retry_deadline_ms` and `audit_shutdown_drain_ms` are the plugin config keys, prefixed because the
plugin config is one flat object shared by every plugin (defaults 4, 1,000, 1,000, 60,000, 10,000). A zero or
negative value means the default; a value above its cap (buffer 1,000,000, 64 workers, enqueue wait 30s, retry
deadline 1h, shutdown drain 25s) is held at the cap.

`retention_days` and `domain_retention_days` are the other two config keys, both defaulting to `90` and both
taking "a zero or negative value means the default". `retention_days` governs the **access** chain (the rows
the HTTP middleware records); `domain_retention_days` governs the **domain** chain (the rows a workflow's
`record_event` writes). They are separate so the two chains can age differently (READ, `plugins/auditlog/plugin.go`
`Config`); see [Retention](#retention).

## The chain

Each tenant has **two** chains -- an `access` chain and a `domain` chain -- and each has its own head
row in `audit_chain_heads`, its own `seq` numbering, its own lock and its own floor. An append is one
transaction: lock the chain's head, hash the new row over the previous row's hash, insert it at
`seq + 1`, and move the head. Two workers appending to one chain queue on that chain's head's lock;
`UNIQUE (tenant_id, stream, seq)` makes a fork impossible to store even if something bypassed the lock.
Tenants never contend with each other. READ: the schema is plugin migration 4 (`plugins/auditlog/migrations.go`).
Since cleat#4543 `record_event` writes the `domain` chain and every HTTP row the middleware records
the `access` chain; before that slice no production code wrote a `domain` row.

`row_hash = SHA-256(domain || prev_hash || fields)`, where the fields are, in order, `tenant_id`,
`seq`, `id`, `timestamp`, `method`, `path`, `status_code`, `user_id`, `ip_address`, `user_agent`,
`duration_ms`, `metadata`. The encoding is a contract so that a verifier that is not cleat can
reproduce it:

- the domain is the bytes `cleat-audit-chain-v1` followed by a NUL;
- `prev_hash` is 32 raw bytes; a tenant's first row uses 32 zero bytes;
- each field is a presence byte (`0` for SQL NULL, `1` for present) and, when present,
  `uvarint(len)` and the UTF-8 bytes;
- every field is text: integers in decimal, UUIDs lowercase and hyphenated;
- the timestamp is UTC to the microsecond, `YYYY-MM-DDTHH:MM:SS.ffffffZ`. It is read from the
  database as epoch microseconds by a dialect-specific expression, never through a driver, so a
  MySQL session's time zone cannot change a hash;
- `metadata` is canonical JSON: keys sorted, no whitespace, numbers as their original token.

`plugins/auditlog/testdata/audit_chain_reference.py` implements this in Python, independently of
the Go code, and generates the test vectors the Go code is checked against. Use it as the
starting point for an offline verifier.

## Reading events: GET /audit/events

`GET /audit/events` returns the caller's tenant's events as a bare JSON array. Each event carries
the API fields `id`, `tenant_id`, `timestamp`, `method`, `path`, `status_code`, `user_id`, `ip_address`,
`user_agent`, `duration_ms`, `metadata` and `seq`. The `seq` field gives the event's place in the
chain and is `null` for events written before the chain existed. The database tier stores these
fields under the same names.

A sealed `record_event` row comes back with its `metadata` opened. If
the worker that served the read cannot open it (it holds neither the sealing key as current nor as
previous), the row carries `metadata_sealed: true` and `metadata` holds the envelope; the field is
absent on every other row. The read still answers 200, and logs one warning with the count. A column that is NULL in the table reads as `0` or `""`. A query that
matches nothing answers `[]`.

| parameter | meaning |
|---|---|
| `method`, `path` | exact match |
| `status` | exact match on `status_code`; a value that is not an integer is ignored |
| `from`, `to` | RFC 3339, inclusive, on the row's timestamp; a malformed value is ignored |
| `user_id` | exact match on the `user_id` column. What that column holds on each kind of row is in [Attribution](#attribution-who-the-log-says-made-a-request): `key:<key id>` for a request made with a tenant key, the workflow's id on a `record_event` row, empty where nobody vouched for the request |
| `run_id` | **a run's audit trail**: the domain chain's `run_id` column in the domain phase, and the pre-split `record_event` rows whose `user_id` is that id in the legacy phase (see *Two streams* below). It combines with the other filters, so `run_id=<id>&path=<event type>` narrows it to one event type |
| `stream` | `access` or `domain`; anything else is a `400`. With none given the default is chosen per filter: `run_id=` or `method=workflow:record_event` implies `domain`, anything else implies `access`. An explicit `stream=access` beside `run_id=` or `method=workflow:record_event` is a `400` (they read the domain chain), and an explicitly empty `stream=` follows the same default rule as an absent one. READ: `resolveEventsStream`, `plugins/auditlog/routes.go` |
| `limit` | at most this many rows; the default is 100 and the most is 1,000. A value that is not a positive integer means the default |
| `cursor` | the `X-Next-Cursor` of the previous page |

Unknown parameters are ignored. A `user_id` or `run_id` that is present and empty is a filter, not an
absent one: `run_id=` answers `[]`, because a workflow's id is never empty, and `user_id=` answers the rows
nobody vouched for.

**Two streams.** A tenant's log is two chains (see [The chain](#the-chain)). `stream=domain` reads the
domain chain and then, as its last phases, the access chain's pre-split `workflow:record_event` rows: those
rows cannot move to the domain chain, because a moved row breaks its hash. A `run_id=` read therefore
returns the run's post-split workflow rows and its pre-split ones together, so a run that straddles the
split reads whole. READ: `phasesFor` and `phaseStream`, `plugins/auditlog/routes.go`.

**The break, in effect since cleat#4543.** A read that does not select the domain stream **stops returning
workflow events written after this release**. `GET /audit/events` with `path=`, `user_id=` or no filter
reads the access chain only, so those events are no longer in its answer. The replacement is the same
filter plus `stream=domain`, or a filter that implies the domain chain (`run_id=`, or
`method=workflow:record_event`). Events written **before** the split stay in the access chain and are still
returned, as the last phases of a domain read -- so a run that straddles the split reads whole, but a plain
read loses its post-split half. MEASURED on PostgreSQL by
`TestTheBreakAPlainReadNoLongerReturnsAPostSplitWorkflowEvent`; UNMEASURED on MySQL and SQL Server locally
(CI).

**The break also reaches `GET /audit/export`.** The HTTP export is **one chain per call and defaults to
`access`** (`ExportOptions.Stream`, `plugins/auditlog/export.go`), so after this release a default HTTP
export stops containing post-split workflow rows. The replacement is `?stream=domain`, one chain per call,
or two calls for a tenant's whole log. `cleatctl audit export` is unaffected: with no `--stream` it already
writes both chains (see [Exporting](#exporting)). READ: `plugins/auditlog/export.go`,
`docs/reference/audit-log.md`'s *Exporting* section.

**`run_id` is the workflow's id.** A pre-split `record_event` row stores the calling workflow's id in
`user_id`. A post-split domain row stores it in the `run_id` column, which `record_event` fills from the
call context's run id (cleat#4543). A run's id equals its workflow's id in this engine today; it would stop
meaning "this run" if the two were ever made distinct. Two limits are worth knowing before relying on it:

- **`run_id` is not covered by `row_hash`.** The hash's fields (above) do not include `stream` or `run_id`,
  so a verifier cannot detect a change to `run_id`; someone with database write access could alter it
  without a verify finding. Hashing it would change the pinned format. READ: `chainRecord`,
  `plugins/auditlog/chain.go`; the test vectors pin the field list.
- **`run_id` is not indexed**, so a `run_id=` read scans the tenant's domain rows. READ: plugin migration 4
  declares the column and creates no index for it.

`run_id` is also a **filter, not an output**: `GET /audit/events` and `GET /audit/export` serialize the
request-shaped columns and `seq`, and neither carries `run_id` or `stream`. So a reader who filtered with
`run_id=` cannot see the value in the answer, and a `stream=domain` export drops the column the producer
fills. READ: `auditEvent`, `plugins/auditlog/routes.go`; `exportEvent`, `plugins/auditlog/export.go`.

**`user_id` and `run_id` compare under the column's collation.** On PostgreSQL the match is exact. On SQL Server
the default collation is case-insensitive (see [database backends](database-backends.md)) and ignores trailing
spaces, so ids that differ only so match each other, within the tenant. On MySQL the match follows the
column's collation, which this repository does not set for `user_id`.

**The order is the chain's: `seq`, newest first.** Rows written before the chain existed have no `seq`; they
come after every chained row, newest timestamp first. Before cleat#4543 the answer was in timestamp order, so
an event that was retried after its request finished (it has the earlier timestamp and the later `seq`)
now appears where it was appended, not where its timestamp would put it.

**Paging.** When more rows follow a page, the response carries `X-Next-Cursor`. Send it back as `cursor`, with
the same filters, to read the next page; the last page has no header. The cursor is opaque, is bound to the
tenant **and the stream** it was given for, and does not carry the filters. A cursor that was not issued by
this endpoint (the export's cursor included) is a `400`, as is another tenant's, as is a cursor from the
other stream: the two chains number their rows independently, so continuing one chain's position on the
other would be a wrong answer rather than an error. A cursor issued before this endpoint knew about streams
carries none and reads as `access`, so it is refused on a read that now resolves to `domain` -- start again
without a cursor. Paging never returns a row twice. A row that
existed when page 1 was read is returned on a later page unless a retention sweep deletes it first: retention
removes the oldest rows by `seq`, which are the ones later pages are heading for. Rows appended after page 1
are not returned. To collect incrementally, use the export's cursor.

## Exporting

    GET /audit/export?from=<rfc3339>&to=<rfc3339>&cursor=<cursor>&format=jsonl
    cleatctl --db "$DSN" audit export (--tenant <tenant-id> | --all-tenants) [--stream access|domain] [--from T] [--to T] [--out FILE]

The HTTP endpoint streams the caller's tenant as JSON Lines. Any authenticated caller of the tenant
may call it, exactly as `GET /audit/events`. There is no cross-tenant HTTP endpoint: an operator uses
`cleatctl audit export --all-tenants`, which connects to the database directly, and writes one
complete export per tenant per chain, one after another.

**`cleatctl` writes BOTH chains by default**, because a tenant has two: with no `--stream` it exports
`access` then `domain`, so a tenant's records end with **two** checkpoint lines, each carrying its own
`stream`. `--stream access` or `--stream domain` writes one. The HTTP endpoint is unchanged and is
still **one chain per call**; the CLI's default is the difference. A tenant whose export stopped early
is the one **missing a checkpoint for either stream**.

**`verify-export` (below) reads ONE chain per file**, because it requires exactly one checkpoint. Write
the file with `--stream access` or `--stream domain` when it is going to be checked offline; a default
two-chain file is refused with exit `2` (`TRUNCATED: 2 checkpoint line(s), want exactly 1`), not verified.

**An export is raw, and sensitive.** Every row is written exactly as it was stored and hashed. It is
**not redacted**, by decision (D49-1a): a redacted export cannot be verified against the chain, and the
export exists to be verified. Which fields can carry content:

- A row recorded for an **HTTP request** carries the method, the URL path (not the query string, not the
  body), the status, the user, the client address, the user agent, the duration, and `metadata`, which is `{}` **unless the
  route notes a document**. The recovery-key route notes its document on the target tenant's chain.
  `GET /api/workflows/changes` notes `{"after": "latest"|"cursor", "def_name": …, "limit": …}` on the caller's
  own chain, so the definition name, which is query-string data, is in the exported, hash-covered row; it never
  holds the cursor value or any state. It carries no workflow payload and no request body.
- A row written by a **workflow** through the `record_event` host function carries whatever that workflow
  supplied: `event_type` in `path` and the `details` object in `metadata`. `user_id` is the workflow id.
  If a workflow puts a secret in `details`, the export has it -- unless the worker ran with
  `--encrypt-sensitive-payloads`, when `metadata` is the sealed envelope and the export holds
  ciphertext (the export is raw, so it is never opened). No shipped reader or verifier decrypts it offline.

Treat the file like a secret: restrict who can read it, and do not paste it into a ticket. Workflow-data
exports, where any exist, are redacted under D49-1a; this one is the integrity artifact and is not.

`from` and `to` are RFC 3339, inclusive, at microsecond resolution. A malformed value is a `400`,
not an ignored filter (`GET /audit/events` ignores one). An export of a range has gaps in `seq`
where the range excluded rows; consecutive records still link.

`stream` selects the chain: `access` (the default, and what an explicitly empty value means) or `domain`;
anything else is a `400`. **One export is one chain**, and the checkpoint names it. A cursor from the other
chain is a `400` before any record is sent (the two chains number their rows independently). A cursor issued
before this endpoint knew about streams carries none and reads as `access`. READ: `ExportTenant`, `plugins/auditlog/export.go`.

**A short export must not read as a complete one.** A chain's last line is always its `checkpoint`
record, so a chain that is missing one is the chain that is truncated. If the server fails after it
has started sending, it aborts the connection instead of ending the stream cleanly, and `cleatctl`
prints `INCOMPLETE` with the tenant, the stream and the number of records written and exits `2`. The
tenant's remaining chains are then not written, so a truncated chain is never followed by the
tenant's other, complete chain. An earlier chain may already have completed and written its own
checkpoint; that says nothing about the chain after it, and a consumer must require a checkpoint for
**each** stream it expects, not one for the tenant.

Rows written before the chain existed come first (ordered by timestamp, then id), then the chained
rows by `seq`. Chained rows appended after the export began are not in it: they are the next
export's, and the checkpoint's `head_seq` says where this one ends.

**Rows removed while an export runs are not the next export's, they are missing from this one.**
Without a `from`/`to` range the chained rows must be an unbroken run, and if a retention sweep (or a
missing row) breaks it, the export fails instead of ending in a checkpoint over a hole: the HTTP
handler answers `409` if nothing was sent yet and otherwise aborts the connection, and `cleatctl`
prints `INCOMPLETE`. Repeat the export. A resume whose next rows were swept away gets the same
answer; start again from the beginning.

Records:

    {"type":"event","cursor":"...","id":"...","tenant_id":"...","seq":12,
     "timestamp":"2026-09-24T01:02:03.456789Z","method":"GET","path":"/workflows",
     "status_code":200,"user_id":"...","ip_address":"...","user_agent":"...","duration_ms":12,
     "metadata":{},"prev_hash":"<64 hex>","hash":"<64 hex>"}
    {"type":"checkpoint","stream":"access","tenant_id":"...","head_seq":15,"head_hash":"<64 hex>",
     "floor_seq":0,"floor_hash":"<64 hex>","from":null,"to":null,"after_seq":null,
     "events":15,"unchained":0}

- `seq`, `prev_hash` and `hash` are `null` for a row written before the chain existed, which the
  chain does not cover.
- `timestamp` and `metadata` are exactly the strings that were hashed (a UTC microsecond timestamp,
  canonical JSON), so a consumer can verify a record from the record alone. A sealed `record_event` row's
  `metadata` is the two-string envelope `{"cleat_sealed_details":"payload-v1","ct":"<base64>"}`.
- `cursor` is a position, not data, and is not covered by the hash. Pass the cursor of the last
  record you received as `cursor=` (`--cursor` on `cleatctl`, single tenant) to resume after it.
  On `cleatctl` it also needs `--stream`, because the cursor resumes one chain and the CLI cannot
  read the chain back out of it. It is opaque: it is not a format to build.
- `checkpoint.stream` names the chain this file is a checkpoint of (`access` or `domain`); one
  **call** is one chain (the route's rule). The CLI writes two calls per tenant by default, so its
  output has two checkpoints per tenant.
- `checkpoint.events` counts the records of this call, and `unchained` how many of them carry no `seq`.
  `head_seq` and `head_hash` are the tenant's chain head when the export began, and `floor_seq` and
  `floor_hash` where retention has moved the start; these are what an external anchor would record.
  `unchained` is the count **in this export**, not the tenant's current one: retention removes old
  unchained rows, so record it beside the head and floor and compare a later export against an
  earlier one's.

The checkpoint also says what kind of export this was, which decides what a verifier may require:
`from` and `to` (set for a range), and `after_seq` (set when the export resumed from a cursor).

Offline verification:

    python3 plugins/auditlog/testdata/audit_chain_reference.py verify-export [options] < export.jsonl

It needs no database and shares no code with cleat. **It verifies ONE chain per file and requires
exactly one checkpoint**, so export with `--stream access` or `--stream domain` for this workflow; a
file written with the default (both chains, two checkpoints) is refused with exit `2`, which is a
failure of the check rather than a finding about the log. `verify-export --help` prints the full rules. It
recomputes every chained record's hash from its own fields; refuses duplicate ids, a `seq` that does not
strictly increase, consecutive records that do not link, and an unchained record after a chained one (an
export sends the unchained ones first); and requires exactly one checkpoint whose `events` matches. What
else it requires depends on the kind of export the checkpoint says it is:

| export | also required |
|---|---|
| full (no range, no `after_seq`) | no gaps; the first chained record is `floor_seq + 1` and links to `floor_hash`; the last is `head_seq` with `head_hash` |
| resumed (`after_seq`) | no gaps; the first is `after_seq + 1`; the last is the head; **no unchained records** (a resume starts in the chained part). The join to the part before the cursor cannot be checked without an anchor |
| range (`from` or `to`) | nothing about coverage: a range has gaps by design, and a record deleted from inside one is not detectable |

Exit `0` verified, `1` a break, `2` could not establish it: an incomplete or unreadable stream, a contradictory
command line, or `INCONCLUSIVE` (below).

The [tenant audit disposal procedure](../design/tenant-provisioning-api.md#6-q5-deletion)
uses the same reference script to compare the rows returned by its transaction's DELETE with the kept exports.
First verify each kept chain with `verify-export --require-full --expect-unchained 0`. Then, with the transaction
still open, run:

    python3 -I plugins/auditlog/testdata/audit_chain_reference.py compare-deleted \
      --tenant <id> --deleted <deleted.jsonl> --kept access=<access.jsonl> --kept domain=<domain.jsonl>

Exit `0` means the sets agree, and is the only exit that prints anything on stdout: one line,
`compare-deleted: ok <n> rows (access=<a> domain=<d>)`, with the count per `--kept` stream name in sorted order
(`domain=0` when that stream had no deleted row). The disposal's commit checkpoint requires that line for every
schema, because psql's `\!` and sqlcmd's `:!!` print no exit status. Exit `1` names the stream and event id and the
failed rule (`unchained`, `own_hash` or `set`). Exit `2` means the inputs could not be read or interpreted.
Either failure requires a rollback. Commit only at the procedure's operator checkpoint after all checks pass.
A release that carries this line is the first one after `v0.8.0`; `v0.8.0`'s comparer prints nothing on exit 0.

**The checkpoint is not signed**, and it says which kind of export the file is, so an edit can delete
records and relabel the file as a range, or move an end to match. From the file alone that is not
detectable, and the verifier prints a `NOTE` saying what it did not establish. The options say what *you*
know from somewhere the editor cannot reach. Each pins the kind you expect (a checkpoint claiming another
is `DOWNGRADED`) and is checked against the **records**, not against the checkpoint:

| option | kind it requires | what it checks |
|---|---|---|
| `--require-full` | full | nothing more: you asked for a whole export |
| `--expect-floor SEQ:HASH` | full | normally a **check, never a verification**: the floor you recorded is at the export's start (compared with the checkpoint's own `floor_hash`, and the first record must link to it) or has been retired. Given a later `SEQ` it is matched to a record like any anchor. Give `--expect-head` too |
| `--expect-head SEQ:HASH` | full, or resumed with `--expect-after` | the chain passes through `SEQ` with `HASH`, `SEQ` at most the export's head: **the anchor that verifies** |
| `--expect-after SEQ:HASH` | resumed, with `after_seq == SEQ` | a **check, never a verification**: the first chained record is `SEQ + 1` linking to `HASH` (the join to the part you already hold), which binds no record's content. Always give `--expect-head` too |
| `--expect-unchained N` | full, or resumed with `--expect-after` (then `N` is 0) | **at most** `N` unchained records: record `N` from the checkpoint's `unchained` when you record the head and floor |

**Only `--expect-head` verifies.** `--expect-floor` (at the floor) and `--expect-after` are checks: on their own an honest file exits `2`. **An anchor is a point the chain passes through**, not the end of the export. The record at `SEQ` must be
in the export with `HASH`; a hash depends on every record before it, so the anchor binds every record at or
below `SEQ`. That is what lets an anchor recorded last week verify an honest export made today, after the
tenant has grown. What it does not bind is everything **above** `SEQ`: those records are held only by the
unsigned checkpoint, and the run prints how many. Record the newest head you have.

- An anchor **above** the export's head means the chain was cut back, or the export is older than the
  anchor: `ANCHOR MISMATCH`.
- An anchor **below** the export's start has been retired by retention (or, for a resumed export, is in the
  part you already hold): the verifier has nothing to compare it with and prints `NOTE ... verified NOTHING`.
- An anchor **at** the export's start (the floor) is compared with the checkpoint's own `floor_hash`. That
  binds the first record's link and no record's content, and whoever edits the file also writes the
  checkpoint, so it does **not** count as verification.

**An anchor is verified only by a record present in the file with the anchored hash, and at least one anchor
must be, or the run is `INCONCLUSIVE` (exit 2).** A resumed export checked by `--expect-after` alone is the same case: a file forged wholesale from the join passes it. Retirement and
"the export starts here" are both decided by the checkpoint, which the editor of a file also chooses: cut
records 1 to 10, move the floor to 10, and a head anchor at 10 matches the forged floor, while an older floor
anchor is retired. Without this rule every anchor becomes a note and the file exits 0. A retired floor anchor
**beside a verified head anchor** is exit 0 with a note: that is every honest sweep. So **refresh the head
anchor more often than `retention_days`**, or an honest export will be inconclusive too.

- **The chain is unkeyed.** Anyone who can edit the file can recompute every hash, so deleting or editing a
  record and re-hashing what follows makes a file that is consistent with itself. Only an anchor at or above
  the edit disagrees with it. `--expect-floor` at the floor binds where the export starts and what it links
  to and **nothing else**: every record after it can have been rewritten.
- **A cut of the first records below your highest verified anchor looks exactly like a retention sweep**
  to an offline check, so no anchor can catch it. What tells them apart is the database: the floor only moves
  forward, so a file whose checkpoint `floor_seq` is **ahead of** the database's was cut. Compare the
  checkpoint's `floor_seq` and `floor_hash` (and `head_seq`, `head_hash`) with `cleatctl audit verify --json`,
  at or after the time of the export. `cleatctl audit verify --retention-days` checks the database's own floor
  against the retention period; it cannot see a cut made to a file. A consumer with no database access has
  only their anchors.

`--expect-after` cannot be combined with `--require-full` or `--expect-floor`. For a whole export give
`--expect-head` with the newest head you have recorded: that is what binds the records. `--expect-floor` adds
a check at the start for as long as the floor has not moved. For a resumed one give `--expect-after` and
`--expect-head`.

**`--expect-unchained` exists because an unchained record has no hash.** The chain cannot say that one was
added, and one added at the front of the file looks like the rows written before the chain existed. One
added after a chained record is refused without any option. The count is a **ceiling**: none are ever added
once the chain exists, but retention removes old ones, so a later honest export has fewer, and the run notes
that a removal cannot be told apart from a sweep. Record the count from the checkpoint's `unchained` (an
editor can change the checkpoint to match, so the recorded value is what counts). The ceiling bounds **only the count**, and it admits one forged row for every unchained row retention has removed since
`N` was recorded (2 recorded, 1 swept, 1 forged is exit `0`); that is inherent offline. Their **contents** are
covered by nothing, whatever is passed.

With no option a downgraded file verifies (exit `0`, with the note). That is the limit of the file alone, and
`chain_export_matrix_test.go` pins it: the whole grid of export kinds, option sets and edits, with the exit
code and finding each must give.

## Verifying

    cleatctl --db "$DSN" audit verify (--tenant <id> | --all-tenants) [--json] [--stream access|domain] [--retention-days N] [--domain-retention-days N]
    GET /audit/verify

`GET /audit/verify` does the same for the caller's tenant, and answers `200` with `"ok": false` and the
break when a chain does not verify: a finding is not an HTTP error, and a `500` means the check could not be
made.

**It verifies both chains.** With no parameter it checks the access and the domain chain and answers
`{"ok": bool, "chains": {"access": <report>, "domain": <report>}}`, where `ok` is true only when both are.
With `stream=access` or `stream=domain` it checks that one chain and answers the older shape plus a `stream`
field: `{"ok": bool, "tenant_id": ..., "stream": ..., "checked": ..., ...}`. Anything else is a `400`, and an
explicitly empty `stream=` is treated as absent (both chains). Each chain is checked against **its own**
retention window -- `retention_days` for access, `domain_retention_days` for domain -- so a domain chain that
ages faster does not report `floor_unexpired` on an intact log. READ: `handleVerify`, `plugins/auditlog/export_routes.go`.

The command recomputes every row from the recorded floor to the head and reports the **first**
break for each chain. It reads and never writes. `--all-tenants` also visits a tenant whose head
row is missing, which is itself a break. It needs the same kind of `--db` role as the other
`cleatctl` commands.

**`cleatctl` verifies both chains by default too.** With no `--stream` it verifies `access` and
`domain` for each tenant, so N tenants give **2N** chains in the denominator line
(`verified 4 of 4 tenant chain(s)`), and each report line names its `stream`. `--stream access` or
`--stream domain` checks one chain. Each chain is checked against its own retention flag:
`--retention-days` for access and `--domain-retention-days` for domain. An error reading one chain
does not abandon the other: that pair is counted unmeasured, the other chain is still reported, and
the run exits `2`.

| exit | meaning |
|---|---|
| `0` | every chain verified |
| `1` | a chain did not verify; the output names the first break |
| `2` | the check could not be completed: bad usage, the audit tables are absent, a query failed. **This is a failure of the check, not a finding about the log.** |

A run that could not read some tenant exits `2` even when others verified, and prints how many
it did read (`verified 2 of 3 tenant chain(s)`), so a partial run cannot be read as a clean one.

Verification is safe on a live log. It bounds its scan by the head it read at the start, so rows
appended meanwhile are not reported as extra rows, and it repeats an attempt whose floor moved
under it (a retention sweep) or that was chosen as a deadlock victim. If the chain keeps
changing faster than it can be read, verify gives up with exit `2`, never with a finding.

Pass `--retention-days N` (the plugin's `retention_days`) to also check that the floor covers only
rows old enough to have expired. Without it, a tenant whose floor exists gets one `NOTE` line on
stderr saying its age was not checked, and `--json` reports `"floor_age_checked": false` (only
meaningful when `floor_seq` is above zero): a check that was not made must not read as one that
passed. See "What a clean result means" for what that does and does not catch.

| break | what it means |
|---|---|
| `edited` | a row's stored hash is not the hash of its own contents |
| `missing` | rows are absent from the middle of the chain, or from its start without the floor accounting for them |
| `relinked` | a row's `prev_hash` is not its predecessor's hash |
| `truncated_tail` | the head is ahead of the newest row: the newest rows are gone |
| `extra_rows` | rows exist beyond the head |
| `head_missing` | chained rows exist and the head row that anchors them does not |
| `head_mismatch` | every row verifies, but the head records a different hash for the newest row |
| `unreadable` | a row could not be hashed at all |
| `rows_below_floor` | chained rows survive at or below the recorded floor. Retention deletes them in the same transaction that moves the floor, so the floor was moved by something else, and every row below it went unverified |
| `floor_unexpired` | the floor covers a row younger than the retention window, or has no recorded timestamp. Only checked when the retention period is supplied; raising `retention_days` later reports floors set under the shorter value |

## Attribution: who the log says made a request

`user_id` is the only column that names a caller, and what it holds depends on how the request was
authenticated:

| request | `user_id` | who vouches for it |
|---|---|---|
| tenant API key, only with `--require-auth=true` (the default) | `key:<key id>`: the key's row id, never the secret | cleat resolved the key |
| operator key on the admin routes, only with `--require-auth=true` | `operator:<key id>`, the id shown by `cleatctl operator-key list` | cleat resolved the key |
| OAuth session, only with `--require-auth=false` (PostgreSQL only) | the signed-in user's email | the OAuth plugin resolved the session |
| a route that needs no credential (`POST /ingest/{source_id}`, `GET /oauth/{provider}/login`, `GET /oauth/{provider}/callback`, `POST /slack/interactive`) | empty | nobody |
| `record_event` from a workflow | the calling workflow's id | cleat (it is the workflow making the call) |

Under the default `--require-auth=true`, a request with no valid credential **on a route that requires one**
is answered `401` before the audit middleware runs, so it writes no row at all.

Under `--require-auth=false` the worker installs no authentication chain, so a tenant API key or operator
key is never resolved and no `key:<id>` or `operator:<id>` is recorded: `user_id` is empty on every request row
except one an OAuth session identified (a `record_event` row still names its workflow). (Derived from the code, not run.)

**When an app calls cleat for its users**, the log says which key made a call, not which person behind
the app asked for it:

- An app acting with its own tenant API key makes every request row name **the app's** key,
  `key:<id>`, the same for every end user.
- A user who signs in through the OAuth plugin (PostgreSQL only; other backends answer `501`) gets a key
  minted for that login, with the description `OAuth login as <provider>:<email>` (or
  `<provider>:subject:<value>`). A row's `key:<id>` can be looked up in `GET /api/keys`, which lists the
  newest 200 keys, so an old login's key may no longer be listed. The id names a login, not a stable user.
  The description is the text the login path writes, but `POST /api/keys` accepts any description, and
  the API does not return the `oauth_identity` column that marks a key as OAuth-minted. So the
  description names a person only if you trust everyone who can mint keys on that tenant.
- The request row for `POST /api/workflows/<id>/signal` or `.../update/<name>` carries the caller's
  `user_id` and the run id in `path`. The two records it can be joined to are described under
  *The caller on the history event, and the join* below.

### The caller on the history event, and the join

A signal or an update records the request's authenticated subject on the history event itself, as an opaque
JSON document in the event's `caller` field (cleat#4514). READ: `engine/types.go`, `engine/updater.go`,
`engine/signaller.go`. MEASURED end to end by `cmd/cleat-worker/caller_end_to_end_on_a_real_worker_test.go`,
which drives the real worker over HTTP.

- `update_received` and a DELIVERED `signal_received` carry `caller`, the TEXT of `{"sub":"<subject>"}` — the
  same subject `user_id` holds for that request: `key:<key id>`, `operator:<key id>`, or the OAuth session's
  subject. A run-to-run signal carries `{"sub":"workflow:<sending run id>"}` instead.
- `GET /api/workflows/{id}/history` returns it as a string-valued `caller` key, redacted at egress like a
  payload: a claim whose NAME looks like a secret (`secret`, `password`, `credential`, `authorization`,
  `apikey`) has its VALUE replaced with `[REDACTED]`, and a document with no such key comes back byte for
  byte. READ: `engine/egress_redaction.go`. MEASURED by `engine/event_caller_egress_test.go` and by the
  history arm of the handler test.
- It is the identity the EDGE resolved — the calling app's key, not an end user behind the app. Carrying that
  end user as a verified fact is a later, separate change and is not built (slice S3 of the design).

### Joining an audit row to its event

The audit row's `metadata` carries the id of the row the handler wrote, so a reader can move between the chain
and the run's own history (cleat#4514, design row 7):

| route | the audit row's `metadata` | the event it joins |
|---|---|---|
| `POST /api/workflows/{id}/update/{name}` | `{"update_request_id":"<raw request id>"}` | the `update_received` event's `update_request_id`, a COMPOSITE key |
| `POST /api/workflows/{id}/signal` | `{"signal_id":<id>,"delivered_to":"<run>"}`, each key omitted when unknown | the `workflow_signals` row whose `id` is `signal_id` |

The two `update_request_id`s share a NAME and not a VALUE. The audit row stores the raw request id; the event
stores `u3:<len(name)>:<name><len(request id)>:<request id><promise id>`. To extract the raw id from the
event's key: skip `u3:`, read the decimal name length, the `:`, that many bytes of name, then the decimal
request-id length, the `:`, and that many bytes. READ: `engine/updater.go`'s `updateRequestKey`. A key written
before the `u3:` prefix existed carries no request id and cannot be joined.

A signal's `workflow_signals` row is DELETED when the workflow consumes the delivery, so for a consumed signal
the audit row is the only durable copy of the link. A replayed `Idempotency-Key` delivers nothing and notes
nothing: its audit row still exists (the request was audited) but carries no `signal_id` and no
`delivered_to`. Two different keys of one tenant sending the same `Idempotency-Key` are the same signal, so the
second is answered `already` and notes nothing — nothing compares callers. MEASURED: the rotation arm of
`cmd/cleat-worker/caller_end_to_end_on_a_real_worker_test.go`.

**What is NOT built here.** The audit row's `actor` and `record_event` are unchanged: attributing a
`record_event` call to an actor is shared with the tenant-policy design and is unanswered. A separate `caller`
column on the idempotency-key record (design row 6) is not built either: refusing a key reused by a different
caller needs a verified on-behalf-of subject, which this release does not have.

**Verified and asserted.** Verified by cleat: the key id, the operator key id and the OAuth session's
email. Asserted by the app: anything it puts in `record_event`'s `details`, which is checked to be a JSON
object and recorded as given.

**The pattern today** for an end user's identity: the app authenticates its user, passes a stable user id
in the update (or signal) payload, and the workflow calls `record_event` with that id in `details`. The id
is the app's assertion; the same log binds it to the app's key through the request row.
See [Call an update from your app](../how-to/call-an-update.md) for the payload half.

Carrying an end user's identity through to the log as a verified fact — rather than the app's own assertion in
the payload — is still not something cleat does; the caller it now records on the event is the app's key. See
*The caller on the history event, and the join* above for what is recorded today, and the design's
[attested actor](../design/attested-actor.md) page for the later on-behalf-of slice.

## What a clean result means, and what it does not

**It means** every row from the floor to the head is present, in order, unedited, and linked to
its predecessor, and the head agrees with the newest row. Anyone who edited or removed a row
without also rewriting the head, the floor, and every later row would be caught.

**It does not mean the log is complete.** An event that was never appended leaves no gap in the chain: one
given up on because the queue stayed full or the database kept refusing it is counted and logged (see
*Delivery*), and one held by a process that was killed is not counted at all. The chain proves the integrity of
what was recorded, not that everything was recorded.

**It does not protect against anyone who can write these tables.** The hash is not keyed, and
nothing outside the database anchors it. That is not only a database administrator: the
credential the workers run with can write `audit_events` and `audit_chain_heads`, so a worker, or
any plugin running in it, can rewrite a whole chain and its head consistently, and verification
will pass.

The floor is a second place to hide a deletion, and the head hash alone does not cover it. Verify
checks it in two ways. Retention deletes the rows at or below the floor in the same transaction that
moves it, so a chained row that survives there means the floor was not set by retention:
`rows_below_floor`, always checked. And retention records the timestamp of the last row it removed
(`floor_ts`), so `verify --retention-days N` reports a floor whose timestamp is inside the retention
window: `floor_unexpired`.

What that leaves. A floor move on its own is not trusted: one `UPDATE` of the head over rows that
are still there is `rows_below_floor`. To hide an edit at seq 50 an attacker needs an `UPDATE` of the
head **and** a `DELETE` of every row up to the floor, and, to pass `--retention-days`, a false
`floor_ts`, which nothing outside the database can contradict. The chain proves the integrity of
what was recorded; it does not stop a writer who does all of that.

If you need the guarantee against a writer, copy `head_seq`, `head_hash`, `floor_seq`, `floor_hash`
and `floor_ts` for each tenant to somewhere the workers' credential cannot write, on a schedule,
and compare: the head must only move forward and the floor must only move forward, at the pace
retention would move it.

**It does not cover rows written before the chain existed.** Migration `3` of the plugin adds the
chain columns and does not backfill them: older rows have no `seq`, are counted as `unchained` in
the report, and are outside the guarantee.

## Retention

Retention removes an expired **prefix of each chain**, at most 5,000 rows per tenant per chain per
sweep, and records what it removed in that chain's head row: `floor_seq` and `floor_hash` (the hash of
the last row deleted), in the same transaction, under that head's lock. The verifier starts at
`floor_seq + 1` and requires the first surviving row to link to `floor_hash`. Rows removed
without the floor moving are reported as `missing`.

**Each chain is swept with its own window.** The access chain's rows are removed when they are older than
`retention_days` and the domain chain's when they are older than `domain_retention_days`; both default to
90, and a zero or negative value means the default. One sweep reads its clock once and derives both cutoffs
from that reading, and it deletes from one chain at a time, so neither chain's window can remove the
other's rows. READ: `cleanupRetention`, `plugins/auditlog/background.go`.

Retention does not re-verify what it deletes. An expired row that had been tampered with can be
removed by a sweep, after which the chain verifies clean from the new floor: the deleted prefix is
no longer verifiable, and that is inherent.

Retention refuses to move the floor over a gap. If rows between the old floor and the new one are
already gone, it rolls back and logs a warning telling an operator to run `audit verify`, because
recording the gap as a floor would turn a finding into a fact.

The sweep visits every tenant that has an expired row, whether or not the tenant is still
registered. It no longer uses one cross-tenant `DELETE`.

**A dropped tenant's audit rows and chain head do not survive `drop-tenant`.** `admin.drop_tenant` deletes the
tenant's `audit_events` and `audit_chain_heads` rows with the rest of its data (cleat#1289; measured on
PostgreSQL 17 and SQL Server 2022 on 2026-11-12, cleat#3716: a tenant with 3 recorded requests had 0 rows and no
head after the drop, while the default tenant's rows were untouched). What the drop leaves is the tombstone
(`admin.tenant_tombstones`): the dropping principal, the time, and each chain's last `seq` and `hash`
(`audit_chain` for access, `audit_domain_chain` for domain, `null` when that chain never existed), which the
drop response also returns. That lets an export of either chain taken **before** the drop be checked against
where it ended, and it is all that is left: after the drop there is nothing to export. If a tenant's audit history has to
be kept past its removal, export it with `cleatctl audit export` first. By owner decision D77 (2026-11-12) a
tenant's audit history does not outlive the tenant; that is reopened only if a stated compliance requirement needs
it kept after offboarding (cleat#3716).

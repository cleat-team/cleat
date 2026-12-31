# The admin API (`--enable-admin-api`)

Every route under `/api/admin/` is **off by default**. While `--enable-admin-api` is unset, each of them
answers `404 {"error":"not found"}`, exactly as an unregistered `/api/` path does, so a caller cannot tell a
gated route from one that does not exist.

## Read this before you turn it on

cleat has an operator credential — a `cleat_op_…` key, distinct from a tenant key, which resolves to no tenant and
is confined to `/api/admin/*` (cleat#2169, delivered in two parts). **The routes that act on the worker require
it.** Decided 2026-12-27 (cleat#5297, closing the question cleat#2267 left open): a drain, a retention sweep
and the capability advertisement are about the whole worker, not about one tenant, and with per-organisation
tenant keys a leaked key of one organisation must not be able to stop the shared worker. So while the flag is on:

- **`POST /api/admin/drain` needs an operator credential.** A tenant key gets `403
  {"error":"this route requires an operator credential"}` (the same refusal the tenant provisioning routes give)
  and the worker is not touched. A drain takes the worker out of rotation (`/readyz` answers 503 `draining`);
  it stops claiming and keeps running until SIGTERM;
- **`POST /api/admin/retention/sweep` needs an operator credential.** A tenant key gets the same `403` before
  the body is read, and nothing is deleted. A sweep runs the worker's own retention with a cutoff the caller
  chooses (`older_than`). It does not enable a retention arm that is switched off, but for an arm that is on, a
  short `older_than` deletes completed history older than that. **Whose history depends on the worker's database
  login.** Through the application login, where row-level security applies, it reaches the worker's own tenant
  only: measured on PostgreSQL as that role (cleat#3572, `TestTheAdminRetentionSweepReachesTheWorkersOwnTenantOnly`),
  not measured on SQL Server. The retention predicates carry no tenant filter of their own, so through a login
  that bypasses row-level security it would reach every tenant's; that is read from the code, not measured;
- **`GET /api/admin/capabilities` needs an operator credential.** A tenant key gets the same `403`. Every field
  of that body describes the worker (deployment tier, what it serves and why not, the flags and database
  settings behind that, process limits) and none belongs to a tenant, so there is no reduced body of a tenant's
  own that would still be true;
- **`GET /api/admin/health` answers a tenant key with five facts only:** `live`, `ready`, `not_ready`,
  `degraded` and `draining`, which `/livez` and `/readyz` already publish without a credential. It leaves out
  `stale_loops`, `loops_blocked_on_database`, `plugins`, `memory_pressure`, `database` (error text and probe
  timings) and `schema` (migration names), which an operator credential still gets, unchanged. Both answers are
  `200`.

**Only an admin-scoped operator key reaches these routes.** A provision-scoped operator key is refused by the
operator layer before the handler runs (also `403`). Mint one with `cleatctl --db "$DSN" operator-key create --description "what it is for"` (`admin` is the default scope; `--description` is required, and `--db` is a global flag that goes before the command name).

With `--require-auth=false` there is no credential to present, so the routes are open to everyone who can reach
the port, as they always were. The worker logs a warning at startup that says so. Enable the flag on a deployment
whose operator keys you trust to this degree, keep the port off the public network, and leave it off otherwise.

**Upgrading.** Automation that drained a worker, ran a sweep, or ran `cleat validate --worker-url` /
`cleat capability-check --worker-url` with a tenant key now gets `403`. Switch it to an admin-scoped operator
key. The Helm `preStop` hook swallows a failed drain (`|| true`), so a chart still holding a tenant key there
stops draining silently rather than failing; see [the Helm section](#the-helm-chart).

## Which routes are worker-level and which are tenant-scoped

The [OpenAPI document](../reference/openapi.md) includes the admin operations
alongside the tenant API. It supplies methods, paths, path parameters, and
schemas where the generator has them. Using a single document gives both
surfaces one drift guard and one input for client generation. The entries
carry `x-cleat-admin-api: true` even when the flag is off. See below for
credential scope, concrete status codes, refusal reasons, and `X-Confirm`
requirements.

Scope was first audited on 2026-09-24 from `cmd/cleat-worker/app.go`. The registrations
now live in the inventory in `routes.go` and `routes_core.go`. The guarded-route rows at the end of the table were
summarised on 2026-12-29 from their sections below, and checked against `routes_workflows.go`, `routes_core.go`,
`plugins/scheduler/routes.go` and `auth/operator_scope.go`.

| Operation or family | Scope and operational constraints |
|---|---|
| Drain | **Worker-level.** `POST` needs an operator credential and refuses a tenant key with `403`; `GET` (read-only status) is open to any authenticated tenant key or admin-scoped operator key. See [the drain lifecycle](#get-apiadmindrain-is-read-only-and-post-is-a-cordon). |
| Admin health | **Worker-level.** An operator credential gets the full detail. A tenant key gets only `live`, `ready`, `not_ready`, `degraded` and `draining`. During a database outage, key lookup prevents access. |
| Admin capabilities | **Worker-level, operator credential only.** A tenant key gets `403`. On an unsharded PostgreSQL worker, failure to read the change-feed switch returns `501`. The worker reads the switch per request, so changes take effect without a restart. |
| Retention sweep | **Worker-level, operator credential only.** A tenant key gets `403`. With the application login the sweep operates on the worker's own tenant data. |
| Id-only instance actions | **Tenant-scoped.** The caller's tenant must own the instance. |
| Tenant-named instance actions | **Tenant-scoped.** An operator can act across tenants as described [below](#acting-on-another-tenant). |
| Reset a run to a step (`reset`) | **Tenant-scoped**, in both families with the other instance actions. Starts a new run from the first N events of a run. See [resetting a run to a step](#resetting-a-run-to-a-step). |
| Tenant creation | **Operator credential only.** A tenant key gets `403`. Creation returns `409` on a worker whose connection is exempt from row-level security. See [the startup check](../explanation/postgresql-schema.md#the-startup-check). |
| Provisioning confirmation | **Operator credential only.** The caller must be the principal that created the tenant. |
| Read tenant quota (`GET`) | **Admin** for any tenant. **Provision** for a tenant its principal created. Tenant keys get `403`. |
| Create or replace tenant quota (`PUT`) | **Admin** for any tenant. **Provision** for a tenant its principal created. Tenant keys get `403`. |
| Recovery key | **Admin-scoped operator key only.** A provision-scoped key or tenant key gets `403`. The tenant must have no live key. |
| Guarded cancel (`cancel-guarded`) | **Tenant-scoped, tenant key.** Refused unless the tenant that holds the run is the incarnation the key authenticated as. A credential whose key resolves to no incarnation gets `403 incarnation_unauthenticated`. An operator key never reaches the route: it is confined to `/api/admin/*` and gets a plain `403` on this path. `501` on MySQL and on a sharded worker. See [guarded cancel](#guarded-cancel-cancel-guarded). |
| Guarded schedule writes (`set-enabled-guarded`, core and `scheduler` plugin) | **Tenant-scoped, tenant key**, with the same incarnation rule and the same `403 incarnation_unauthenticated` for a key with no incarnation. An operator key is refused before the handler (a plain `403` on the core route, `401` on the plugin route). `501` on MySQL, and where the worker cannot take the tenant lock. See [guarded schedule writes](#guarded-schedule-writes-set-enabled-guarded). |
| Drained suspend and drop (`suspend-drained`, `drop-drained`) | **Operator credential only.** **Admin** for any tenant. **Provision** for a tenant its principal created; any other tenant, or one that does not exist, gets `404`. A tenant key gets `403`. PostgreSQL and SQL Server only: `501` on MySQL and on a sharded worker. See [the drained routes](#guarded-suspend-drop-and-resume-the-drained-routes). |
| Drained resume (`resume-drained`) | **Admin-scoped operator key only.** A provision-scoped key gets `403` at the scope gate, as does a tenant key. Same `501` on MySQL and on a sharded worker. See [the drained routes](#guarded-suspend-drop-and-resume-the-drained-routes). |

The id-only tenant-scoped routes are checked by `callerOwnsTarget` before anything runs, and answer 404 (never
403) for another tenant's workflow, so they do not confirm it exists. They sit behind the flag because they are
destructive operator actions, not because they cross tenants — the tenant-named form below is the one that
crosses, and only for an operator.

## Creating a tenant

`POST /api/admin/tenants` creates a tenant, and `POST /api/admin/tenants/{tenant}/confirm` ends the handshake.
Both need an **operator credential** (a tenant key is refused with `403`, because a tenant key reaches
`/api/admin/*` when this flag is on and must not create tenants), and both answer `501` on a worker that cannot
provision: MySQL, which is single-tenant, or a sharded worker.

On a single-database PostgreSQL worker with `--tenant-isolation=role`, enable role
creation with `--tenant-role-provision-db-file`. Mount a file readable only by the
worker (mode `0600`) containing one PostgreSQL URL. Use the same direct, stable
writable primary database as `--db` and let the worker set the URL's search path
from `--schema`. The provisioning pool has two connection slots and uses the URL
from this file for role-mode create and replay. Confirm uses the runtime
connection. See [worker configuration](../reference/worker-config.md#tenant-role-provisioning)
for PostgreSQL grants and log settings.

A worker without this configuration, or without support for role-mode create,
returns `501 role_provisioning_unsupported` before the access audit middleware.
A configured connection or role operation that fails returns
`503 role_provisioning_failed`. After correcting a startup configuration failure,
restart the worker. A failed role operation rolls back the new tenant, role,
schema, mapping and provisional key together. An org created by name may remain.
Retry with the same tenant UUID after correcting the failure or after a lost
response. A matching replay reuses an existing registration without resetting
the password. It can repair a matching tenant with no role registration if its
canonical login and schema names are free. Failed replay preserves any existing
credential.

A service that only creates tenants should hold a **provision-scoped** operator key, not an admin one:

```bash
cleatctl operator-key create --scope provision --principal clew-service --description "tenant provisioning"
```

The `principal` is a name you choose. Rotating the key keeps authority over the tenants it created.

A provision-scoped key reaches only these routes, and the handler further limits it to tenants its principal created:

- `POST /api/admin/tenants`
- `POST /api/admin/tenants/{id}/confirm`, `suspend`, `suspend-drained`, `drop-checked` and `drop-drained`
- `GET /api/admin/tenants/{id}/drop-plan`
- `GET` and `PUT /api/admin/tenants/{id}/quotas/{resource}`
- `DELETE /api/admin/tenants/{id}`

Every other `/api/admin/` route answers it `403` at the scope gate, before the handler runs: drain, health,
capabilities, the retention sweep, both instance-action families, `recovery-key`, `resume`, `resume-drained` and
`DELETE /api/admin/tenants/{id}/tombstone`. The tenant id in the path must be in the canonical lower-case, hyphenated
spelling.

```bash
curl -X POST -H "Authorization: Bearer $PROVISION_KEY" -H 'Content-Type: application/json' \
  http://worker:8080/api/admin/tenants \
  -d '{"tenant_id":"<uuid, optional>","display_name":"Acme","org_name":"Acme Org","key":{"description":"first key"}}'
```

See `ProvisionTenantRequest` in the [OpenAPI document](../reference/openapi.md)
for the JSON schema. These fields affect identity and retries.

| Field | Operational meaning |
|---|---|
| `tenant_id` | optional. A UUID **you** choose makes the create idempotent. The nil UUID is refused (it is the default tenant). Omitted, one is generated. |
| `name` | optional, unique across the whole deployment (not per org). Omitted, it is the tenant id. |
| `display_name` | does not affect identity. |
| `org_id` **or** `org_name` | exactly one. `org_name` finds the org or creates it. |

**The key is provisional until you confirm it.** The create returns `201` with a key that authenticates
immediately and **lapses after 15 minutes** (`valid_for_seconds`). Store it durably, then
`POST /api/admin/tenants/{tenant}/confirm` with `{"key_id": "<the key_id the create returned>"}`: that key becomes
permanent. **Confirm names the key**, because a repeated create can replace it: if a retry and a stalled original both
reach the worker, the second is issued a new key and the first is revoked, and a confirm that took no key id would
make permanent whichever one was live, possibly one nobody holds. A confirm of a replaced key is `409`.

To replay the create, use the same creator principal, tenant ID, name, and org. When the tenant has
**no live confirmed key**, the replay returns `200` with the tenant and a **fresh provisional key** and
revokes earlier provisional keys. A live key is neither disabled nor expired. This works after a lost response
or a crash before storing the key, and when all previously confirmed keys are disabled or expired.
If any confirmed key is still live, the replay returns `200` with the tenant and **no key**.
Successful replays are audited on the tenant's chain. The worker's `admin: provision tenant` log
records `outcome=replayed` and `key_issued=true` when the replay issues a key.

| Request | Result |
|---|---|
| id free, name free | `201`, the tenant and a provisional key |
| id exists, same name and org, created by this principal, no live confirmed key | `200`, the tenant and a fresh provisional key |
| the same, with a live confirmed key | `200`, the tenant and no key |
| id exists, created by this principal, with a different name or org | `409 tenant_differs`, with `fields` naming which |
| id exists and **another principal** created it, or it was made offline | `409 tenant_exists`, with nothing about the tenant |
| name held by another tenant | `409 name_taken` |
| `org_id` names no org | `404` |
| confirm, the named key lapsed, was replaced by a repeat, or is not this tenant's | `409 no_provisional_key`: repeat the create |
| confirm, not this principal's tenant | `404` |
| confirm without a `key_id`, or a malformed one | `400` |

A tenant made offline (`cleat-worker --create-tenant`) has no recorded creator, so no provisioner can replay or
confirm it: this route can only ever mint a key for a tenant it created. The creation is audited on the new
tenant's own chain, with the principal as the subject.

### From Go: `backendkit`

`backendkit` wraps both calls, and the handshake's ordering is yours to keep: **store the key, then confirm it.**

```go
admin := backendkit.NewProvisioner(backendkit.New(workerURL, backendkit.WithAPIKey(provisionKey)))

// TenantID is a UUID you choose, and it is required: it is what makes a retry safe.
tenant, key, err := admin.EnsureTenant(ctx, backendkit.TenantRequest{TenantID: id, OrgName: "Acme Org"})
switch {
case errors.Is(err, backendkit.ErrTenantExists), errors.Is(err, backendkit.ErrNameTaken):
    return err // someone else's tenant, or a taken name: repeating it unchanged cannot help
case err != nil:
    return err // anything else: repeating the same call is safe
}
if key != nil { // nil once a key has been confirmed
    if err := saveKey(ctx, tenant.ID, key.Secret); err != nil { // durably, before confirming
        return err
    }
    if err := admin.ConfirmKey(ctx, tenant.ID, key.KeyID); err != nil {
        return err
    }
}

// Then act for the tenant with its own key. The library keeps no keys: lookupKey is yours.
clients := &backendkit.TenantClients{Base: backendkit.New(workerURL), KeyResolver: lookupKey}
c, err := clients.For(ctx, tenant.ID)
```

A `FirstKey` is redacted when it is printed, logged with `slog` or JSON-encoded, so read `key.Secret` to store it and never an encoded copy. The type's doc says what that does not cover: `fmt` cannot call a method on an unexported struct field, so a `FirstKey` held in one still prints its secret under `%v`. Each refusal in the table above has a sentinel (`ErrTenantExists`, `ErrNameTaken`, `ErrTenantDiffers` with the differing fields in a `*TenantDiffersError`, `ErrOrgNotFound`, `ErrNoProvisionalKey`, `ErrProvisioningUnavailable`), wrapped beside the `*UpstreamStatusError`. A **confirm's `404` has no sentinel**: the worker answers it identically for a missing tenant, a tenant this credential did not create, and a worker with the admin API off, so the client cannot say which.

## Rotating a tenant's own key (`/api/keys`)

A tenant manages its own API keys with its own key. These routes are **not** under `/api/admin/` and do not need
`--enable-admin-api`; they need authentication (`--require-auth`, the default), because a tenant that the worker
did not authenticate has no identity to rotate. With authentication off they answer `403`. An **operator** key is
refused with `403` here too: an operator has no tenant, so there is no key set for it to manage.

The [OpenAPI document](../reference/openapi.md) supplies the key schemas.
The operation names below orient the status, limit, and ordering rules.

| Request | Result |
|---|---|
| Mint a key | `201`. The secret is shown once. `expires_at`, when given, must be an RFC 3339 timestamp (for example `2027-01-02T15:04:05Z`), in the future, and at or before **2038-01-01T00:00:00Z**. A `400` names the rule it broke; the 2038 limit applies to all databases because MySQL's timestamp columns end in January 2038. The key is permanent immediately. |
| List keys | `200`, newest first. The list omits secrets and hashes. The history listing is the 200 most recently created keys, revoked and expired ones included, so an older key can fall outside it. |
| List the live keys: `GET /api/keys?live=true` | `200` with `live_only: true`: every enabled, unexpired key, provisional ones included, with no row limit, so keys outside the 200-row history window are listed too. Any other value, or none, keeps the history listing. The database clock selects the rows and the worker clock computes each key's `status`. |
| Revoke a key | `404` for a key outside the caller's tenant. Revoking an already revoked key returns `200` with `already_revoked`. |
| a revoke that would leave the tenant with **no live key** | `409 last_key`. Repeat with `?force=true` to do it anyway. |
| a mint when the tenant holds 25 live keys | `409 key_limit`: revoke one first. |
| a malformed body, an unknown field, trailing data, an `expires_at` that is not an RFC 3339 timestamp, a past `expires_at`, an `expires_at` past 2038-01-01, a `key_id` that is not a UUID, a `force` that is not a boolean | `400`; a body over 16 KiB is `413`. |

To rotate: mint the replacement **with the old key**, store it, check it works, then revoke the old key **with
the new one**. The old key stops authenticating at once. The tenant is always the one the credential proves; there
is no way to name another in the request.

The last-key rule serialises on the tenant's row, so two concurrent revokes of a tenant's last two keys leave
exactly one standing (measured: without the lock both succeed, on PostgreSQL and on SQL Server). It protects
against a mistake, not against a determined caller: `?force=true` removes the last key, after which only an
operator can restore access: `POST /api/admin/tenants/{tenant}/recovery-key` (below), or `cleat-worker
--generate-api-key` offline.

### The incarnation a key resolves to

A key authenticates a tenant, and a tenant id can be reused: a tenant that is dropped and recreated under the same
id is a second **incarnation** of it. On PostgreSQL and SQL Server `GET /api/keys` answers with

    X-Cleat-Tenant-Incarnation: <decimal>

the incarnation of the tenant row the authenticating key resolved to. The key's own resolution statement reads it
beside the key row, so it is the incarnation the request **authenticated as**, and it stays that for the life of the
request: a request held while the tenant is dropped and recreated still answers with the first incarnation, and
the key of the second incarnation answers with the second. It is never a later read of the tenant row. A guarded
write (the routes that take an `incarnation` in their body) compares it with the body's and with the locked row's.

The header is **absent**, on a `200` as on any reply, when the worker cannot say:

- on **MySQL**, which has no tenant table to read it from (the guarded routes answer `501` there);
- on a **worker that predates it**;
- when the key's resolver is one of the engine's own stores (`PostgresStore`, `MSSQLStore`, `MySQLStore`,
  `ShardedStore`) and not `auth.TenantStore`, which reports none by design;
- for an operator credential, which has no tenant.

A route that needs an incarnation refuses a request that has none. A client must treat a missing header as "unknown",
never as zero.

The statement joins the tenant row with a `LEFT JOIN`, so which keys authenticate is unchanged. The cost of the join
is **UNMEASURED** (one more primary-key lookup per authenticated request). On SQL Server the key table is read
`WITH (REPEATABLEREAD)`, which holds the key row's shared lock to the end of the statement, so a concurrent
`UPDATE` of that same key row (revoking or expiring it) waits for the resolution to finish. With read-committed
snapshot off, that lock and the row lock a tenant drop takes on the tenant row are taken in opposite orders by the
resolver and the drop, so the two can deadlock and SQL Server picks the victim. If the resolver is chosen the caller
gets a `401` for a tenant that is being dropped; if the drop is chosen it fails with error 1205 and can be
repeated. **UNMEASURED.**

### `admin.lock_tenant_incarnation()`

A guarded write locks the tenant's row before it compares incarnations. The migration that adds the routine
(PostgreSQL `036_a_lock_tenant_incarnation.sql`, SQL Server `051_a_lock_tenant_incarnation.sql`) takes **no tenant
argument**: it locks the row of the tenant the session's context already names, with the lock a tenant drop takes
(`FOR UPDATE` / `UPDLOCK, ROWLOCK`), and returns that row's incarnation, or NULL when there is no such row. With no
tenant in the session it raises. Callers open a transaction first, because the lock lasts to the end of it; on SQL
Server a call outside a transaction is refused.

| | PostgreSQL | SQL Server |
|---|---|---|
| Shape | `admin.lock_tenant_incarnation() RETURNS bigint`, `pg_proc.pronargs = 0` | procedure with one `@incarnation BIGINT OUTPUT` parameter |
| Runs as | `SECURITY DEFINER`, `search_path = pg_catalog, admin` | the caller, under ownership chaining |
| `EXECUTE` | revoked from `PUBLIC`, granted to `cleat_app` | revoked from `PUBLIC`, granted to `cleat_app_role` |

With `--plugin-db` the plugin pool's role was not granted it, so the guarded plugin route answers `501` there
rather than locking a row in a database it cannot reach: the next section says how a worker decides that.

## Guarded schedule writes (`set-enabled-guarded`)

Two routes enable or disable a schedule **only if the tenant that holds the id is still the one the request's key
authenticated as**. A tenant that is dropped and recreated under the same id is a different tenant with the same
name, and `/enable` and `/disable` write to whichever holds the id when they run.

| | Method and path | Table |
|---|---|---|
| core | `POST /api/schedules/{name}/set-enabled-guarded` | `workflow_schedules` |
| plugin (`scheduler`) | `POST /schedules/{id}/set-enabled-guarded` | the plugin's `schedules` |

Both take a tenant key and a strict body, `{"enabled": <bool>, "incarnation": <integer>}`. `incarnation` is the
value `X-Cleat-Tenant-Incarnation` carried on the caller's last `GET /api/keys` (or on any earlier guarded reply).
Both fields are required: a missing or `null` field, an unknown field, data after the object, or an `incarnation`
below 1 is a `400` and nothing is written.

**Every reply the routes write carries `"guarded": true`**, the errors as much as the `200`, and
`X-Cleat-Tenant-Incarnation` when the key resolved to an incarnation. A reply with no `guarded` came from a worker
or a proxy that does not have the route, or was written before the route was matched: the authentication
middleware's `401`, and the core family's failure to open the tenant's store (`401`, `500`, `503`). Those carry no
`guarded` and no `detail`, and a caller reads them as "nothing was attempted".

| Status | `detail` | When |
|---|---|---|
| `200` | | written; `{"status": "enabled"}` or `{"status": "disabled"}` |
| `400` | | the body does not decode as above, a plugin id that is not a UUID, or enabling a plugin schedule whose cron has no future match |
| `401` | | plugin route only: no tenant on the request (`{"error": "tenant required"}`) |
| `403` | `incarnation_unauthenticated` | the key's resolution reported no incarnation (an operator credential, an engine store as the key resolver, an older resolver). Nothing was read or written |
| `404` | `schedule_not_found` (core) | no such schedule for this tenant |
| `409` | `incarnation_moved` | the key and the body name different incarnations (refused before any transaction), or the locked tenant row is not the key's incarnation, or there is no tenant row |
| `413` | | the body is over the route's bound (core: 4 KiB, fixed; plugin: `--plugin-max-body-size`) |
| `500` | | anything else; the text carries no driver error |
| `501` | none | MySQL: there is no tenant row to lock |
| `501` | `incarnation_lock_unavailable` | this worker cannot take the tenant lock where the schedules are written, or the function is not in that database (`42883`, `42P01`, SQL Server `2812`, `208`) |
| `404`, no `guarded` | | an **older worker**, which has neither route; nothing was written |

The order is fixed, and a refusal stops it: MySQL `501`, then the co-location verdict (`501`), then the tenant, the
id and the body (`401`, `400`, `413`), then the key's incarnation (`403`, or `409` when it differs from the body's),
then **one transaction** that takes `admin.lock_tenant_incarnation()`, compares the locked row's incarnation with
the **key's** (the body's value is compared only in the step before), reads the schedule (`404`) and writes. It never
falls back to `/enable` or `/disable`.

**Where each route is served** is decided once at startup, per route, by database **identity** (the cluster and the
database, `pg_control_system()` and the database OID on PostgreSQL; the server name and `DB_ID()` on SQL Server),
never by comparing connection handles and never by finding the function:

- **core**: served unless the worker is sharded (`--shards-file`: a tenant's row is on one shard and its schedules on
  another), is MySQL, or runs a store that cannot guard. Otherwise `501 incarnation_lock_unavailable`, before the
  body is read.
- **plugin**: served when the plugin runtime pool is the engine database. With no `--plugin-db` the plugin pool is a
  separate pool on the same database, and the route is served. With `--plugin-db` on another database it answers
  `501 incarnation_lock_unavailable` even where that database holds the function and a matching tenant row. A
  sharded worker with no `--plugin-db` keeps its plugin pool on shard 0, so the plugin route is served there while
  the core route is not. A host that embeds the plugin and does not set `Environment.GuardedWriteLockColocated`
  gets `501`.
- A probe that fails (a role that may not call `pg_control_system()`, a connection error) is `false`, logged at
  WARN with the error code only, and the route answers `501` until the worker restarts and probes again.

**Not done in this change:** the routes are served on the co-location verdict alone. Admitting a guarded write
through the schedule-coverage gate's generation (`docs/design/schedule-coverage-guard.md`) is a later change.

### The schedule listings' `X-Cleat-Schedules-Guarded` header

`GET /api/schedules` (core) and `GET /schedules` (the scheduler plugin) carry `X-Cleat-Schedules-Guarded: true` when,
for **that reply**, all three of these hold. The header is the whole claim: no other input (not the dialect, a flag,
or the repository's history) decides it.

1. **The route is served.** The worker serves that backend's `set-enabled-guarded` route (the co-location verdict
   above). It is never set on MySQL, on a sharded worker, or for the plugin listing under `--plugin-db` on another
   database.
2. **The enumeration is complete.** The reply is a `200` for the whole listing. A scan error or an error from the row
   iterator is the `500` it always was (`{"error": "failed to list schedules"}`), and an error reply never carries the
   header.
3. **Coverage is established.** The fleet-wide admission gate (`docs/design/schedule-coverage-guard.md`, `--coverage-controller-url`,
   `--coverage-engine-alias` and `CLEAT_COVERAGE_ADMISSION_TOKEN`) admitted the request **before the read** and
   confirmed it **after the read completes and before the status is written**. A generation that changes while the
   read runs is therefore withheld.

**Absent means "not established", never "not covered".** A worker with no coverage controller, a sharded or
`--plugin-db` worker (whose gate never admits), a controller that is unreachable, busy or refusing, an engine database that does not
hold the generation's permit, and a reply that is not a complete `200` all send no header, and a caller reads the
absence as "do not rely on this listing for a guard". A `200` with no header is still a correct listing.

**What it does not promise.** It is an observation at reply time that this listing was read while the gate admitted it.
It is **not** proof that the caller's schedules are co-located with the tenant row for a deletion (D-H in the
design), it says nothing about the next reply, and a reply can reach the caller after the generation it observed has
ended. A caller that drains a tenant still takes the guarded routes' own lock and compares incarnations; it does not
substitute this header for them. Admitting a guarded *write* through the gate's generation is not part of this
change.

**What it costs.** A marked-capable listing (a worker with a gate, on a served route) makes up to three controller
calls (admit, redeem, release) and two serializable reads of the engine database's coverage state per request. Each
controller call is bounded at 3 s and each read at 2 s, so a hung controller costs at most 13 s and the listing still
answers `200`, unmarked. A lineage holds at most 1024 admissions at once; past that the controller answers `503 busy`
and the listing is unmarked, never an error. While a listing is in flight it holds its admission, so it can lengthen a
generation revoke's drain by at most that one request's duration. A worker that cannot mark makes no controller call.
The per-request cost is **UNMEASURED**.

The core listing declares the header in the OpenAPI document (`GET /api/schedules`, an optional string on the 2xx response). The plugin's route is not in that document and is described here.

## A tenant's own audit read-logging and retention policy (`/api/tenant/policy`)

**READ** (`cmd/cleat-worker/app.go`, `api_tenant_policy.go`, `auth/operator_middleware.go`):
this tenant-plane path follows `/api/keys`; it is outside `/api/admin/` and needs no
`--enable-admin-api`. Both GET and PUT require a tenant API key and `--require-auth`.
An operator credential is refused with 403; authentication off is also 403.
Tenant keys have no finer scopes (`auth/tenant_keys.go`), so GET and PUT use the
same credential as listing and minting a tenant's own keys. The authenticated key
selects the tenant, including when a header tenant resolver is configured.

**READ** (`api_tenant_policy.go`): GET returns the stored fields below, `revision`,
read-only `bounds`, `in_effect: false`, and an `effect_notice` saying no worker reads
these values yet. S4 adds the audit reader; S6 adds the retention reader. PUT accepts
the policy fields and a required `revision` copied verbatim from GET (including null
for a tenant with no settings row). A successful PUT returns the same shape as GET.
A stale revision returns **409**: GET again before retrying. A change to execution
limits also invalidates the revision because both share the settings row.
READ (the handler capability checks): a store without the policy writer or bounds
reader returns **501**; a failed bounds read returns **500**, with no fallback.

| Policy field | Accepted value |
|---|---|
| `audit_read_logging` | `all`, `writes_only`, or null to clear |
| `retention_events_days` | positive 32-bit integer days, or null |
| `retention_completed_days` | positive 32-bit integer days, or null |
| `retention_dead_letter_days` | positive 32-bit integer days, or null |
| `retention_events_forever` | boolean or null |
| `retention_completed_forever` | boolean or null |
| `retention_dead_letter_forever` | boolean or null |

**READ** (`engine/tenant_policy.go`, design sections 5.1–5.3): the three retention
arms cover events and compaction state, completed runs, and dead-lettered runs.
The designed logging levels are `all` (record every request) and `writes_only`
(permit skipping only a tenant's successful GET/HEAD; keep operator requests and
refusals). **UNMEASURED** enforcement: S4 must add and test that decision; storing
either level here does not change logging today.

**READ** (`tenantPolicyWriteRequest.apply`): absent fields keep their stored value.
For each retention arm, presenting either field replaces that arm: days selects a
finite window; `forever: true` selects forever; null or `forever: false` clears it.
Days and forever cannot both be present and non-null, **even with forever false**.
READ: PUT is a partial update: filter the GET response to the fields being changed
and the revision before sending it; for a finite window send days and omit
the response's `forever: false`. Omit bounds and response metadata. Sending `forever: false` alone clears that
arm, including any existing finite window; omit the arm to keep it.
The response has null days and null forever for an unset arm, null days and true
forever for forever, or positive days and false forever for a finite window.

**READ** (same function): writes below `audit_read_floor` are refused, never clamped.
A changed finite window below its floor or above its ceiling is refused; forever is
refused only against a written ceiling. Messages name the refusing bound and value.
Unknown levels, non-positive days, conflicting retention fields, unknown body fields
(including `bounds`), and missing or non-string/non-null revisions return **400**.
Clearing an override is allowed; changing one field does not revalidate untouched
fields after an operator raises a bound. Worker retention flags are not consulted
by this route; their default-ceiling rule belongs to S6.

**READ** (`migrations/postgres/022_a_tenant_policy_and_the_operator_bounds_exist_and_read_as_unset.sql` and corresponding
MySQL 019 / SQL Server 028 migrations): the operator's singleton bounds row is
seeded with `audit_read_floor: writes_only` and all six retention bounds null.
This leaves today's behaviour unchanged: both levels are allowed and no retention
bounds are introduced. The default effective read-logging level remains `all`
(design section 5.1); GET reports an unset stored level as null.

### Setting the operator's bounds

**READ** (`cmd/cleatctl/setpolicybounds.go`): use the database credential with
`cleatctl set-policy-bounds`; a tenant cannot write bounds through HTTP. `--show`
prints the row as JSON. These flags change it:

```text
--audit-read-floor all|writes_only
--events-floor-days N       --events-ceiling-days N
--completed-floor-days N    --completed-ceiling-days N
--dead-letter-floor-days N  --dead-letter-ceiling-days N
--clear-events-floor       --clear-events-ceiling
--clear-completed-floor    --clear-completed-ceiling
--clear-dead-letter-floor  --clear-dead-letter-ceiling
--schema NAME              (PostgreSQL only; default public)
```

**READ** (`setPolicyBounds`): a non-positive or oversized bound, unknown read level,
floor above ceiling, simultaneous set and clear, `--show` with changes, or no action
is refused with exit **2**. Database failures exit **1**. The read floor cannot be
cleared; `writes_only` is its lowest value. Each clear flag removes one retention
bound. PostgreSQL `--schema` applies to both reads and writes; other dialects refuse
it. The command prints a warning that no worker reads these values yet.

**READ** (`setPolicyBounds`, design section 5.2): the command never rewrites a tenant's
stored policy. Raising the floor above a tenant's stored level takes effect through
the combine when S4 ships, rather than lowering or replacing that tenant's value.
This command is a read-modify-write with no concurrency precondition; concurrent
operators can overwrite each other's changes.

**UNMEASURED**: MySQL and SQL Server command execution and revision round trips are
left to the CI dialect runs of `TestSetPolicyBoundsOnEveryDialect` and
`TestTenantPolicyRouteOnEveryDialect`. PostgreSQL results and mutation evidence are
reported in the pull request. Audit middleware recording of PUT is READ from
`plugins/auditlog/middleware.go`, not separately measured here.

## Recovering a tenant that has locked itself out

A tenant can remove its own last key (`DELETE /api/keys/{key_id}?force=true`). After that nothing it holds
reaches `/api/keys`. `POST /api/admin/tenants/{tenant}/recovery-key` is how an operator gives it a way back
without a shell on a worker (cleat#3578).

    POST /api/admin/tenants/{tenant}/recovery-key
    X-Confirm: {tenant}
    {"reason": "the last key was revoked with force=true on 2026-10-30; the owner asked for access back"}

The `recovery-key` route requires an **admin-scoped operator key**. A provision-scoped key is refused
(`403`), as is a tenant key. The owner accepted [creator replay](#creating-a-tenant) as a supported
recovery path on 2026-12-17 (D-B). When the tenant has no live confirmed key, its creator can
replay the matching create request to get a fresh provisional key.

The rows are in the order the worker checks them, and a request that fails two checks gets the earlier row. The `400` and `413` share one row because the body-size check falls between the `400` checks on the id and the `400` checks on the body. The `404` and the three `409`s are decided inside the mint, under the tenant's row lock, in the order of their rows.

| Result | When |
|---|---|
| `403` | not an admin-scoped operator key: a provision-scoped key at the route's scope gate, a tenant key in the handler |
| `501` | no tenant provisioner on this worker: MySQL, or a sharded worker (the same `501` as the tenant lifecycle routes) |
| `400`, `413` | in this order: the id is not a UUID or is the default tenant; `X-Confirm` is not the same id, typed back; a body over 4 KiB is `413`; the body is not exactly `{"reason": …}` with, optionally, a positive `incarnation`; the reason is unacceptable (below); or `incarnation` is not positive |
| `404` | no such tenant, a dropped tenant (its row went with it) |
| `409 incarnation_moved` | the body carried an `incarnation` and the tenant that holds this id now is another incarnation of it (it was dropped and recreated). Nothing is minted, and the refusal is logged and **not** written to the tenant's audit chain: that tenant is not the one the operator meant |
| `409 tenant_suspended` | an operator suspended the tenant: resume it first |
| `409 tenant_has_live_keys` with `live_keys` | the tenant can still act for itself. Nothing is minted. This includes a recovery key minted a moment ago that has not lapsed, so **at most one is outstanding** |
| `201` with `key_id`, **`secret` (shown once)**, `provisional: true`, `expires_at`, `valid_for_seconds: 900`, `Cache-Control: no-store` | the tenant has **no live key** and is not suspended |

**`incarnation` is optional and binds the mint to one incarnation of the tenant.** It is compared with the tenant's
row under the same lock as the "no live key" guard, so a drop and recreate cannot slip in between the compare and the
insert: a key minted for the old incarnation goes with its drop. Absent, the mint is bound by the id alone, as before.
A worker that predates the field refuses the body (`400`, nothing minted), so a caller that sends it is never silently
unbound.

**The guard is one fact, decided in the transaction that mints, under the tenant's row lock:** the tenant has no
live key. It is the same lock `POST /api/keys` takes, so a tenant minting or revoking at the same moment and this
call are one serial decision. The key is **provisional** (15 minutes), so a reply that is lost lapses and the
operator can call again; a permanent key whose reply was lost would be live, held by nobody, and would block every
retry. It adds one key and revokes nothing.

**The reason is required** and is recorded in the audit row on **the tenant's own chain**, covered by the chain
hash, beside `operator:<key id>`: the tenant can read, in its own log, who recovered it and why. A refused
attempt (`409`) is recorded the same way, with what refused it. The reason must be non-empty after trimming, at
most 500 characters, free of control characters, and **must not contain an API key** (`cleat_sk_…` or
`cleat_op_…`, in any case) **or a standalone run of 64 hex digits** (the shape of a session token): the audit
chain is append-only, so a credential pasted into a free-text field would be in it for good, and the `400` does not
repeat the reason. The second rule also refuses a sha-256 digest, which is the same bytes; that is the price, and
the remedy is to cite the digest by its first 12 digits. The secret is in the reply and **nowhere else**: not
in the audit row, not in the log.

**What the tenant does with it:** use the recovery key to `POST /api/keys` for a permanent key, then `DELETE
/api/keys/{key_id}` the recovery key. Do not wait for it to lapse. This route does not rely on the confirm route.

**The confirm route can make a recovery key permanent, and an operator should not be surprised by it.** A recovery
key is a provisional key like any other, so `POST /api/admin/tenants/{tenant}/confirm` with its `key_id` makes it
permanent, and it then outlives its 15 minutes. Only the creator recorded on the tenant can do that: the principal
of the operator key that called `POST /api/admin/tenants`, or that key itself if it has no principal. That is an
identity, not a scope. An operator who did not create the tenant, such as an admin recovering a tenant that a
provisioning service created, gets `404`; an admin that created the tenant itself is its creator and can confirm
its own recovery key. The call needs that identity's credential and the recovery key's `key_id`, and its reply
carries no secret, so it does not hand the creator the key.

**What this does not stop, stated plainly.** An admin operator can recover a tenant that revoked its keys
*deliberately*. That is not new power: `cleat-worker --generate-api-key` gives anyone with a shell the same, and
`/api/admin/*` already reaches every tenant's runs. What the route changes is that the power is now reachable over
HTTP by a credential that can be stolen, which is why it is admin-scoped, why the tenant must hold no live key, and
why every use is attributed to the operator and recorded, with a reason, where the tenant can read it. PostgreSQL
and SQL Server only, like the rest of tenant provisioning.

## Managing tenant quotas

`GET /api/admin/tenants/{tenant}/quotas/{resource}` reads the quota.
`PUT /api/admin/tenants/{tenant}/quotas/{resource}` creates or replaces the complete quota.
Use a lowercase hyphenated UUID and a resource matching
`^[a-z0-9](?:[a-z0-9_-]{0,253}[a-z0-9])?$`, such as `workflow_starts`.
Use the literal path without percent encoding or a trailing slash.

Both methods return `200` with an opaque strong `ETag`, `Cache-Control: no-store`, and the complete JSON row.

```json
{"limit_count":1000,"window_seconds":3600,"enforce":true}
```

PUT requires all three fields. Use a positive signed 64-bit integer for
`limit_count`, a positive signed 32-bit integer for `window_seconds`, and
a boolean for `enforce`.

- Send `If-None-Match: *` to create a row.
- Send `If-Match` with the exact ETag from GET or PUT to replace that revision.
- After an ambiguous PUT, read the quota and compare it with what you sent. If
  the row differs, use the newly read precondition to deliberately reapply the
  change. Each successful PUT advances the tag, including identical replacements.

| Status | Meaning |
|---|---|
| `400` | A matched route has an invalid UUID, or the PUT body is malformed or incomplete. |
| `403` | A tenant key, or a provision key addressing a path outside its scope. |
| `404` | Tenant unknown or outside the caller's creator scope, quota absent on GET, or unmatched path or method. |
| `412` | Create found an existing row, or replacement found an absent row or a different revision. |
| `413` | PUT body exceeds `--max-body-size`. |
| `428` | PUT needs exactly one supported precondition. Lists, weak tags, duplicate headers, and `If-Match: *` are refused. |
| `501` | The worker is sharded or its quota capability is unavailable. |
| `503` | A transient quota store failure. See `Retry-After`. |

The creator comparison uses the same principal as suspend. Missing tenants,
tenants created offline, and tenants created by another principal all return
the same `404 {"error":"not found"}` to a provision key. On MySQL the tenant
registry has no creator field. An admin key can manage the default tenant's
quota, while provision keys receive the concealed 404.

`cleatctl quota set` accepts resource names outside the HTTP spelling. On a
case-insensitive collation, such a row can block an HTTP create with `412`.
Use the canonical spelling for rows that HTTP clients manage. Direct SQL
writers and older CLI versions must advance `updated_at` on every change for
ETag preconditions to detect their writes. Keep the quota table co-located with
tenant data for [complete tenant deletion](#dropping-a-tenant).

## Suspending and resuming a tenant

`POST /api/admin/tenants/{tenant}/suspend` and `POST /api/admin/tenants/{tenant}/resume` set and clear a tenant's
`suspended` flag. A suspended tenant may not start new workflows; `cleatctl suspend-tenant` documents exactly what
else it does and does not stop (runs already executing are not stopped). Suspending deletes nothing, and resume
undoes it. Both answer `200 {"tenant_id": "...", "suspended": true|false}`. Suspend is idempotent. Resume is idempotent
for the flag only: every resume also moves the tenant's `fence` (see [Planning a drop](#planning-a-drop)), including a
repeated resume and a resume of a tenant that was never suspended. They exist because
dropping a tenant (a later step) requires the tenant to be suspended first, and a service that creates tenants must
be able to take that step for the ones it made without holding a key that can suspend anyone's.

**What suspension does to work that arrives while it lasts.** A start by the API is refused with a `403`. A start by a
plugin on the tenant's behalf (a cron schedule, an event trigger, a job-queue dispatch) is refused too, and what it
was going to start is **dropped, not deferred**: resuming the tenant does not release a backlog of firings that
came due while it was suspended. Runs that were already executing finish, and reads are unaffected (cleat#3594).

| Caller | `suspend` | `resume` |
|---|---|---|
| admin operator key | **any** tenant, `200` | **any** tenant, `200` |
| provision operator key | only a tenant **its principal created**, `200`. Any other tenant, one made offline, and one that does not exist are all `404` with the same body | `403`: **never** |
| tenant key | `403` | `403` |

**A provision key can suspend and can never resume**, and that is deliberate. The flag is one bit and does not record
who set it. An admin suspends a tenant for non-payment, the trial-expiry sweep suspends one, `cleatctl suspend-tenant`
suspends one: if the service that created the tenant could clear the flag it could lift any of them, merely because
it created the tenant. To undo a provisioner's own suspension, use an admin key. (Recording who suspended was
considered and rejected for now: every writer of the flag would have to keep that record true, and a stale record
would reopen the hole.) Suspending a tenant an admin has already suspended succeeds and changes nothing.

A tenant key reaches `/api/admin/*` when the flag is on, and must not suspend a tenant, so the handler refuses it
itself. A provision key reaches `suspend` only with the tenant id in its one canonical spelling (lower-case,
hyphenated) and only with `POST`; any other spelling is `403` from the scope. Like provisioning, these routes answer
`501` on MySQL and on a sharded worker. The change is audited on the tenant's own chain, with the operator as the
subject.


## Planning a drop

`GET /api/admin/tenants/{tenant}/drop-plan` says what dropping a tenant would remove, and the two facts a drop
will require, without removing anything (cleat#3552). It is `cleatctl drop-tenant`'s preview as an API, for the
service that provisioned the tenant. It answers `200` with counts only, never a row:

```json
{"tenant_id": "...", "name": "acme", "suspended": true, "fence": 4, "now": "2026-12-27T10:00:00.123456Z",
 "unsettled_runs": 0, "unsettled_internal_runs": 0,
 "tables": [{"table": "workflow_instances", "rows": 12}, ...], "total_rows": 140,
 "plugin_tables": [{"table": "public.my_plugin_rows", "rows": 3}],
 "uncounted_plugin_tables": [], "skipped_plugin_tables": [],
 "retained": [{"table": "admin.tenant_tombstones", "reason": "the record this drop leaves: ..."},
              {"table": "admin.plugin_dep_overrides", "reason": "append-only audit record of an operator using ..."}]}
```

- `now` is the database's clock at the moment the plan's header was read (`clock_timestamp()` on PostgreSQL,
  `SYSUTCDATETIME()` on SQL Server), in UTC. Compare a deadline against it, never against the caller's own clock.
- `fence` is the tenant's drain fence: a value of one global sequence that every resume moves, to the next value of the
  sequence, and no suspend moves. A resume of a tenant that was never suspended moves it too. The plain routes do not
  compare it; the [drained routes](#guarded-suspend-drop-and-resume-the-drained-routes) do, so that a caller can detect
  that a resume happened between its read and its write.
- `unsettled_runs` is the number of the tenant's runs that have not reached a terminal status (not `done`, `failed`,
  `dead_lettered`, `terminated` or `cancelled`). A drop will require it to be `0` and `suspended` to be `true`. Note that
  suspending a tenant does not make runs that were already started finish; it stops new ones.
- `unsettled_internal_runs` counts runs in the same unsettled statuses whose exact definition version has internal
  exposure. Updated workers include this field even when the count is zero. Older workers omit it.
- `tables` lists every table counted, zeros included, so an empty table and an absent one do not look alike. On
  PostgreSQL the tenant's data is counted in the tenant's own scope and the `admin.*` tables on the admin
  connection; on SQL Server one list, derived from the catalogue, is counted in the tenant's scope.
- `plugin_tables` are the per-tenant tables plugins have registered in `admin.plugin_tables` (PostgreSQL; on SQL Server
  they are already in `tables`). A registered table the tenant's scope could not read is named in
  `uncounted_plugin_tables` instead of being reported as empty, and a registry row that names a table that does not exist
  in `skipped_plugin_tables`; `admin.drop_tenant` still deletes the former and skips the latter.
- `retained` names the tables a drop **keeps**, each with the reason, so that a reader is not left to infer from what is
  removed what survives. Nothing in it is counted into `total_rows`, and nothing is on both lists. Today it holds the
  tombstone a drop writes (see below) and `admin.plugin_dep_overrides`, the append-only record of an operator deploying
  past an unmet plugin dependency, whose tenant column is `for_tenant_id` for that reason; a table that must outlive its tenant (an append-only audit record) is added
  here, and must not carry a column named `tenant_id` on SQL Server, whose `admin.drop_tenant` deletes from every table
  that does.
- It is a snapshot taken statement by statement, not a moment and not a lock: each count is read separately, so a run that starts or finishes while the plan is read can make two counts disagree by one, and runs can start or finish between the plan and a drop. A drop checks what it requires for itself.

Who may call it is the same as `suspend`: an admin-scoped operator key for any tenant; a provision-scoped key only for a
tenant its own principal created; a tenant key never. A tenant that does not exist, one the caller did not create and
one made offline all answer the same `404`. The default tenant answers `400`. PostgreSQL and SQL Server only.

## Dropping a tenant

`DELETE /api/admin/tenants/{tenant}` removes a tenant and everything it owns (cleat#3552). It is the destructive step
of the provisioning API, so it is refused unless every one of these holds, checked in this order:

1. The caller is an operator whose scope reaches the route, and the id is a UUID that is not the default tenant (`400`).
2. The **`X-Confirm` header is the tenant's id, typed back**, exactly as the lower-case canonical string (`400` otherwise).
   It is a header and not a query parameter because query strings are logged. It is checked before anything is read, so
   a malformed request reveals nothing about a tenant.
3. The request includes **`X-Audit-Loss: accepted`** (`400 audit_disposition_required` otherwise). The plain
   DELETE binds to the tenant ID and rejects either checked header with `400`.
4. The tenant exists and the caller has a claim to it: an admin-scoped key has one to any tenant, a provision-scoped key
   only to a tenant its own principal created. A tenant that does not exist, one the caller did not create and one made
   offline all answer the same `404`.
5. The tenant is **suspended** (`409`, `"reason": "not_suspended"`), so no new work is arriving.
6. The tenant has **no unsettled run** (`409`, `"reason": "unsettled_runs"`, with `"unsettled_runs": N`). Settle or
   cancel them first; `GET …/drop-plan` shows the count. A drop does not stop a run that is executing, because
   removing its rows makes its next heartbeat fail on a fence it no longer has.

Steps 5 and 6 are checked in the same transaction as the drop, under a lock on the tenant's row, so a resume cannot slip
in between the check and the delete.

**A drop deletes the tenant's audit trail** (`audit_events` and `audit_chain_heads`), with the rest of its data. If you
need that history, run [`cleatctl audit export`](../reference/audit-log.md) for the tenant **before** the drop.

```json
{"tenant_id": "...", "dropped": true, "already_dropped": false, "dropped_at": "2026-10-30T04:00:00.000000Z",
 "dropped_by": "clew-service", "incarnation": 27, "audit_expectation": "none", "audit_chain": {"seq": 41, "hash": "…"},
 "audit_domain_chain": {"seq": 9, "hash": "…"}}
```

### Checked drop

Use `POST /api/admin/tenants/{tenant}/drop-checked` with `X-Confirm`, the positive
`incarnation` returned by `GET …/drop-plan` as `X-Tenant-Incarnation`, and exactly
one audit disposition:

- **`X-Audit-Expect`** carries the coverage printed by [`cleatctl audit expect`](../reference/cli.md#cleatctl-audit-expect).
  Export and verify both streams in every schema holding the tenant's audit data
  before requesting the drop. The worker compares heads and event counts under
  the writer's locks and verifies the audit relations used by the delete.
  `409 audit_moved` means the comparison or relation check failed and the
  transaction rolled back. `409 audit_unchained` requires explicit acceptance
  of loss for rows outside the hash chain, which hashes cannot authenticate.
- **`X-Audit-Loss: accepted`** binds the request to the plan's incarnation and
  accepts loss of the audit trail. The plain DELETE and this checked form log the
  same acceptance warning after commit. A repeat adds no acceptance warning.

A match reports `audit_expectation: "matched"` and `audit_chains` in schema lock
order, with access before domain. The match covers the heads and counts in the
compared relations. A writer that waits out the drop can subsequently append to
a new chain. The reply reports accepted unchained loss through the scalar
`audit_unchained_loss` count. For either accepted-loss route the first reply
reports `audit_expectation: "none"`.

A checked request for an absent or concealed tenant returns
`404 tenant_not_found`. A visible tenant or tombstone with a different
incarnation returns `409 incarnation_moved` and identifies the requested
incarnation. A worker from before S5k returns a reason-less `404` to an admin
key or a scope-gate `403` to a provision key. In a mixed fleet, check which
worker the request reached and whether the provision key reaches the new route.
backendkit sends the checked request once and never falls back to DELETE.

If a restore does not preserve the sequence history, re-baseline saved plans by
fetching fresh drop plans and re-verifying exports before issuing any drop.

**The tombstone.** The same transaction writes a row to `admin.tenant_tombstones` (`007_a_dropped_tenant_leaves_a_tombstone.sql`, PostgreSQL and SQL
Server) holding the tenant's name, org, creator, who dropped it, when, and where **each** of its audit chains ended
(`audit_chain` and `audit_domain_chain` are each `null` when the tenant had no chain in that stream; the first is the
**access** head, which is every chain that exists until a later slice writes a `domain` row). The audit log's row for
the request is enqueued after the handler returns, so a crash in between can lose it; the tombstone cannot be lost
without the drop. It does three things:

- **A repeat is safe.** Repeating a drop that succeeded answers `200` with `"already_dropped": true` and changes nothing,
  so a caller whose response was lost can repeat the request. Who may see that is decided as for the tenant: a
  provision-scoped key sees it only for a tenant it created.
- **The id cannot be reused by accident.** `POST /api/admin/tenants` with a dropped id answers `409`,
  `"reason": "tenant_id_dropped"`, and creates nothing (no org either), until an admin deletes the tombstone (below). What the worker, its caches and the logs still hold
  under the id would otherwise be inherited by a new tenant.
- **A start for a dropped tenant is refused**, as for a suspended one.

**What the audit log records.** The request is recorded on the **default** tenant's chain, attributed to the operator, with
the dropped tenant's id in the path. It is deliberately not recorded on the dropped tenant's own chain: that chain is
deleted with the tenant, so a row there would be recorded and then removed. The tombstone holds the head of **each** of
the deleted tenant's chains (each one's last `seq` and `hash`), so a copy of either chain taken earlier can still be
checked against where it ended.

**What the reply does not promise.** The tenant's keys and rows are gone when it returns. The one thing a worker still
holds for it is the egress allowlist, which is cached per tenant: a dropped tenant's entry is honoured until its TTL
(30 seconds by default) runs out, after which the lookup finds nothing and denies. Do not read the reply as "no worker is
still acting for this tenant" within that window.

Who may call it is the same as `suspend`, and allows both the plain and checked forms: an admin-scoped key for any tenant, a provision-scoped key only for a tenant its own principal created, a tenant
key never. PostgreSQL and SQL Server only, and not on a sharded worker.

**A provision-scoped key may drop the tenants its own principal created** (owner decision D54, 2026-10-30). This
supersedes the design discussion's earlier line that a drop would be operator-only and never the provisioner's: a service
that deletes an org removes the org's tenant with the key it created it with, so the callers are the same as for `suspend`.
The drop is refused while any run is unsettled, is tombstoned and is audited, and it is irreversible.

### Deleting a tombstone, so a dropped id can be used again

```
DELETE /api/admin/tenants/{tenant}/tombstone
X-Confirm: {tenant}
```

A dropped id answers `409 tenant_id_dropped` on create until its tombstone is deleted. This is the one act that removes
it. It is **admin-only**: an admin-scoped operator key. A provision-scoped key is refused with `403` (by the scope gate,
and again by the handler), a tenant key is not an operator, and the default tenant has no tombstone. Reuse is its own
route and not a flag on create so that a service which can create tenants can never recreate an id that was dropped,
because what the worker, its caches and the logs still hold under that id would be inherited by whoever gets it.

`X-Confirm` must be the tenant's id, typed back, in the canonical lower-case spelling. It is checked before anything
is read.

The route waits for any disposal holding the tombstone and checks every inventoried audit table for the id.
If any rows remain, it answers `409` with `reason: audit_rows_remain`, `schema`, `table` and `count`.
If the table identities cannot be confirmed, it answers `409` with `reason: audit_moved` and
`phase: comparison_identity` (PostgreSQL) or `phase: release_inventory` (SQL Server).
Both conflicts roll back the tombstone deletion.

Release an id only after a held full stop began after the drop committed and every process that ran before
the drop has exited. Verify the stop with a refused connection and review each graceful shutdown log for
`AUDIT EVENT LOST`. Account for every plain tenant DELETE sent for the id. The sender must have exited or its
call must have returned with its context ended, and any intervening proxy's request timeout must have elapsed.
Under the stop, inventory and dispose of any audit rows using the procedure and operator commit checkpoint in
[tenant provisioning, Q5](../design/tenant-provisioning-api.md#6-q5-deletion).
After lifting the stop, run the inventory again immediately before calling the route. Every schema on the same
DSNs must be empty for the id. A queued append can land on a new tenant's chain if an old process survives reuse.

```json
{"tenant_id": "...", "tombstone_deleted": true,
 "tombstone": {"tenant_id": "...", "name": "acme", "org_id": "...", "created_by": "clew-service",
               "dropped_by": "operator:...", "dropped_at": "2026-10-30T04:00:00.123456Z",
               "audit_chain": {"seq": 41, "hash": "…"},
               "audit_domain_chain": {"seq": 9, "hash": "…"}}}
```

`created_by`, `audit_chain` and `audit_domain_chain` are each `null` when the tombstone had none.

**THIS DISCARDS THE AUDIT CHAIN ANCHORS, and you must archive the response.** The tombstone is the only record of where
each of the dropped tenant's audit chains ended (each chain's `seq` and `hash`, in `audit_chain` and
`audit_domain_chain`); the chains themselves were deleted with the tenant.
After the delete nothing says where either stopped, so a copy of a chain taken earlier can no longer be checked against
its end. The reply carries everything the row held, and the worker logs the same fields at `WARN` (ids, a name, a chain
position and a hash: observability data, not secrets), but neither is a durable record, so keep the response.

**The audit row records that it happened and not what was deleted.** The request is audited on the **default**
tenant's chain, attributed to the operator, with the tenant's id in the path and the status; an audit row has no field for
the tombstone's contents. (A durable record of deleted tombstones, and a detail field on the audit row, were considered
and not built.)

A repeat is **`404`**, not `200`: deleting a tombstone is a one-off operator act and not a step a saga repeats, and once
the id has been reused it may belong to a live tenant. An id that was never dropped is the same `404`. PostgreSQL and SQL
Server only, and not on a sharded worker.

## Guarded suspend, drop and resume: the drained routes

`suspend-drained`, `drop-drained` and `resume-drained` are the guarded forms of suspend, the drop and resume
(cleat#3552, S5c-2b). A plain suspend or drop acts on whatever the tenant is when the request arrives. These act on **one
incarnation of the tenant as the caller read it**, and refuse with a `409` if the tenant is no longer that: the caller's
deadline has passed, the tenant was resumed since its fence was read, or the id now names another tenant. All three are
PostgreSQL and SQL Server only, and answer `501` on MySQL and on a sharded worker.

    POST /api/admin/tenants/{tenant}/suspend-drained     {"not_after": "2026-12-27T12:00:00Z", "fence": 41, "incarnation": 7}
    POST /api/admin/tenants/{tenant}/drop-drained        {"not_after": "2026-12-27T12:00:00Z", "fence": 41, "incarnation": 7}
    POST /api/admin/tenants/{tenant}/resume-drained      {"incarnation": 7}

`fence` and `incarnation` are the values `GET …/drop-plan` reports. The bodies are strict: an unknown field, a second
JSON value, a `not_after` that is not RFC 3339, or an absent or non-positive `incarnation` is a `400` and nothing is
written. A `fence` or `not_after` field on `resume-drained`, which takes neither, is a `400`. The
plain `/resume` takes **no body** and is unchanged.

**The checks, in this order, after the tenant row's lock is held** (for a tenant that exists; the order is the contract: a request that is wrong
in two ways answers the first):

| # | Check | Refusal |
|---|---|---|
| 3 | `not_after` against the **database's** clock, read after the lock, so time spent waiting for the lock counts. At or past it | `409 request_expired` |
| 4 | the request carries a `fence` (suspend-drained and drop-drained) | `409 fence_required` |
| 5 | the `fence` is the tenant's current one | `409 fence_moved` |
| 6 | the `incarnation` is the tenant's | `409 incarnation_moved` |
| 7 | the write; for a drop, then `not_suspended`, `unsettled_runs` and the audit comparison, as the checked drop | the write, or `409` with that `detail` |

That is the order for a tenant that exists. `suspend-drained` has no `not_suspended` step (it suspends, and a tenant that
is already suspended is not refused for it) and its step 7 is `unsettled_runs` and then the write; `resume-drained` has
only the incarnation compare. **A `drop-drained` of a tenant that is already gone has its own, shorter order**, because
there is no live row to compare and the tombstone answers instead: the tombstone's `incarnation` first
(`409 incarnation_moved`), then the fence (`409 fence_required`, then `409 fence_moved`, against the fence that made the
tombstone), and no deadline check at all. A repeat that is wrong in two ways therefore answers `incarnation_moved` where
the live-row order would have answered `fence_moved`. A tenant that is gone and has no tombstone, or one the caller may not
see, is `404`.

`resume-drained` takes no deadline and no fence: it is a back-out, and a back-out that expires is not one. It compares
the incarnation on the locked row, resumes, and moves the fence like every resume.

**Every reply of the three carries `"guarded": true`**, the `4xx` and `5xx` ones as much as the `200`. A reply without it
came from a worker that does not have the route: the tenant tail answers an unknown tail `404 {"error":"not found"}`,
and a provision-scoped key is refused by the scope gate with a `403`, both written before any handler. **Treat a reply
without `guarded` as "nothing was attempted", never as a refusal of the guarded act.** The `409` body is
`{"error", "detail", "guarded"}`, plus `"unsettled": N` for `unsettled_runs`.

| Caller | `suspend-drained` | `drop-drained` | `resume-drained` |
|---|---|---|---|
| admin operator key | any tenant | any tenant | any tenant |
| provision operator key | only a tenant its principal created; any other, and one that does not exist, `404` | the same | `403` at the gate: **never** |
| tenant key | `403` | `403` | `403` |

`suspend-drained` suspends only if the tenant has **no unsettled run**, counted under the same row lock the guarded cancel
(`POST /api/workflows/{id}/cancel-guarded`) and the drop take, in the transaction that sets the flag. A cancel that races
the count waits for the lock and then finds the tenant suspended (`409 tenant_suspended`). A tenant that is already
suspended and drained succeeds; it is counted all the same. The `200` is
`{"tenant_id", "suspended", "fence", "incarnation", "guarded"}`: the `fence` and `incarnation` to carry into the next guarded request.

`drop-drained` is the checked drop with its binding in the body. It needs `X-Confirm` (the tenant id, typed back) and
exactly one audit disposition, `X-Audit-Expect` or `X-Audit-Loss: accepted`, as the checked drop; it refuses
`X-Tenant-Incarnation` (`400`), because the incarnation is in the body. A repeat of a drop that committed answers
`200 already_dropped` with the first reply's tombstone, **even past `not_after`**, and only to the principal that may
see the tombstone and only for **the fence that made it**: another fence, or a tombstone written with none, is `409
fence_moved`; no fence is `409 fence_required`; another incarnation is `409 incarnation_moved`, never `already_dropped`.
The tenant's drain fence at the drop is recorded on the tombstone.

**What the table cannot tell you.** `request_expired` is judged by the database's clock and not the caller's, so a
caller whose own clock runs ahead cannot make the worker accept a request past `not_after`; it can make it refuse one
early. And none of the three stops a run that is already executing: `suspend-drained` refuses while one is unsettled,
and the caller settles or cancels first.

## Guarded cancel (`cancel-guarded`)

`POST /api/workflows/{id}/cancel-guarded` is `/cancel` with the refusals a caller that is about to drop a tenant needs, and
**only if the tenant that holds the run's id is still the one the request's key authenticated as**. A tenant that is dropped
and recreated under the same id is a different tenant with the same name, and `/cancel` cancels whichever holds the id when it
runs. `/cancel` is unchanged.

The body is strict: `{"reason": <string>, "preemptive": <bool>, "incarnation": <integer>}`. `reason` and `preemptive` are
optional, as on `/cancel`. **`incarnation` is required** and is the value `X-Cleat-Tenant-Incarnation` carried on the caller's
last `GET /api/keys` (or on any earlier guarded reply). A missing or `null` `incarnation`, an unknown field, data after the
object, or an `incarnation` below 1 is a `400` and nothing was read or written. A body that named no `incarnation` was served
by the previous version of this route; it is a `400` now.

**Every reply the route writes carries `"guarded": true`**, the errors as much as the `200`, and `X-Cleat-Tenant-Incarnation`
when the key resolved to an incarnation. A reply with no `guarded` came from a worker or a proxy that does not have the route,
or was written before the route was matched (the authentication middleware's `401`, the family's failure to open the tenant's
store); a caller reads it as "nothing was attempted".

| Status | `detail` | When |
|---|---|---|
| `200` | | cancelled or requested, exactly as `/cancel` does it: `{"status": "cancelled"}` or `{"status": "cancellation_requested"}`, with `workflow_id` and `forwarded_from` when the verb went to the end of a continued run |
| `400` | | the body does not decode as above |
| `403` | `incarnation_unauthenticated` | the key's resolution reported no incarnation: an operator credential, an engine store as the key resolver, an older resolver, **and a worker started without `--require-auth`, which has no key**. Nothing was read or written |
| `404` | | no such run, a run of another tenant's, or an internal run: one body for all three |
| `409` | `incarnation_moved` | the key and the body name different incarnations (refused before any run is read), or the locked tenant row is not the key's incarnation, or there is no tenant row |
| `409` | `tenant_suspended` | the tenant is suspended or dropped, read under the tenant row's lock |
| `409` | `defer_phase_in_progress` | the run is `terminating`, or a claimed defer segment is running |
| `409` | `state_conflict` | the run is already settled |
| `413` | | the body is over the signal bound (not moved by `--max-body-size`) |
| `500` | | anything else; the text carries no driver error |
| `501` | none | MySQL: there is no tenant row to lock |
| `501` | `incarnation_lock_unavailable` | this worker cannot take the tenant lock where the run is (a **sharded** worker), or the function is not in that database (`42883`, `42P01`, SQL Server `2812`, `208`) |
| `404`, no `guarded` | | an **older worker**, which has no such route; nothing was written |

The order is fixed, and a refusal stops it: MySQL `501`, then the co-location verdict (`501`), then the body (`400`, `413`),
then the key's incarnation (`403`, or `409` when it differs from the body's), then `/cancel`'s own prelude (the `404` of a
foreign, an internal and an absent run), then **one transaction** whose first statement is `admin.lock_tenant_incarnation()`:
it compares the locked row's incarnation with the **key's** (the body's value is compared only in the step before), refuses a
suspended or dropped tenant, and then locks the run and cancels. Every step before the prelude reads only configuration, the
body and the request's context, so a request refused there is refused alike for a run the tenant owns, a foreign one, an
internal one and one that does not exist, and resolves no store. The lock order is the tenant row, then the run rows, which is
a drop's order.

**A sharded worker now answers `501 incarnation_lock_unavailable`**, where the previous version served it: the shard that holds a
run can hold its own `admin.tenants`, and that row is not provably the one a tenant drop locks. A worker started without
`--require-auth` now answers `403 incarnation_unauthenticated`, where the previous version served it.

## The guarded drain helpers: where they can run

`backendkit` carries the helpers that drive the routes above (cleat#3552): `DrainTenant` disables a tenant's schedules,
cancels every unsettled run with `cancel-guarded` and suspends the tenant with `suspend-drained`; `DropTenantDrained` sends
the fenced `drop-drained`; `BackOutDrain` and `RestoreSchedules` undo a drain, or find that its drop already happened. They
send only the guarded routes, and never the plain `/cancel`, `/suspend`, `/resume`, schedule enable or disable, or `DELETE`.

**The guarded drain is available on no deployment until D-I's coverage mechanism is enabled.** A drain may cancel runs and
suspend a tenant only when it knows no schedule can start another run behind it, and it knows that only from a schedule
listing that says so: `X-Cleat-Schedules-Guarded: true` on a complete `200`. Today a worker can set that header only if it is

- unsharded, with no `--plugin-db` (a sharded or split worker holds a withheld gate and never marks a listing), and on
  PostgreSQL or SQL Server (the MySQL worker refuses `--coverage-controller-url`);
- started with `--coverage-controller-url` and `CLEAT_COVERAGE_ENROLLMENT_TOKEN`. This worker enrolls nothing (only a sharded
  or split worker does); the token is required because the worker refuses to start with the controller URL and no token, and
  its schedule gate comes from the admission alias below; and
- started with `--coverage-engine-alias` and `CLEAT_COVERAGE_ADMISSION_TOKEN` (a different credential from the enrollment
  token), which together name its lineage and prove it to the controller's admission routes. Setting only one of the two is a
  refusal to start.

Against any other deployment `DrainTenant` cancels nothing, and what it returns says which refusal it met:

- a MySQL worker attaches no incarnation to its key replies (it has no `admin.tenants` to read one from), so the first
  step, the `GET /api/keys` probe, ends the drain at once with `ErrDrainUnsupported` and `LegacyPlans` set. Nothing is
  cancelled, disabled or suspended, and it does not wait. Only when the tenant has no usable key (none stored, or one the
  worker refuses with `401`) does that step take the lost-key read instead. That read is a `drop-plan`, which MySQL answers
  `501`, and then the drain ends with `GateRefusals` set;
- a sharded PostgreSQL or SQL Server worker has no tenant provisioner, but its key replies carry the incarnation, so the
  probe passes. The first `drop-plan` read answers `501`, and the drain ends at once with `ErrDrainUnsupported` and
  `GateRefusals` set; it does not wait;
- an unsharded worker that is not configured as above serves `drop-plan` but marks no listing guarded: after its stall wait
  the drain ends `ErrDrainUnsupported` with `UnguardedListings` set;
- a fleet in which some workers lack the guarded schedule routes answers the older ones with an unguarded `404`: the drain
  ends `ErrDrainUnsupported` with `Unguarded` set when every reply to a guarded-route send in the last round was unguarded,
  and `ErrDrainBlocked` when a round mixes a guarded reply with an unguarded one;
- `LockUnavailable` is only the guarded `501 incarnation_lock_unavailable` reply, from a worker that serves the routes and
  cannot take the incarnation lock.

A restore that meets a guarded `501` leaves the drain record `restoring`: a `501` settles nothing.

**The audit loss is accepted by the helper.** Every `drop-drained` the helpers send carries `X-Audit-Loss: accepted`: the
helper's signature has no audit disposition, so it records, between the operator's audit export and the drop, the caller's
acceptance of the loss of the tenant's audit rows with the tenant. The export therefore **precedes** `DropTenantDrained`;
nothing in the helper can check that it happened.

**Where the guarded drain is not available, and the deployment is unsharded and meets the co-location precondition below,
use the plain two-step drop** through `SuspendTenant` and `DropTenant` (with `AcceptAuditLoss()`), after the operator's audit
export. Stop the application's own starts and cancels first, and let the tenant's runs settle: the plain `DELETE` acts on
whatever the tenant is when it arrives.

**The co-location precondition**, for the plain `DELETE` and for every verb that drops: no worker that serves or has served
the engine database ran with `--plugin-db`, or with a shards file listing it beside another database; or every such other
database holds no row of the tenant. It is established from evidence that covers past workers and every shards file ever
deployed, as well as the current ones: the configuration history, or a read of each such database. **Where that history is
missing, the precondition is not established, and the `DELETE` is an engine-only delete:** it deletes the tenant from the
engine database and nothing else, and whatever the tenant has in the plugin database or in the other shard stays behind.

**A sharded worker serves no tenant drop** (`501`: it has no tenant provisioner). That does not cover a `DELETE` served by an **unsharded** worker on a database that is or was a shard: that worker serves
the route, and the precondition above is what makes it safe.

## Resetting a run to a step

`POST /api/admin/instances/{id}/reset` (and `/api/admin/tenants/{tenant}/instances/{id}/reset`) starts the same
workflow again as a **new run** whose history is the first N events of an existing run. The new run is `ready`,
replays those N events without calling anything, and then runs on live from step N. Use it when a run went wrong at
a known step and the steps before it were right: nothing before N is done twice.

```bash
curl -X POST "$WORKER/api/admin/instances/$RUN/reset" \
  -H "Authorization: Bearer $KEY" -H "X-Confirm: reset" -H "Content-Type: application/json" \
  -d '{"generation": 4, "step": 3}'
```

`generation` is the run's current generation, as for the other instance actions: a stale one is `409`
(`generation_mismatch`). `step` is required and has no default. The reply:

```json
{"status":"reset","old_run_id":"…","new_run_id":"…","old_status":"running","old_closed":true,"step":3,
 "reexecutes_from":{"step":3,"event_type":"call","service":"billing","op":"charge"},
 "cancel_request_dropped":false,
 "dropped":{"signals":1,"pending_signals_left":0,"promises":0,"children":0}}
```

**What N means.** N is an *event step*, as `GET /api/workflows/{id}/history` lists them. Steps `0` to `N-1` are
kept and step N is run again, so `reexecutes_from` names the event you are about to redo. `1 ≤ N ≤` the number of
events; N equal to the number of events keeps everything and runs on from the end. `0` is `400`: start a new run
instead. A step that falls **inside one call** that took several records (a retried call between its failed attempts
and its outcome, an await between the wait and its answer, a stream between its chunks, a failed scope acquisition
and its retry) is `400` and names the step the call began at: reset to that step.

**What happens to the old run.** An **open** run (`ready`, `running`) is closed as `terminated` with
`error_op = reset` and an `admin_action` audit event, and its generation is bumped, so a worker that still holds it
is fenced out and its next write is refused. There is no defer phase: its cleanup would undo the new run's work. A
**settled** run (`failed`, `terminated`, `dead_lettered`, `cancelled`) is left exactly as it is; nothing is
written to it. A run in its defer phase is `409`, whether it is waiting for a worker (`terminating`) or a worker has
claimed the segment and it reads `running` with cleanup still to finish: reset it once it settles. **A `done` run that
a worker completed cannot be reset:** the worker deletes a completed run's event history when it finishes it, so there
is nothing to copy, and the reply says so (`409`) rather than blaming the step. Start a new run from the workflow's
input instead.

The new run is linked to the old one with `continued_from`, the same link continue-as-new uses, so a signal, a cancel
or a terminate sent to the old id is delivered to the new run, and `GET` on the old id's terminal run finds it. The
price of reusing that link is that **a reset of a settled run cannot be told from a continue-as-new by the link
alone**: the old row carries no marker, and the step is recorded in this reply and in the request's audit row
(`old_run_id`, `new_run_id`, `step`). An open old run does carry `error_op = reset`. A run that has a successor
cannot be reset again, re-replayed or retried (`409`, naming the successor): reset the successor instead.

**A cancel already requested.** On an open run the request is carried to the new run. On a settled run it is not,
and the reply says `cancel_request_dropped: true`.

**What is dropped, and reported.** Everything the old run recorded at or after step N is not carried:
`dropped.signals` counts the `signal_received` events the new run will not see, `dropped.promises` and
`dropped.children` count the promises and child workflows created after N. Signals still *unconsumed* on the old run
are not carried: they stay on the old run, which is closed or settled, so nothing will read them and they are effectively
dropped (`pending_signals_left` counts them). Signals sent from now on go to the new run. **Update requests recorded after N
are dropped and not counted.** Carrying any of this over is not supported yet.

**Locks, scopes and queue slots.** The new run holds exactly what the first N events say it holds, decided in the
same transaction as the reset. A lock the prefix took and did not release is moved from the old run, or taken fresh
if the old run no longer holds it (a settled run has released it), with a new lease; if another workflow holds it now
the reset is `409` and changes nothing, and a lock whose row disappears while the reset runs (released, or
expired and reaped) is taken the same way. Anything an **open** old run took at or after N is released with it. A
settled run's leftover rows are not touched, and on a **sharded** store a lock or scope the old run took at or after
N lives on the shard its key hashes to, out of the reset's reach, so it stays until it expires and the new run's
re-executed acquire answers false until then. A scope is moved only
if the old run is open and still holds it and took no scope at or after N; releasing a scope records no event, so
otherwise the reset is `409` naming the step to reset to (a settled run whose last scope in the prefix succeeded can
only be reset to a step before that scope). A queue slot, and the run's own concurrency key, move to the new run, which
is then claimed like any other. On a **sharded** store a reset that would have to move or take a lock or scope is
`409`: those rows live on the shard their key hashes to.

**What is refused (`409` unless stated), each naming the step:** a run whose history was removed by
`--retention-days`; a **compacted** run, at any step (compaction deleted the rows below its first retained step, and
copying the compaction state is not supported; the worker compacts a run past `--compaction-threshold` events, 100 by
default); a prefix holding an unresolved ambiguous call (resolve it first), a defer-phase event, a child workflow, a
promise or an update request (reset to a step before it); a stored checksum chain that does not verify (the copy is
re-chained under the new run's id, and a tampered source is refused rather than laundered into a chain that verifies);
a run with no event history to copy (a `done` run a worker completed, or a run that has recorded nothing); a run
in its defer phase; a stale generation; a run that already has a successor; `400` for a step out of range or inside a
call.

**A step that failed after its side effect.** The new run's calls after step N get fresh idempotency keys (they are
derived from the workflow, the run and the step), so a call that had already taken effect before the old run failed is
made again by the new one. Check the external system before you reset to a step whose call is not safe to repeat.

## Acting on another tenant

`/api/admin/tenants/{tenant}/instances/{id}/…` addresses the same instance operations (force-complete, force-fail,
re-replay, reset, resolve) at an explicit tenant. That form is what an operator credential is for:

| Caller | May name | Result |
|---|---|---|
| `cleat_op_…` operator credential | **any** tenant | the operation runs against the named tenant. An operator has no tenant, so the id-only routes above refuse it with `401` — that is deliberate, and the cross-tenant capability exists only where the URL says which tenant. |
| tenant API key | **its own tenant only** | naming another tenant is `404`, not `403` (a `403` would confirm the tenant and the workflow exist). Naming its own tenant is identical to the id-only route. |
| **no identity at all**, with `--require-auth=false` | **nothing** | `401`. This is the one row where the named form differs from the id-only one, and the difference is the point: the id-only route falls back to the process-wide store, which is **one constant scope** no request can redirect, so serving an identity-less request there is safe. This route opens a store for whatever the URL names, so the same fall-back would let an unauthenticated caller reach **any** tenant. Naming a tenant requires something to name it. |

**Measured before that refusal existed**, with `--require-auth=false` on an identity-less request: naming another tenant opened that tenant's store and force-completed its workflow, `200 {"status":"completed"}`, audited as `operator=unknown`. The id-only route's posture under the same flag is unchanged.

**The tenant is in the path rather than looked up from the workflow id, and that is a security property rather
than a style choice.** Resolving it would need a read spanning tenants, which the store has no way to make:
PostgreSQL scopes by row-level security on `cleat.tenant_id`, MySQL by the tenant's own database, SQL Server by
its tenant predicates. Naming the tenant makes the **scope** the authorization — the store is opened for the
named tenant, so a workflow that tenant does not own is not visible at all and the caller gets a `404`. There
is no second comparison to keep in step with the scope, and no new cross-tenant read to get wrong.

A `{tenant}` that is not a UUID is `400`: it is bound to `cleat.tenant_id`, where a non-UUID is a cast error
raised by the policy rather than a clean refusal.

**Not included, on purpose:** tenant-level roles (`admin` vs `member`). The operator credential is one axis of
authorization and tenant roles are another; #2047 decision 2A still lets any authenticated tenant caller export
and verify its own audit log.

Routes outside `/api/admin/` (`/api/workflows`, `/api/definitions`, `/api/versions/...`, and the rest) are the
ordinary tenant API and are not affected by this flag.

## Calling them

```bash
cleat-worker --db "$DATABASE_URL" --enable-admin-api ...

# CLEAT_OPERATOR_KEY is an admin-scoped operator key (minted with `cleatctl --db "$DSN" operator-key create --description "..."`, whose default scope is admin);
# a tenant key is refused with 403.
curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" http://worker:8080/api/admin/drain
```

## The Helm chart

`adminApi.enabled` (default `false`) is what passes `--enable-admin-api`. It is a separate value on purpose:
a drain key being configured does not turn on a route that lets an operator key drain workers.

| `adminApi.enabled` | the pod's `preStop` hook |
|---|---|
| `false` (default) | `sleep` for `worker.preStopSleepSeconds` (5), so the pod leaves Service endpoints before SIGTERM arrives |
| `true`, with `auth.adminApiKey` or `auth.existingSecret` | `POST /api/admin/drain` with that key, which must be an **admin-scoped operator key**: a tenant key gets `403`, and the hook's `\|\| true` swallows it, so the pod terminates without draining |
| `true`, no key | the same `sleep`: the drain call cannot authenticate |

The kubelet sends SIGTERM as soon as the `preStop` command returns, and the drain hook returns when the POST is
answered (202), not when the drain is complete. What lets a run in flight finish is the worker's own SIGTERM
handling: it drains for `--shutdown-grace` (chart: `worker.shutdownGrace`, 20s) before it cancels anything. The
pod's `terminationGracePeriodSeconds` (chart: `worker.terminationGracePeriodSeconds`, 60) has to outlast the
`preStop` command plus that drain, and a template test fails if it does not. See
[zero-downtime-deploy.md](zero-downtime-deploy.md#what-sigterm-does) for what happens to a run that outlasts the grace.

Set `adminApi.enabled` only where the operator keys you have issued are trusted to drain workers and to run the
retention sweep, and put an admin-scoped operator key in `auth.adminApiKey` (or the Secret `auth.existingSecret`
names). **Whether a given chart's key is an operator key is not something the chart can check**: a tenant key there
fails silently.

## `GET /api/admin/drain` is read-only, and `POST` is a cordon

`POST` stops the worker claiming and reports `/readyz` 503 `draining`. It does not stop the process, so a
Kubernetes container is not restarted (and does not resume claiming) because something called it. `GET` reports
progress, and `complete` once nothing is in flight; it changes nothing. Before cleat#2285 the first `GET` after
the last run finished also cancelled the worker, so a status poll from any authenticated key stopped a worker
that had been asked to drain, and a drain nobody polled never finished. What ends a process now is SIGTERM.

## Adding an admin route

Follow the [inventory procedure](../reference/openapi.md#adding-an-operation)
and set `gate: gateAdminAPIOnly` on the route. Set `admin: true` on each
operation, with the auth class that matches what its handler admits:
`auth: authOperator` for an operation a tenant key is refused on, and
`auth: authTenantOrOperator` for one a tenant key also reaches (the health
detail, `GET` drain, and the instance-action families are of this second kind).
The served `security` is the same for both, so the label in the inventory is the
only record of the class, and the handler's own gate (`requireWorkerOperator`
and the like) is what enforces it. Give each operation its method, template,
handler name, summary, and example path. For a single handler, use the same handler name on
the route and operation. For a method walk or family, provide the operation
`serve` closures in addition to the route's dispatcher. The registration loop
applies the gate, and the document entry follows from the inventory.

`TestEveryAdminRouteIsAbsentUntilTheAdminAPIIsEnabled` checks the gate and
the admin metadata. Record whether the operation is worker-level or
tenant-scoped in the scope table above.

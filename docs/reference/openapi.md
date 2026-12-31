# The OpenAPI document

`GET /api/openapi.json` is the machine-readable description of cleat's
[HTTP contract](../design/implementation-boundary.md). The worker generates it
from the inventory used to register routes and dispatch their operations.
Handlers determine behavior such as replay, idempotency, and ordering. The
black-box contract suite is tracked in cleat#4883.

## Coverage

**READ** (`cmd/cleat-worker/routes.go`, `app.go`, and `openapi.go`). The
document includes inventory operations for infrastructure probes, workflow runs
and their subroutes, definitions and libraries, schedules, dead letters,
instances, keys, tenant policy, versions, the document itself, and the admin
API. The dynamic start operation is represented by literal
`POST /api/workflows/<name>/start` paths. The generator selects the newest
schema-bearing definition per name and emits a start path when its entry-point
schema contains parameters. Internal definitions are filtered out before
selection. Untyped definitions contribute no start path.

Admin operations share the document and carry `x-cleat-admin-api: true` and
the `admin` tag. A second document would require a new route. The admin API
already has public documentation, and sharing a document gives both surfaces one
drift guard and one input for client generation. Admin operations are listed
with either setting of `--enable-admin-api`. With the flag off they return the
same 404 as an unregistered path. See the [admin API guide](../operations/admin-api.md)
for access policy and operational behavior.

`cleat-mcp` builds its tool list from literal start paths and skips workflow
path segments containing braces (`cmd/cleat-mcp/main.go`). A workflow name is
written percent-escaped in its path key (`a/b` is `/api/workflows/a%2Fb/start`),
and `cleat-mcp` unescapes it, then lists only a name that is already a legal MCP
tool name (`[A-Za-z0-9_.-]`): a `tools/call` carries only the tool name, so a
rewritten name (`a/b` as `a_b`) would start a different workflow.

## Deliberate limits

**READ** (`cmd/cleat-worker/openapi.go`, `openapi_components.go`,
`routes_core.go`, and `wire_core.go`).

- `x-cleat-excluded` lists each excluded registration and its reason. It
  combines inventory entries without operations and named registrations outside
  the inventory. These include the plugin router (`/api/plugins`) and the
  runtime patterns contributed by plugins, the SPA catch-all (`/`), the
  internal holds listener (`/internal/holds/{run_id}`), and the pprof routes on
  the default mux behind `--pprof-addr`.
- The renderer derives path parameters from templates and types them as strings.
  Handlers can impose stricter rules, such as parsing `{step}` and `{version}`
  as integers. Consult the route guides for query parameters and request
  headers, such as `?wait=` in the [change feed](change-feed.md) and
  `?force=true` and `X-Confirm` in the [admin API](../operations/admin-api.md).
  The document's parameters describe only the path. Credential headers are
  described by the security schemes.
- Static responses use the `2XX` range and the shared `default` error. The
  infrastructure probes also declare a `503` response. The checked tenant drop
  declares its `404` and `409` responses, the three drained tenant routes
  declare `400`, `404` and `409`, and `recovery-key` declares its `409`; the
  drained routes name what they refuse in the `409` body's `detail`. The three
  operator-only worker operations, `POST /api/admin/drain`, `POST
  /api/admin/retention/sweep` and `GET /api/admin/capabilities`, declare their
  `403`, and `GET /api/admin/health` declares its tenant-key body as the second
  alternative of its `2XX` (cleat#5297). Literal start operations
  declare `201` and `400`. Other concrete status codes and refusal reasons may
  appear in descriptions or handler documentation. A `requestBody` appears
  only when the operation supplies a schema.
- The security requirements list credential schemes. Admin operations
  advertise operator bearer, tenant bearer, and tenant API-key header as
  alternatives. Individual handlers can restrict callers further. For example,
  provisioning, `POST` drain, the retention sweep and capabilities refuse tenant
  keys with 403. The id-only instance actions under `/api/admin/instances/`
  admit an operator credential only when `--tenant-resolver=header:<name>` names
  the tenant; otherwise they answer an operator `401`.
- The run, history and version schemas include storage and topology fields for
  compatibility. The doc comments on the declared response types identify the
  fields a second implementation may omit. See cleat#4935.

## Version and releases

**READ** (`cmd/cleat-worker/openapi.go`). The format is OpenAPI `3.1.0`.
`info.version` is the generator's fixed value `1.0.0`, independent of the
worker's release version. Deploying a workflow can change a tenant's generated
paths and schemas while both version fields stay the same. Worker releases can
also change the inventory or schemas in the document. Configure the client's
base URL to point at the worker you fetched the document from. The generator
omits `servers`.

## Fetch and generate TypeScript types

**READ** (`cmd/cleat-worker/routes_core.go`, `openapi.go`, and
`auth/middleware.go`). With authentication enabled, fetch the document with a
tenant key in either `Authorization: Bearer …` or `X-Cleat-API-Key`. The
middleware refuses operator credentials with 403 and requests missing a key
with a plain-text 401. With `--require-auth=false`, the worker installs no
authentication layer, so a presented key is ignored, not resolved, and the
document comes from the process-wide store. The one exception is
`--tenant-resolver=header:<name>`: a valid tenant UUID in that header makes the
request a tenant's, and the document then comes from that tenant's store (a
request with such a header on a worker that has no store factory is refused). A
successful request returns `application/json`.

Use the address configured with `--api-addr`. This example assumes a local
listener such as `--api-addr :8080` and a tenant key in `CLEAT_API_KEY`.

**MEASURED** on 2026-12-13. The generator and TypeScript example below passed
using the JSON from `TestEmitOpenAPIDocumentForTheGeneratedClientCheck` and
`npx --yes --package typescript@5.9.3 tsc --strict --noEmit example.ts`.
The live `curl` is **UNMEASURED**. Run it against a local worker to verify
the fetch for your tenant.

```bash
curl -fsS -H "Authorization: Bearer ${CLEAT_API_KEY}" \
  http://localhost:8080/api/openapi.json -o openapi.json
npx --yes openapi-typescript@7.10.1 openapi.json -o api.d.ts
```

The generated declarations can type the JSON request sent by your HTTP client.
For example, use this body for `POST /api/workflows/{id}/signal`.

```typescript
import type { operations } from "./api";

type SignalBody =
  operations["post_api_workflows_by_id_signal"]["requestBody"]["content"]["application/json"];

const body: SignalBody = { signal_name: "approved" };
```

Inspect the generated document with `jq`. The top-level tags are the sorted
union of the inventory operations' tags.

```bash
jq -r '.tags[].name' openapi.json
jq -r '."x-cleat-excluded"[].pattern' openapi.json
jq -r '.openapi, .info.version' openapi.json
```

**READ** (`scripts/run-openapi-client-check.sh` and
`.github/workflows/openapi-client.yml`). CI emits the document through
`TestEmitOpenAPIDocumentForTheGeneratedClientCheck`, runs the pinned generator,
and compiles fixtures with TypeScript `5.9.3`. It tests both typed workflow
starts and a non-start signal request. A misspelled required field must fail
compilation. The check exits 0 on success, 1 on a document finding, and 2 if
the check could not measure the document.

## Adding an operation

**READ** (`cmd/cleat-worker/route_inventory_test.go` and
`openapi_routes_test.go`). Add a worker-owned route to `apiRouteInventory` in
`cmd/cleat-worker/routes.go`, or extend the operation list on its existing
route. A route needs a registration `pattern` and a route-level `serve`
closure. Supply the route's `handlerName` and each operation's `method`,
`template`, `handlerName`, `summary`, `examplePath`, and `auth`. On a
single-handler route the two handler names must agree, and the route's
`serve` calls the handler. In a method walk or family, give each operation
its own `serve` closure and supply matchers for family operations. Keep any
declared `Allow` in sync with the operation methods. An inventory entry
without operations needs a non-empty `why`.

Supply `requestBody` and `responses` where there are shapes to publish, and
use `tags` to group related operations. The renderer supplies a generic
`2XX` response if no success response is declared. Use a declared auth kind
so the renderer can generate the security requirement.

The CI tests fail on direct mux registrations outside the inventory loop
(`TestEveryRegistrationIsTheInventoryLoop`) or malformed entries
(`TestTheRouteInventoryIsWellFormed`). The document follows the inventory
automatically. `TestEveryInventoryOperationIsInTheDocument` compares the
method and path sets in both directions and checks the inventory exclusions
and their reasons. Its typed-start fixture checks that the dynamic operation
is rendered as a literal path. `TestTheStartOperationIsUnchanged` pins that
operation's shape. Separate tests check deterministic output and unique
operation IDs.

For static operations, IDs start with the lowercase method and the path
template, with `{parameter}` segments rendered as `by_parameter` and slashes
replaced with underscores. The renderer maps remaining characters outside
`[A-Za-z0-9_]` to underscores. If IDs collide, it appends an eight-digit
hexadecimal SHA-256 prefix of `method template`, preceded by an underscore,
to each colliding ID, so
declaration order does not decide which ID an operation gets. The signal ID
used above is pinned by `TestOperationIDsAreUniqueAcrossTheDocument`.

See [worker configuration](worker-config.md) for listener and authentication
flags and [error codes](error-codes.md) for handler errors.


### Guest memory limits

`POST /api/definitions` accepts an optional integer `max_memory_mb` in MiB.
A positive request sets the guest linear-memory limit for that definition
version. The worker refuses requests above its configured default and C#
requests below the measured 52 MiB .NET startup minimum with HTTP 400.
Omitting the field or sending zero selects the operator default and clears
any previous request on a successful same-byte redeploy. Definition reads
include the field when the stored request is positive.

During a rolling upgrade, `cleat deploy` checks the worker's OpenAPI schema
before submitting a positive request. It omits the field when the flag is
omitted or zero so these deployments can reach older workers.

### Sortable state key declarations

`POST /api/definitions` accepts an optional `sortable_state_keys` array of
at most eight distinct keys. Keys are case-sensitive and contain 1 to 64 ASCII
letters, digits, dots, underscores or hyphens. An omitted field preserves a
version's existing declaration. An explicit `[]` declares the empty set.
Changing a version's declaration returns HTTP 409, so deploy a new version
to correct a declaration. Dropping and re-creating the immutability trigger
is an owner-only operation outside the supported surface: on PostgreSQL and
SQL Server it can be done inside one maintenance transaction; on MySQL,
trigger DDL commits implicitly, so it requires a maintenance window with
writers stopped (see the MySQL sortable state keys section of
`docs/operations/upgrading.md`).

Both HTTP 201 and HTTP 200 deploy replies carry the stored set in byte order,
with `[]` for an empty set. During a rolling upgrade, compare the echoed set
with the requested set. An older worker's reply omits the field.

An explicit `sortable_state_keys` array, including `[]`, requires the active
database to record its sortable-state migration (PostgreSQL 031, MySQL 029,
or SQL Server 046). MySQL returns HTTP 400 while migration 029 is pending. See
[MySQL upgrade and restore guidance](../operations/upgrading.md#mysql-sortable-state-keys).
The worker also returns HTTP 400 for a non-empty declaration at an elevated PostgreSQL
default transaction isolation. Workflow listings can use
[`order_by=state.<key>`](../how-to/find-a-run.md#order-by-a-published-state-key) with cursor pagination.

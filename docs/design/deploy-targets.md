# The deploy targets (#4878)

**Status: Proposal.** Written 2026-12-13 against develop at `a68d0c19`.
**READ** identifies behaviour established from the tree. **DERIVED** identifies
a consequence of that behaviour. **UNMEASURED** identifies an outcome that
needs a live check. The interface, CLI examples, and slices describe future work.

Related issues are #4878, #4930, #4935, and #4877.

## 1. Questions a maintainer must answer

| Question | Recommended answer |
|---|---|
| How does the caller choose a target? | Use `--db` for direct deployment or `--worker-url` for HTTP. With neither flag, prefer `CLEAT_DATABASE_URL` over `CLEAT_API`. |
| Which target supports MySQL and SQL Server? | Direct deployment reuses the in-process engine store path exercised by `deploy-workflow`. HTTP works with the worker's configured backend. |
| What must the worker carry for parity? | Add task queue, history limit, and entry-point schemas to the declared request. Read ABI and minimum compatible version from the artefact. |
| How does HTTP select a tenant? | Require a tenant API key locally. Refuse an explicit `--tenant` and report when an ambient `CLEAT_TENANT_ID` is ignored. |
| Which other commands move? | Keep this change scoped to `deploy`. |

## 2. Deploy paths today

**READ.** These paths persist uploaded WASM in `workflow_defs`.

| Entry point | Write path | Backends |
|---|---|---|
| `cleat deploy --db` | CLI transaction and raw upsert (`cmd/cleat/main.go:1338-1374`) | PostgreSQL (`cmd/cleat/db.go:40-49`) |
| `cleatctl deploy workflow` | Engine store (`cmd/cleatctl/deploy.go:356`) | PostgreSQL, MySQL, SQL Server |
| `deploy-workflow --driver` | Engine store factory (`cmd/deploy-workflow/main.go:74-128,236-247`) | PostgreSQL, MySQL, SQL Server |
| `POST /api/definitions` | Request-scoped engine store (`cmd/cleat-worker/server.go:3559-3563,3694-3703`) | Worker's configured backend |

Library install also writes definitions. Its rows reference published members
and carry no uploaded WASM bytes (`engine/store_library.go:124-134`,
`engine/mssql_library.go:130-150`).

## 3. Field gap

**READ at the proposal baseline.** The direct upsert is at
`cmd/cleat/main.go:1361-1374`. The declared HTTP body is `createDefRequest`
at `cmd/cleat-worker/server.go:65-83`, registered as `CreateDefRequest`
at `cmd/cleat-worker/wire_core.go:592` and bound to the POST at
`cmd/cleat-worker/routes_core.go:378-388`. The table compares writes and names,
including differences caused by handler or store defaults.

| Field | Direct PostgreSQL deploy | HTTP request and write | Gap |
|---|---|---|---|
| `name` | Explicit `--name`, metadata name, then filename (`cmd/cleat/main.go:1464-1478`). | Required `name` (`cmd/cleat-worker/server.go:66`). | Carry the CLI-resolved name. |
| `version` | Positive binary stamp, otherwise database `MAX(version)+1` (`cmd/cleat/main.go:1338-1352`). | Optional `version`. A readable stamp must be positive and an explicit positive version must match it. Without readable metadata, omission uses `ListWorkflowDefs` to pick the next version, starting at 1 (`cmd/cleat-worker/server.go:67,3600-3633`). | Carry the readable stamp. With unreadable metadata, let the worker allocate. |
| `wasm_bytes` | Raw file bytes (`cmd/cleat/main.go:1361-1374`). | Required `wasm_bytes_base64` (`cmd/cleat-worker/server.go:68,3580-3589`). | Wire name and encoding differ. |
| `abi_version` | Binary metadata, fallback 1 (`cmd/cleat/main.go:1227-1233`). | No request field. Handler assigns 1 (`cmd/cleat-worker/server.go:65-83,3694-3701`). | Read metadata in the handler. |
| `min_version` | Binary metadata, fallback 1 (`cmd/cleat/main.go:1227-1233`). | No request field. Handler leaves `MinVersion` at zero (`cmd/cleat-worker/server.go:65-83,3694-3701`). | Read metadata in the handler. Compatibility checks use this value (`engine/version_compat.go:28-49`). |
| `plugin_deps` | Binary metadata map (`cmd/cleat/main.go:1227-1233,1299-1306`). | Optional `plugin_deps` supplies the row declaration. Admission checks both the body and the binary (`cmd/cleat-worker/server.go:70,3681,3694-3701`). | Send the metadata map to preserve the row declaration. |
| `entry_points` | Writes an empty array (`cmd/cleat/main.go:1361-1374`). | Declares `entry_points` but the handler never reads it (`cmd/cleat-worker/server.go:69,3558-3744`). | Resolve the unused field with #4935. |
| `task_queue` | Writes `--task-queue`, default `default` (`cmd/cleat/main.go:1132,1361-1374`). | No request field and no `WorkflowDef` field (`cmd/cleat-worker/server.go:65-83`, `engine/store_types.go:235-324`). | Add engine storage and a request field. |
| `max_history_length` | Writes `--max-history-length`, default 0 (`cmd/cleat/main.go:1136,1361-1374`). | No request field. Store already accepts the engine field (`cmd/cleat-worker/server.go:65-83,3694-3701`, `engine/store_deployment.go:318-332`). | Add a request field and map it. |
| `entry_point_schemas` | Reads `<wasm>.schema.json` (`cmd/cleat/main.go:1238-1265,1361-1374`). | No request field. Store already accepts the engine field (`cmd/cleat-worker/server.go:65-83,3694-3701`, `engine/store_deployment.go:318-332`). | Add a request field and map it. |
| `tenant_id` | `--tenant`, then `CLEAT_TENANT_ID`, then the default tenant (`cmd/cleat/main.go:1275,1480-1488`). | No request field. Scope comes from authentication, with a default-store fallback when auth is disabled (`cmd/cleat-worker/server.go:65-83,255-271`, `auth/middleware.go:259-274`). | Require a tenant credential for CLI uploads. |
| `exposure` | Insert takes the schema default. Upsert preserves current exposure (`cmd/cleat/main.go:1361-1374`). | No request field. Handler resolves exposure from the artefact and tenant policy (`cmd/cleat-worker/server.go:3643-3678,3694-3701`). | Document worker admission and exposure rules. |
| `input_validation_disabled` | Upsert preserves the existing value (`cmd/cleat/main.go:1363-1371`). | No request field. Store writes the handler's zero value (`cmd/cleat-worker/server.go:65-83,3694-3701`, `engine/store_deployment.go:318-332`). | Outside request parity. Preserve on direct redeploy. |
| `disabled_at`, `gc_eligible` | Upsert preserves both (`cmd/cleat/main.go:1363-1371`). | No request fields. The store upsert writes nil and false from the handler payload (`cmd/cleat-worker/server.go:3694-3701`, `engine/store_deployment.go:318-332`). | Document the HTTP difference. Preserve both on direct redeploy. |

**READ.** Among the upload paths, only `cleat deploy --db` writes a
caller-selected task queue. Store deploys omit it (`engine/store_deployment.go:318-332`,
`engine/mysql_ops.go:1027-1041`, `engine/mssql_deployment.go:496-513`). Fresh
rows therefore use the schema default, while those upserts preserve any existing
queue. Library install can copy a queue from a published member. Run start uses
the stored queue (`engine/store_lifecycle.go:1919-1927`,
`engine/mysql_lifecycle.go:872,927,1950`, `engine/mssql_lifecycle.go:1375,1814,1834`).
Adding a queue to the store payload is necessary for HTTP callers to route new
definitions to queues such as `gpu`.

**MEASURED in the exploration on 2026-12-13.**
`rg -n 'req\.EntryPoints' cmd -g '*.go' -g '!**/*_test.go'` found zero reads
(the original census used `grep`). OpenAPI still declares the field through the
registered request type. The table resolves the field inventory called out in
`docs/design/implementation-boundary.md:548`.

## 4. Behaviour beyond the request fields

- **READ.** Until cleat#5318 the decoder accepted unknown JSON keys; the deploy
  route now refuses one with a 400 (`handleCreateDefinition` calls
  `decodeStrictJSONBody`, `cmd/cleat-worker/server.go`; the line numbers this
  paragraph cited at `a68d0c19` had moved and are dropped, 2026-12-29). The CLI
  must reject unsupported options locally. In particular, the worker has no
  upload equivalent of `--force`: the comment in `classifyDeployError`
  (`cmd/cleat-worker/server.go`) says "There is no force field on this API on
  purpose".
- **DERIVED.** An HTTP upsert can clear a definition's deprecation state.
  Existing PostgreSQL direct redeploys preserve it. Keep the HTTP store policy
  as a separate store decision. Section 7 gives direct deployment one policy
  across dialects.
- **READ.** The worker checks capabilities and resolves exposure from the
  artefact and tenant policy (`cmd/cleat-worker/server.go:3643-3689`). Direct
  deploy emits an unmeasured-capability warning where applicable
  (`cmd/cleat/main.go:1317-1320`).
- **READ.** The sharded store takes a deploy lock and preflights every shard
  (`engine/sharded_store_defs.go:210-275`). Use the worker target to reach
  that path. A direct deploy writes to the configured database.

## 5. Target interface in the CLI

```go
type deployTarget interface {
    Deploy(ctx context.Context, req deployRequest) (deployResult, error)
}

type deployRequest struct {
    Name                     string
    WASMBytes                []byte
    Meta                     *wasm.Metadata
    Schemas                  json.RawMessage
    TaskQueue                string
    MaxHistory               int
    Tenant                   string
    Force                    bool
    AllowMissingPlugins      bool
    AllowMissingCapabilities bool
}

type deployResult struct {
    Version int
    Outcome deployOutcome
}
```

The CLI selects and validates the target before reading the artefact or
opening the transport. Selection retains whether a flag was explicitly passed
so validation can distinguish a tenant flag from an environment default and
a queue flag from its parser default. The request carries resolved inputs.
`Meta` is nil when unreadable. Each target owns its transport and returns
typed errors with the original cause.

The `--task-queue` parser default is `default` (`cmd/cleat/main.go:1132`), so
"the flag was passed" is what decides whether a queue is written or sent. The
worker target omits `task_queue` unless the flag was passed, and the direct
targets write the queue only then; without it, S1's preservation rule keeps a
custom queue on conflict. Sending the parser default would silently reset a
`gpu` or `high-memory` queue on every HTTP redeploy.

Two explicit target flags conflict (`errTargetUnsupportedFlag`). A single
explicit flag wins over environment settings. With neither flag,
`CLEAT_DATABASE_URL` wins and the CLI reports when it ignores `CLEAT_API`.
Otherwise `CLEAT_API` selects HTTP. With no target configured, deploy asks
for a destination and exits. A dry run with no target retains the existing
PostgreSQL preview (`cmd/cleat/main.go:1138-1144,1190`,
`docs/reference/cli.md:87-88`). There is no implicit localhost destination.

| Input | Direct PostgreSQL | Direct MySQL or SQL Server | Worker URL |
|---|---|---|---|
| `--name` | Resolve name locally. | Same. | Send as `name`. |
| `--force` | Pass to replacement check. | Set `ReplaceUnderOpenRuns`. | Refuse locally with `errTargetUnsupportedFlag`. |
| `--allow-missing-plugins` | Apply to plugin admission. | Same gate with detected dialect. | Send `allow_missing_plugins`. |
| `--allow-missing-capabilities` | Refuse locally with `errTargetUnsupportedFlag` because direct deploy has no capability gate. | Same refusal. | Send `allow_missing_capabilities`. |
| `--task-queue` | Write the queue when the flag was passed; S1 preserves the existing queue otherwise. | Same rule through S1. | Send `task_queue` only when the flag was passed; omit it otherwise. |
| `--max-history-length` | Write limit. | Write limit through the store. | Send `max_history_length` after S2. |
| Entry-point schema sidecar | Store schemas when present. | Store schemas when present. | Send `entry_point_schemas` when present after S2. |
| `--tenant` | Resolve tenant, using `CLEAT_TENANT_ID` as fallback. | SQL Server: same precedence. MySQL: refuse an explicit `--tenant` with `errTargetSingleTenant` and report an ambient `CLEAT_TENANT_ID` as ignored — MySQL is single-tenant by decision (`tiers.yaml` `tenancy.multi_tenant: [postgres, mssql]`, enforced by `migrations/mysql/001_schema.sql:275-289`), so a tenant other than the one the database holds would deploy where no MySQL worker claims definitions. | Refuse an explicit flag with `errTargetUnsupportedFlag`. Report an ambient `CLEAT_TENANT_ID` as ignored. Use the key's tenant. |
| `--dry-run` | Preview without connecting. | Preview the detected dialect without connecting. | Preview without reading a credential file or contacting the worker. |

Direct targets keep the positive stamp and next-version fallback. The HTTP
client sends the readable stamp and omits `version` when metadata is
unreadable. It sends `Meta.PluginDeps` as `plugin_deps`. With unreadable
metadata it omits the field and reports that the row will have an empty
declaration. Worker admission still checks the binary and body declarations
(`cmd/cleat-worker/server.go:3681,3694-3701`,
`engine/plugin_deps_check.go:99-152`).

`Outcome` has three values. Direct targets use a tenant-scoped existence read
for the resolved name and version to report `created` or `updated` after a
successful write. This is advisory under concurrent writes and feeds no value
back into the upsert. `unchanged` comes only from
`WorkflowDefUnchangedError`, which covers a replacement check no-op under
open runs. Matching bytes can still go through an upsert when there are no open
runs (`engine/workflow_def_replacement.go:227-274`,
`cmd/cleat/main.go:1427-1442`). HTTP maps 200 to `unchanged` and 201 to
`created`. The 201 covers inserts and updates alike, so HTTP success copy
says “Deployed” for either (`cmd/cleat-worker/server.go:3706-3720,3735-3742`).

## 6. HTTP authentication and errors

Use `--worker-url` for the worker base URL, following
`cleat capability-check`, and `CLEAT_API` for its environment fallback,
following `cmd/cleat-mcp/main.go:95-101`. POST to `/api/definitions`. Accept
an absolute HTTP or HTTPS URL with a host and an optional proxy path prefix.
Reject URL userinfo, queries, and fragments, and use a verified HTTPS
endpoint for network deployments. Treat redirects as errors for this write.
The worker's HTTP listener is opt-in via `--api-addr`. TLS is supplied by a
proxy (`cmd/cleat-worker/config.go:92`, `cmd/cleat-worker/main.go:3149-3178`).

Read `CLEAT_API_KEY_FILE` first when configured, otherwise
`CLEAT_API_KEY`. Trim whitespace and send the key as
`Authorization: Bearer`. A missing or empty key, or an unreadable configured
key file, yields `errTargetAuthRefused` before any request. This also applies
to a development worker with `--require-auth=false`. Today a keyless request
gets 401 with auth enabled and can use the default tenant with auth disabled
(`auth/middleware.go:259-274`, `cmd/cleat-worker/server.go:255-271`). A
configured key is still validated with auth disabled. The worker refuses an
operator key on this tenant route (`auth/operator_middleware.go:101-104`).
Follow the credential file precedence and redaction in
`contract/validate/validate.go:550-566`. Diagnostics omit credentials and
credential file paths.

**READ** for worker responses. Proxy and client entries specify proposed
behaviour.

| Condition | Named error | CLI detail |
|---|---|---|
| DNS or connection failure, TLS verification error, timeout or interrupted response, refused redirect | `errTargetUnreachable` | Report the transport cause with a sanitized destination. For connection failure, check `--api-addr`. A timeout or reset during upload may leave the outcome unknown. |
| Proxy 502 or 504 | `errTargetUnreachable` | The proxy answered and reported that it could not complete the request to the worker. |
| No usable configured key, or 401/403 | `errTargetAuthRefused` | Name the key variables for local and 401 failures. For an operator-key refusal, ask for a tenant key. Preserve the worker's reason. |
| Invalid URL or incompatible flags | `errTargetUnsupportedFlag` | Name the setting and the reason before opening the transport. |
| 409 | `errTargetConflict` | Preserve the exact worker error for open runs, deploy in progress, installed library member, or reserved library prefix (`cmd/cleat-worker/server.go:3480-3556`). The open-runs remedy is to build with a higher version. |
| 400 | `errDeployRefused` | Preserve validation details for the name, base64, stamp, or exposure (`cmd/cleat-worker/server.go:3576-3589,3605-3633,3672-3678`). |
| 404 or 405 | `errDeployRefused` | Report the resolved request path. Check the base URL and whether the worker serves the route. |
| 413 | `errTargetTooLarge` | Report encoded request bytes and the worker limit, `--max-definition-body-size` (`cmd/cleat-worker/server.go:596-613,627-632`). |
| 422 | `errDeployRefused` | Print missing plugin names or capability IDs. Use workers that supply them, or explicitly pass the corresponding override (`cmd/cleat-worker/plugin_deps_gate.go:57-61`, `cmd/cleat-worker/capability_admission_gate.go:104-113`). |
| 429 | `errTargetRateLimited` | Surface `Retry-After` when present (`cmd/cleat-worker/server.go:3926-3960`). |
| 501 | `errDeployRefused` | Print the worker sentence verbatim. The capability set could not be derived, the record could not be read, or an override could not be recorded (`cmd/cleat-worker/capability_admission_gate.go:67-127`). |
| 500 or 503 | `errTargetServerFault` | Surface the worker error and `X-Request-Id` for tracing. Surface `Retry-After` on transient faults (`cmd/cleat-worker/store_errors.go:76-96`). |
| Other 4xx or 5xx | `errDeployRefused` for 4xx, `errTargetServerFault` for 5xx | Preserve status and response detail. |
| 200 unchanged or 201 upsert with a valid response | Success | Use the returned version and the outcome from section 5. Surface an unmeasured `capability_check` when present. |
| Unexpected success status or malformed success body | `errTargetServerFault` | Report the response problem and that the write may have completed. |

All failures exit nonzero. Use a bounded client deadline sized for uploads
of tens of MiB. The worker defaults to a 64 MiB body limit and a 30 s HTTP
read timeout (`cmd/cleat-worker/config.go:292,305-307`). Mention both settings
when diagnosing an interrupted upload. Avoid automatic retries. A lost
response can follow a successful upsert, and replay can run admission and
override recording again. The caller can inspect the deployed version and
decide whether to repeat the upload.

## 7. Direct deployment on MySQL and SQL Server

Use the store path that `deploy-workflow` already exercises, in-process in
`cmd/cleat`. This keeps deployment available with just a DSN and lets the
CLI pass its resolved tenant and payload. The standalone binary opens the
default tenant's store (`cmd/deploy-workflow/main.go:74-128`). Calling the
worker remains useful when deployment needs its admission checks or sharded
store.

Reuse `detectNonPostgresDialect` (`cmd/cleat/db.go:68-80`). Refuse
`mysql://` with the supported MySQL DSN form because the driver expects
its native DSN syntax (`cmd/cleatctl/dialect.go:90-100`). Put the driver
opens in `openDialectDB` in `db.go` and have the AST guard require every
`sql.Open` in `cmd/cleat` to be there. The existing PostgreSQL-only helper
can enforce its dialect restriction for other commands before delegating
(`cmd/cleat/db_open_guard_test.go:14-40`). Both drivers are already root
module dependencies (`go.mod:21,24,25`). Measure the binary size change in
the implementation.

Scope version lookup and storage to the resolved tenant (PostgreSQL and SQL
Server; MySQL has one tenant, and section 5 refuses a second). Use the detected
dialect in `engine.PluginNameRegistry` so MySQL reads `registered_plugins`
and PostgreSQL and SQL Server use `admin.registered_plugins`
(`engine/plugin_registry.go:38-50`, `cmd/deploy-workflow/main.go:246`).
Pass `ReplaceUnderOpenRuns` to the store's existing replacement check
(`engine/store_deployment.go:309`, `engine/mysql_ops.go:1021`,
`engine/mssql_deployment.go:477`).

The direct PostgreSQL upsert preserves `exposure`, `disabled_at`,
`gc_eligible`, and `input_validation_disabled` on conflict. The current
store deploy upserts assign those fields (`engine/store_deployment.go:318-332`,
`engine/mysql_ops.go:1027-1041`, `engine/mssql_deployment.go:498-513`).
With a zero-value payload that can widen exposure to `auth` and clear
deprecation. Add `CarryForwardOnConflict bool` with `json:"-"` to
`WorkflowDef`. The direct store caller sets it. Each upsert retains the
matched row's four values when set and uses the payload on insert. Writers
using the zero-value option keep their existing store policy.

**DERIVED.** Preserve the fields in the atomic conflict update, using the
matched row in the deploy transaction. An earlier read and write-back could
overwrite a metadata update committed between the two operations. The
replacement checks lock the existing definition inside the transaction
(`engine/workflow_def_replacement.go:227-240,280-295`). The upsert's
conflict arm should leave the four columns as they are at write time.
Verify statement ordering on live backends in S6.

Both direct implementations use the same names for CLI failure classes.
Invalid target inputs use `errTargetUnsupportedFlag`. Unavailable databases
use `errTargetUnreachable`, and database authentication or permission
refusals use `errTargetAuthRefused`. Plugin admission and invalid artefacts
use `errDeployRefused`. The store's conflict sentinels use
`errTargetConflict`. Transaction, scope, query, and commit failures outside
those classes use `errTargetServerFault`. Preserve the stage and driver or
store cause in the diagnostic, with connection credentials removed. Keep the
existing PostgreSQL wording, including “Error inserting workflow definition”
for insert failures (`cmd/cleat/main.go:1375-1383`).

## 8. Commands that stay database-direct

| Command | Reason |
|---|---|
| `versions` | Keep its direct tenant selection in this deploy-only change. The worker already serves `GET /api/versions/{name}` under the key's tenant (`cmd/cleat-worker/routes_core.go:498`, `engine/version_handler.go:147-165`). |
| `rollback` and `rollback --clear` | The direct pin changes routing atomically and checks split traffic. The available routes mutate one rule at a time (`cmd/cleat/main.go:2381-2403`, `cmd/cleat-worker/server.go:2285-2371`). |
| `lock` | Keep child-version resolution and the local `cleat.lock` write together. An HTTP implementation would compose reads or need a resolution endpoint (`cmd/cleat/main.go:2824-2847`). |
| `plugin install/list/update/uninstall` | These commands manage the `plugin_defs` catalogue. `/api/plugins` reports plugins linked into the worker. Catalogue management would need an operator API (`migrations/postgres/001_schema.sql:332-339`, `cmd/cleat-worker/main.go:2916-2938`, `cmd/cleat/plugin_cmd.go:111,193,203`). |
| `schedule` | Keep scheduling for its own change. The worker already exposes create, list, delete, enable, and disable (`cmd/cleat-worker/routes_core.go:283-357`). |

## 9. Proposed CLI reference text

Use `cleat deploy --db <dsn> place_order.wasm` to deploy directly to
PostgreSQL, MySQL, or SQL Server. The direct target prints the workflow,
version, byte count, and queue. MySQL and SQL Server also print their dialect.

```text
Deployed workflow "place_order" version 1 (18342 bytes) to queue "default" (mysql)
```

Use `cleat deploy --worker-url <base-url> place_order.wasm` to deploy through
the worker. Set `CLEAT_API_KEY_FILE` or `CLEAT_API_KEY` to a key for the
destination tenant. The worker checks the artefact's exposure, plugin
dependencies, and required capabilities. The upload carries the selected queue,
history limit, and any entry-point schemas from the sidecar.

```text
Deployed workflow "place_order" version 1 (18342 bytes) to http://localhost:8080
```

For 200 unchanged, report “Workflow place_order version 1 is unchanged.
Build with a higher --version to deploy new bytes.” If a worker option is
unsupported, say which one. For example, “--force requires a direct database
target” or “--tenant cannot select the tenant for an HTTP deploy. Use a tenant
API key.” A missing key reports “Set CLEAT_API_KEY_FILE or CLEAT_API_KEY to
a tenant API key.” If the worker rejects admission, show the missing plugins
or capabilities and name `--allow-missing-plugins` or
`--allow-missing-capabilities` respectively. Both overrides are explicit.
The worker logs and records capability overrides
(`cmd/cleat-worker/capability_admission_gate.go:87-113`).

Add `--dry-run` to print the target, name, version or version-allocation rule,
byte count, plugin dependencies, queue, history limit, and whether schemas
are present. This prints a summary and opens no connection. With no configured
destination, it prints “dry run (no database configured): previewing the
direct --db (PostgreSQL) target”.

## 10. Implementation slices

| Slice | Scope | Depends on | Rough size |
|---|---|---|---|
| S1. Engine queue | Add `TaskQueue` to `engine.WorkflowDef` and the three store INSERT/MERGE arms. On insert an empty queue writes `default`, matching the schema (`migrations/postgres/001_schema.sql:439`, `migrations/mysql/001_schema.sql:315`, `migrations/mssql/001_schema.sql:293`). On conflict an empty input keeps the existing queue, while a nonempty input updates it. Test all three dialects, including an older caller redeploying a custom-queue definition. | None | Medium |
| S2. Wire parity | Extend `createDefRequest` with optional `task_queue`, `max_history_length`, and `entry_point_schemas`. Map omitted or empty queue to the S1 unspecified input. Map history and schemas onto existing engine fields. Read ABI and minimum compatible version from the binary, both defaulting to 1 when metadata is unreadable. Coordinate `entry_points` with #4935. Keep it accepted for older clients until that contract decision permits a change. Update the shape tests (`cmd/cleat-worker/wire_core_test.go:287-438`) and generated OpenAPI component. | S1 for queue | Medium |
| S3. Target interface | Extract the request, result, and error types. Wrap current PostgreSQL deployment, preserving its success and failure text. Add selection and option validation tests and derive the direct outcomes. | None | Small |
| S4. Worker target | Add `--worker-url`, `CLEAT_API`, credential and URL validation, the schema check in section 11, status mapping, and dry-run summary. Send the readable stamp, plugin metadata, queue, history, and schemas. Send the existing plugin and capability override bits from their CLI flags. Test target selection, local refusals, older worker schemas, and response handling. | S2 and S3 | Medium |
| S5. Additional direct dialects | Add dialect detection and the scoped store factories, pass the dialect to plugin admission, translate store errors, implement caller-only conflict preservation in the three upserts, update the database opener guard, and refuse a MySQL `--tenant` other than the database's (section 5). When it lands, update `tiers.yaml`'s CLI `cli_dialects` and the comment recording the 2026-08-09 "narrow the claim" decision (section 11). | S1 and S3 | Large |
| S6. Verification | Deploy through the CLI to fresh databases on all three dialects and through a worker with a tenant key. Verify field persistence, custom queues, two-tenant isolation, and conflict preservation. Compare properties emitted by the HTTP CLI's encoder with `components.schemas.CreateDefRequest.properties` from generated `/api/openapi.json`. Use the actual encoder with all supported fields set in the CLI fixture and generate the schema with the worker harness. Assert the emitted set is covered, since the schema also declares legacy `entry_points`. | S4 and S5 | Medium |
| S7. CLI and how-to docs | Update `docs/reference/cli.md` and the MySQL/SQL Server deployment block in `docs/how-to/deploy-workflows.md:61-89`. Say which options each target carries and which commands still require a direct database. | S4 and S5 | Small |

## 11. Compatibility and rollout

Ship S2 before or with S4. A permissive older handler can acknowledge an
upload while discarding queue, history, or schemas. The HTTP CLI must check
support for the fields it will send using `GET /api/openapi.json` on the same
base URL with the same tenant credential and redirect policy
(`cmd/cleat-worker/routes_core.go:450-458`). Map transport and HTTP failures
as in section 6. If a successful schema response lacks the component or an
emitted field, report `errDeployRefused` and ask for a worker with S2. During
a rolling upgrade, point the CLI at a worker or pool already serving S2 on
every replica. A dry run skips the schema check.

This is a transport and storage access change over the existing tiers.
Worker configuration needs no new entries. `tiers.yaml` needs one when S5
lands: the CLI component's `cli_dialects` gains `mysql` and `mssql`, and the
comment recording the 2026-08-09 decision to narrow the claim rather than build
a multi-dialect CLI is rewritten to match (`tiers.yaml`, the comment after `tier1.dialects`). The manifest
is the declared source of truth and nothing compares it with this document
(CLAUDE.md: do not claim support in a doc that `tiers.yaml` does not grant), so
S5 makes both edits together. #4877 documents
the current wire surface. S2 is an extension to that declared surface under
#4935.

## 12. Unmeasured

- **UNMEASURED.** Live worker response bodies, reverse proxy failure mapping,
  and upload deadlines. Check these with a worker and a proxy, including long
  uploads and interrupted responses.
- **UNMEASURED.** Deprecation and exposure outcomes during concurrent
  redeploys. Exercise the transaction ordering in S6 on each dialect.
- **UNMEASURED.** Cache invalidation timing after a worker deploy. Verify a
  warm-cache redeploy and subsequent run, comparing the invalidation key
  (`cmd/cleat-worker/server.go:3733`) with the tenant-scoped cache key
  (`cmd/cleat-worker/setup.go:113-116`).
- **UNMEASURED.** Deployment DSN shapes outside the current detector and
  downstream consumers of CLI output. Validate with representative supported
  DSNs and existing deploy scripts in S5 and S7.

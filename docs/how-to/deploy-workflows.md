# How to deploy workflows

## Overview

Deploying a cleat workflow is a two-step process: build your workflow source code to a WebAssembly (WASM) binary, then deploy that binary directly to the database or through a worker API.

## Step 1: Build the workflow

Use the `cleat build` command to analyze, transform, and compile your workflow package to WASM:

```bash
# Build with the default Go compiler.
cleat build -o ./out ./path/to/workflow/

# Build for other language targets.
cleat build -o ./out --target rust ./path/to/rust-workflow/
cleat build -o ./out --target python ./path/to/python-workflow/
```

A **Python** rebuild is not byte-reproducible, so a redeploy is handled by a source digest
rather than by identical bytes; see "Redeploying a version" in
`docs/reference/cli.md` for when that makes a redeploy a no-op and what the digest covers
(cleat#4545).

What `cleat build` does:

1. Loads and analyzes the Go package (or other language source)
2. Builds a call graph and computes the durable closure
3. Verifies `HostCalls` threading through all code paths
4. Generates WASM imports for host functions and a host adapter
5. Generates WASM exports for each workflow entry point
6. Compiles to a `.wasm` binary with embedded metadata (name, version, ABI version, plugin dependencies)

The output is a `.wasm` file in the directory specified by `-o`:

```
$ cleat build -o ./out ./examples/order/
  Analyzing package ./examples/order/...
  Found 12 functions, 1 entry point(s), 5 in cleat closure.
  Durable leaves: DurableCall, DurableSleep, SetQueryState
  Verifying HostCalls threading... OK
  Generating WASM imports (3 host functions used)... OK
  Generating host adapter... OK
  Generating WASM exports (1 entry point(s))... OK
  Build directory: /tmp/cleat-build-12345/
  Compiling WASM module (GOOS=wasip1 GOARCH=wasm)... OK
  Wrote /tmp/cleat-build-12345/place_order.wasm (2.3 MB)
  Embedded metadata: place_order v1 (ABI v1)
```

The output filename is derived from `cleat.yaml`'s own `name:` field when the
workflow has one -- `place_order.wasm` here assumes a `cleat.yaml` with
`name: place_order` next to the source (cleat#2692). With no `cleat.yaml`, or
one with no usable `name:`, it falls back to the entry point's own SOURCE
FILE instead: a `PlaceOrder` entry point living in, say, `order.go` then
produces `order.wasm` (cleat#2407). `--name` on `deploy` is independent of
either -- it need not match the artifact's filename at all.

## Step 2: Deploy the WASM binary

### Choose a direct database or worker target

Direct `cleat deploy` accepts a PostgreSQL connection string, a native MySQL
DSN or a SQL Server connection string through `--db` or `CLEAT_DATABASE_URL`.
Use native DSNs instead of `mysql://` URLs, and use `sqlserver://` URLs or
ADO-style connection strings instead of `mssql://`, `jdbc:sqlserver:` or `odbc:` forms.

```bash
cleat deploy --db 'user:password@tcp(db.example.com:3306)/cleat' ./out/place_order.wasm
cleat deploy --db 'sqlserver://user:password@db.example.com:1433?database=cleat' ./out/place_order.wasm
```

For MySQL, first provision the database named in the DSN so the client can
connect. Deploy derives its destination database by prefixing the tenant UUID
with `cleat_` and replacing hyphens with underscores. Direct MySQL deploy
uses the all-zero UUID, so it writes to
`cleat_00000000_0000_0000_0000_000000000000`. The deploy credentials must be
able to see and write `workflow_defs` there and have `CREATE` on the tenant
database because opening the tenant store issues `CREATE DATABASE IF NOT EXISTS`.
On a fresh server, run the following with
a MySQL DSN and migration credentials to create the default tenant database,
migrate both databases and exit:

```bash
cleat-worker --migrate-only --driver mysql --db "$CLEAT_DATABASE_URL"
```

A normal worker start can create the tenant database and verifies both schemas.
To apply migrations while starting the worker, use `--migrate-on-start`.

For a worker deploy, set `CLEAT_API_KEY_FILE` to a file containing a key for
the destination tenant, or set `CLEAT_API_KEY` with no key file configured.
Use a verified HTTPS URL or HTTP on loopback. Set the URL with `--worker-url`
or `CLEAT_API`.

```bash
cleat deploy --worker-url https://worker.example.com ./out/place_order.wasm
```

Direct deploy uses database credentials and supports `--force` to replace bytes
under an open run. Worker deploy uses the API key's tenant and supports
`--allow-missing-capabilities` and `--allow-no-entry-point`. Both accept
`--allow-missing-plugins`.
See the [CLI deploy reference](../reference/cli.md#deploy) for target precedence,
credential providers, flags and tenant rules.

`cleat versions` and `cleat schedule` support the worker API or direct
PostgreSQL. Rollback (including `--clear`), lock and plugin catalogue
administration with `cleat plugin` require direct PostgreSQL.

The standalone `deploy-workflow` command also accepts `--driver mysql` or
`--driver mssql`.

```bash
deploy-workflow --driver mysql --db "$CLEAT_DATABASE_URL" place_order ./out/place_order.wasm
cleatctl -driver mssql -db "$CLEAT_DATABASE_URL" deploy workflow place_order ./out/place_order.wasm
```

`cleatctl deploy workflow` and `cleatctl versions` support all three dialects
(cleat#3994), and so does `cleatctl deploy plugin` (cleat#4005; it was refused on MySQL
and SQL Server before).

### Deploying with `cleat deploy`

Use `cleat deploy` to store the built WASM binary in `workflow_defs`. These
examples use a direct database connection:

```bash
# Deploy with a specific name.
cleat deploy --db "$CLEAT_DATABASE_URL" --name place_order ./out/place_order.wasm

# Deploy to a specific task queue.
cleat deploy --db "$CLEAT_DATABASE_URL" --name place_order --task-queue high-memory ./out/place_order.wasm
```

The deploy command:

1. Reads the WASM file, embedded metadata and any entry-point schema sidecar.
2. Uses a direct database connection or submits the definition through the worker API.
3. Uses a readable positive version stamp or allocates the next version for the tenant and workflow name.
4. Stores the definition with the WASM bytes, version, ABI compatibility details and plugin dependencies.

### Dry-run preview

A real deploy requires a database or worker target. Pass `--dry-run` to
preview without connecting to either. A direct preview works even without
a configured destination. For an unstamped artifact it prints version 1.
A real deploy can allocate a higher version if the workflow already exists.

```bash
cleat deploy --dry-run --name place_order ./out/place_order.wasm
cleat deploy --worker-url https://worker.example.com --dry-run ./out/place_order.wasm
```

The direct preview includes a summary such as:

```text
Would deploy workflow "place_order" (version 1) from ./out/place_order.wasm (2457600 bytes) to queue "default"
  Metadata: place_order v1 (ABI: 1, min ver: 1)
Dry run: no changes were made.
```

Deploy prints sizes in raw bytes (cleat#3027). The worker preview also shows
the destination, version or allocation rule, plugin dependencies, queue,
history limit, schema presence and selected overrides. It skips HTTP requests
and key-file reads.

### Database role and tenant

For direct PostgreSQL deploy, use the worker's `cleat_app` role to satisfy
row-level security. Direct PostgreSQL and SQL Server deploy use the global
`--tenant` flag, then `CLEAT_TENANT_ID`, then the all-zero UUID. Place the
flag before the subcommand:

```bash
cleat --tenant <tenant-uuid> deploy --db "$CLEAT_DATABASE_URL" ./out/place_order.wasm
```

Direct MySQL deploy always uses the default tenant. Worker deploy uses the
tenant of its API key and refuses an explicit `--tenant`.

### Version management

A readable positive WASM stamp determines the version. For an unstamped
artifact, deploy allocates the next version for the tenant and workflow name,
starting at 1. Redeploying a default build targets its stamped version (1).
It may update that version or report it as unchanged. Stamp version 2 when
building a new version:

```bash
# Deploy v1.
cleat deploy --db "$CLEAT_DATABASE_URL" --name place_order ./out/place_order.wasm

# Build and deploy v2 after making changes.
cleat build --version 2 -o ./out ./path/to/workflow/
cleat deploy --db "$CLEAT_DATABASE_URL" --name place_order ./out/place_order.wasm
```

A real deploy prints a `Deployed workflow` line. When a **direct PostgreSQL**
deploy redeploys different bytes under the same name and version (allowed
because no run is open on it, or because `--force` was passed), it prints one
more line after that one (cleat#3792; READ, `cmd/cleat/deploy_target.go:701`):

```text
Deployed workflow "place_order" version 1 (2457600 bytes) to queue "default"
  Replaced the existing definition: version 1 held different bytes.
```

A first deploy, a redeploy of identical bytes and a no-op print no such line.
Direct MySQL, direct SQL Server and `--worker-url` deploys never print it: those
paths do not report whether the deploy replaced the definition.

### Listing versions

Use direct PostgreSQL or a worker target.

```bash
cleat --db "$CLEAT_DATABASE_URL" versions place_order
# 2
# 1
cleat --worker-url https://worker.example.com versions place_order
```

### Rollback

Use direct PostgreSQL to pin a version or clear the pin.

```bash
cleat --db "$CLEAT_DATABASE_URL" rollback place_order 1
# Rolled back "place_order" to version 1.
# New runs will use version 1 until 'cleat rollback --clear place_order'.
```

A rollback is a **pin, not a one-off**: it holds that version for new runs until
you clear it, and the tool's own message names the command that does. This
section used to stop at *"New instances will use version 1"*, which reads as
finished — the tool says `New runs`, and says what ends the pin (cleat#3027).

The WASM blob IS the version. Rolling back changes which WASM binary new workflow instances execute. Existing in-flight instances continue with the version they started on.

## Step 3: Deploy via REST API

When the worker runs with `--api-addr`, you can deploy workflows programmatically via the `POST /api/definitions` endpoint. `--require-auth` defaults to true, so most deployments need an API key (`cleat-worker --generate-api-key <tenant-id> --db "$CLEAT_DATABASE_URL"`) in the `Authorization` header:

```bash
# Encode the WASM binary as base64 and POST.
WASM_B64=$(base64 -w0 ./out/place_order.wasm)

curl -X POST http://localhost:8080/api/definitions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer $CLEAT_API_KEY" \
  -d "{
    \"name\": \"place_order\",
    \"wasm_bytes_base64\": \"$WASM_B64\"
  }"
```

There is no `namespace` field. The request also takes these optional fields:

- `task_queue`: at most 255 UTF-16 code units, no NUL. Omitted or empty means `default` on a new definition, and keeps the current queue on a redeploy. A non-empty value sets it.
- `max_history_length`: 0 (no limit) to 2147483647.
- `entry_point_schemas`: the `<wasm>.schema.json` sidecar, keyed by entry point.
  - Each `params` must be a JSON Schema object or null.
  - The text must be valid UTF-8, with no `\u0000` and no unpaired surrogate escape.
  - It must stay within what every supported database stores, so it is refused with a `400` rather than failing in the database: at most 16 MiB in all; at most 100 nested arrays and objects, counting the two levels around each schema; object keys of at most 65,535 bytes; and in each number, at most 308 digits before the decimal point as written, at most 16,383 digits after the decimal point once the exponent is applied, an exponent no larger than 308 plus the fraction digits MySQL reads (the zeros after the point and the first 17 significant digits; the rest do not count), and a magnitude below 1.797693134862e308 (the canonical largest double, `1.7976931348623157e+308`, is the one exception).
  - The schemas do not set the definition's exposure.
  - Go, Python, TypeScript and C# builds write the sidecar; Rust and Java builds do not, so their entry points start untyped.

A redeploy that leaves out `max_history_length` or `entry_point_schemas` writes no limit and no schemas. The ABI and minimum compatible version come from the binary's stamp, or 1 when it has none or a value outside 1-2147483647.

The version is the one the binary is stamped with (`cleat build --version N`, default `1`); leave `version` out and that stamp is used. A `version` that disagrees with the stamp is refused with a `400` naming both numbers, and so is a binary stamped `0`, because a worker only runs a binary under the version it is stamped with: a row numbered anything else is a version that never runs. A binary that carries no version stamp at all is given the next free number. The response is a `201` with the version:

```json
{
  "created": true,
  "name": "place_order",
  "version": 1,
  "plugin_deps": null
}
```

That `201` is the answer for a new version and for a redeploy of identical bytes. A
redeploy whose bytes differ but whose `source_digest` matches the stored one is a
**no-op**: the response is `200 {"status": "unchanged", "name": ..., "version": ...}`
(with `source_digest`), and the deployed bytes are kept. This is the Python rebuild case
(cleat#4545); every other target, and every build from before that change, carries no
digest and is answered exactly as before.

## Entry points are checked at deploy

A worker upload **refuses** a module whose `cleat.metadata` is readable, declares no entry point, and which
exports no `handle_*` function, with `400` and a message that says so. A workflow start that names no entry
point cannot run such a module, so it would deploy cleanly and fail at its first start. A module whose
metadata cannot be read at all is not checked, as before, and neither is one that declares an entry point.

Which modules this refuses, as read from the build code (not every producer has been run):

- a `cleat build --target python` whose entry-point schema emitter failed. The build prints
  `Warning: could not compute an entry point schema` and then stamps no entry points. Fix what that warning
  names, usually that `cleat_sdk` is not importable, and rebuild;
- a Java build with an empty entry-point manifest;
- a Go module built before `cleat build` stamped entry points (first released in v0.3.0), and a module
  stamped by a standalone script that was given none.

Rebuilding with `cleat build` is the fix. If every start of the workflow names its entry point (`__entry_point`
in the input, or `entry_point` on the HTTP start), deploy it anyway with the override:

    cleat deploy --worker-url https://worker.example.com --allow-no-entry-point ./out/place_order.wasm
    POST /api/definitions   {..., "allow_no_entry_point": true}

The override covers this one deploy and is **logged at `WARN`, not recorded**: unlike the two overrides below,
it writes no audit row. A new `cleat` refuses `--allow-no-entry-point` locally against a worker that predates it,
because the CLI checks every field it sends against the worker's own schema before it posts. `cleat deploy --db`
does not run this check and refuses the flag.

## Plugin dependencies are checked at deploy

A definition can declare the plugins it needs (`plugin_deps`: plugin name to version constraint). A deploy
**refuses** one that names a plugin no worker has ever registered, with `422` on the REST API and a
non-zero exit from the commands, naming **every** missing plugin and which declaration named it (the WASM
binary's embedded `plugin_deps`, the definition's own, or both). Nothing is written when it refuses
(cleat#3600).

**What a build records (cleat#4526).** Every SDK's build reads the plugin names a workflow passes as **string
literals** to a plugin call (`PluginCall`/`pluginCall`/`plugin_call`, their streaming and typed forms, and
`WaitForEvent`, because the engine calls a plugin for a wait as it does for a call) and stamps them into the
binary's `plugin_deps`, so the check above has something to check. `cleat deploy` prints them:

```
  Plugin deps: audit-log, notifications
```

A plugin whose name the build cannot read, because the call passes a variable or a computed string, is
not guessed at and not dropped. It is listed under **`unknown`**:

```
  Plugin deps: audit-log; unknown: 1 call site(s) choose the plugin at run time and are not checked at deploy (wf.go: h.PluginCall(name))
```

**`unknown` means the deploy check does not cover that call.** `plugin_deps_unknown` is carried in the binary for
the output and is read by nothing that refuses a deploy, an install or a claim; only the named plugins are
checked. Changing a literal plugin name into a variable therefore takes that plugin out of every check. For a
build that is not Go the line adds that the names come from the scanned sources: a plugin call in a file the scan
does not read (a path-dependency crate, a second Gradle module, a referenced C# project) is not seen. A binary
built before this carries no plugin names at all, and `none recorded` on one cannot be told from a workflow that
calls no plugin.

"Registered" means a worker recorded a plugin of that **name** when it started. That record is kept
(nothing deletes from it), so a deploy does not fail across a rolling restart or a maintenance window, and
it catches a typo or a plugin that was never installed anywhere. It does not check versions, and it does not
check that a worker carrying the plugin is up now: a worker still checks its own loaded plugins and their
versions when it claims a run, and releases a run it cannot serve. So a deploy that passes is not a promise
that a run will start.

Because the record is written by workers, a **first** deploy that names a plugin must come after a worker
carrying that plugin has started once, or must say it is deliberate:

    cleatctl deploy workflow <name> <wasm> --allow-missing-plugins
    deploy-workflow --allow-missing-plugins ...
    cleat deploy --allow-missing-plugins ...
    POST /api/definitions   {..., "allow_missing_plugins": true}

An override changes **only the deploy that carries it**, and it is **recorded, not just logged**: before the
definition is written, one row goes into `admin.plugin_dep_overrides` (the tenant, the definition and version,
who asked, which path took it, and each missing plugin with its constraint and which declaration named it), and
it is also logged at `WARN`. That table is append-only for the application role on PostgreSQL and SQL Server. It is kept after the tenant is dropped, as an audit record is. If
the row cannot be written the deploy is **refused**: there is no override without a record of it. The row says the
check was bypassed, not that the deploy then succeeded. An override covers a missing plugin only: it does not turn
"the registry could not be read" into "allowed". **A library install has no override**: it refuses a bundle whose
members name an unregistered plugin (`422`, naming each plugin and the member that declared it) and writes
nothing, because an install goes into a running system.

`cleatctl deploy` carries the previous version's `plugin_deps` forward, so a redeploy is refused when one of
those plugin names has not been registered by any worker **since migration `008` was applied to that
database**; a plugin that registered once stays registered, even after it is retired. A definition that
declares no plugin dependencies is not affected. Nothing the repository ships declares any.

**Sharded deployments.** The registry, and the override record, live in the worker's own database, which for a
sharded worker is the **first shard's**: the same database worker registration writes and where the schema's
other administrative tables are. A deploy asks that one registry once, before the first shard is written; a
refusal leaves nothing on any shard. A shard whose stored `source_digest` matches the incoming one is **not
written** (cleat#4545), so after a mixed answer a deploy can write some shards and not others, and the shards
then hold different bytes built from the same source. A name registered only in another shard's
registry does not count. A direct database deploy reads the registry of the database it is given. A direct deploy
against a non-first shard reads that shard's registry and can refuse plugins that were
registered on the first shard. Use the first shard's DSN or the recorded
`--allow-missing-plugins` override. A worker-targeted deploy follows the worker's
registry and shard handling. Library install is not available on a sharded store yet.

**Upgrading.** The registry starts empty, and only a worker running a version that carries it writes to it: an
older worker writes nothing, and the worker table has no plugin column to fill it from. So from the moment
migration `008` runs until the first upgraded worker starts, every deploy or install that declares
`plugin_deps` is refused. **Upgrade at least one worker before deploying definitions that declare
`plugin_deps`, or pass `--allow-missing-plugins`** (deploy only; an install has no override, so install after
an upgraded worker has started). During a rolling upgrade (supported only where that release's notes say so, and not for
0.5.0 to 0.6.0: see [Upgrading](../operations/upgrading.md#automatic-migration-recommended))
an older worker still claims and releases runs exactly as before: the check a worker makes against its own loaded plugins when it claims a run is unchanged,
and the registry plays no part in it.

## Capabilities are checked at deploy

A workflow's module requires a set of `call.*` capability ids: the `env.cleat_*` functions it imports. Every
core-module guest an SDK builds imports at least one (`cleat_complete` from the Go codegen, `cleat_defer_phase`
from the Rust and Java SDKs), so this applies to every core-module workflow, not only ones that use a plugin.

**This check runs at `POST /api/definitions` and at library install** (`POST /api/libraries/{library}/install`,
cleat#5260). Worker-targeted `cleat deploy` uses the definitions endpoint and is subject to capability admission.
Direct `cleat deploy`, `cleatctl deploy workflow` and `deploy-workflow` bypass that endpoint and its gate.

**A library install runs the same check, for the whole bundle, before it writes anything.** It derives each member's
required `call.*` ids from the member's published bytes and checks them against the pool's capability record, read
inside the install's own transaction. The answers follow the deploy's, with these differences:

- a **core-module** member that needs an id no worker has served refuses the **whole bundle** with `422`, and no
  definition row is written. Every missing id is listed, one entry per member that needs it, and each entry names that
  member in `required_by`: `{"id", "code", "detail", "required_by"}`. The body also carries `"detail":
  "library_capabilities_unmet"`, so a client can tell this refusal from the plugin-dependency `422`;
- a pool record that cannot be read while there is something to check is `501` with `"detail":
  "capability_admission_unavailable"`, which is worth retrying; a member whose required set could not be derived at
  all is `501` with `"detail": "capability_required_set_unavailable"`, which is a fault in the worker and is not;
- a **component** member is admitted **unmeasured**, because a component's required set is not judged yet (see "A
  component's required set is not judged yet" below). The `200` carries the deploy's
  `capability_check: {"status": "unmeasured", "reason": …}`, whose reason names each such member, and the worker
  logs one `WARN` per member. Nothing is recorded. A component is still exempt from claim-time derivation, so it is
  checked at **no** layer;
- there is **no override on an install**: `allow_missing_capabilities` on an install body is ignored, and the
  install is refused all the same. An install goes into a running system, as the plugin-dependency check on an
  install has no override either. Start a worker that serves the calls, then install again;
- the check runs on **every** install, a reinstall of the bundle you already hold included, so it can refuse an
  install that an earlier worker pool accepted.

The refusal order is: not found `404`, exposure `400`, definition collision `409`, plugin dependencies `422`,
capabilities `422` or `501`, and then the write.

At the definitions endpoint, each required id is checked against the pool's capability record, which workers write when
they register (and which nothing deletes from):

- some worker has recorded the id as **served** → met;
- only **disabled** rows → `422` with `code: "disabled-by-deployment"`, naming in `detail` what disabled it;
- **no row** → `422` with `code: "tier-lacks-capability"`.

The refusal body is declared: `{"error": …, "missing_capabilities": [{"id", "code", "detail"}]}`.

Because the record is written by workers, **a first deploy of a core-module guest must come after a worker that
serves what the workflow calls has started once**, or the deploy must say it is deliberate:

    POST /api/definitions   {..., "allow_missing_capabilities": true}

The field name must be spelled exactly. Before cleat#5318 unknown JSON fields were ignored, so a misspelt name silently meant
`false`; an unknown field on `POST /api/definitions`, or data after the JSON object, is now a `400` that names the field, and
nothing is written. An override changes **only the deploy that carries it**, is logged at `WARN`, and is **recorded, not
just logged**: before the definition is written, one append-only row goes into
`admin.capability_admission_overrides` (the tenant, the definition and version, who asked, and each missing id
with its code and detail). If that row cannot be written the deploy is **refused** with `501` and nothing else
is written. It is kept after a tenant is dropped, as an audit record is.

If the pool record cannot be read while there is something to check, the deploy fails closed with `501`.

**A component's required set is not judged yet.** A component (rather than a core module) is **admitted and says
so**: the response carries `capability_check: {"status": "unmeasured", "reason": …}` on whichever success body
the handler writes (`201`, or `200` for an identical redeploy), a `WARN` names the definition and version, and
nothing is recorded. Worker-targeted `cleat deploy` reports the unmeasured result. An artefact with an unparseable import section, or
one newer than this tool's ABI, is treated the same way.

**`--enable-workflow-fetch`.** A workflow importing `cleat_fetch` needs a worker started with that flag to be
*runnable*. At deploy, the POST refuses it with `disabled-by-deployment` naming the flag only while the pool has
**never** recorded `call.cleat_fetch` as served. Once any worker has served it, a later flag-off restart's
`disabled` row does not flip that answer (a served and a disabled row coexist, and the served row wins), so the
deploy is admitted even if every worker currently running has the flag off. That admitted-but-unserved run is
released at claim time by the worker that cannot serve it. Before this check existed, such a deploy succeeded and
the run failed at runtime; the difference is that the refusal now comes at deploy time for a pool that has never
served the call.

**Met is advisory, and the claim-time check decides.** "Met" means some worker has served the id at least once.
It does not say a worker serving it is up now, and it says nothing about versions. A met deploy is not a promise
that a run will start: the claiming worker re-derives the run's required ids against its own served set, and
releases the run when it cannot serve them.

## Locking child workflow versions

If your workflow calls child workflows, pin their versions at build time for reproducible deployments:

```bash
# Resolve child versions from the database and write a lock file.
cleat --db "$CLEAT_DATABASE_URL" build -o ./out ./path/to/workflow/

# Or write/refresh it as its own step.
cleat lock --db "$CLEAT_DATABASE_URL" ./path/to/workflow/
```

This generates a `cleat.lock` file that pins each child workflow to a specific version. During deployment, the lock file ensures the parent is paired with the correct child versions.

> Corrected 2026-10-03 (cleat#3027). This read *"Or **manually** create/update the
> lock file"* above the command that does it. `cleat lock` is a subcommand
> (`cmd/cleat/main.go`'s `runLock`, with `--update` to re-resolve from the
> database), so nothing here is manual -- and the wording implied a lock file a
> reader maintains by hand, which is the shape this audit looks for: a step
> justified by a limitation the tool does not have.

## Installing a workflow library

A **workflow library** is a set of immutable, versioned workflows the cleat operator publishes once,
and a tenant installs by reference instead of deploying the same code itself (cleat#3540). It is
PostgreSQL and SQL Server only; MySQL answers `501`.

    POST /api/libraries/{library}/install
    {"bundle_version": "1.2.0"}

It is called with the tenant's **own** API key and writes only that tenant's definitions: one row per
member of the bundle, naming the member it came from and holding no bytes of its own. What it does:

- **One transaction for the whole bundle.** Every member is installed and the install is recorded, or
  nothing is written. A half-installed upgrade cannot exist.
- **An upgrade is the same call with a different `bundle_version`.** It refreshes the tenant's
  definitions from their members, records the new bundle, and rewrites when. It does not delete a version
  an earlier bundle installed, because that version's runs replay it. Installing the bundle you already
  hold changes nothing, and does not re-enable a version you disabled.
- **It never replaces your own code.** If the tenant already deployed a definition under a name and version
  the bundle installs, or holds one from a different library, the install stops with `409` and writes nothing.
- **Exposure is resolved as a deploy resolves it.** A member that declares `public` is refused (`400`) for a
  tenant the operator has not opted in.

Every published library is installable by every tenant. A `404` means that library has no such bundle.

An install runs **capability admission** (cleat#5260): a core member's required `call.*` ids are checked against the
pool record before anything is written, a component member is admitted as unmeasured, and there is no override. See
[Capabilities are checked at deploy](#capabilities-are-checked-at-deploy) for the answers.

> A **sharded** deployment answers `501` to an install: serving many tenants on a sharded worker is not
> supported yet. A library can still be **published to every shard**, ready for when it is; see
> [Publishing to a sharded deployment](#publishing-to-a-sharded-deployment).

### Seeing what you hold, and what you could install

Two read-only routes answer from the tenant's own API key, so a service that has no database handle can ask
(cleat#3627). Both answer `501` on a sharded deployment and on MySQL, like the install.

    GET /api/library-installs
    {"installs":[{"library":"acme-flows","bundle_version":"1.2.0","installed_at":"2026-10-31T12:00:00Z","installed_by":"key-of-tenant-a"}]}

    GET /api/libraries            (optionally ?library=acme-flows)
    {"bundles":[{"library":"acme-flows","bundle_version":"1.2.0","published_at":"2026-10-31T12:00:00Z","members":[{"name":"acme-flows.order","version":3,"wasm_sha256":"ab12","wasm_length":7,"exposure":"auth"}]}]}

- **`/api/library-installs` is your own and no other tenant's.** It lists the bundle of each library your
  tenant holds, ordered by library, and `[]` when it holds none.
- **`/api/libraries` is the same for every tenant.** Any tenant may install any published library, so this is
  the catalogue of what is published, newest first within a library, each member with its digest and size and
  never its bytes. It does not say who published a bundle. If the operator has configured an entitlement check
  that refuses your tenant a library, that library is left out of this list too, so the list never offers what
  the install would refuse. `exposure: "public"` on a member tells you the install will be refused (`400`)
  unless the operator has opted your tenant in.
- `backendkit` has one method for each: `Client.InstalledLibraries` and `Client.PublishedLibraries`.

## Publishing a workflow library

Publishing is the **operator's** act, and the database makes that true: only a login that holds the
`cleat_library_publisher` role can write the library schema (and that role can insert and read but never
update). Connect with such a login; the superuser login works too, and the application role does not.
PostgreSQL and SQL Server only.

    cleatctl --db "$PUBLISHER_DSN" library publish acme 1.2.0 checkout.wasm pay.wasm
    cleatctl --db "$PUBLISHER_DSN" library list acme

- **A member is named by its own stamp.** Each binary's `cleat.metadata` carries its `workflow_name` and
  `workflow_version`; publish reads them from the file and lets nothing on the command line rename or
  renumber it. A binary with no readable stamp, or a `<file>.schema.json` that is not valid JSON, is refused.
- **A member's name starts with its library's name and a dot.** In the example above the stamps must say
  `acme.checkout` and `acme.pay`, and publish refuses a member named `checkout`, `acme.` (nothing after the
  dot), `Acme.checkout` (the prefix is case-sensitive) or `other.checkout` (another library's prefix). The
  refusal names the prefix and a name that would pass; set the workflow's name in its stamp and rebuild. The
  prefix is what keeps a library's workflows and a tenant's own apart (owner decision D59, cleat#3629), so a
  **library name cannot contain a dot** either: it would make two libraries' prefixes overlap.
- **A published prefix is reserved, in both directions.** Once a library is published, a tenant's own deploy of
  any name that starts with `<library>.` is refused (`409` on `POST /api/definitions`, a non-zero exit from
  `cleat deploy` and `cleatctl deploy workflow`), at any version, whether or not the library holds that name.
  An install is refused (`409`) when the tenant already holds workflows of its own under the prefix, and the
  error names them. Both are what stop a tenant's `acme.checkout` version 2 from silently shadowing an installed
  `acme.checkout` version 1, because a start without a version runs the highest one whatever its origin. A row
  a tenant already holds under a prefix (possible only for a library published before this rule) is not
  touched: it keeps running, and only a later deploy or install is refused until it is renamed or removed. The
  comparison is the database's own, and on PostgreSQL and SQL Server it is exact: `ACME.checkout` is a different
  name from `acme.checkout` and is not under the `acme.` prefix. (SQL Server compared names
  case-insensitively until migration `011`, cleat#3635, owner decision D60.)
- **A publish is refused while a tenant holds names under the prefix.** Before it writes anything, publish asks
  which tenants already hold workflow names that start with `<library>.` and refuses if any do, listing each
  tenant and name with its versions; rename or remove them, then publish again. This is the other half of the
  reserved prefix above: a tenant cannot deploy under a published prefix, and a library cannot be published over
  names a tenant already has. On a sharded deployment every shard is asked before any is written. The check
  reads tenants through a function the publisher may call and nothing else (migration `010`), and it sees
  the tenants listed in `admin.tenants` plus the default tenant. A tenant with workflow rows and no
  `admin.tenants` row is not seen on SQL Server, and is not seen on PostgreSQL either when the reader function's
  owner does not bypass row-level security (a superuser or `BYPASSRLS` owner reads every tenant directly).
- **A bundle is a consistent set.** Every `child_versions` pin in a member's stamp must name another member
  of the *same* bundle at that exact version, so a tenant that installs the bundle can never resolve a child it
  does not contain. A name appears once per bundle.
- **Members and bundles are immutable.** Publishing a `(library, name, version)` that already exists with the
  same bytes and the same entry-point schemas (the `.schema.json` beside the binary, which the bytes do not
  carry) is a no-op; with different bytes it is refused, naming both digests, and with the same bytes and
  different schemas it is refused saying so (publish the changed build under a new version). Publishing a bundle version that exists with exactly the same members is a no-op, which
  is how a publish that stopped partway is repaired; with a different member set it is refused and says what
  differs.
- **One transaction.** The members, the bundle and its listing are all written, or none are.
- **`library list [<library>] [--json]`** shows each bundle, who published it and when, and its members with
  their digest and size. It never prints the bytes.
- A plugin a member declares in `plugin_deps` is not checked at publish: it is checked, against the registry of
  plugins workers have registered, when a tenant installs.

### Publishing to a sharded deployment

A sharded worker keeps a library's members in the same database as the tenant rows that reference them, so a
bundle has to be published to **every shard**. Give `--db` the **admin shard** (the first entry in the worker's
`--shards-file`, see [`--shards-file`](../reference/worker-config.md#--shards-file)) and each other shard once
with `--replicate-to`, in the worker's order, each with **that shard's own publisher login**. The role is granted
per database, and the worker's own connection strings are not publisher logins:

    cleatctl --db "$SHARD1_PUBLISHER_DSN" library publish acme 1.2.0 checkout.wasm pay.wasm \
      --replicate-to "$SHARD2_PUBLISHER_DSN" --replicate-to "$SHARD3_PUBLISHER_DSN"

- **Every shard is opened and pinged before the first write**, so a mistyped or unreachable DSN, or a shard that
  is another kind of database, is found with nothing changed.
- **The admin shard is written first**, and a failure there changes nothing anywhere.
- **Every other shard is then written**, and one failing does not stop the rest. There is no transaction across
  databases, so a publish can reach some shards and not others. The error names the shards written, the ones
  that failed and the ones not tried, and **running the same command again completes it**: a shard that already
  holds the bundle is left as it is.
- **A conflict is not repaired by running it again.** A shard that already holds *different* content under the
  same member or bundle key refuses it, because published content is immutable. The error says so; publish the
  changed build under a new version.
- Shards are called `shard-1`, `shard-2`, ... in every message, with the host and database each one means printed
  beside an error. A connection string's user and password are never printed.
- `cleatctl` cannot check that `--db` really is the admin shard or that the shards are in the worker's order:
  the shards file is the authority. `library list` reads the one database `--db` names, so run it against each
  shard's publisher DSN to see what that shard holds.

## Running under Docker Compose: migrate, then the worker, then the key

A Compose stack has no host to mint a key on, so the worker owns its own: give it
[`--api-key-file`](../reference/worker-config.md#--api-key-file), and on first start it registers a
key for its own tenant, writes it to the file mode 0600, and never prints the value. The order is:

1. **`migrate`** — one-shot, on the owner DSN, because DDL needs it.
2. **`app-role`** — one-shot, gives the unprivileged `cleat_app` role its password. The schema
   creates that role `NOLOGIN` and passwordless on purpose; the worker runs as it because
   PostgreSQL never applies row-level security to a superuser, and the RLS policies are the tenant
   isolation these tables have.
3. **`worker`** — with `--api-addr` and `--api-key-file` on a named volume. It creates and
   registers the key on first start.
4. **`app`** — reads the same file from the same volume, read-only.

`CLEAT_APP_PASSWORD` is read from the host environment (or a `.env` file beside the compose file),
not from the `postgres` service's `environment:` block: Compose interpolates `${…}` before any
container starts. Export it, and `docker compose config -q` then answers whether it is set — the
`${CLEAT_APP_PASSWORD:?…}` form makes `config` fail on the exact mistake of forgetting it, rather
than leaving the worker to fail later with `password authentication failed`.

```yaml
services:
  postgres:
    image: postgres:16
    environment:
      POSTGRES_USER: cleat
      POSTGRES_PASSWORD: cleat
      POSTGRES_DB: cleat
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U cleat -d cleat"]
      interval: 3s
      timeout: 5s
      retries: 10

  migrate:                       # one-shot; the owner role, because DDL needs it
    image: ${CLEAT_WORKER_IMAGE:-ghcr.io/cleat-team/cleat-worker:latest}
    command: ["--migrate-only", "--db=postgres://cleat:cleat@postgres:5432/cleat?sslmode=disable"]
    depends_on: { postgres: { condition: service_healthy } }
    restart: "no"

  # The schema creates cleat_app NOLOGIN and passwordless on purpose. This
  # one-shot supplies the password.
  app-role:
    image: postgres:16
    environment: { PGPASSWORD: cleat }
    command:
      - psql
      - -v
      - ON_ERROR_STOP=1
      - -h
      - postgres
      - -U
      - cleat
      - -d
      - cleat
      - -c
      - "ALTER ROLE cleat_app LOGIN PASSWORD '${CLEAT_APP_PASSWORD:?set CLEAT_APP_PASSWORD}';"
    depends_on: { migrate: { condition: service_completed_successfully } }
    restart: "no"

  # A fresh named volume is mounted root-owned and the worker image runs as the
  # unprivileged `cleat` user, so the worker cannot create a file at the mount
  # point until the directory is given to it. Harmless if your runtime already
  # does this.
  key-dir:
    image: ${CLEAT_WORKER_IMAGE:-ghcr.io/cleat-team/cleat-worker:latest}
    user: "0:0"
    entrypoint: ["chown"]
    command: ["cleat:cleat", "/run/cleat"]
    volumes: [ "cleat-api-key:/run/cleat" ]
    restart: "no"

  worker:
    image: ${CLEAT_WORKER_IMAGE:-ghcr.io/cleat-team/cleat-worker:latest}
    stop_grace_period: 60s
    command:
      # cleat_app, not the postgres superuser: PostgreSQL never applies RLS to a
      # superuser, and the RLS policies are the tenant isolation these tables have.
      - "--db=postgres://cleat_app:${CLEAT_APP_PASSWORD:?set CLEAT_APP_PASSWORD}@postgres:5432/cleat?sslmode=disable"
      - "--migrate-db=postgres://cleat:cleat@postgres:5432/cleat?sslmode=disable"   # DDL rights for the boot-time schema step
      - "--api-addr=:8080"
      - "--api-key-file=/run/cleat/api-key"      # read when present, created 0600 when not, never printed
    volumes: [ "cleat-api-key:/run/cleat" ]
    depends_on:
      app-role: { condition: service_completed_successfully }
      key-dir:  { condition: service_completed_successfully }
    healthcheck:
      # /livez answers only once the API listener is up, and the key file is
      # created BEFORE that listener starts, so healthy implies the file exists
      # -- which is what the app below waits for.
      test: ["CMD", "wget", "--no-verbose", "--tries=1", "--spider", "http://localhost:8080/livez"]
      interval: 5s
      timeout: 3s
      retries: 5
      start_period: 15s
    restart: unless-stopped

  app:
    image: your-app
    # A 0600 key is readable only by the user that owns it. Run this service as
    # the worker's uid (`docker compose exec worker id -u cleat`) or copy the key
    # once into a file this service owns (`install -m 0400 -o <app-uid>`).
    environment:
      CLEAT_URL: http://worker:8080
      CLEAT_API_KEY_FILE: /run/cleat/api-key
    volumes: [ "cleat-api-key:/run/cleat:ro" ]
    depends_on:
      worker: { condition: service_healthy }     # NOT the short form: the app
                                                 # reads the file once at startup
                                                 # and exits if it is absent
volumes:
  cleat-api-key:
```

Notes on the parts that are easy to get wrong:

- **`/livez` is auth-exempt**, which is why the healthcheck needs no key: it is an infrastructure
  path outside the auth middleware, and it is the same probe `docker-compose.cluster.yml` uses.
- **`service_healthy`, not the short `depends_on: [worker]`.** The short form means
  `service_started`; a consumer that reads the file once at startup and exits when it is absent
  would race the worker, which creates the file only after connecting, checking the schema and
  registering the key. The healthcheck is what makes the ordering observable.
- **The `key-dir` one-shot is not optional on a fresh volume.** Without it the worker cannot write
  in `/run/cleat`, and that is now refused at startup rather than discovered after a key has been
  registered (see [`--api-key-file`](../reference/worker-config.md#--api-key-file)).
- **The app reads the key from the volume, not from the worker's log.** Nothing in this stack greps
  a log for a key; the file is the only place the value appears.
- **Persist the volume.** It holds the only copy of the key: the database stores only its SHA-256.
  If the volume is not persisted, each start registers a new live key, and the previous ones stay
  in `admin.tenant_api_keys` until revoked.

The whole snippet is **UNMEASURED** as a running stack in this repository: no container is started
by the change that documents it. What was run is `docker compose config -q` with
`CLEAT_APP_PASSWORD` set (syntax and interpolation only) and the same command with it unset, which
fails naming the variable. What would measure it: `docker compose up`, then (a) the worker log shows
the notice with the path and no `cleat_sk_` value, (b)
`docker compose exec worker stat -c '%a' /run/cleat/api-key` prints `600`, (c) the app authenticates,
and (d) a second `up` reuses the file.

**The alternative order, for a deployment that already mints keys explicitly:** `migrate` →
`cleat-worker --generate-api-key <tenant UUID>` (prints the key) → write the printed value to the
path as a secret, mode `0400`, owned by the worker's user → start the worker with `--api-key-file`.
`--generate-api-key` is unchanged and remains the right tool for admin and CI; what it does not do
is keep the value out of a log or a terminal, which is why the worker-owned file is the recommended
order above.

## Production deployment checklist

Before deploying to production:

- [ ] Use a database connection string with `sslmode=require`
- [ ] Verify the WASM binary size is reasonable (monitor with `ls -lh`)
- [ ] Test the workflow with `cleat run --input <json> <package>` before deploying
- [ ] Run `cleat vet` to catch validation issues early
- [ ] Pin child workflow versions with a lock file
- [ ] Have a rollback plan (`cleat rollback` to the previous version)

## Next steps

- See the [zero-downtime deployment guide](../operations/zero-downtime-deploy.md) for blue/green worker pool replacement
- See the [production ops guide](../operations/deploying-to-production.md) for monitoring, scaling, and configuration
- See the [disaster recovery guide](../operations/disaster-recovery.md) for recovery procedures

> All three links were dead (cleat#3027). The first resolved to
> `docs/how-to/zero-downtime-deploy.md`; the other two resolved to `docs/guide/`,
> which does not exist in this tree at all. All three targets live under
> `docs/operations/`.

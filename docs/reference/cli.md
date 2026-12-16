# cleat CLI Reference

The `cleat` CLI compiles workflow packages to WASM, deploys them, and manages
the full workflow lifecycle. Usage:

    cleat <command> [flags] <args>

Global flags:

| Flag | Env var | Default | Description |
|------|---------|---------|-------------|
| `--db` | `CLEAT_DATABASE_URL` | `""` | PostgreSQL connection string for commands that need a database |
| `--worker-url` | `CLEAT_API` | `""` | Base URL of a cleat-worker's HTTP API. `build`, `deploy`, `versions`, `schedule`, `rollback` and `plugin` use it as their target |
| `--api-addr` | | `""` | An alias of `--worker-url` in this position only. `cleat run --api-addr` is `run`'s own listen address |

In the global position, both flags go **before** the subcommand, as in
`cleat --worker-url http://worker:8080 versions place_order`. Deploy also
accepts `--worker-url` after the subcommand.

**A worker target** needs a tenant API key in `CLEAT_API_KEY_FILE` or `CLEAT_API_KEY`. The worker scopes the request to
that key's tenant, so an explicit `--tenant` is refused with a worker target and `CLEAT_TENANT_ID` is reported as
ignored. The base URL may carry a path prefix (a reverse proxy); it may not carry userinfo, a query or a fragment.

**Which target is used**, first match wins:

1. `--worker-url` (or `--api-addr`) present: the worker. It is an error to pass it with `--db`, and an empty value
   (an unset shell variable) is an error, never a fall-through to another target.
2. `--db` present (even empty) or an explicit `--db-credential-provider` other than `env`: the database. A present
   `--db` never selects the worker, even when `CLEAT_API` is set. Either one together with `--worker-url` is an error.
   An explicit `--db-credential-provider env` alone does not count as choosing the database: the ambient rules below
   still apply. An empty `--db` with no `CLEAT_DATABASE_URL` and no non-env provider selects no target, and never the
   ambient worker.
3. `CLEAT_DATABASE_URL`: the database. `CLEAT_API` is then ignored, with one note on stderr.
4. `CLEAT_API`: the worker.
5. Otherwise no target.

A command that does not take a worker target (`lock`, `run`, `dev`, `vet`, ...) refuses an explicit
`--worker-url`/`--api-addr` rather than ignoring it. These commands ignore ambient `CLEAT_API`.
`lock` over a worker is tracked in #5029.

---

## build

Compile a workflow package to WASM. Runs the full transformer pipeline: package
loading, call graph construction, cleat closure computation, HostCalls
threading verification, WASM import/export generation, host adapter generation,
and compilation.

    cleat build [flags] <package-path>

| Flag | Default | Description |
|------|---------|-------------|
| `-o <dir>` | temp dir | Output directory for generated WASM and auxiliary files |
| `--target <name>` | `go` | Compilation target: `go` (standard Go toolchain, fully implemented), `rust`, `java`, or `python` |
| `--entry <file:func>` | `""` | Entry point in `file.py:func_name` format (Python target only) |
| `--json` | `false` | Output diagnostics as JSON to stdout (progress goes to stderr) |
| `--channel <name>` | `stable` with a target, else `latest` | Child version resolution channel |

**A build needs no database.** With no target (no `--db`, `CLEAT_DATABASE_URL`, `--worker-url` or `CLEAT_API`) it
completes, opens nothing, and reads child versions from `cleat.lock` if there is one. When it resolves child
versions through a target, it first prints one line naming where it reads them: `from the database named by
CLEAT_DATABASE_URL` (the connection string is never printed) or `from the worker at <url>`. A build with no child
workflow to resolve opens nothing and validates no URL, key or DSN.

Over a worker the build resolves each child from `GET /api/workflows/{name}/tags` (the channel) and
`GET /api/versions/{name}` (the latest non-deprecated version), then writes `cleat.lock` as it does from the
database. A worker that answers anything other than a plain "this tag is absent" is an error, never a silent
fallback to the latest version. Three kinds of child cannot be resolved by name over a worker: one whose name
contains `/` (#5032), one named `stale` (#5031), and one with an internal version, whose channel tags the worker does
not serve (#5030). For these the build keeps an existing `cleat.lock` pin and says so; with none it refuses, and
the message lists what works: add the pin to `cleat.lock` by hand, build with `--channel latest`, resolve through
`--db`, or unset `CLEAT_API` to build from `cleat.lock` alone.

With any target set, including an ambient `CLEAT_API`, the default channel is `stable` for every build, a childless
one included, because the channel is embedded as the workflow's run-time child binding policy.
`cleat run <package>` resolves children through the database only, as before; it does not consult `CLEAT_API`.

Example:

    cleat build -o ./out ./testdata/basic/
    cleat build --target rust -o ./out ./examples/rust-workflow/
    cleat build --target python --entry workflow.py:handler -o ./out ./

---

## init

Scaffold a new workflow project from a template.

    cleat init [--template <name>] <project-name>

| Flag | Default | Description |
|------|---------|-------------|
| `--template <name>` | `basic` | Project template: `basic` or `agent` |

The `basic` template creates a single `main.go` with a `Hello` entry point.
The `agent` template creates a multi-file AI agent project with
`docker-compose.yml`.

The `agent-workflow` template scaffolds the agent LOOP itself -- a deployable
definition (`cleat/agentworkflow`, shipped once in the SDK), not a caller of
one. `agent` is the client: it starts this as a child by name. Deploy it as
`agent` regardless of the project's own name -- the README explains why.

Example:

    cleat init --template agent my-agent
    cleat init --template agent-workflow my-agent-workflow
    cleat init my-project

---

## deploy

Upload a compiled WASM workflow to a worker or directly to a database.

    cleat deploy [flags] <wasm-file>

| Flag | Default | Description |
|------|---------|-------------|
| `--db <conn>` | `CLEAT_DATABASE_URL` | Direct database target |
| `--worker-url <base-url>` | `CLEAT_API` | Worker target. Use verified HTTPS or local HTTP on loopback |
| `--name <name>` | derived from WASM metadata or filename | Workflow name |
| `--task-queue <queue>` | `default` | Task queue (e.g. `default`, `gpu`, `high-memory`) |
| `--allow-missing-capabilities` | off | Allow missing worker capabilities. The worker logs and records the override |
| `--force` | off | Direct database only. Replace the WASM of a version that has open runs and different bytes (see below) |

> Corrected 2026-08-09: this table previously also listed a `--namespace`
> flag. Namespace/tenant is set at
> workflow *start* time instead, via the `tenant_id` field in the
> `POST /api/workflows/<name>/start` body — see the `run` section below and
> `docs/reference/multi-tenancy.md`.

Set `--worker-url` or `CLEAT_API` for the worker, or `--db` or
`CLEAT_DATABASE_URL` for the database. An explicit target takes precedence over
the environment. With both environment variables set, the database takes
precedence. The worker takes its tenant from the API key, read from
`CLEAT_API_KEY_FILE` or, when no file is configured, `CLEAT_API_KEY`.

    cleat deploy --worker-url https://worker.example.com ./out/place_order.wasm

The CLI checks the worker's OpenAPI schema for the fields it will upload.
For worker deploys, omitting `--task-queue` uses the worker default for a new
version and preserves the queue on redeploy. `--dry-run` previews the
deployment without connecting or reading a worker credential file.

**Redeploying a version.** The version comes from the artifact's stamp, and
`cleat build` stamps `1` unless given `--version`. Redeploying a version whose
bytes are identical is a no-op. Redeploying a version with **different** bytes is
refused while any run of that version is still open, because a run replays its
recorded history under whatever bytes the version holds, and replacing them under
a live run can make it diverge. The error names the version and the number of open
runs. Build with a higher `--version` and deploy that, so the open runs keep the
code they started on, or pass `--force` to replace the bytes on purpose.
`deploy-workflow` takes the same `--force`, and the worker's upload API answers `409` for the same refusal (it has no force
option). `cleatctl deploy workflow` always assigns the next version, so it cannot
hit this. cleat#3497.

**Declaring sortable state keys.** Once the active database records its sortable-state
migration (PostgreSQL 031, MySQL 029, or SQL Server 046), pass one repeatable `--sortable-state-key <key>` per key to
`cleatctl deploy workflow`. The command compares the latest binary after
normalizing its version stamp. A matching binary is skipped when the flag is
omitted or the declared set matches. A different set deploys the binary as the
next version with a matching stamp. Existing runs keep their version.

**Python rebuilds, and the source digest.** A Python build is **not** byte-reproducible:
componentize-py gives a different SHA-256 for every build of unchanged source
(READ: the five-build measurement, five distinct digests and sizes, in
`cmd/cleat/build_python.go`'s header; this document did not run it). Before cleat#4545,
that meant every Python rebuild counted as new bytes, so
redeploying an unchanged version while a run was open was **always** refused -- the
workaround was `--force` or a higher `--version`.

`cleat build --target python` now stamps a `source_digest` into `cleat.metadata`, and
deploy treats a redeploy as a **no-op** when the bytes differ but that digest matches
what is deployed: the deployed bytes are kept, `cleat deploy` prints what happened and
exits 0, `deploy-workflow` does the same, and the upload API answers
`200 {"status":"unchanged"}` where it answered `409`. A **different** digest, or a
digest missing on either side, is still refused exactly as before -- which is every
non-Python target, and every build from before this change.

The digest covers:

- every `*.py` file under the entry file's directory, recursively, by content;
- the entry file's base name and the entry function;
- the cleat SDK version, read from the same checkout or installed package the build
  compiles from;
- the Python version (the interpreter that runs the build script, **not** the CPython
  componentize-py bundles);
- the componentize-py version;
- the target runtime (`--runtime`): the default and `--runtime wasmtime` name the same
  Component Model binary and share a digest, while `--runtime wazero` produces a
  decomposed core module and gets a different one.

It does **not** cover: installed pip dependencies; a module imported from outside the
entry directory; a symlinked **subdirectory** inside the entry directory (the walk reads
regular files only, so a package reached through a symlink is not scanned); the SDK's own
source or the WIT beyond their version strings; or a modified SDK checkout whose version
was not bumped. A change in any of those changes
the artifact without changing the digest, so it is **not** deployed by a same-digest
redeploy -- use `--force`. A change to the artifact's **own metadata** is likewise not
part of the digest; on identical bytes the ordinary upsert applies it, but on rebuilt
bytes deploy answers "unchanged", so `--force` is how to apply it. The build-level
metadata cases are `--exposure`, `--channel` and a changed `plugin_deps` stamp; a
Python source's own `@cleat_entry(expose=...)` declaration lives in the `.py` file, so
for Python that one **is** covered by the content hash.

If the build cannot determine the SDK, Python or componentize-py version it stamps
**no** digest and warns; such a redeploy is refused exactly as before.

The reproducible-build attempt the owner asked for was made and measured on 2026-12-04
(componentize-py 0.25.1, Python 3.12.15, the `examples/python-hello` fixture). **None of
the knobs made a build byte-identical**: three builds per configuration gave three
distinct SHA-256s for the baseline, and still three distinct SHA-256s each with
`SOURCE_DATE_EPOCH=0`, with `PYTHONHASHSEED=0`, and with a pinned `TMPDIR` parent (that
last one rules out only the parent's location -- `cleat build` still creates a random
directory inside it). Two causes are known from reading the build: `stamp_metadata.py`
writes `created_at = now()` on every build, and the five-build measurement's **sizes**
differ by about 84 KB, which a timestamp cannot explain. So the digest, not
reproducibility, is the guarantee; the full measurement is in the cleat#4545 pull
request.

**When a running worker picks up replaced bytes.** A worker keeps each definition it
has loaded in memory (and, with `--wasm-cache-dir`, on disk) and checks it against the
database. A replacement of a different length is noticed on the next task, because the
length is compared every time. A replacement of the **same length** is noticed by
comparing a SHA-256 of the stored bytes, which the worker asks for at most once every
5 seconds per definition, so after `--force` (or any replacement) a worker **may run
the previous bytes for up to about 5 seconds**. A worker that cannot reach the database
keeps serving what it has. The interval is a fixed constant of the worker, not a flag
(cleat#3516).

Example:

    cleat deploy --db "postgres://..." --name place_order ./out/place_order.wasm

`./out/place_order.wasm` here assumes a `cleat.yaml` with `name: place_order`
next to the source -- the build names the artifact after that field when
there is one, falling back to the entry point's own source file when there
is not (docs/how-to/deploy-workflows.md, cleat#2692, cleat#2407).

---

## dev

Run a workflow locally with live-reload for development.

    cleat dev [flags] <package-path>

| Flag | Default | Description |
|------|---------|-------------|
| `--input <json>` / `-i` | `{}` | Workflow input as JSON |
| `--entry-point <name>` / `-e` | `""` | Entry point function name |
| `--concurrency-key <key>` / `-c` | `""` | Concurrency key for virtual object scope |
| `--watch` / `-w` | off | Watch the target package directory for `.go` file changes and re-run automatically |

> Added 2026-08-09: `--watch`/`-w` was missing from this table. It's real —
> `cmd/cleat/dev.go` parses it (`args[i] == "--watch" \|\| args[i] == "-w"`)
> and drives `runDevWithWatch`, an fsnotify-based watch loop.

When `--input` is not provided and stdin is a pipe, input is read from stdin.

Example:

    cleat dev --input '{"userID":"u1","cart":[]}' ./testdata/basic/

---

## run

Build (if needed) and execute a workflow in-process.

    cleat run [flags] <package-path>
    cleat run --wasm <file.wasm> [flags]

| Flag | Default | Description |
|------|---------|-------------|
| `--wasm <file>` | `""` | Path to pre-built `.wasm` file (skip build step) |
| `--entry-point <name>` | `place_order` | Entry point function name |
| `--input <json>` | `{}` | Workflow input as JSON |
| `--api-addr <addr>` | `:8080` | HTTP API + web UI listen address (empty to disable) |
| `--target <name>` | `go` | Build target when WASM is not pre-built: `go` (standard Go, fully implemented), or `rust` |

Example:

    cleat run --input '{}' ./testdata/basic/
    cleat run --wasm ./out/place_order.wasm --entry-point place_order

---

## vet

Validate a workflow package without compiling.

    cleat vet [flags] <package-path>

| Flag | Default | Description |
|------|---------|-------------|
| `--lang <name>` | auto-detected | Language target: `go`, `rust`, `java`, `as`, `python` |
| `--json` | `false` | Output results as JSON |
| `--ci` | `false` | Output in GitHub Actions annotation format (takes precedence over `--json`) |
| `--channel <name>` | none | Go only. Child version resolution channel, as for `cleat build`. Only `frozen` changes the verdict: it refuses a child whose name is not a compile-time constant |

Auto-detection checks for `go.mod`, `Cargo.toml`, `build.gradle.kts`,
`build.gradle`, `.py` files, or `package.json` (in that order).

Example:

    cleat vet ./testdata/basic/
    cleat vet --lang rust --ci ./my-crate/

**Run it before you push a Go workflow.** The checks that `cleat build` enforces on
Go source (for example E008, E009, the HostCalls threading check and the W002
floating-point warning) are not run by `go build`, `go vet` or `go test`, so a
workflow can pass all three and still be rejected by `cleat build`. `cleat vet
<package-path>` runs that analysis without compiling. For a Go package it gives the
same verdict on the analysis as `cleat build`: `cleat vet`, `cleat build` and
`cleat build --json` agree on the closure errors, the threading check and the
refusals that read the source's declarations: a `//cleat:exposure` that names two
classes or one that is not `auth`, `public` or `internal`, and, with
`--channel frozen`, a child it cannot pin (see
[Which child names the build can pin](../explanation/workflow-versioning.md);
cleat#3524). It exits 1 on any of them and 0 otherwise; warnings such as W002
are printed and do not change the exit status. In CI, `--ci` writes GitHub
annotations. Pass the same `--channel` you build with: without `--channel frozen`
`cleat vet` cannot know the build will pin children.

`cleat build` refuses all of these before it compiles anything, so a refused build
leaves no `.wasm` (and no generated files) in its `-o` directory.

A clean `cleat vet` does not promise that `cleat build` will succeed. `cleat build`
then generates code and compiles the WASM, either of which can fail, and resolves
child versions against the lock file or the database.

---

## versions

List deployed versions of a workflow, latest first.

    cleat versions <workflow-name>

Takes a worker (`--worker-url` or `CLEAT_API`, from `GET /api/versions/{name}`) or the database (`--db` or
`CLEAT_DATABASE_URL`). The output is the same on both. Over a worker a workflow named `stale` (#5031) or one whose
name contains `/` (#5032) cannot be addressed and is refused with the reason.

Example:

    cleat versions place_order

---

## rollback

Pin new workflow instances to a previous version.

    cleat rollback <workflow-name> <version-number>
    cleat rollback --clear <workflow-name>

Requires `--db` or `CLEAT_DATABASE_URL`. A worker target is refused, naming #5027: the worker has no route that pins
a version atomically.

Example:

    cleat rollback place_order 3

---

## schedule

CRUD management of cron-triggered workflow schedules.

    cleat schedule <add|list|delete|enable|disable> [args]

All five subcommands take a worker (`--worker-url` or `CLEAT_API`, through `/api/schedules`) or the database.
Validation of the cron expression, timezone and policies runs on the CLI first, so its errors read the same on both,
and `--input` must be valid JSON. Over a worker a schedule name containing `/` is refused for every subcommand
(#5032): the worker accepts such a name on create but cannot address it afterwards, and `list` notes any that
already exist. The worker blanks the definition name of an internal workflow in `list`.

### add

    cleat schedule add --cron <expr> --def <wf-name> \
        [--entry-point <name>] [--input <json>] <name>

| Flag | Required | Description |
|------|----------|-------------|
| `--cron <expr>` | yes | 5-field cron expression |
| `--def <name>` | yes | Workflow definition name |
| `--entry-point <name>` | no | Entry point function name |
| `--input <json>` | no | Workflow input JSON (default `{}`) |

### list

    cleat schedule list

### delete

    cleat schedule delete <name>

### enable / disable

    cleat schedule enable <name>
    cleat schedule disable <name>

Example:

    cleat schedule add --cron "0 * * * *" --def place_order hourly-report
    cleat schedule list
    cleat schedule disable hourly-report

---

## dag

Inspect and generate from a DAG (directed acyclic graph) specification.

    cleat dag <validate|run|generate> [options] <spec.json>

| Subcommand | Description |
|------------|-------------|
| `validate` | Parse a DAG spec, check for errors |
| `run` | Generate and run a dev workflow from a DAG spec (`--input <json>`, `--output <file>`) |
| `generate` | Generate a compilable workflow file (`--output <file>`) |

Example:

    cleat dag validate ./dag-spec.json
    cleat dag generate --output ./workflow.go ./dag-spec.json

---

## plugin

These commands manage packages for the [WASM plugin design](../contributor/plugins/third-party-plugin-guide.md).
The worker does not load installed modules. Plugins shipped with cleat are
[in-tree drivers](../contributor/plugins/plugin-developer-guide.md#plugins-are-part-of-the-os).

    cleat plugin <validate|install|list|update|uninstall> [flags]

| Subcommand | Description |
|------------|-------------|
| `validate` | Validate a plugin package |
| `install` | Install a plugin from a source path |
| `list` | List installed plugins |
| `update` | Update an installed plugin |
| `uninstall` | Remove a plugin |

`install`, `list` (installed), `update` and `uninstall` manage the plugin catalogue in the database. A worker target
(`--worker-url` or `CLEAT_API`) is refused before anything is fetched, naming #5028: the worker has no route for the
catalogue. `validate` and `list --available` read no catalogue and take no target.

Example:

    cleat plugin list
    cleat plugin install ./path/to/plugin

---

## lock

Resolve and pin child workflow versions for reproducible builds.

    cleat lock [--db <conn>] [--update] <package-path>

| Flag | Default | Description |
|------|---------|-------------|
| `--db <conn>` | `CLEAT_DATABASE_URL` | PostgreSQL connection string |
| `--update` | `false` | Without a package, re-resolve every child named in the existing lock file. With a package, the same as without `--update`. |

Writes a `cleat.lock` file with pinned child workflow versions.

`lock` is author-facing: an author pins child versions on a laptop and commits `cleat.lock`, so it will take a worker
target as `build` does (#5029). Until then it needs `--db` or `CLEAT_DATABASE_URL` and refuses an explicit
`--worker-url`. A pin can be written into `cleat.lock` by hand, and `build` over a worker keeps it.

`cleat lock <package>` resolves the children the build can see in that package and
**keeps every other entry in an existing lock as it was**, so a child started from an
imported package that you listed by hand stays pinned at the version you chose.
`cleat lock --update` with no package re-resolves **every** name in the lock, including
those, and prints `Changed <name>: vA -> vB` for each version it moves. Neither removes
an entry: delete a stale one from `cleat.lock` by hand. (cleat#3521)

Example:

    cleat lock ./testdata/basic/
    cleat lock --update

---

## capability-check

Judge a built workflow `.wasm` against a deployment tier's advertised capability
set (cleat#4946). The required call set is derived from the artefact's own WASM
import section. For components, the check maps every function declared by an
imported Cleat interface through the registry's `wit:` entries. WASI interface
imports produce notices. Each finding names its subject and the text report
lists the imports that produced it. Deploy admission and claim-time checks
continue to treat component requirements as unmeasured.

    cleat capability-check --deployment-tier <file> <workflow.wasm>
    cleat capability-check --worker-url <base-url> <workflow.wasm>

Flags must come before the workflow path; a flag written after it is refused
with a suggestion rather than silently ignored.

| Flag | Default | Description |
|------|---------|-------------|
| `--deployment-tier <file>` | `""` | Judge against a tier advertisement file (offline) |
| `--worker-url <base-url>` | `""` | Judge against a running worker's served form; exactly one of this and `--deployment-tier` is required |
| `--registry <file>` | embedded | Override the embedded capability registry (tests) |
| `--known-deployment-tiers <dir>` | embedded | Override the embedded known-tier set (tests) |
| `--json` | `false` | Print the declared JSON report instead of text |

The `--worker-url` credential comes from `CLEAT_API_KEY_FILE` (a file holding
the key) or `CLEAT_API_KEY`, sent as a bearer token, and is never printed. A URL
carrying userinfo, a query string or a fragment is refused rather than echoed —
including a URL that does not parse and carries userinfo — because credentials
belong in those variables, not in the URL. A worker that redirects the
capability fetch to a different host is refused (exit 2) rather than followed:
the report names the URL it was given, so it must judge the advertisement that
URL served.

Exit codes:

| Exit | Meaning |
|------|---------|
| 0 | every required call id is in the target's effective set |
| 1 | a finding: `tier-lacks-capability`, `no-tier-implements`, `disabled-by-deployment` or `not-in-registry` |
| 2 | could not establish (`UNMEASURED`): an unreadable or unparseable artefact, an artefact ABI newer than the tool's registry, an unreadable target or `invalid-tier-set`, or a known-tier set that could not be read while an id is absent from the target |

Exit 2 is a failure of the check, not a finding about the workflow, and the
message says so. No result of a check that did not run is a 0.

Example (offline, file form; flags first):

    cleat capability-check --deployment-tier deploy/capabilities/database.yaml workflow.wasm

The text report prints the preconditions beside the verdict — the artefact form,
ABI version and digest, the registry version, the target's source and version,
and the known-tier source — so a report that never looked cannot read like one
that checked and passed. `--json` prints one object with the declared schema:
`schema_version`, `verdict`, `exit`, `preconditions`, `required`, `findings`,
`notices`, and `unmeasured` only when the verdict is `unmeasured`.

---

## cleatctl: storage-tier-only commands

Database-backed `cleatctl` commands use `--db` (or `CLEAT_DB_URL`) to select the
database connection. These commands require the database deployment tier,
which this page calls the *storage tier* ("tier" as defined in
[the implementation boundary](../design/implementation-boundary.md), not the support tiers of
`tiers.yaml`). This section names the commands that are meant to stay there.

Rule (cleat#4936): a command a workflow author needs to ship a workflow **must work** on every
tier. A command that only administers the deployment's database is storage-tier-only. The commands
below are storage-tier-only. A command with no dialect note runs on PostgreSQL, MySQL and SQL
Server. A note names the only dialects it runs on, and on any other dialect `cleatctl` refuses
before the subcommand runs.

- `cleatctl quota` — get, set or list a tenant's quota rows.
- `cleatctl set-tenant-trial` — schedule a tenant for suspension when a trial of N days expires.
- `cleatctl set-policy-bounds` — write, or show with `--show`, the operator's bounds on tenant policy.
- `cleatctl set-tenant-setting` — write up to four runtime-limit values on one tenant's settings row in one call, or show them with `--show`. (PostgreSQL only)
- `cleatctl egress-allow` — list, add or remove the hosts a tenant's workflows may fetch.
- `cleatctl service-grant` — list, grant or revoke the services a tenant may call.
- `cleatctl oauth-allow` — list, admit or revoke the identities that may sign in to a tenant through an OAuth provider; revoking also revokes the keys that identity minted. (PostgreSQL only)
- `cleatctl allow-public-exposure` — opt a tenant into deploying `public` workflows. (PostgreSQL and SQL Server only)
- `cleatctl revoke-public-exposure` — undo `allow-public-exposure`. (PostgreSQL and SQL Server only)
- `cleatctl operator-key` — create, list or revoke operator keys.
- `cleatctl set-secret` — write one tenant secret, encrypted, from stdin or a file.
- `cleatctl retire-secret` — stop a tenant secret resolving.
- `cleatctl set-deployment-secret` — write one deployment-wide credential, encrypted.
- `cleatctl retire-deployment-secret` — stop a deployment secret resolving.
- `cleatctl reseal-secrets` — re-encrypt tenant secrets under the current master key.
- `cleatctl reseal-deployment-secrets` — re-encrypt deployment secrets under the current master key.
- `cleatctl reseal-payloads` — re-seal stored payload ciphertexts under the payload key, or move them from an old key with `--from-key-file`. (PostgreSQL only)
- `cleatctl queue` — list, create, update, disable or enable a tenant's concurrency queues.
- `cleatctl change-feed` — set the change feed's retention, or reset it (new epoch, empties the feed, keeps the switch).
- `cleatctl slack` — map, list or unmap Slack workspace-to-tenant mappings.
- `cleatctl backup` — create, list, update or delete backup configs, request a backup now, or list backup history.
- `cleatctl revoke-api-key` — revoke an API key by id, hash or stdin, or list keys. A tenant can list its own keys over HTTP with `GET /api/keys` and revoke one by id with `DELETE /api/keys/{key_id}`; HTTP covers only the tenant's own keys, so cross-tenant listing, listing by hash and stdin input stay storage-tier-only. (PostgreSQL only)

`cleatctl library publish` is author-facing, so it is not on this list. It has no HTTP route yet (cleat#5020).

A command not named here is not thereby available on every tier. Some have an HTTP counterpart
under `/api/definitions`, `/api/versions` or the operator routes under `/api/admin/tenants/`, and
the rest are not classified by cleat#4936.

## cleatctl tenant provisioning over HTTP

```text
cleatctl provision-tenant --tenant-id <uuid> --key-out <path> (--org-id <uuid> | --org-name <name>) [flags]
cleatctl confirm-tenant --tenant-id <uuid> --key-file <path> [--worker-url <url>]
```

Both commands use the worker HTTP API and require an operator credential with
access to the tenant. Set `CLEAT_API_KEY_FILE` to a readable credential file
or set `CLEAT_API_KEY`. When the file variable is set, cleatctl uses that file
and reports an error if it cannot read a valid credential from it.

| Flag | Command | Meaning |
|---|---|---|
| `--worker-url` | Both | Worker base URL, defaulting to `CLEAT_URL`. Use absolute HTTP or HTTPS. A path prefix is allowed. Userinfo, queries, fragments and redirects are refused. |
| `--tenant-id` | Both | Required non-nil UUID. Reuse it on each provision retry. For confirm, it must match the saved file. |
| `--key-out` | Provision | Required path to a new file for the one-time secret. |
| `--org-id` or `--org-name` | Provision | Give exactly one. Use an existing organization's non-nil UUID or a name to find or create. |
| `--name` | Provision | Optional unique tenant name. The worker uses the tenant ID when omitted. |
| `--display-name` | Provision | Optional display name. |
| `--key-description` | Provision | Optional description stored with the key. |
| `--key-file` | Confirm | Required path to the complete, regular key file saved by provision. |

Use an operator-controlled output directory on a filesystem that supports
directory sync. Provision reserves a new file with mode `0600` before contacting
the worker. It writes the tenant ID, key ID and secret, syncs the file and its
parent directory, closes the file and prints the confirmation command. Existing
paths are kept intact. If a path holds a complete file, confirm that key or move
the file before provisioning again. If a crashed run left an incomplete file,
remove it before retrying.

When the worker already has a live confirmed key for the tenant, a replay
reports that nothing was written. After a lost reply or unsaved key, rerun
provision with the original tenant ID and organization. For a tenant with no
confirmed key, the replay revokes any previous provisional key and issues a
replacement. Provisional keys lapse after 15 minutes. If confirm reports
`409 no_provisional_key`, the key was replaced or lapsed. Provision again with
a free output path.

Confirm preserves the key file. After confirmation, move the secret into its
intended storage and delete the file. The commands keep the secret out of
their arguments and output.

| Exit | Case | Output |
|---|---|---|
| 0 | Help for either command | Usage on stderr |
| 0 | Provision saved the key | Tenant ID, key ID, outcome and confirm command on stdout |
| 0 | Provision replay with a confirmed key | Nothing-written message on stdout |
| 0 | Confirm succeeded or was already confirmed | Status on stdout |
| 1 | Provision received 4xx or 501, or reservation setup failed | Diagnostic on stderr |
| 1 | Confirm received an HTTP failure or no usable reply | Diagnostic on stderr |
| 2 | Invalid arguments, URL or credential, occupied output path, or invalid confirm file | Diagnostic on stderr |
| 3 | Provision received a key but could not save it | Do-not-confirm and retry guidance on stderr |
| 4 | Provision received no usable reply, including a redirect or a 5xx other than 501 | May-have-issued and retry guidance on stderr |

When no key arrives, provision clears its reservation only if it still refers
to the same empty file. On a save failure it may also clear its own partial file.
If cleanup cannot safely remove a path, stderr names the retained path and the
command keeps its original exit code.

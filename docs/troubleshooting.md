# Troubleshooting Guide

Common problems encountered when building, deploying, and running cleat workflows,
organised by symptom with diagnosis steps and fixes.

> **New to cleat?** Start with the [Quick Start Tutorial](tutorials/quick-start.md).
> **Looking for a specific error code?** Jump to [Common Error Codes](#6-common-error-codes).

---


## "the database schema is behind this worker"

A worker refused to start because the database has not been migrated to the version
of the binary. A worker no longer migrates on start (cleat#2117). Run the migration as
a deploy step and start the worker again:

```bash
cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL" [--migrate-db "$MIGRATOR_DATABASE_URL"]
```

The message says how many migrations are missing and which. "the database has no
schema_migrations table" means the database has never been migrated. A message naming
a plugin ("the database's plugin schema is behind") is the same problem for a plugin's
tables, and the same fix. For a single node or development, `--migrate-on-start` makes
the worker migrate itself. If a `--migrate-only` run is already in progress, wait for it.

The opposite case is not an error: a schema *ahead* of the binary starts, with a
warning, so that a rolling upgrade does not wedge on the workers it is replacing. That is
the schema's rule only: whether a rolling upgrade is supported is for each release's notes,
and it is not for 0.5.0 to 0.6.0 (see
[Upgrading](operations/upgrading.md#automatic-migration-recommended)).

## Table of Contents

1. [WASM Build Failures](#1-wasm-build-failures)
2. [Database Connection Issues](#2-database-connection-issues)
3. [Replay Divergence Debugging](#3-replay-divergence-debugging)
4. [Plugin Issues](#4-plugin-issues)
5. [Worker Scaling and Performance](#5-worker-scaling-and-performance)
6. [Common Error Codes](#6-common-error-codes)

---

## 1. WASM Build Failures

### Symptom: "go build" succeeds but "cleat build" fails

When `go build ./workflows/my-workflow` compiles fine but `cleat build ./workflows/my-workflow` produces errors, the pipeline has detected a determinism violation or unsupported construct.

**Diagnosis: How to confirm**

Run `cleat vet` on your workflow to get the specific error code:

```bash
cleat vet ./workflows/my-workflow/
```

The output includes an error code (E001--E021). Each code maps to a specific violation.
See the [complete error code reference](#61-determinism-violation-codes-e001--e021) below.

**Fix: How to resolve**

Address the specific error code:

| Code | Violation | Fix |
|------|-----------|-----|
| E001 | `go` goroutine | Use `h.ChildWorkflow()` for parallelism |
| E002 | Channel send / receive | Use `h.AwaitSignals()` or `h.PollSignal()` |
| E003 | `time.Now()` | Replace with `h.Now()` |
| E004 | `time.Sleep()` | Replace with `h.DurableSleep()` |
| E005 | `net/http` | Use `h.DurableCall()` with a service name |
| E006 | `database/sql` | Use `h.DurableCall()` with a service name |
| E007, E018 | `math/rand`, `math/rand/v2` | Replace with `h.Random()` |
| E008 | Interface dispatch | Use concrete types |
| E009 | Function value call | Call functions directly by name |
| E010 | `os` package | Pass configuration via workflow input |
| E011 | `reflect` | Use compile-time generics or type switches |
| E012 | `close()` on channel | Use signals instead of channels |
| E013 | `sync.Mutex`, `sync/atomic` | Remove; workflow code is single-threaded |
| E014 | `time.After`, `time.NewTicker` | Use `h.DurableSleep()` |
| E015 | `fmt.Print*`, `log.Print*` | Use `h.DurableLog()` |
| E016 | `os.Getenv`, `os.Exit` | Pass config via workflow input; return errors |
| E017 | `crypto/rand` | Use `h.Random()` |
| E020 | Durable calls in `init()` | Move to workflow entry point |
| E021 | Map iteration | Collect and sort keys before iterating |

See [Go Workflow Constraints](workflow-go-constraints.md) for detailed explanations
and migration examples.

---

### Symptom: Missing imports after transformation

After running `cleat build`, the transformed code references `cleat.HostCalls` but
has no import statement for the `cleat` package, or the import path is wrong.

**Diagnosis: How to confirm**

Inspect the build output (printed by `cleat build` with `--verbose`) for errors like:

```
transformer: missing cleat import in file workflows/order.go
```

Or look at the intermediate transformed files in the build directory (printed by
`cleat build --dry-run`).

**Fix: How to resolve**

Make sure your workflow entry point function accepts `cleat.HostCalls` as its
first parameter:

```go
import "github.com/cleat-team/cleat/cleat"

func PlaceOrder(h cleat.HostCalls, input string) error {
    // h is available here
}
```

The transformer auto-threads `HostCalls` through the call graph, but it needs
at least one function that explicitly receives it. If all your functions only
use `HostCalls` transitively, add `HostCalls` as a parameter to at least the
exported entry point.

See [WASM Compilation: Auto-Threading](explanation/wasm-compilation.md#auto-threading)
for details on how the transformer propagates `HostCalls`.

---

### Symptom: Python WASM build fails

Building a Python workflow fails at the `cleat build` step with an error from the
wasmtime Python runtime bundler.

**Diagnosis: How to confirm**

Look for errors mentioning `cpython`, `python3`, `libpython`, or `runtime bundle`
in the build output.

**Fix: How to resolve**

Python WASM support requires the wasmtime backend (`--backend wasmtime`).
Ensure that:

1. The worker was compiled with CGo enabled and the wasmtime backend included
   (`backend_wasmtime.go` requires CGo).
2. The CPython WASM runtime bundle is available at the expected path (set
   `--python-runtime` or `CLEAT_PYTHON_RUNTIME`).
3. The python-sdk is installed and the workflow uses `from cleat import ...` imports.

See the [Python SDK documentation](../python-sdk/README.md) for setup instructions.

---

## 2. Database Connection Issues

### Symptom: Worker fails to start -- "no database connection string found"

```
Error: no database connection string found: set --db, CLEAT_DATABASE_URL, or CLEAT_DATABASE_URL
```

**Diagnosis: How to confirm**

The worker has no configured database URL. Check the credential resolution order:

```bash
# Check each source:
echo "CLI flag:  $CLEAT_DB_URL"        # --db flag
echo "Env var 1: $CLEAT_DATABASE_URL"         # environment variable
echo "Env var 2: $CLEAT_DATABASE_URL"   # environment variable
```

**Fix: How to resolve**

Set the database connection string via one of:

```bash
# CLI flag (highest priority):
cleat-worker --db "postgres://user:pass@host:5432/cleat?sslmode=require"

# Environment variable:
export CLEAT_DATABASE_URL="postgres://user:pass@host:5432/cleat?sslmode=require"

# Or for cleat-specific override:
export CLEAT_DATABASE_URL="postgres://user:pass@host:5432/cleat?sslmode=require"
```

See [Credentials](../engine/credentials.go) for the full resolution logic.

---

### Symptom: Worker exits at startup -- "schedule coverage configuration refused"

The worker logs one error-level record with the message `schedule coverage configuration refused`,
the text in the record's `error` attribute, and exits with status 1. It applies only when a coverage
setting is present: with `--coverage-controller-url` empty, and neither alias flag set, nothing here
runs. A `--migrate-only` run skips the check, so a deploy job that carries the controller's
environment is not refused. `--coverage-controller-url` also reads `CLEAT_COVERAGE_CONTROLLER_URL`
when the flag is empty.

**Diagnosis: How to confirm**

Find the `error` text in the worker log and look it up below. The checks run in this order and the
first that fails is the one reported, so after fixing one, expect that another may follow.

| `error` text | Cause | Fix |
|---|---|---|
| `--coverage-engine-alias requires --coverage-controller-url` | An alias flag is set and the controller URL is empty. | Set `--coverage-controller-url`, or remove the alias flag. |
| `--coverage-plugin-alias requires --coverage-controller-url` | Same, for the plugin alias. | Same. |
| `--coverage-enrollment-timeout must be positive` | The timeout is zero or negative. | Give a positive duration, or drop the flag (default 5m). |
| `--coverage-controller-url is not supported with --driver=mysql: there is no coverage evidence schema for MySQL` | The coverage guard is PostgreSQL and SQL Server only. | Unset the URL on a MySQL worker. |
| `--coverage-controller-url requires CLEAT_COVERAGE_ENROLLMENT_TOKEN` | The token variable is empty. It is read from the environment only, never a flag. | Export `CLEAT_COVERAGE_ENROLLMENT_TOKEN` (the controller's `CLEAT_COVERAGE_CONTROLLER_TOKEN`), then run again: a URL error below may follow, because an empty token is reported before the URL is checked. |
| `--coverage-controller-url: the coverage controller URL is not a valid URL` | The value does not parse or has no host. | Give a full `https://host[:port]` URL. |
| `--coverage-controller-url: the coverage controller URL must not carry credentials` | The URL has userinfo (`user:password@`). | Remove it; the token goes in the environment. |
| `--coverage-controller-url: the coverage controller URL is plaintext http to a non-loopback host: use https, or front the controller with a TLS terminator` | `http://` to a host that is not `localhost` or a loopback address. | Use `https://`, or put a TLS terminator in front of the controller. |
| `--coverage-controller-url: the coverage controller URL scheme must be http or https` | Another scheme. | Use `https://` (`http://` only to loopback). |
| `--plugin-db with --coverage-controller-url requires --coverage-plugin-alias` | A split worker has no plugin alias. | Topology 1 below. |
| `--coverage-plugin-alias requires --plugin-db` | A plugin alias without a plugin database. | Remove the flag, or add `--plugin-db`. |
| `an unsharded --plugin-db worker with --coverage-controller-url requires --coverage-engine-alias` | A split, unsharded worker has no engine alias. | Topology 1 below. |
| `--coverage-engine-alias is for an unsharded worker: a sharded worker's aliases are its shards-file names` | The engine alias is set with `--shards-file`. | Topology 2 below. |
| `CLEAT_COVERAGE_ADMISSION_TOKEN is for a co-located worker (unsharded, no --plugin-db): a sharded or split worker can never hold positive coverage` | An admission token is set on a sharded or split worker. | Unset `CLEAT_COVERAGE_ADMISSION_TOKEN`. |
| `CLEAT_COVERAGE_ADMISSION_TOKEN must differ from CLEAT_COVERAGE_ENROLLMENT_TOKEN` | The two tokens are equal. | Give the worker the lineage's own admission credential. |
| `a co-located worker names its lineage with --coverage-engine-alias and proves it with CLEAT_COVERAGE_ADMISSION_TOKEN: set both or neither` | Only one of the two is set. | Topology 3 below. |

The three topologies, which the last rows refer to:

1. **Unsharded with `--plugin-db`:** `--coverage-engine-alias` and `--coverage-plugin-alias`, no
   admission token.
2. **Sharded (`--shards-file`):** no `--coverage-engine-alias` (the shard names in the file are the
   aliases); `--coverage-plugin-alias` only with `--plugin-db`.
3. **Co-located (unsharded, no `--plugin-db`):** `--coverage-engine-alias` and
   `CLEAT_COVERAGE_ADMISSION_TOKEN` together, or neither. In this topology the alias is the
   admission alias and nothing is enrolled.

**The configuration passes and the worker still exits.** The next refusals are logged as
`refusing to start (schedule coverage): <text>` and exit 1:

| text begins | Cause and fix |
|---|---|
| `shard name "<name>" appears twice in the shards file` | Two shards share a name. Each shard needs one distinct controller alias; rename one in the shards file. |
| `coverage evidence schema:` or `shard <name>: coverage evidence schema:` | The runtime role cannot read the coverage evidence tables, or they are missing. The text names the table and the SQLSTATE; migrate that database (`--migrate-only`) and check the runtime role's grants on the two evidence tables. |
| `shard <name>: <N> core migration(s) pending: ...; run --migrate-only against this shard before starting a registry-aware worker` | That shard is behind. Run `cleat-worker --migrate-only` against it, then start the worker. |
| `shard <name>: could not establish whether the schema is current` | The migration state could not be read from that shard; fix connectivity to it. |
| `enrollment (shards): ...` or `enrollment (plugin): ...` | The controller refused or never committed. `coverage enrollment refused with HTTP 401: unauthorized` is a token the controller does not hold (it must equal the controller's `CLEAT_COVERAGE_CONTROLLER_TOKEN`). `HTTP 422` with a reason ending `alias is not in the controller's registry` is an alias missing from the controller's registry file. `coverage enrollment did not complete before the deadline; marks still pending for: ...` means the controller kept answering 502, 503 or 504, or could not be reached, for `--coverage-enrollment-timeout`; check the controller, its ledger and its database logins. |

For these inner texts see [`--coverage-controller-url`](reference/worker-config.md#--coverage-controller-url);
for the controller side, its flags, registry file and routes see the
[Coverage Controller Reference](reference/coverage-controller.md), and for the design see
[the schedule coverage guard](design/schedule-coverage-guard.md).

---

### Symptom: PostgreSQL -- authentication failures

```
pq: password authentication failed for user "cleat"
```

**Diagnosis: How to confirm**

Check the PostgreSQL connection string format and the `pg_hba.conf` settings
on the server.

**Fix: How to resolve**

1. Verify the connection string format: `postgres://username:password@host:5432/dbname`.
2. URL-encode special characters in the password (e.g., `%40` for `@`, `%25` for `%`).
3. Check if `pg_hba.conf` allows password-based auth for the connecting IP range.
4. Test with `psql` using the same credentials:

   ```bash
   psql "postgres://username:password@host:5432/dbname"
   ```

**SSL mode issues:**

If you see `pq: SSL is not enabled on the server` but did not explicitly request SSL:

```bash
# Disable SSL (development only):
cleat-worker --db "postgres://user:pass@host:5432/cleat?sslmode=disable"

# Require SSL (production):
cleat-worker --db "postgres://user:pass@host:5432/cleat?sslmode=require"
```

For production, use `sslmode=verify-full` with a CA certificate:

```bash
cleat-worker --db "postgres://user:pass@host:5432/cleat?sslmode=verify-full&sslrootcert=/path/to/ca.pem"
```

---

### Symptom: MySQL -- SSL/TLS errors

```
Error 2026 (HY000): TLS/SSL error
or
driver: bad connection
```

**Diagnosis: How to confirm**

MySQL 8.0+ defaults to `--require-secure-transport` which rejects non-TLS
connections from non-localhost users.

**Fix: How to resolve**

**Option 1: Configure the server to allow non-SSL connections (development only):**

```sql
ALTER USER 'cleat'@'%' REQUIRE NONE;
FLUSH PRIVILEGES;
```

**Option 2: Connect with SSL (production):**

```bash
cleat-worker --db "cleat:password@tcp(host:3306)/cleat?tls=true"
```

With a custom CA:

```bash
cleat-worker --db "cleat:password@tcp(host:3306)/cleat?tls=custom&tls-ca=/path/to/ca.pem"
```

**Timezone errors:**

MySQL's default timezone can cause timestamp mismatches. Set the timezone in the
connection string:

```bash
cleat-worker --db "cleat:password@tcp(host:3306)/cleat?parseTime=true&loc=UTC"
```

---

### Symptom: MSSQL -- driver setup or authentication failure

```
login error: mssql: cannot connect: driver name is not supported
or
login error: Login failed for user '...'
```

**Diagnosis: How to confirm**

MSSQL authentication depends on the driver configuration. The worker uses the
`mssql` driver (`github.com/denisenkom/go-mssqldb`).

**Fix: How to resolve**

**SQL Server Authentication:**

```bash
cleat-worker --db "sqlserver://sa:password@host:1433?database=cleat&encrypt=disable"
```

**Windows Authentication (integrated security):**

```bash
cleat-worker --db "sqlserver://host:1433?database=cleat&encrypt=disable&trusted_connection=yes"
```

**Common MSSQL issues:**

- `encrypt=disable` is required for development instances that do not have a
  TLS certificate configured.
- TLS certificate hostname mismatch: set `TrustServerCertificate=true` or
  `encrypt=true&TrustServerCertificate=true`.
- For SQL Server Express or named instances, use the `instance` parameter:
  `sqlserver://host:1433?instance=INSTANCENAME&database=cleat`.

Connection pools are configured per-tenant when using MSSQL RLS; see
[mssql_store.go](../engine/mssql_store.go) for details.

---

### Symptom: "SKIP LOCKED" errors in logs

```
ERROR: could not obtain lock on row in relation "workflow_instances"
```

**Diagnosis: How to confirm**

This usually indicates a database backend that does not support `SKIP LOCKED`,
or a transaction isolation issue.

**Fix: How to resolve**

- **PostgreSQL**: `SKIP LOCKED` is supported in PostgreSQL 9.5+. Ensure your
  server version meets this requirement.
- **MySQL**: `SKIP LOCKED` is supported in MySQL 8.0+ and MariaDB 10.6+.
  Older versions will return a syntax error.
- **MSSQL**: `SKIP LOCKED` syntax differs slightly. The engine's `READPAX`
  hint is used instead; see [mssql_store.go](../engine/mssql_store.go).

The `SKIP LOCKED` query is the core claim pattern:

```sql
SELECT * FROM workflow_instances
WHERE status = 'ready' AND next_wake_at <= now()
ORDER BY created_at ASC
LIMIT 20
FOR UPDATE SKIP LOCKED;
```

If this query produces errors, your database version or configuration does not
support this feature. Upgrade your database or check that the statement timeout
is not too low (the query waits briefly for row-level locks).

See [Execution Engine: Claim Loop](explanation/execution-engine.md#claim-loop)
for details of the claim pattern.

---

## 3. Replay Divergence Debugging

### Symptom: "replay divergence" errors in logs

```
replay divergence at step 0: expected call, got sleep.
  actual request: [redacted: 35 bytes, sha256=3fd491e156d686f8]
  expected request: [redacted: 35 bytes, sha256=8434bd0ab42c6ee5]
Run 'cleat vet' on your workflow code to check for common non-determinism issues
```

**Diagnosis: How to confirm**

Replay divergence occurs when the workflow produces a different sequence of
host function calls during replay than it did during original execution. Each
divergence error includes:

- The step number where divergence was detected.
- What the replaying workflow called compared to what the event history expects.
- For each request or payload the call carries, **its size in bytes and the first 16 hex digits of its
  SHA-256, never its text**. A divergence message is handed to the workflow and from there reaches the
  run's stored error, the logs and the API, and by replay time the engine holds the *decrypted*
  payload, so the message names a payload and does not print it. The same size and hash on the
  `actual` and `expected` lines mean the two payloads are identical and the divergence is elsewhere;
  different ones mean the call's payload changed. (The hash lets you compare a payload; it is not a
  secret, so a payload with very little in it can be guessed from it.) The labels (`actual request:`,
  `expected request:`, `actual body:`, `expected body:`, `actual input:`, `expected (cached) input:`
  and `expected (cached) output:`) are unchanged.

**Fix: How to resolve**

1. **Run `cleat vet`** on your workflow code to catch determinism violations
   that the build pipeline may have missed:
   ```bash
   cleat vet ./workflows/my-workflow/
   ```

2. **Check for non-deterministic patterns**:
   - Map iteration without sorted keys (E021)
   - Floating-point values in control flow (W002)
   - External input sources not going through `HostCalls`

3. **Inspect the event history** for the failed workflow to compare what was
   recorded vs what was replayed (the divergence message itself only gives a payload's size and
   hash, so this is where you read what the recorded payload held):
   ```bash
   cleatctl --db "$CLEAT_DB" replay <workflow-id> --entry-point <entry-point>
   ```
   `cleatctl replay` loads the recorded history and replays it, printing the events as it goes. The
   raw history is served as a JSON array at `GET /api/workflows/<id>/history`, and `cleatctl debug`
   has an interactive `events` command.

   **There is no `cleatctl events` subcommand**, and this step used one until 2026-09-25. It is not
   in the `switch` in `cmd/cleatctl/main.go`; `events` exists only *inside* the `cleatctl debug`
   REPL, which is why the command looked plausible.

4. **Verify that all external communication uses `h.DurableCall()`**.
   Direct HTTP, database, or file I/O during execution will not be recorded in
   event history and will diverge on replay.

See [Determinism in Cleat Workflows](determinism.md) for a complete list of
determinism rules and common pitfalls.

---

### Symptom: Checksum verification failures

```
cleat_replay_checksum_failures_total: 1
checksum mismatch at step 42 for workflow wf-abc-123
```

**Diagnosis: How to confirm**

Each event in the event history has a SHA-256 checksum. During replay, the
engine verifies that the checksums match. A mismatch means the event data was
corrupted or tampered with, or the workflow produced different output for a
replayed step.

**Fix: How to resolve**

1. **Check for data corruption**: Verify that the `event_history` table is not
   being modified externally (e.g., by direct SQL updates, backups restoring
   from a different point in time).
2. **Check for non-determinism**: If the workflow produced different output for
   the same input, check for time-based logic, random number generation, or
   external API calls that bypass `DurableCall`.
3. **Temporarily tolerate mismatches** (emergency only): Set
   `failOnChecksumMismatch` to `false` to downgrade checksum failures from
   abort to warning. This should only be used as a temporary measure while
   investigating the root cause.

See [Determinism: Event History Integrity](determinism.md#event-history-integrity).

---

### Symptom: "version mismatch" or "stale WASM version" errors

```
version validation: workflow instance wf-abc expects version 5 but deployed version is 6
```

**Diagnosis: How to confirm**

A workflow instance was created with one version of the WASM binary, but the
worker is trying to replay it with a different version.

**Fix: How to resolve**

This can happen when:

1. **A new version was deployed while instances were in-flight on the old version.**
   The old instances continue to replay against their original version because
   the WASM binary is keyed by `def_name:def_version` in the module cache.

2. **Workflow definitions were garbage collected.**
   If the version GC removed older versions, in-flight instances cannot find
   their WASM binary. Check `cleatctl versions list`.

   **Version GC is opt-in, and its retention is configurable.** Three flags,
   added in cleat#1315; before that the policy was compiled in and unreachable
   from any interface, and this step told you to adjust it with
   `cleat-worker --gc-min-versions 5 --gc-max-age 60d` — two flags that have
   never existed on any binary.

   ```bash
   cleat-worker --version-gc-interval 24h --version-gc-min-versions 5 --version-gc-max-age 1440h
   ```

   | flag | default | meaning |
   |---|---|---|
   | `--version-gc-interval` | **0 — off** | how often the sweep runs. 0 disables it entirely |
   | `--version-gc-min-versions` | 3 | versions retained per workflow regardless of age or activity |
   | `--version-gc-max-age` | 720h (30d) | age at which a **deprecated** version becomes eligible |

   **`--version-gc-interval` defaults to 0 on purpose**, for the same reason
   `--completed-workflow-retention-days` does: GC deletes workflow definitions
   permanently, and this failure — an in-flight instance that cannot find its
   WASM binary — is what that costs. An operator opts in having decided how
   long their own replays need old versions reachable.

   **So if a version disappeared, ask which of three things ran**, because the
   answer changes what you do next:

   ```bash
   cleatctl versions gc --dry-run                       # report only
   cleatctl versions gc --min-versions=5 --max-age=720h # with a policy
   ```

   ```
   POST /api/versions/gc?dry_run=true&min_versions=5&max_age=720h
   ```

   plus the scheduled sweep, if `--version-gc-interval` is set. The worker logs
   `version gc swept` on every pass **including the ones that remove nothing**,
   with the policy it used — so "the sweep ran and found nothing" and "the sweep
   is disabled" are distinguishable in the log rather than both being silence.

   Both manual surfaces **refuse** a policy they cannot parse rather than
   falling back to the default, including `0`: the sweep treats a zero
   `min_versions` or `max_age` as unset and substitutes 3 and 30 days, so
   accepting 0 would run under a policy you did not ask for and report success.
   `--max-age=7` is refused too — a bare number is 7 **nanoseconds** to Go, not
   seven days.

   Re-derive rather than trusting this paragraph; an earlier version of it named
   one caller when there were two:

   ```bash
   git grep -n GarbageCollectVersions -- '*.go' | grep -v _test
   ```

   Three non-test hits now: the definition, `cmd/cleatctl/versions.go`, and
   `cmd/cleat-worker/setup.go`'s `runVersionGCSweep`. `engine/version_handler.go`
   reaches it through the same definition. A hit anywhere else means a fourth
   caller nobody has documented.

3. **Rollback scenario.**
   If you need to replay an instance against a different version after a
   rollback, use the `WithAllowVersionMismatch` engine option as an escape
   hatch. This should only be used temporarily:
   ```go
   engine.WithAllowVersionMismatch(true)
   ```

**Emergency workaround**: If a version was deleted by GC and you need it back,
redeploy the workflow at the same version number or restore the WASM binary
from a backup.

---

### Symptom: Event history is too large, replay is slow

A long-running workflow with thousands of events takes minutes to replay.

**Diagnosis: How to confirm**

Check the event count for the workflow. There is no `cleatctl` subcommand for this (see the note in
the replay step above), but the history is served as a JSON array, so:

```bash
curl -s "http://localhost:8080/api/workflows/<id>/history" | jq 'length'
```

If the event count exceeds 1000, compaction may help.

**Fix: How to resolve**

Compaction replaces sequential events with summary snapshots, reducing both
storage and replay time. Enable it with:

```bash
cleat-worker --compaction-threshold 1000 --compaction-interval 5m
```

- `--compaction-threshold`: Event count threshold that triggers compaction
  (default: 1000).
- `--compaction-interval`: How often the compaction loop runs (default: 5m).

For very long-running workflows, consider using `ContinueAsNew` to split the
workflow into multiple runs with fresh event histories.

See [Execution Engine: Compaction](explanation/execution-engine.md#compaction).

---

## 4. Plugin Issues

### Symptom: Plugin fails to initialise -- "plugin not found" or "Init failed"

```
Error: plugin "my-plugin" not found in registry
or
Error: plugin "my-plugin" Init failed: missing required config key "api_key"
```

**Diagnosis: How to confirm**

Plugins load when the worker starts. Check the startup logs for plugin
registration and initialisation messages. Each plugin's `Init()` method is
called in dependency order.

**Fix: How to resolve**

1. **Plugin not registered**: Verify that the plugin package is imported in the
   worker binary. Plugins register themselves via `init()` functions. If a
   plugin is not imported, it will not appear in the registry.
   ```go
   import _ "github.com/cleat-team/cleat/plugins/slacknotify"
   ```

2. **Missing or invalid config**: Check the plugin configuration file
   (`--plugin-config`). The configuration is loaded at startup and passed to
   `plugin.Environment.Config`. Required configuration keys vary by plugin;
   check the plugin's documentation.

3. **Dependency not satisfied**: Some plugins depend on other plugins or
   services. The `Requires` field in `PluginInfo` lists dependencies. The
   engine loads plugins in topological order; if a dependency is missing, the
   plugin fails to initialise.

See [Plugin Reference](../plugin/plugin.go) for the `Plugin` interface and
`PluginInfo` structure.

---

### Symptom: Database migration errors during plugin startup

```
Error: plugin "my-plugin" migration failed: column "new_field" does not exist
```

**Diagnosis: How to confirm**

Plugins that need database tables run migrations during `Init()`. Migration
errors usually mean the schema is out of sync between the plugin version and
the database.

**Fix: How to resolve**

1. **Run pending migrations**: Some plugins expose a migration command or apply
   migrations on startup. Check the plugin's documentation for the correct
   migration procedure.

2. **Check the plugin `DatabaseAccess` level**: Plugins declare their database
   access requirements in `PluginInfo`:
   - `DatabaseAccessNone` -- no database access.
   - `DatabaseReadOnly` -- read-only queries.
   - `DatabaseReadWrite` -- read/write access including schema migrations.

   A plugin with `DatabaseReadWrite` may create or alter tables during `Init()`.
   If the database user lacks DDL permissions, migrations will fail.

3. **Manual schema fix**: If the migration script is failing on a specific
   statement, you can apply the change manually and restart the worker. The
   migration should detect that it has already been applied and skip it.

---

### Symptom: Plugin dependency ordering -- "circular dependency" or topological sort failure

```
Error: plugin "A" and plugin "B" have a circular dependency
```

**Diagnosis: How to confirm**

The plugin loader computes a topological order from each plugin's `Requires`
field. If plugin A requires B and B requires A, the sort fails.

**Fix: How to resolve**

1. Break the circular dependency by removing one of the `Requires` entries.
2. If both plugins truly depend on each other, consider merging them into a
   single plugin or extracting the shared dependency into a third plugin that
   both depend on.

---

### Symptom: Plugin panic -- worker logs a panic and the plugin is marked unhealthy

```
[plugin] my-plugin panicked: runtime error: index out of range [5] with length 3
...
plugin "my-plugin" is unhealthy: plugin "my-plugin" panicked: ...
```

**Diagnosis: How to confirm**

When a Go-compiled plugin panics during a host function call, the `RecoverPluginFunc`
wrapper catches the panic and marks the plugin as unhealthy. Subsequent calls to
any host function in that plugin return a `PanicError` without executing the function.

Check the plugin health status:

```bash
cleatctl plugin status
```

**Fix: How to resolve**

1. **Identify the root cause**: The panic error includes the panic value and
   the full goroutine stack trace. Look at the log lines from the panic event.
2. **Restart the worker**: The `PluginHealthTracker` is in-memory only. Restarting
   the worker clears the unhealthy state and re-initialises all plugins.
3. **Fix the bug**: The stack trace pinpoints the exact line in the plugin code
   that panicked. Fix the bug and redeploy the worker.

**Long-term solution**: Compile plugins as WASM modules instead of linking them
into the worker binary. WASM provides process-level isolation, so a plugin crash
cannot affect the worker or other plugins. See the [plugin recovery docs](../plugin/recovery.go)
for details on the crash recovery boundary.

---

## 5. Worker Scaling and Performance

### Symptom: Claim contention -- multiple workers fighting for the same instances

```
worker A claimed instance wf-123
worker B attempted to claim instance wf-123 but it was already locked
```

**Diagnosis: How to confirm**

The claim loop uses `SELECT ... FOR UPDATE SKIP LOCKED` to prevent duplicate
claims. If workers are fighting over instances, check the sticky worker fast path.

**Fix: How to resolve**

1. **Verify sticky worker assignment**: After claiming an instance, the worker
   records itself as the sticky worker. Subsequent polls use the sticky fast path
   to reclaim instances previously assigned to this worker. Check that sticky
   assignment is working correctly:
   ```sql
   SELECT id, assigned_to, sticky_worker_id FROM workflow_instances WHERE status = 'running';
   ```

2. **Reduce the number of workers**: If too many workers are polling the same
   queue, reduce the worker count or increase the poll interval.

3. **Check the reaper interval**: The reaper runs every
   `max(--heartbeat, 10s)` -- 10 seconds at the default, not 30. If instances
   are being claimed and then quickly released, note that lowering the
   heartbeat below 5s does **not** speed reclaim: the window is
   `max(2 x --heartbeat, 10s)` and the 10-second floor makes every value at or
   below 5s identical. To shorten reclaim you must lower the floor's effect,
   which `--reclaim-timeout` cannot do either -- it is refused below
   `2 x --heartbeat`. To LENGTHEN it, which is the case a database failover
   needs:
   ```bash
   cleat-worker --heartbeat 5s --reclaim-timeout 5m
   ```

See [Execution Engine: Claim Loop](explanation/execution-engine.md#claim-loop)
and [Execution Engine: Sticky Workflow Fast Path](explanation/execution-engine.md#sticky-workflow-fast-path).

---

### Symptom: Heartbeat failures -- worker marked as dead

```
reaper: reclaimed instances from worker dead-worker-123 (stale heartbeat)
```

**Diagnosis: How to confirm**

The reaper reclaims instances where `heartbeat_at` is older than
`--reclaim-timeout`, or when that is unset, `max(2 x --heartbeat, 10s)` -- **10
seconds** at the defaults, which is 2x the 5s heartbeat and not 30s/6x as this
page previously said.

This indicates the worker stopped sending heartbeats, which is **not** the same
as the worker being dead: the heartbeat is written to the same database the
workflow's events are, so a database failover silences every worker at once and
makes every run reclaimable ten seconds in. If that is what you are seeing, see
`--reclaim-timeout` in [tuning](operations/tuning.md).

**Fix: How to resolve**

1. **Check worker process health**: Is the worker process still running?
   Check for OOM kills, segfaults, or other process termination.

2. **Check database connectivity**: A temporary database connection loss will
   cause heartbeat failures. The worker enters a reconnect loop with exponential
   backoff (1s, 2s, 4s, ... up to 30s). Check the worker logs for connection
   errors.

3. **Adjust the heartbeat interval**: If your workload has many in-flight
   workflows that each generate heartbeat queries, the cumulative database load
   may cause delays:
   ```bash
   cleat-worker --heartbeat 10s
   ```

4. **Verify instance ownership**: The heartbeat `UPDATE` checks
   `assigned_to = <worker_id>`. If another worker stole the instance (e.g., after
   a network partition), the heartbeat silently fails, and the original worker
   releases the instance. This is normal behaviour -- the instance will proceed
   on the new worker.

See [Execution Engine: Heartbeat / Keepalive](explanation/execution-engine.md#heartbeat--keepalive)
and [Execution Engine: Reaper](explanation/execution-engine.md#reaper).

---

### Symptom: Memory pressure -- WASM module cache growing too large

```
WASM cache: evicting entry my-workflow:v5 (total size: 2.1 GB, limit: 1 GB)
```

**Diagnosis: How to confirm**

The WASM module cache is an LRU cache keyed by `def_name:def_version`. Standard
Go WASM binaries are 4-10 MB each. With many workflow definitions and versions,
the cache can consume significant memory.

Monitor cache metrics:

- `cleat_wasm_cache_entries` -- current number of cached modules.
- `cleat_wasm_cache_bytes` -- total cached bytes.
- `cleat_wasm_cache_evictions` -- eviction rate.

**Fix: How to resolve**

1. **Adjust cache limits**: Configure the maximum entries and total size.
   The flags are `--wasm-cache-max-entries` and `--wasm-cache-max-mb`; this
   step named `--wasm-cache-size` and `--wasm-cache-bytes`, neither of which
   exists, and the worker rejects unknown flags at startup (cleat#1311). Note
   the unit: megabytes, not a size suffix.
   ```bash
   cleat-worker --wasm-cache-max-entries 500 --wasm-cache-max-mb 2048
   ```

2. **GC old versions**: Remove deprecated workflow versions that are no longer
   needed:
   ```bash
   cleatctl versions gc --dry-run
   cleatctl versions gc  # remove --dry-run to apply
   ```
   See [version_gc.go](../engine/version_gc.go) for configuration.

3. **Tune the LRU eviction policy**: The cache evicts the least recently used
   entry when the max entries or max bytes limit is hit. High eviction rates
   indicate the cache is too small for your deployment.

---

### Symptom: Slow workflow execution -- performance issues

A workflow that should complete in seconds is taking minutes.

**Diagnosis: How to confirm**

1. **Enable tracing**: If the worker is configured with an OTLP endpoint, each
   workflow execution creates a root span with child spans per event step.
   Check the tracing dashboard for slow steps.

2. **Check WASM cold start time**: Loading a WASM module from the database
   takes 50-100 ms for standard Go modules. If you see long load times, check
   the `wasm_bytes` column size in `workflow_defs`.

3. **Profile with `cleat-bench`**: it's a separate binary (`cmd/cleat-bench`)
   that profiles a workflow already deployed to a database, by name -- not a
   source package path, so build and deploy it first (see
   [Deploying workflows](how-to/deploy-workflows.md)):
   ```bash
   cleat build -o ./out ./workflows/my-workflow/
   cleat deploy --db "$CLEAT_DATABASE_URL" --name my-workflow ./out/my-workflow.wasm
   cleat-bench --db "$CLEAT_DATABASE_URL" --workflow my-workflow --count 100
   ```

**Fix: How to resolve**

1. **Reduce WASM module size**: Avoid importing large packages like
   `encoding/json` (adds 1-2 MB) in workflow code. Use `cleat-gen` code
   generation for JSON serialisation.

2. **Check the event count**: If the workflow has many events, compaction
   may help (see [Event history replay is slow](#symptom-event-history-is-too-large-replay-is-slow)).

3. **Check database query performance**: Slow `SELECT ... FOR UPDATE SKIP LOCKED`
   queries can delay the claim loop. Check for missing indexes on
   `workflow_instances(tenant_id, status, next_wake_at)`.

4. **Check the circuit breaker**: If the worker encountered consecutive database
   errors, it backs off with exponential backoff (up to 30s). Check for
   `circuit breaker open` or `backoff` in the worker logs.

See [Execution Engine: WASM Module Cache](explanation/execution-engine.md#wasm-module-cache)
and [Execution Engine: Tracing](explanation/execution-engine.md#tracing).

---

## 6. Common Error Codes

### 6.1 Determinism Violation Codes (E001--E021)

These codes are emitted by the `cleat build` pipeline's static analyser
(in [internal/closure/closure.go](../internal/closure/closure.go)).

| Code | Severity | Rule | Suggestion |
|------|----------|------|------------|
| E001 | Error | Goroutines (`go f()`) | Use `h.ChildWorkflow()` |
| E002 | Error | Channel send / receive | Use `h.AwaitSignals()` |
| E003 | Error | `time.Now()` | Use `h.Now()` |
| E004 | Error | `time.Sleep()` | Use `h.DurableSleep()` |
| E005 | Error | `net/http` import | Use `h.DurableCall()` |
| E006 | Error | `database/sql` import | Use `h.DurableCall()` |
| E007 | Error | `math/rand` import | Use `h.Random()` |
| E008 | Error | Interface dispatch | Use concrete types |
| E009 | Error | Function value calls | Direct function call |
| E010 | Error | `os` package reference | Pass via workflow input |
| E011 | Error | `reflect` package reference | Generics or type switches |
| E012 | Error | `close()` on channel | Signals instead |
| E013 | Error | `sync.Mutex`, `sync/atomic` | Remove (single-threaded) |
| E014 | Error | `time.After`/`NewTicker`/`NewTimer` | `h.DurableSleep()` |
| E015 | Error | `fmt.Print*` / `log` output | `h.DurableLog()` |
| E016 | Error | `os.Getenv` / `os.Exit` | Workflow input / return error |
| E017 | Error | `crypto/rand` import | `h.Random()` |
| E018 | Error | `math/rand/v2` import | `h.Random()` |
| E020 | Error | Durable calls in `init()` | Move to entry point |
| E021 | Error | Non-deterministic map iteration | Sort keys before iterating |
| E021 | **Error** | Map iteration (`range` over a map) | Use sorted keys |
| W002 | Warning | Float in control flow | Use `math.Float64bits()` |
| W003 | Warning | Entry point takes a single `string`, so it receives the whole input JSON | Add a second parameter, or take a struct |

See the full [Go Workflow Constraints](workflow-go-constraints.md#4-complete-error-code-reference)
reference for detailed explanations of each code.

---

### 6.2 Engine Error Codes

These codes classify runtime errors for retry decisions. They appear in the
`error_code` column of `workflow_instances` and in structured log output.

| Code | String representation | Meaning |
|------|----------------------|---------|
| `ErrUnknown` | `"unknown"` | Unclassified error |
| `ErrTransient` | `"transient"` | Retryable (DB connection lost, timeout) |
| `ErrPermanent` | `"permanent"` | Non-retryable (invalid input, not found) |
| `ErrCancelled` | `"cancelled"` | Workflow was cancelled |
| `ErrTimeout` | `"timeout"` | Execution exceeded its deadline |
| `ErrAmbiguous` | `"ambiguous"` | Call outcome unknown after crash; caller should check the external service before retrying |
| `ErrRetriesExhausted` | `"retries_exhausted"` | All retry attempts were exhausted |
| `ErrResultRejected` | `"result_rejected_by_store"` | The store refused the workflow result as it was written |
| `ErrOperator` | `"operator"` | An operator force-failed the workflow (`POST /api/admin/instances/:id/force-fail`) without supplying an `error_code`; not derived by the engine |

**This table was missing `ErrResultRejected` until 2026-09-25**, while
`namedErrorCodes` (`engine/errors.go`) carried it — which matters because that list is what
restricts an operator-supplied `error_code`, so the doc understated the set an operator may name.
The authoritative list is that variable, not this table; keep the two in step by hand, since
`ErrorCode` has no iota range to derive one from the other (`String()`'s default case exists
precisely because `ErrorCode(99)` is a legal value).

**Force-fail's `error_code` is restricted to this set** (cleat#1977, D5):
`POST /api/admin/instances/:id/force-fail` with no `error_code` records
`"operator"`; one naming a code from this table is stored as given; any other
value is rejected with 400 before the row is touched.

**Retry behaviour:**

- Only `ErrTransient` is automatically retried by the engine.
- `ErrAmbiguous` is NOT retried automatically because the call may have succeeded
  on the server side even though the response was not persisted.
- `ErrPermanent` is never retried.

See [engine/errors.go](../engine/errors.go) for the implementation.

---

### 6.3 Plugin Error Codes

| Error | Source | Meaning |
|-------|--------|---------|
| `PanicError` | `plugin/recovery.go` | Plugin panicked during host function execution. Plugin is marked unhealthy. |
| `"plugin not found"` | Plugin registry | The requested plugin name is not registered. Check imports. |
| `"Init failed"` | `plugin.Plugin.Init()` | Plugin initialisation returned an error. Check config and dependencies. |
| `"circular dependency"` | Plugin loader | Two or more plugins have circular `Requires` references. |
| `"migration failed"` | Plugin `Init()` | Database migration during plugin init failed. Check schema version. |

On panic, the `PluginHealthTracker` marks the plugin unhealthy and subsequent
invocations return the panic error without calling into the plugin. Restart
the worker to recover.

See [plugin/recovery.go](../plugin/recovery.go) for panic recovery wrappers and
the `PanicError` type.

---

## Cross-Reference Index

| Issue | Related Documentation |
|-------|---------------------|
| Build-time determinism errors | [Go Workflow Constraints](workflow-go-constraints.md) |
| WASM transformer pipeline | [WASM Compilation](explanation/wasm-compilation.md) |
| Determinism rules | [Determinism Guide](determinism.md) |
| Replay mechanism | [Execution Engine](explanation/execution-engine.md) |
| Plugin interface and lifecycle | [Plugin Reference](../plugin/plugin.go) |
| WASM sandbox and security | [Security Model](explanation/security-model.md) |
| Worker configuration flags | [CLI Reference](reference/cli.md) |
| Database schema | [Database Reference](reference/database-backends.md) |
| Schedule coverage guard: worker flags and the controller | [Coverage Controller Reference](reference/coverage-controller.md) |
| Testing workflows with replay | [Testing Workflows](how-to/test-workflows.md) |

# Upgrading cleat

This guide covers all upgrade scenarios for a cleat deployment: worker binary
upgrades, database schema migrations, workflow definition version changes,
rollback procedures, and PostgreSQL major version upgrades.

## Migration is a deploy step

**A worker does not migrate the database when it starts** (cleat#2117; this changed
in 0.3.0). A normal start *verifies* that the schema is not behind the binary and
refuses to start, with the remediation in its message, if it is. So every release
migrates first, then rolls the workers:

```bash
# 1. Once per release, from anywhere that can reach the database. Use a role with
#    DDL rights (--migrate-db), which the workers' runtime role should not have.
cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL" [--migrate-db "$MIGRATOR_DATABASE_URL"]

# 2. Then start or restart the workers (the rolling restart below).
```

`--migrate-only` applies the core and plugin migrations and exits `0`; any failure is
non-zero. It is idempotent, needs no master key, and is safe if two run at once. How
each deployment shape does step 1:

| deployment | the migration step |
|---|---|
| Helm | a `pre-install`/`pre-upgrade` hook Job (`charts/cleat/templates/migrate-job.yaml`); `migration.*` values |
| raw Kubernetes | apply `k8s/migrate-job.yaml`, `kubectl wait`, then apply the Deployment |
| systemd / .deb | `ExecStartPre=cleat-worker --migrate-only` in the shipped unit |
| docker compose | a one-shot `migrate` service the workers `depends_on` (`docker-compose.cluster.yml`) |
| single node, development | `cleat-worker --migrate-on-start`: the worker migrates itself, as before |

**A schema ahead of the binary starts.** During a rolling upgrade the migration job
runs before the last old workers have been replaced; those workers see a schema newer
than they know. They start, with a warning naming both versions, rather than refuse and
wedge the rollout. This relies on migrations staying additive within a release line;
the worker reports both versions and does not check that they are compatible.
A schema *behind* the binary is refused. This is the mechanism, not a promise that two
releases can run together: see
[Worker binary upgrade](#worker-binary-upgrade-rolling-restart) for what is and is not tested.

**Before you upgrade from a release that migrated on start:** anything that started a
worker against a fresh or older database and relied on it migrating now needs a
`--migrate-only` step or `--migrate-on-start`. A worker started without either on an
un-migrated database exits with the message above.

## Worker binary upgrade (rolling restart)

Cleat workers are stateless and horizontally scalable. A worker handles SIGTERM by
draining in-flight work before it cancels (cleat#2285); it used to cancel at once and
write the runs it interrupted as failed. So replacing workers one at a time does not
fail the runs they were on.

**That is about stopping one worker. It is not a statement that two releases can run
side by side**, which a rolling update does for as long as it takes. What cleat checks
across releases is the schema: a worker starts against a schema ahead of it and refuses
one behind it (above). Nothing tests two different releases claiming and replaying the
same runs together; the rolling-restart tests in `tests/upgrade` simulate replacing
workers as goroutines claiming through one store, on PostgreSQL, all one version. So
whether a given upgrade may be rolled is something that release's notes have to say.
**0.5.0 to 0.6.0 may not: stop every 0.5.0 worker first** (the paragraph "Moving from
0.5.0 to 0.6.0" under [Automatic migration](#automatic-migration-recommended)). For any
other step, treat a rolling upgrade as untested unless the notes for that release say
it is supported.

**Finish upgrading every worker before you deploy workflows built with an SDK release that carries
cleat#4539, in Go, Rust, Java, TypeScript or Python.** Such a workflow imports a host function,
`cleat_wait_for_event_resumable`, that an older worker does not have. For Go, Rust and Java it is the
workflow's `WaitForEvent` that imports it; for TypeScript the runtime plugin imports it, so every
TypeScript workflow built with that release is affected, whether or not it calls `waitForEvent`; for
Python the SDK's module-level import block pulls in every binding, so every Python workflow built with
that release is affected too, whether or not it calls `wait_for_event`. (That is **measured**
2026-12-04: a component built from `python-sdk/examples/hello_workflow.py`, which calls no wait,
reports `import cleat:host-calls/durable-wait;` under `wasm-tools component wit`.) The
host registers only the imports a module asks for, so on an older worker such a module fails to
instantiate, and a half-rolled fleet is where that happens. This is **read**, not run against an
old worker. The places read are:
- the Rust SDK's `wait_for_event` in `crates/cleat-sdk/src/host_calls.rs`;
- the Java SDK's `waitForEventMs`, whose import is in `crates/cleat-java/src/main/java/cleat/HostCalls.java`;
- the TypeScript runtime plugin in `crates/cleat-js-plugin/src/groups/plugins.rs`;
- the Python SDK's module-level `from wit_world.imports.durable_wait import (...)` in
  `python-sdk/cleat_sdk/host_calls.py`, generated from `python-sdk/wit/cleat.wit`;
- the Go SDK's `WaitForEventResumable`, which the generator links when a workflow calls `WaitForEvent`
  (`wasm/usage.go`, `wasm/generator.go`).

A workflow built before that release links only `cleat_wait_for_event`, and it keeps the old behaviour
on a newer worker. That is **read**, resting on the engine test
`TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome`, which **measures** it for a module that
links only the old import. It is **unmeasured** with a Rust or TypeScript guest built before the
change, because none is in the tree. For Java it was **measured once**, in
[cleat#4745](https://github.com/cleat-team/cleat/pull/4745), with a guest built from the pre-change SDK
and an uncommitted driver; that is not reproducible from the tree.

### Manual rolling restart

If you manage workers directly (systemd, supervisor, or bare processes):

```bash
# For each worker node:
# 1. Install the new binary
cp cleat-worker-v2 /usr/local/bin/cleat-worker

# 2. Send SIGTERM to the running worker
kill -TERM $(pgrep cleat-worker)

# 3. Wait for the worker to shut down gracefully,
#    then start the new binary
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 20
```

The worker on SIGTERM will:

1. Stop claiming new workflow instances from the database
2. Wait for all in-flight workflow executions to complete, for at most
   `--shutdown-grace` (default 20s)
3. Cancel whatever is still running and **release** it (never fail it) by
   clearing `assigned_to`, so another worker replays it from its durable history
4. Exit

Other workers in the pool immediately pick up any instances the shutting-down
worker releases. A durable call that was still running when the grace ended can
run again on the worker that picks the run up (at-least-once); see
[What SIGTERM does](zero-downtime-deploy.md#what-sigterm-does).

### Kubernetes rolling update

A rolling update runs the old and the new release side by side until it finishes. Read
the note above first: it is not supported for 0.5.0 to 0.6.0, and untested otherwise
unless the release notes say it is supported.

```bash
# Update the worker image tag in your deployment manifest
kubectl set image deployment/cleat-worker \
    cleat-worker=cleat/worker:2.0.0

# Or edit the manifest directly
kubectl edit deployment cleat-worker
```

Kubernetes handles the rollout automatically:

1. A new pod starts with the updated image
2. The old pod receives SIGTERM from the kubelet
3. The old pod drains its in-flight workflows
4. The new pod begins claiming from the queue
5. Repeat for each pod until all are updated

Verify the rollout:

```bash
kubectl rollout status deployment/cleat-worker
```

### Helm chart, autoscaling off: scale with `replicaCount` (cleat#3768)

This subsection is about the Deployment the Helm chart creates (`<release>-cleat`), not the raw-manifest
`cleat-worker` example above.

**The rule.** With `autoscaling.enabled=false`, change the worker count with `--set replicaCount=N` (or in your
values file) and `helm upgrade`. Do not use `kubectl scale`. With autoscaling off the chart renders
`.spec.replicas`, so Helm owns it; `kubectl scale` writes it as a second manager, and the next `helm upgrade` on
Helm 4 (server-side apply is its default) then fails:

```text
conflict with "kubectl" with subresource "scale" using apps/v1: .spec.replicas
```

The release is left as it was, with the replica count you scaled to. The chart does not change this (it keeps
rendering `replicaCount` with autoscaling off), because avoiding the field would change what `replicaCount` means:
a fresh install would start at 1. With autoscaling on, the chart does not render `replicas` and nothing here applies
(cleat#3761).

**If someone already scaled by hand,** run the upgrade with `--force-conflicts` and the count you want, so it is
not silently reset to `replicaCount`:

```bash
helm upgrade <release> <chart> -n <namespace> --force-conflicts --set replicaCount=<the count you want> ...
```

Two things to know before you do:

1. Without `--set replicaCount=...` the upgrade sets the count back to `replicaCount` (3 by default).
2. `--force-conflicts` takes **every** field that conflicts, not only `.spec.replicas`. A field someone else set
   with `kubectl set image` or `kubectl edit` (image, env, resources) goes back to the chart's value too. Look first:
   `kubectl get deployment <deployment> -o yaml --show-managed-fields`.

`--server-side=false` also gets past the conflict, and it resets the count to `replicaCount` the same way. It does
more than one upgrade: Helm 4's default `--server-side=auto` repeats the previous release's method, so later plain
upgrades stay client-side and no longer conflict. They also reset a `kubectl scale` to `replicaCount` without a
warning. Prefer `--force-conflicts` unless you want that.

Measured 2026-12-31 on k3s v1.31.5 with this repository's chart (`autoscaling.enabled=false`, `replicaCount=3`, a
fresh release per row, `--no-hooks`). Re-run with `kubectl scale deployment/<deployment> --replicas=N` after an
install, then each upgrade:

| `kubectl scale` to | `helm upgrade` (Helm 4.3.0) | with `--force-conflicts` | with `--server-side=false` | `helm upgrade` (Helm 3.17.3) |
|---|---|---|---|---|
| 1, 2 or 5 | **fails** (conflict above), count stays | succeeds, count becomes 3 | succeeds, count becomes 3 | succeeds, count becomes 3 |
| 0 | succeeds, count becomes 3 | succeeds, count becomes 3 | succeeds, count becomes 3 | succeeds, count becomes 3 |
| 3 (the same as `replicaCount`) | succeeds | succeeds | succeeds | not run |

Also measured on Helm 4.3.0: after `--force-conflicts --set replicaCount=5`, a plain `helm upgrade --set
replicaCount=5` succeeds and keeps 5, and a later `kubectl scale` conflicts again. `--dry-run=server` and
`--dry-run=client` did **not** report the conflict (both exited 0 on a release that a real upgrade refused), so a
dry run is not a check for it. With autoscaling on, a scale to 5 followed by a plain upgrade succeeded on both Helm
versions. Not measured: Helm 4 other than 4.3.0, and Kubernetes other than 1.31.5.

**Why a scale to 0 does not conflict.** A scale to 0 through the `scale` subresource leaves `kubectl` owning no
field: after it, the Deployment's managed fields listed no manager for `.spec.replicas` at all (measured, a fresh
release and one scaled to 5 first), and the Helm upgrade that followed succeeded. That fits the `replicas` field of
the `autoscaling/v1` `ScaleSpec` being `omitempty` (read in `k8s.io/api` v0.31.5), so a zero is dropped from what
`kubectl` sends. A main-resource patch to 0
(`kubectl patch deployment <deployment> -p '{"spec":{"replicas":0}}'`) does record `kubectl-patch` as its owner
and conflicts like any other count (measured). So the stop-first procedure below, which scales to 0 first, is
unaffected. The mechanism is inferred from those two observations, not traced through the API server.

### Configuration changes during upgrade

If the new binary introduces or removes CLI flags, update your worker
configuration alongside the binary. The binary rejects unknown flags at
startup, so you must coordinate the binary and configuration change:

```bash
# Good: update config and binary together
cleat-worker --db "$CLEAT_DATABASE_URL" --concurrency 20 --new-flag value

# Bad: mismatched binary and config
# cleat-worker v1 with --new-flag => error
# cleat-worker v2 without --new-flag => uses default
```

## Database schema migration

### Automatic migration (recommended)

**0.3.0 requires a fresh database. There is no upgrade path from v0.2.0** --
the schema rebaseline (`event_history` partitioning plus migration
compaction, cleat#2059) breaks compatibility with any pre-0.3.0 database on
purpose, and is the last change before the 0.3.0 tag. Provision a fresh
database for 0.3.0; there is no cleat v0.7.0, and no version of cleat before
0.3.0 to migrate from.

**0.5.0 requires a fresh database too. There is no upgrade path from v0.4.0**
(owner decision, cleat#3405). 0.4.0 and 0.5.0 record migrations under the same
version numbers for different files, and 0.5.0 replaces the `workflow_instances`
columns with `workflow_leases` and `workflow_payloads`, so a database a 0.4.0 worker
wrote cannot be brought forward by running 0.5.0's `--migrate-only`. In-place
upgrade is the first candidate for 0.6.0.

**What the worker checks.** Every migration a 0.5.0 runner applies is recorded in
`schema_migrations` with the file's name and the SHA-256 of its bytes. Before it
changes anything, `cleat-worker` compares what the database recorded with what the
binary ships, and refuses when a recorded version:

- carries no name or checksum. Every database migrated before 0.5.0 is like this,
  0.4.0 included, because the columns did not exist;
- or is a version the binary ships, under a different name or checksum.

  There is one exception: PostgreSQL version 1 also accepts `001_schema.sql` with the checksum
  0.5.0 to 0.6.x shipped (`00efd767...`). The two files differ only in statements that failed where the
  role `cleat_dispatcher` could not be created or ran unchanged where it could, so a database that recorded
  the earlier file has the same schema. The recorded row is left as it is, so 0.5.0 to 0.6.x workers keep
  starting against a database that was *upgraded* from those releases.
  **The reverse is refused.** A database first migrated by a worker that carries the new `001` records the
  new checksum, and every 0.5.0 to 0.6.x worker refuses it at version 1 as a foreign chain:
  `version 1: database has 001_schema.sql (5efe9d21...); this binary ships 001_schema.sql (00efd767...)`
  (measured 2026-12-01 with a worker built from this tree with the earlier `001` and the earlier check, not a
  published release; the commands are in the "Existing databases" section of cleat#4693).

The refusal happens at `--migrate-only`, at a normal start and at
`--migrate-on-start`, before the runner creates or alters anything, before plugin
migrations, and, on MySQL, after checking the tenant database as well. A refused
database is left exactly as it was found. The message starts `foreign migration
chain`, names each mismatched version with both sides, and exits non-zero:

```
foreign migration chain: the migrations recorded in public.schema_migrations were not
applied by this binary's chain, so this database was built by a different cleat version
and cannot be used as is.
  version 1: database has no identity (schema_migrations has no name or checksum column);
  this binary ships 001_schema.sql (<sha256 of the file>)
  ...
Nothing was changed. ...
```

A recorded version the binary does *not* ship, carrying a name and checksum, is
allowed. That is the rolling-upgrade case described under
[Migration is a deploy step](#migration-is-a-deploy-step), where workers on release
N run against a database release N+1's deploy step already migrated.

**Moving from 0.5.0 to 0.6.0** is an in-place upgrade (owner decision D79, which
reverses D18 for this step). The supported path is:

1. **Stop every 0.5.0 worker.**
2. Run 0.6.0's `cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL"` against the
   database (with `--migrate-db` for a role that has DDL rights). It applies the
   migrations added since 0.5.0 and the plugins' own, and leaves every run's event
   history as 0.5.0 wrote it.
3. Start the 0.6.0 workers. Runs that were in flight are resumed: runs that were parked
   on a timer or a signal, runs that were queued and not yet claimed, and a step that
   was executing when its worker stopped (it is reclaimed once its lease expires).

**Running 0.5.0 and 0.6.0 workers at the same time (a rolling upgrade) is untested and
not supported for this step.** A 0.5.0 worker started against a 0.6.0-migrated schema
is the case no test covers; stop all of them first. If rolling upgrades are wanted
later, that is a new decision.

**How to stop first, by deployment shape.**

- **Helm.** A plain `helm upgrade` does **not** stop anything, and it **succeeds silently**.
  The chart's migration is a `pre-upgrade` hook, which Helm runs before it replaces any pod,
  so the schema migrates while the 0.5.0 pods are still Ready, and the default rolling update
  then runs old and new workers together. Measured on a real cluster (cleat#3758), it printed
  `Upgrade complete` and warned of nothing. Stop the workers first:

  ```bash
  # The Deployment is named <release>-cleat, or just <release> when the release name contains "cleat".
  kubectl scale deployment/<deployment> --replicas=0 -n <namespace>
  kubectl wait --for=delete pod -l app.kubernetes.io/instance=<release> -n <namespace> --timeout=180s
  helm upgrade <release> <chart> -n <namespace> --set image.tag=<the 0.6.0 tag> ...
  # Autoscaling on (the default): ALWAYS run this next, not only if the Deployment looks wrong (see below):
  kubectl scale deployment/<deployment> --replicas=<autoscaling.minReplicas> -n <namespace>
  ```

  Measured (Helm 4.3.0, Kubernetes 1.31, PostgreSQL, an empty database): the
  HorizontalPodAutoscaler switches itself off at 0 replicas (`ScalingActive=False`,
  `ScalingDisabled`), so it needs no separate pause, and the migration hook then runs with no
  workers. **What the replica count is afterwards depends on autoscaling** (cleat#3761, measured
  2026-11-13 on k3s v1.31.5, Helm 4.3.0). The 0.5.0 chart rendered `replicas` unconditionally, so
  Helm restored `replicaCount` when it applied the chart. The 0.6.0 chart does not render it while
  `autoscaling.enabled` is true (the default), because Helm and the autoscaler were both writing it
  and a Helm 4 `helm upgrade` then failed with a field-ownership conflict. So with autoscaling on,
  upgrading a release the 0.5.0 chart created leaves the Deployment **at 0 under Helm 4's default
  server-side apply, every time** (the workers stay down, with no error, until you scale them up),
  and at 1 under client-side apply (Helm 3, or a release first installed that way), from which the
  autoscaler raises it to `autoscaling.minReplicas` within about 15 seconds. **So run the scale-up
  after every stop-first upgrade with autoscaling on, whatever the Deployment reads:** under
  server-side apply it is always needed, and under client-side apply it is harmless. With
  `autoscaling.enabled=false` Helm still restores `replicaCount` after a scale to 0 (measured 2026-12-31 on Helm 4.3.0,
  also when an earlier `kubectl scale` to 5 came first), but a manual scale to any other count makes a later
  Helm 4 upgrade fail until you use `--force-conflicts` (see
  [Helm chart, autoscaling off](#helm-chart-autoscaling-off-scale-with-replicacount-cleat3768)). **Not measured:** Helm 3 itself (client-side apply was measured with
  Helm 4's `--server-side=false`), runs in flight, a large database.

  The chart does not stop or refuse this for you: a guard that refused a `helm upgrade` over live 0.5.x workers
  (cleat#3758) was removed in cleat#3759, so the scale-down above is the only protection.
- **Raw Kubernetes (`k8s/`).** Scale the worker Deployment to zero and wait for its pods to
  go before you apply `k8s/migrate-job.yaml`; the manifest does not do this for you (not tested).
- **Docker Compose.** Stop the worker services before `docker compose up`, because the
  `migrate` service otherwise runs while the old workers are still up (not tested).
- **systemd.** `ExecStartPre` migrates on each worker's own restart, so restarting workers one
  at a time migrates under the ones still running; stop every worker unit first, then start
  them (not tested).

**The binary does not guard this step.** The refusal described in
[Stop-first migrations are refused while workers are live](#stop-first-migrations-are-refused-while-workers-are-live)
applies to a release that ships a migration marked stop-first, from the release that carries
cleat#3760 onward. No migration in the 0.5.0 to 0.6.0 step is marked (a marker is part of the file's checksum, so
it cannot be added to a migration that has shipped), and the 0.6.0 binary predates the guard.
For this step the scale-down above is still the only protection.

Why mixing matters is an inference, not a reproduction: a post-0.5.0 PostgreSQL migration drops
`NOT NULL` from `workflow_defs.wasm_bytes` (`005_workflow_libraries.sql`), so a 0.5.0 worker
that reads a library member's definition could meet a `NULL` it cannot scan (cleat#3758).

What is checked end to end, by `scripts/upgrade_from_v040.py --from-version v0.5.0
--expect upgrade` (the **Upgrade From v0.5.0** workflow, on every push to a `release/**`
branch, every pull request into one, and on demand; cleat#3735): a database seeded by the *published* 0.5.0 worker is
migrated in place by the release candidate to the schema a fresh release candidate
produces, with each plugin that gained a migration since 0.5.0 recording it and every
run's event history unchanged by the migration; then every run that was in flight
completes on the release candidate (a step running at the kill, runs asleep on a timer or
waiting on a signal, parents awaiting a child, and runs queued and never claimed), and a
run whose recorded checksums were corrupted is refused. **On all three dialects**, one job each: `Upgrade From v0.5.0 (PostgreSQL)`, `(SQL Server)`
and `(MySQL)`, plus `(SQL Server, CS_AS)`, the SQL Server upgrade in a database created under the
case-sensitive collation `SQL_Latin1_General_CP1_CS_AS` (it held on that and on a `_UTF8` collation when
measured, cleat#3735; a database whose collation is not the default is not otherwise exercised). On SQL Server and MySQL the schema comparison includes column collations,
because the 0.6.0 migrations changed several; on MySQL it also compares the tenant's own
schema (where the runs live) to a fresh core schema. The workflow is not yet a *required* check on release branches.

**Moving from 0.4.0.** There is no export/import tool. The route is to run the two
side by side until 0.4.0 has nothing left to do:

1. Provision a fresh database and run 0.5.0's `cleat-worker --migrate-only` against it.
2. Deploy your workflow definitions to it from source, as you would to a new environment.
3. Point new starts at the 0.5.0 deployment. Leave the 0.4.0 workers running on their
   own database until their in-flight runs finish. Runs are not carried across.
4. Keep the 0.4.0 database, or a dump of it, for as long as you need its history and
   results. Query it directly, or through the 0.4.0 admin API while those workers run.

What is checked end to end, by `scripts/upgrade_from_v040.py` (the **Upgrade From
v0.4.0** workflow, on every push to a `release/**` branch): a database seeded by the
*published* 0.4.0 worker, with finished, failed, dead-lettered, parked and
mid-execution runs, is refused by the release candidate, and a fresh database
migrates and serves a run. It matches the refusal on the `foreign migration chain`
phrase. What it does **not** cover: upgrades from 0.3.x or 0.2.x, downgrade, MySQL and
SQL Server (the seed provisions a tenant with `cleat-worker --create-tenant`, which is
PostgreSQL only), and a real deployment's data rather than a synthetic one. On all
three dialects the refusal itself is tested in-tree, by
`migration/a_foreign_migration_chain_is_refused_test.go` and
`cmd/cleat-worker/a_foreign_migration_chain_is_refused_before_any_change_test.go`.
The second takes a fingerprint of the whole database before and after each refused run.

The guidance below describes ordinary migrations between later releases,
once those exist: migrate as a deploy step (see
[Migration is a deploy step](#migration-is-a-deploy-step)), then start the workers,
which verify the schema at startup and refuse to start if it is behind:

```bash
cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL"
cleat-worker --db "$CLEAT_DATABASE_URL"     # verifies; does not migrate
```

The migration run logs what it applies:

```
INFO[0000] Applied schema migration 002_add_promises_table  duration=12ms
INFO[0000] Schema is up to date at version 003
```

### The migration command

**Migrations are applied by `cleat-worker --migrate-only`** (cleat#2117), a deploy
step described [above](#migration-is-a-deploy-step). It builds the same runner a worker
used to run at startup, applies every pending migration (core, then plugin) and exits.
There is still no `migrate` subcommand on `cleat` or on `cleatctl` (cleat#1315); an
older version of this section offered `cleat migrate up` and `cleat migrate status`,
which never existed. Check the surface rather than trusting this paragraph:

```bash
cleat 2>&1 | grep 'Valid commands'
```

Migrations are idempotent: the runner records each applied version in
`schema_migrations` and skips it thereafter, so running `--migrate-only` repeatedly
applies nothing twice.

**To see what has been applied**, read the tracking table directly:

```sql
SELECT version, applied_at FROM schema_migrations ORDER BY version;
```

**To see what a worker would refuse**, start it without `--migrate-on-start`: it
verifies the schema, changes nothing, and if a migration is missing says which.

### Migration files

Each migration is a numbered SQL file under the dialect's directory in the repository's
`migrations/` directory, `migrations/<dialect>/NNN_name.sql`, and the binary embeds the whole tree:

```
migrations/
  postgres/001_schema.sql
  postgres/002_...sql
  mysql/001_schema.sql
  mssql/001_schema.sql
```

Each dialect has its own numbered series, applied in numeric order. There are no down files
(see [Rolling back a schema migration](#rolling-back-a-schema-migration--there-is-no-down-path)).

### Stop-first migrations are refused while workers are live

Most releases are additive: a schema one release ahead of a running worker still serves it, which
is why a worker starts against a schema **ahead** of its binary (see
[Running old and new workers side by side](#running-old-and-new-workers-side-by-side)). Some
migrations are not: dropping or renaming something the previous release reads, or tightening a
constraint it relies on, breaks a still-running old worker (cleat#3758 was one). Such a release
must be applied with every old worker stopped. `cleat-worker --migrate-only` enforces that for you
(cleat#3760).

**The rule is in the migration file.** A migration the previous release's workers cannot survive
carries one line in its leading comment block (the comment lines at the top of the file, before the first statement):

```sql
-- cleat-stop-first: <one line: what the previous release reads that this drops or changes>
```

A release is stop-first, on a dialect, when its **pending** migrations include a marked file.
Only pending files count, so an additive release migrates exactly as before, and running
`--migrate-only` again on a migrated database never refuses. The marker is read loudly: an empty
reason, a second marker in one file, or a marker after the first statement is an error that names
the file, not a comment that is silently ignored. Prose that merely mentions the marker
(`-- see cleat-stop-first: ...`) is not a marker. **No migration that has shipped is marked.**

**Authors:** mark a file when the previous release's workers cannot run against it, and **only
when the file first ships.** The marker is part of the file, so it is part of the file's
SHA-256 (see *What the worker checks* above): adding it to a migration a database has already
applied changes the checksum, and that database is then refused as a foreign chain.

**What `--migrate-only` does.** Before it changes anything, it reads each database it is about to
migrate (every shard with `--shards-file`, and on MySQL the tenant database). If a stop-first
migration is pending it reads the worker registry and **refuses, with a non-zero exit and nothing
changed**, while any worker has heartbeated within `--live-worker-window`. The message names the live
workers (`worker_id`, host, pid, address, last heartbeat as stored), the marked migrations with their
reasons, and the next step. Then:

| situation | result |
|---|---|
| no pending stop-first migration (an additive release, or already migrated) | migrates as before; the registry is not read |
| a pending stop-first migration, no worker row, or only rows older than the window | migrates |
| a pending stop-first migration and a worker within the window | **refused** |
| `--allow-live-workers` | migrates without reading the registry, and says so |
| the database has never been migrated | migrates: no worker can have registered |
| a shard (or the MySQL tenant database) that has never been migrated, added to a running fleet | its own marked files are not counted: no previous-release worker reads it. The run still refuses if another database has a pending marked file |
| the registry cannot be read | refused (it fails closed); fix the read or use `--allow-live-workers` |

- **`--live-worker-window`** (default `5m`, above 0 and at most `24h`). A worker that was stopped
  cleanly removes its row at once; a worker that **crashed** leaves its row, which stops counting
  this long after its last heartbeat, so a crashed worker never blocks a migration forever.
  The default is the window the secret-key gate uses for "could this worker still be serving": a
  a worker refuses to start with a heartbeat of 150 seconds or more, so its gap stays below 300 seconds and 5 minutes covers it. Keep it at
  least twice the fleet's `--heartbeat`; a shorter window can miss a live worker.
- **`--allow-live-workers`** (default off). For an operator who knows every worker is gone, for
  instance a crashed worker's row they would rather not wait out. It is never the default.
- Both apply to `--migrate-only` only. `--migrate-on-start`, a single node's own opt-in, is not guarded.

**Every deployment shape that runs `--migrate-only` before the workers is covered, with no
manifest change:** the Helm pre-upgrade hook, `k8s/migrate-job.yaml`, the `migrate` service in
`docker-compose.cluster.yml`, and `ExecStartPre` in the systemd unit. **It is a backstop; the stop steps
stay the procedure.** It reads the registry once and then migrates, so it catches a fleet that was not stopped,
but it does not stop a worker that starts during the migration (a systemd `Restart=on-failure` unit, or a
Deployment that is not really at zero). The systemd unit has one more edge: a worker that crashed
right after a binary upgrade with a marked migration pending refuses to restart, because its own row is
still inside the window, and it may reach systemd's start limit. Stop the units, wait out the window,
or pass `--allow-live-workers` once.

### Safety checks

Before applying a migration, the worker or migration tool runs sanity checks:

- The migration must not lock critical tables for extended periods
- `CREATE INDEX CONCURRENTLY` is used for large-table indexes
- `ADD COLUMN` must have a `DEFAULT` value or be nullable (no table rewrites)
- The migration must not drop columns that are still referenced by running
  workflow instances

If a migration fails, the worker logs the error and exits. Fix the migration
and restart.

### Lock risk: set `lock_timeout` yourself, because no migration sets it

**Nothing in this repo sets `lock_timeout` or `lock_wait_timeout`.** A session
value you set before running the migrations is the only thing bounding how long
a migration waits for its lock — and how long your writers queue behind it.

Re-derive rather than trusting this paragraph; it is the kind of claim that
rots, and the version of this section before cleat#1334 asserted the opposite:

```
git grep -c lock_timeout -- migrations/ migration/ '*.go' plugins/
# no matches. Every occurrence in the repo is prose.
```

**Which migrations are exposed**: every one that runs `ALTER TABLE`. Do not work
from a list — it grows with each release, and the risk is not confined to the
expensive statements. `docs/schema-partitioning-design.md` measures a
*metadata-only* `ALTER` queued behind a single 10-second open reader at
`0.08s → 9.43s`, with `SELECT`s arriving after it blocked for 7.8–8.4s:

> Outage length is set by your longest open transaction, not by the DDL.

So an `ADD COLUMN` with no default is exposed on the same terms as a constraint
rebuild. List them for a given release with:

```
git diff --name-only <previous-tag>..<this-tag> -- migrations/ |
  while read -r f; do grep -l 'ALTER TABLE' "$f"; done
```

**Mitigation**:
- **Set the timeout on the connection the migration tool makes, not in a `psql`
  session.** This is the protection, not a supplement to one — and the
  distinction is the part that is easy to get wrong. Migrations are applied by
  `cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL"` (or by a `--migrate-on-start` worker), which opens its
  own connection from the DSN; a `SET lock_timeout = '5s';` you type into a
  separate `psql` session has no effect on it whatsoever. Put it in the DSN or
  the environment:

  ```
  # Postgres. lib/pq forwards `options` in the startup packet and reads
  # PGOPTIONS (connector.go: `Options string `postgres:"options" env:"PGOPTIONS"``).
  CLEAT_DATABASE_URL='postgres://.../cleat?options=-c%20lock_timeout%3D5s'
  # or, equivalently:
  PGOPTIONS='-c lock_timeout=5s' cleat-worker --migrate-only --db "$CLEAT_DATABASE_URL"

  # MySQL. go-sql-driver sends unrecognised DSN parameters as session
  # system variables on connect (dsn.go: `Params map[string]string`).
  CLEAT_DATABASE_URL='user:pw@tcp(host:3306)/cleat?lock_wait_timeout=5'
  ```

  A migration that cannot take its lock then fails fast and can be retried,
  instead of holding the write queue open behind it.
- **Check for long-running transactions first**, since they are what the
  timeout is protecting you from:
  ```sql
  SELECT pid, state, now() - xact_start AS age, query
  FROM pg_stat_activity
  WHERE xact_start IS NOT NULL AND now() - xact_start > interval '30 seconds'
  ORDER BY age DESC;
  ```
- Run during a maintenance window or off-peak hours.
- On Postgres each migration file runs in a single transaction, so a failed
  migration leaves no intermediate state visible to other sessions.
- On MySQL, `ALTER TABLE` implicitly commits. A migration that rebuilds a
  foreign key therefore has a brief window with no constraint in force, and a
  failure part-way through leaves the earlier statements applied.

**What this section used to say, recorded because it was actively harmful.**
Until cleat#1334 this was headed "Migration 007: Foreign Key CASCADE" and told
operators that the Postgres migration set `SET LOCAL lock_timeout = '30s'`
inside a `DO` block, that this *overrode* any session value they set, and that
shortening it meant editing the migration SQL.

Every part of that was false. There was never a CASCADE migration numbered 007
on either dialect -- the five `ON DELETE CASCADE` foreign keys it claimed to add
are declared in `001_schema.sql` from the beginning, and no migration has ever
set `lock_timeout`. (`migrations/postgres/007_input_validation_disabled.sql`,
added later by cleat#1981, is a later, unrelated migration that happens to
share the number -- it does nothing with CASCADE or `lock_timeout`, and this
section's history predates it.) The cost was not the missing guard on its own:
an operator who did the right thing was told their setting was inert, which is
a gap plus a reason not to look for it.

**Its second bullet was inert too, which is why this section is rewritten rather
than patched.** That one read "Set `lock_timeout` before running for the
migration runner's *other* statements: `SET lock_timeout = '5s';`" — correct
advice in the wrong place twice over. It scoped the setting to the statements
the phantom `DO` block supposedly did not cover, and it named a bare `SET`,
which applies to whichever session runs it. The migration runner connects from
the DSN, so a value set anywhere else never reaches it. Both bullets pointed an
operator away from the only thing that works.

Three further paragraphs went with it -- a pre-migration orphan check for
`concurrency_keys`, a "do not re-apply the CASCADE migration manually" warning
citing the idempotency of its Postgres `DO` block and its MSSQL `IF EXISTS`
guards, and a rollback procedure for undoing the CASCADE. All three described
the same phantom migration, so all three were instructions about a file that
was never there -- and, since cleat#1981, a different file sits at that same
number; none of this history ever applied to it.

### SQL Server: three plugin-owned columns are rewritten (cleat#3641)

Plugin migrations run in the same step as the core ones, so everything below happens during
`cleat-worker --migrate-only` (or a `--migrate-on-start` worker), **not at worker boot**. A worker started
without either, on a database where these steps are pending, refuses and changes nothing:

```
refusing to start: the database's plugin schema is behind this worker: plugin migration(s) not applied:
event-triggers v11, jobqueue v6, scheduler v4.
```

Measured on the real binary, exit code 1. The three steps each run `ALTER TABLE ... ALTER COLUMN ... COLLATE
Latin1_General_100_BIN2` on an `NVARCHAR(MAX)` column so that it compares exactly (owner decision D60):

| plugin (step) | table.column | size to expect |
|---|---|---|
| `eventtriggers` (11) | `event_subscriptions.def_name` | one row per subscription; small |
| `scheduler` (4) | `schedules.workflow_name` | one row per schedule; small |
| `jobqueue` (6) | `task_queue.def_name` | **one row per queued job; check this one** |

**It is not a metadata-only change.** Migration `011` was, because the core columns are `NVARCHAR(255)`; these
are `NVARCHAR(MAX)`, and SQL Server rewrites them. Measured on SQL Server 2022 (16.0.4265.3, **Developer
Edition only**), on a table with `task_queue`'s column definitions and 1,000,000 rows (719.6 MB):

| | plain `ALTER COLUMN` (what the step runs) |
|---|---|
| duration | 17.1 s the first time, 8.8 s on a repeat |
| transaction-log records | about 2.7 million |
| table used space | 719.6 MB before, **1,439.3 MB** after |
| while it runs | a point read and an insert both waited for the whole statement (longest 8.6 s and 8.7 s of a 9.3 s statement), none failed |

Treat that as a scaling figure of **roughly 9 to 17 s and a doubled table per million rows of this column, with
reads and writes blocked**, and measure on a copy of your own data. It is linear across one measured size only.

- **Count first:** `SELECT COUNT_BIG(*) FROM task_queue;` If the queue holds completed jobs you do not need,
  removing them before the migration shortens it in proportion.
- **Run it with enqueuers stopped, or in a window.** An enqueue that arrives during the statement waits for it,
  so a client with a shorter timeout fails.
- **Not measured:** Standard Edition, rows with long values, more than 1,000,000 rows, whether rebuilding the
  table afterwards returns the extra space, and a failure part-way through. `ALTER COLUMN ... WITH (ONLINE = ON)`
  took 56 s with a longest read of 0.3 s and a longest insert of 2.4 s on Developer Edition, but it depends on the
  edition, so the step does not use it.
- **Nothing reads these columns in a `WHERE`**, so the change fixes no behaviour you can see today. It exists
  so that the schema compares workflow names exactly everywhere.
- MySQL's equivalent is the next section.

### MySQL: the same three plugin-owned columns are rewritten, and writers wait for the whole copy (cleat#3658)

The MySQL half of the section above. `event_subscriptions.def_name`, `schedules.workflow_name` and
`task_queue.def_name` were still `utf8mb4_0900_ai_ci` after core migration `012` (cleat#3640), which
converted the core columns. Three new plugin steps convert them — `eventtriggers` 12, `scheduler` 5 and
`jobqueue` 7 — and they are **new versions rather than an arm added to the old ones**, because MySQL
already has the previous steps recorded as applied: their `Up` is empty for MySQL and the runner records
a version whether or not any SQL ran, which the log states plainly — `scheduler v4: no MySQL migration —
skipping`. A step reusing the old version would never execute on a database that has already migrated.

**A MySQL collation change rebuilds the table.** `ALGORITHM=INPLACE` is refused outright on all three
tables (error 1845), so each step asks for `COPY, LOCK=SHARED`: the table is copied once, **reads
continue and writers wait for the whole copy.**

Measured on MySQL 8.4.11 with a 128 MB buffer pool, on the plugins' real table definitions, under load
(2.8 to 4.7) and with a writer and a reader probing throughout:

| table.column | rows | duration |
|---|---|---|
| `event_subscriptions.def_name` | 100,000 | 1.2 s |
| `schedules.workflow_name` | 100,000 | 1.3 s |
| `task_queue.def_name` | 1,000,000 | **16.6 s** |
| `task_queue.def_name` | 3,000,614 | **56.2 s** |

**`task_queue` is the one to size for**: one row per queued job, so it scales with load rather than with
configuration. Its growth is measured across two points (about 17 to 19 s per million rows) and is not
claimed beyond them. The table carries two secondary indexes and `CHECK (json_valid(...))` on its JSON
columns, so the rebuild re-validates and re-indexes every row. No probe call failed.

- **Run it with enqueuers stopped, or in a window.** A write that arrives during the copy waits for it, so
  a client with a shorter timeout fails.
- **The figures scale with the host** and with the table. Measure on a copy of your own data.
- **Not measured:** other buffer-pool sizes, other MySQL versions, other machines, `task_queue` above
  3,000,614 rows, and a failure part-way through a step.
- **Nothing reads these columns in a `WHERE`**, so this fixes no behaviour you can see today. It makes the
  schema compare workflow names exactly everywhere.

`--migrate-only` applies these with the core migrations. A worker started without it, on a database where
they are pending, refuses and changes nothing — measured on the real binary against a MySQL database
migrated by the previous release:

```
refusing to start: the database's plugin schema is behind this worker: plugin migration(s) not applied:
event-triggers v12, jobqueue v7, scheduler v5.
```

Exit code 1, and all three columns were still `utf8mb4_0900_ai_ci` afterwards.

### MySQL: a schedule's fire times become `datetime(6)`, and the migration must run in the workers' time zone (cleat#4630)

`workflow_schedules.next_run_at` and `last_run_at` (core migration `015`) and the scheduler plugin's
`schedules.next_run_at` and `last_run_at` (plugin step `scheduler` 6) change from `timestamp(6)` to `datetime(6)`.
A `timestamp` ends at 2038-01-19 03:14:07 UTC, and `next_run_at` is computed from the cron expression up to four
years ahead, so from about 2034 a schedule whose next fire is past that date could not be written: MySQL answers
`Error 1292 (22007): Incorrect datetime value`. A cap is not an option, because `next_run_at` is when the schedule
fires. `datetime(6)` reaches 9999-12-31. The due-query now compares with `UTC_TIMESTAMP(6)` instead of `NOW(6)`.

**Run `--migrate-only` in the same session `time_zone` your workers use.** Converting `timestamp` to `datetime`
shows each stored value in the migrating session's zone and keeps that text. A schedule's value is the UTC literal
the Go driver wrote. Measured on MySQL 8.4.13 (the value written as `2030-06-01 12:00:00`):

| workers' session | migration's session | value after the migration |
|---|---|---|
| `+00:00` | `+00:00` | `12:00:00`, kept |
| `+00:00` | `+02:00` | `14:00:00`, **moved +2 h** |
| `+02:00` | `+02:00` | `12:00:00`, kept |
| `+02:00` | `+00:00` | `10:00:00`, **moved -2 h** |

If neither DSN sets `time_zone`, both take the server's default and match, and nothing moves. If the workers' DSN
sets `time_zone` and the migration's does not, or the reverse, **every schedule's `next_run_at` and `last_run_at`
is silently moved by the difference**: give the migration connection the workers' `time_zone` first. The migration
does not refuse, because it cannot tell which side is right.

- **Writers wait for the whole copy.** `ALGORITHM=INPLACE` is refused (error 1845), so the step is a table copy
  (`COPY, LOCK=SHARED`): reads continue, writes wait. 200,000 schedule rows took 2.1 s on MySQL 8.4.13 on a loaded
  laptop; the table holds one row per schedule. Run it with workers stopped, as every migration is.
- **This assumes the DSN's `loc` is the driver's default, UTC.** Nothing in the tree sets `loc`; with `loc=Local` on a non-UTC host the Go driver would send local-time literals, the old `timestamp` comparison was right, and `datetime` with `UTC_TIMESTAMP(6)` would be off by the host's offset.
- **A related defect it removes:** with a session `time_zone` that is not UTC, the old comparison read a schedule as
  due early by the session's offset when the session is ahead of UTC, and late when it is behind (cleat#4686).
- **Not measured:** MariaDB; a sharded MySQL deployment; the writers' behaviour during the copy; other `timestamp`
  columns that hold a computed future time (for example `next_wake_at`, which the MySQL store caps at 2038-01-01,
  cleat#4621).

### The application role can no longer rewrite a tombstone (cleat#3638)

`admin.tenant_tombstones` is the one record of where a dropped tenant's own audit chain ended; the
chain is deleted with the tenant, so this row is what lets an earlier copy of that chain still be
checked. It is written once, read, and deleted by an operator, and nothing updates it. PostgreSQL
migration `007` granted `cleat_app` `SELECT, INSERT, DELETE` and said so in a comment. The
application role held `UPDATE` anyway, on both dialects: on PostgreSQL through `001`'s
`ALTER DEFAULT PRIVILEGES IN SCHEMA admin`, which applies when a table is *created* and was never
taken back, and on SQL Server through `001`'s schema-level `GRANT ... ON SCHEMA::[admin]`, which no
table-level `DENY` overrode.

Migration `011` (PostgreSQL) revokes it and migration `014` (SQL Server) denies it.

**This is not a behaviour change.** The statements against the table in this tree are the drop's
`INSERT`, the reads and the operator's `DELETE`; nothing updates the row. What changes is a
capability. `cleat_app` is the credential a compromised worker process holds, and with `UPDATE` it
could rewrite the anchor an earlier copy of a deleted tenant's audit chain is checked against — after
which the check would agree with a chain somebody had edited.

- **It runs in the deploy step**, with the other core migrations: `cleat-worker --migrate-only`,
  from a role with DDL rights. Nothing needs to be drained first.
- **Cost.** Both are privilege statements, not data ones: no table is rewritten and no row is read.
  Measured on PostgreSQL 16: the `REVOKE` completed immediately while another session held an
  `ACCESS SHARE` lock on the table, so an ordinary reader is not blocked. SQL Server's lock
  behaviour for a `DENY` was not measured separately.
- **Nothing else is narrowed.** `SELECT`, `INSERT` and `DELETE` are unchanged, and the tests assert
  them on both dialects; the drop route and the operator's delete route go on working as this login.
- **To undo it:** `GRANT UPDATE ON admin.tenant_tombstones TO cleat_app;` (PostgreSQL) or
  `REVOKE UPDATE ON [admin].[tenant_tombstones] FROM cleat_app_role;` (SQL Server). The second removes
  only the table-level `DENY` and leaves the schema-level `GRANT` beneath it intact.
- **If your deployment grants the application role's privileges outside these migrations,** that
  grant will hand `UPDATE` back on the next run. `deploy/postgres/900-app-role.sh` and
  `deploy/mssql/900-app-role.sh` do not — every `GRANT` and `DENY` this login has comes from
  `migrations/` — so the shipped deployment path keeps the restriction.

## Running old and new workers side by side

**This is not supported for 0.5.0 to 0.6.0:** stop every 0.5.0 worker first (see
[Moving from 0.5.0 to 0.6.0](#automatic-migration-recommended)). For any other step it is
untested unless that release's notes say it is supported: no test in this repository runs
two different releases against the same runs. Before 1.0 a minor release can change
behaviour. What follows is how the pieces are designed to fit, and what each rests on.

### Database schema compatibility

- A worker starts against a schema **ahead** of it, with a warning naming both versions, and
  refuses one **behind** it (see [Migration is a deploy step](#migration-is-a-deploy-step)).
  That is all that is checked. The design **relies on migrations staying additive within a
  release line**; the worker reports both versions and does not check that they are
  compatible.
- **The 0.6.0 migrations are not all additive:** on SQL Server and MySQL they change column
  collations (see the schema comparison under "Moving from 0.5.0 to 0.6.0"). A 0.5.0 worker
  against that schema is the case no test covers.
- Whether a later minor or patch release's migrations are additive is for that release's
  notes. Do not infer it from the version number.

### Workflow definition compatibility

- A workflow definition is a WASM blob in the database, with its own host-call imports and an
  `abi_version` in its metadata. A run executes the definition version it recorded.
- **Nothing guarantees that a module built by one release runs on another.** A worker that
  meets a module whose `abi_version` is higher than its own logs a warning and **runs it
  anyway**; it does not refuse, and a host call the module expects may be missing
  (cleat#1054). The ABI version is 1 in 0.5.0 and on the 0.6.0 development branch, so no
  module can declare a higher one yet.
- The host-call set (`engine/imports.go`) did not change between 0.5.0 and the 0.6.0
  development branch as of 2026-11-13. That is an observation about two releases, not a
  policy, and no test runs a module built by one release on a worker of another.

### Practical rollout window

```bash
# Phase 1: both worker versions run concurrently
# Old workers (v1) handling existing workflows
cleat-worker-v1 --db "$CLEAT_DATABASE_URL"

# New workers (v2) also connect and claim from the queue
cleat-worker-v2 --db "$CLEAT_DATABASE_URL"

# Phase 2: old workers are drained (see zero-downtime deploy guide)
kill -TERM $(pgrep cleat-worker-v1)

# Phase 3: only new workers remain
cleat-worker-v2 --db "$CLEAT_DATABASE_URL"
```

During the coexistence window:

- Both worker versions claim from the same `SELECT ... FOR UPDATE SKIP LOCKED`
  queue. Each instance is claimed by exactly one worker.
- New workers execute WASM modules at their recorded version, which has been
  compiled against the host interface of the worker that compiled it.
- No workflow runs on two different binaries at the same time; each instance is
  assigned to a single worker and replayed there.

## Rolling back a worker upgrade

If a worker binary upgrade causes issues, roll back by restarting the previous
binary. **For PostgreSQL this works to 0.5.0 to 0.6.x only for a database that was
created before 0.7.0** (cleat#4683): a database first installed or first migrated by
0.7.0 or later records a `001_schema.sql` checksum those workers refuse at version 1
(see *What the worker checks* above), and its way back is a restore from backup (item 2
below).

### Manual rollback

```bash
# 1. Stop the new worker
kill -TERM $(pgrep cleat-worker)

# 2. Install the previous binary
cp cleat-worker-v1 /usr/local/bin/cleat-worker

# 3. Restart
cleat-worker --db "$CLEAT_DATABASE_URL"
```

### Kubernetes rollback

```bash
# Rollback to the previous revision
kubectl rollout undo deployment/cleat-worker

# Or rollback to a specific revision
kubectl rollout undo deployment/cleat-worker --to-revision=3

# Verify the rollback
kubectl rollout status deployment/cleat-worker
```

### Rolling back a schema migration — there is no down path

**Schema migrations are one-way. Nothing in cleat reverses them**, and the
answer to "the migration is the problem" is not a command:

| | |
|---|---|
| `*.down.sql` files in the tree | **0** (`git ls-files 'migrations/**/*.down.sql'`) |
| a `Down` function in `migration/runner.go` | none |
| a `migrate` subcommand on `cleat` or `cleatctl` | none |

This section used to prescribe `cleat migrate down --db "$CLEAT_DATABASE_URL"` and
`--target 001`. The command, the flag and the migration files are all absent
(cleat#1315), so an operator reaching for the documented way back was reaching
for something that has never existed — at the moment they could least afford
the detour.

**What to do instead**, in order of preference:

1. **Roll the worker binary back and leave the schema forward**, where the release's
   migrations are additive. An older worker starts against a newer schema, but nothing
   checks that the migrations were additive, so whether this is safe is for that release's
   notes — see *Database schema compatibility* above. **A PostgreSQL database first
   migrated by 0.7.0 or later is refused by a 0.5.0 to 0.6.x worker at version 1**, so this
   item does not apply to it. **For 0.5.0 to 0.6.0 it is untested**
   (the 0.6.0 migrations change column collations), and the supported way back is item 2.
2. **Restore from backup** if the schema change itself must be undone. Take the
   backup *before* the upgrade; this is the only way back from a major-version
   schema change, and it is why the checklist asks for one.
3. **Write a forward migration** that undoes what the previous one did, if the
   database cannot be taken offline for a restore. It is a new numbered file,
   not a rollback.

Removing a column or table by hand is not on this list. The schema is reached
by procedures as well as by Go (`finalize_workflow_status` and its siblings),
so a hand-edited schema can satisfy every Go query and still break at a call
this document cannot enumerate.

## Rolling back a workflow definition version

Cleat stores WASM blobs in the database with version numbers. Each
`cleat deploy` creates a new version. The `cleat rollback` command lets you
revert a workflow definition to a previous version:

```bash
# List versions of a workflow
cleat versions place_order

# Output:
# Version 3 (latest) - deployed 2025-03-01
# Version 2 - deployed 2025-02-15
# Version 1 - deployed 2025-02-01

# Rollback to version 2
cleat rollback place_order 2
```

After rollback:

- New workflow instances of `place_order` use version 2.
- Running instances at version 3 continue until they complete. If a running
  instance needs to replay (e.g., after recovery), it replays using the version
  recorded in `workflow_instances.def_version`, which is version 3.
- Completed and failed instances are unaffected.
- Version 3 remains in the database and can be restored with another rollback.

### What `cleat rollback` does

`cleat rollback` writes a routing rule pinning new runs to the named version.

It is a row in `workflow_routing` at weight 1.0, replacing any existing rules
for that workflow in one transaction. That table is what the worker already
consults before falling back to the latest version, so a rollback needs no
separate resolution path. **`workflow_defs` has no active-version column** --
an earlier version of this document said it did, and the command wrote nothing
at all (cleat#1887).

The pin **persists** across later deploys. Deploying a newer version after a
rollback does not re-expose it; run `cleat rollback --clear <name>` to return
the workflow to latest-wins. This is deliberate: a deploy silently clearing the
pin would re-ship the version an operator had withdrawn.

A rollback is refused if the workflow has weighted routing rules, rather than
discarding a live experiment; clear them first.

It does **not**:

- Terminate running instances
- Delete the newer version from the database
- Change the WASM binary stored for any version
- Replay completed instances

The pinned version is used only for **new** workflow instances. Running
instances continue with the version they started on, which is correct for
deterministic replay.

### Rollback considerations

- **WASM compatibility**: the rolled-back version must be compatible with the
  worker binary version running in the pool. If the worker binary was also
  upgraded, check that the old WASM blob imports host functions that exist in
  the current worker.
- **Input schema**: if the input format changed between versions, new instances
  created with the old version must receive input in the old format. Update any
  callers or API consumers accordingly.
- **Side effects**: rollback changes the behavior of new instances only.
  Existing running instances at the newer version continue with that version's
  logic. This is intentional and safe because replay must be deterministic.

## PostgreSQL major version upgrade

Cleat requires PostgreSQL 16+, and since migration 077 that is enforced rather
than advisory: the runner refuses to apply anything to an older server, naming
the version and the reason. `WITH INHERIT FALSE` in 077 is PostgreSQL 16 syntax
and carries the cross-tenant isolation boundary -- see
`docs/explanation/postgresql-schema.md`, "PostgreSQL 16 is required".

When upgrading PostgreSQL to a new major version,
follow this procedure.

### Procedure

#### 1. Schedule maintenance window

PostgreSQL major version upgrades require downtime because:

- The database must be stopped during the upgrade
- System catalogs are rewritten (cannot run in-place)
- Cleat workers cannot operate without a database connection

Plan for the upgrade to take 2-10x longer than a `pg_dump | pg_restore` of
your database size (system catalog upgrade is I/O intensive).

#### 2. Drain workers

Drain the worker pool before taking the database offline:

```bash
# Set all workers to drain mode via the admin API (needs --enable-admin-api and an admin-scoped
# operator key; a tenant key gets 403: see admin-api.md)
curl -X POST -H "Authorization: Bearer $CLEAT_OPERATOR_KEY" http://localhost:8080/api/admin/drain

# Or send SIGTERM to each worker. It waits up to --shutdown-grace for runs to finish, then exits.
pkill -TERM cleat-worker

# Wait for all workers to exit (check with pgrep). The admin API drain only cordons (stops claiming); it does
# not exit the process.
```

#### 3. Verify no in-flight workflows

```sql
SELECT COUNT(*) FROM workflow_instances WHERE status = 'running';
```

If any workflows are still running, wait for the drain to complete before
proceeding.

#### 4. Shut down the old PostgreSQL

```bash
pg_ctlcluster 15 main stop
```

#### 5. Run pg_upgrade

Use `pg_upgrade` (recommended) for in-place major version upgrades:

```bash
# Install the new PostgreSQL version alongside the old one
# (exact package names vary by distribution)

# Run pg_upgrade
pg_upgrade \
    --old-datadir /var/lib/postgresql/15/main \
    --new-datadir /var/lib/postgresql/16/main \
    --old-bindir /usr/lib/postgresql/15/bin \
    --new-bindir /usr/lib/postgresql/16/bin \
    --link

# The --link flag uses hard links to avoid copying data files,
# making the upgrade near-instantaneous for large databases.

# If --link is not available, use --copy (slower but safer
# when filesystems differ).
```

#### 6. Update connection strings

Update the database URL in all worker configurations, environment variables,
and deployment manifests to point to the new PostgreSQL version:

```bash
export CLEAT_DATABASE_URL="postgres://user:pass@db-host:5433/cleat?sslmode=require"
```

Note the port change: PostgreSQL 16 defaults to port 5433 if installed
alongside version 15 on the same host.

#### 7. Start workers

Restart the cleat worker pool:

```bash
cleat-worker --db "$CLEAT_DATABASE_URL"
```

#### 8. Verify

```sql
-- Check that all tables are accessible
SELECT COUNT(*) FROM workflow_instances;
SELECT COUNT(*) FROM event_history;

-- Check the reaper reclaims any stale instances
SELECT id, status, assigned_to, heartbeat_at
FROM workflow_instances
WHERE status = 'running'
  AND heartbeat_at < NOW() - INTERVAL '30 seconds';
```

#### 9. Remove old PostgreSQL cluster

After confirming the upgrade is stable:

```bash
pg_dropcluster 15 main
```

### Alternative: pg_dump/pg_restore

For very large databases, `pg_upgrade` is significantly faster. However,
`pg_dump` / `pg_restore` is a viable alternative:

```bash
# On old server
pg_dump "postgres://user:pass@old-host:5432/cleat?sslmode=require" \
    -Fc -f cleat-backup.dump

# On new server
pg_restore "postgres://user:pass@new-host:5432/cleat?sslmode=require" \
    -d cleat cleat-backup.dump
```

After restore, all `running` instances are stale. The reaper reclaims them
within 60 seconds, and they replay from their event history.

### Compatibility checklist

Before upgrading PostgreSQL, verify:

- [ ] The new PostgreSQL version is 16+ (cleat requirement, per `tiers.yaml`'s
      `dialect_versions` -- corrected 2026-08-09; this checklist disagreed
      with the "PostgreSQL 16+" stated earlier in this same file)
- [ ] The `pg_upgrade` path from your current version to the target version
      is supported (see [PostgreSQL documentation](https://www.postgresql.org/docs/current/pgupgrade.html))
- [ ] All workers have been drained
- [ ] A full backup exists before the upgrade
- [ ] Connection strings have been updated to point to the new server
- [ ] The new server has the same extensions installed (`pgcrypto` for UUID
      generation, if used)
- [ ] Indexes are rebuilt (pg_upgrade with `--link` does not rebuild indexes;
      run `REINDEX` after upgrade for optimal performance)

## Related guides

- [Zero-downtime deployment](zero-downtime-deploy.md) -- blue/green worker pool
  replacement with no downtime
- [Disaster recovery](disaster-recovery.md) -- recovery from full database
  restore, RPO/RTO, and cross-region failover
- [Deploying to production](deploying-to-production.md) -- configuration,
  monitoring, scaling, and health checks

## RLS Behavior Change: Fail-Open to Fail-Closed (v2.x)

### What changed

Row-level security (RLS) policies previously used a default-tenant fallback when
no tenant context was set. A query without `cleat.tenant_id` would silently
return data for the default tenant (`00000000-0000-0000-0000-000000000000`).

As of this release, queries without tenant context **fail with an error**:
- **PostgreSQL**: The RLS policy calls `cleat.assert_tenant_set()`, which throws
  `cleat.tenant_id is not set — tenant context required for RLS-scoped query`.
- **MSSQL**: The application layer returns an error (`tenant ID must be set
  before setting session context for an RLS-scoped transaction`) before any
  query reaches the database. The MSSQL RLS security policy was already
  fail-closed (NULL SESSION_CONTEXT blocks all rows), but the error was silent.

### Migration

Run the standard migration command (`cleat-worker --migrate-db` or
`cleatctl migrate`) against the current migration tree. The fail-closed
`cleat.assert_tenant_set()` function and the RLS policies that call it have
been part of the baseline schema (`migrations/postgres/001_schema.sql`) since
the cleat#2059 rebaseline, so on a deployment already on that baseline this
step is a no-op; it only does work on a deployment still on the pre-rebaseline
numbered chain, where it originally shipped as migration `008_rls_fail_closed.sql`.

No application code changes are required for normal operation. The existing
`WithTenant()` pattern in the dispatch loop already sets tenant context before
every workflow operation.

### Impact on direct database access

Administrative queries that bypass the application (e.g., `psql` for debugging)
will fail against RLS-protected tables unless tenant context is set:

```sql
-- Before running queries against RLS-protected tables:
SELECT set_config('cleat.tenant_id', '<tenant-uuid>', false);
```

### Migration ordering

Migrations must be applied in order; the migration runner enforces this. On
the pre-rebaseline numbered chain, this ordering hazard was real: replaying
migration `002_constraints.sql` (bare `CREATE POLICY`, no
`DROP POLICY IF EXISTS` guard) after `008_rls_fail_closed.sql` without first
manually dropping the RLS policies would fail. `migrations/postgres/001_schema.sql`,
the current baseline, carries the RLS policies' LAST definition directly and
is applied once, so there is no such sequence to replay.

### MSSQL limitation

MSSQL security policies require inline table-valued functions for filter
predicates, which cannot throw errors. The MSSQL RLS policy remains silently
fail-closed. The application-layer error provides the explicit failure.

## MySQL sortable state keys

Apply migration 029 through the worker's migration runner. It appends a
nullable declaration column, creates the projection table and installs three
triggers. Existing workflow versions have empty declarations and require no
backfill. The append defaults to an instant operation on eligible tables
on MySQL 8.0.29 and later. On ineligible tables the server can rebuild the
table. The projection's order index fits the InnoDB limit with 16 KiB pages.

MySQL commits DDL as it runs. If installation stops partway through, correct
the failure and resume with the same migration account. Keep deployments
that state keys disabled until the runner records version `29`. Verify the
column, `workflow_state_sort` table and its run foreign key and order index,
and `workflow_defs_sortable_state_keys_bu`,
`workflow_instances_state_sort_ai` and `workflow_instances_state_sort_au`
in the catalog. Check both the shared database and each affected tenant
database. Each database has its own migration record. Preserve completed
records and let the runner write pending records after installation succeeds.

The triggers execute under the migration account's DEFINER. Keep that
account and its TRIGGER privileges, access to the referenced run and
definition columns, and INSERT, UPDATE and DELETE access to the projection
table. Follow the existing MySQL trigger creation prerequisites for servers
with binary logging enabled. The application connection needs SELECT on
`schema_migrations` and access to the declaration column through its normal
definition INSERT and SELECT privileges.

For a full restore, import the definitions, runs and saved projection rows
before installing the projection triggers. Installing the triggers before
importing run rows can populate the same projection rows the dump contains.
Preserve or recreate the trigger DEFINER with its required privileges.

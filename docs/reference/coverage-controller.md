# Coverage controller: `cleat-coverage-controller`

`cleat-coverage-controller` is the **reference** admission controller for the schedule coverage
guard (cleat#5142). It is **not a production managed profile**: it shows what a controller must do
and gives the worker something to enrol with, and a platform that runs this guard supplies its own
fencing and its own operations around it. The worker side is **off by default**: with an empty
`--coverage-controller-url` the worker never contacts a controller (see
[`--coverage-controller-url`](worker-config.md#--coverage-controller-url)).

This page is the reference for the controller's flags, environment, registry file, routes and fence
command. For why the guard exists and what it proves, read
[the design](../design/schedule-coverage-guard.md). For the worker's startup errors, read
[the troubleshooting entry](../troubleshooting.md#symptom-worker-exits-at-startup----schedule-coverage-configuration-refused).

## Running it

    cleat-coverage-controller --listen 127.0.0.1:8480 --registry registry.json --ledger-dir /var/lib/cleat-coverage

### Flags

| flag | required | meaning |
|---|---|---|
| `--listen` | yes | Address to listen on, for example `127.0.0.1:8480`. The server speaks **plain http**, so keep it on loopback or behind a TLS terminator: the worker refuses plain `http://` to any other host. |
| `--registry` | yes | Path to the [registry file](#the-registry-file). |
| `--ledger-dir` | yes | Directory for the durable ledger. Keep it off storage that is snapshotted together with the engine databases. |
| `--fence-command` | no | A program, run as `<kind> <deployment> <lineage> <incarnation\|->`, that fences a binding. Exit status 0 means fenced. Without it every revoke and recovery refuses. See [the fence command](#the-fence-command). |

### Environment

Names only. The controller never logs a value, and none of them belongs on a command line.

| variable | required | meaning |
|---|---|---|
| `CLEAT_COVERAGE_CONTROLLER_TOKEN` | yes | The bearer a worker presents to `/v1/enrollments`. It is the worker's `CLEAT_COVERAGE_ENROLLMENT_TOKEN`. |
| `CLEAT_COVERAGE_OPERATOR_TOKEN` | no | A bearer of its own. **Setting it turns the `/v1/lifecycle/*` routes on**; without it none is served. It must differ from the controller token. |
| the variable named by `mark_writer_dsn_env` | yes, per engine target | Connection string of that database's mark-writer login. |
| the variable named by `publisher_dsn_env` | when named | Connection string of the `cleat_coverage_publisher` login. |
| the variable named by `reader_dsn_env` | when named | Connection string of a runtime-role login that can `SELECT` both evidence tables. |
| the variable named by `admission_token_env` | when named | The admission credential of one lineage. It is the co-located worker's `CLEAT_COVERAGE_ADMISSION_TOKEN`. |

The three kinds of bearer are three different credentials. The controller refuses to start if the
operator token equals the controller token, if an admission token equals either, or if two lineages
share one admission token.

## The registry file

One JSON object, read once at start. It holds the **names** of environment variables, never a
connection string or a token. Decoding is strict: an unknown field, or any data after the object,
refuses the file.

Top level:

| field | required | meaning |
|---|---|---|
| `deployment_id` | no | The deployment's UUID (not the nil UUID). Without it the lifecycle routes answer `not_configured`. |
| `engine_targets` | yes, at least one | The engine databases. |
| `plugin_targets` | no | The split plugin targets. |

Each `engine_targets` entry:

| field | required | meaning |
|---|---|---|
| `aliases` | yes | A non-empty list of names a worker may use for this database. No empty or duplicate alias, across the whole registry. A worker's `--coverage-engine-alias` or a shards-file name must be one of them. |
| `lineage_id` | yes | The database's lineage UUID, unique in the registry. |
| `destination_id` | yes | The destination UUID. |
| `dialect` | yes | `postgres` or `sqlserver`. There is no MySQL target. |
| `mark_writer_dsn_env` | yes | Name of the variable holding the mark-writer connection string. |
| `publisher_dsn_env` | no | Names the `cleat_coverage_publisher` login. A lineage that lacks it or `reader_dsn_env` cannot be activated or recovered. |
| `reader_dsn_env` | no | Names a runtime-role login that can `SELECT` both evidence tables. See above. |
| `admission_token_env` | no | Without it, no co-located worker is admitted to this lineage. |
| `ancestor_lineage_ids` | no | Registered lineages this database was cloned or restored from. Declared by the operator, never discovered. No self, no unregistered lineage, no cycle. |

Each `plugin_targets` entry names `alias`, `destination_id` and `scheduler_destination_id`. An
engine alias and a plugin alias are separate namespaces.

An example, with placeholder identifiers and variable names that hold nothing:

    {
      "deployment_id": "00000000-0000-4000-8000-0000000000d1",
      "engine_targets": [
        {
          "aliases": ["engine-a"],
          "lineage_id": "00000000-0000-4000-8000-0000000000a1",
          "destination_id": "00000000-0000-4000-8000-0000000000a2",
          "dialect": "postgres",
          "mark_writer_dsn_env": "ENGINE_A_MARK_WRITER_DSN",
          "publisher_dsn_env": "ENGINE_A_PUBLISHER_DSN",
          "reader_dsn_env": "ENGINE_A_READER_DSN",
          "admission_token_env": "ENGINE_A_ADMISSION_TOKEN"
        }
      ],
      "plugin_targets": []
    }

## Routes

The controller answers on three groups of routes, and **a different bearer opens each group**. Which
groups exist depends on the environment:

- `/v1/lifecycle/*` is served only when `CLEAT_COVERAGE_OPERATOR_TOKEN` is set.
- `/v1/admissions*` is served only when at least one lineage names `admission_token_env`.
- Everything else goes to the enrollment handler, which answers only `/v1/enrollments`.

Every group checks the bearer **first**, before it reads a body, and a wrong bearer is `401`
whatever the path or method. After that, an unknown path is `404` and a wrong method is `405`
with an `Allow` header. A request body is capped at 1 MiB and is decoded strictly (an unknown field,
or data after the object, is `400`).

| route | method | bearer | body | answer |
|---|---|---|---|---|
| `/v1/enrollments` | POST | controller token | `enrollment_id`, `kind` (`shards` or `plugin`), `worker_id`, `hostname`, `engine_aliases`, `plugin_alias` (plugin only), `sharded` | `200` committed; `503` incomplete, busy, or the ledger could not record it; `422` rejected; `400` unreadable body |
| `/v1/lifecycle/activate` | POST | operator token | `lineage_id` | `200` with the new `permit` |
| `/v1/lifecycle/revoke` | POST | operator token | `lineage_id`, optional `drain_timeout_ms` | `200` |
| `/v1/lifecycle/prepare` | POST | operator token | `lineage_id`, `kind` | `200` |
| `/v1/lifecycle/recover` | POST | operator token | `lineage_id`, `kind` | `200` |
| `/v1/lifecycle/status` | GET | operator token | none; optional query `lineage_id` | `200` with `lineages`; without the query, every engine lineage |
| `/v1/admissions` | POST | that lineage's admission token | `alias` | `200` with `admission_id` and `permit` |
| `/v1/admissions/redeem` | POST | that lineage's admission token | `admission_id`, `permit` | `200` |
| `/v1/admissions/release` | POST | that lineage's admission token | `admission_id` | `200`, also for an unknown handle |

Notes:

- **Enrollment** is what a sharded or split worker does at boot. The worker retries `502`, `503`
  and `504` and network errors until `--coverage-enrollment-timeout`; every other answer ends the
  boot with status 1. A rejection's `reason` names the cause, for example an alias the registry does
  not hold.
- **`drain_timeout_ms`** is `0` to `30000` and defaults to `10000`. Outside the range is `400`.
- **`kind`** for `prepare` is `rollback`, `restore`, `failover` or `in_place`. `recover` also
  accepts `controller`, which has no `prepare` step. Any other value is `422 invalid_kind`.
- **Admissions** are for a co-located worker. A token identifies exactly one lineage, and an
  `alias` that is not that lineage's answers the same `401` as a bad token, so the alias space cannot
  be probed. A handle expires 30 seconds after its last successful redeem, and a lineage holds at
  most 1024 live handles (`503 busy`).
- **Deadline.** An operator request is bounded at 55 seconds from arrival, 5 under the server's
  60 second write timeout.

### Lifecycle answers

A lifecycle body is `{"status", "code", "reason", ...}`. `status` is `ok`, `refused`, `unavailable`,
`rejected` or `error`: a refusal that maps to `503` is `unavailable`, any other mapped refusal is
`refused`.

| `code` | HTTP | meaning |
|---|---|---|
| `generation_open` | 409 | The lineage already has an open generation: revoke it first. |
| `lineage_marked` | 409 | The lineage carries a mark and can never obtain positive coverage. |
| `not_reconciled` | 409 | The lineage stays inactive until a recovery reconciles it. |
| `not_prepared` | 409 | No recovery of this kind was prepared: call `prepare` first. |
| `recovery_pending` | 409 | A recovery of another kind is pending. |
| `no_generation` | 409 | There is no generation to revoke. |
| `not_revoking` | 409 | The generation is not being revoked. |
| `drain_pending` | 409 | Admissions of the revoking generation are still in flight. |
| `busy` | 503 | Another operation holds the controller; retry. |
| `fence_unavailable` | 503 | The old binding could not be fenced. With no `--fence-command` the reason ends `no fence is configured`. |
| `evidence_unavailable` | 503 | The engine database's evidence could not be read or written. |
| `history_unrecoverable` | 503 | The ledger could not be reconciled with the database; the lineage stays inactive, retry. |
| `not_configured` | 503 | The lineage lacks a deployment id, publisher or reader login. |
| `ledger_unavailable` | 503 | The ledger could not record the event. |
| `unknown_lineage` | 422 | The lineage is not in the registry. |
| `unknown_ancestry` | 422 | The database holds evidence for a lineage outside it and its declared ancestors. |
| `lost_history` | 422 | The database holds evidence the ledger never recorded: the ledger history is lost. |
| `id_reused` | 422 | An id this controller generated was issued before; nothing was published. |
| `invalid_kind` | 422 | Unknown recovery kind. |
| `bad_request` | 400 | The body is not valid for the route, or `lineage_id` is not a UUID. |
| `unauthorized` | 401 | Wrong or missing bearer. |

Admission routes answer in the same shape, with `stale_generation` (409, also for an unknown, foreign
or expired handle), `lineage_marked`, `not_reconciled`, `not_configured` and `busy` (503).

## The fence command

`--fence-command` names **one program**, not a command line: no shell runs it, and no argument
can be added to the flag. The controller runs it as

    <program> <kind> <deployment> <lineage> <incarnation|->

- `kind` is `revoke`, or the recovery kind (`rollback`, `restore`, `failover`, `in_place` or
  `controller`).
- `deployment` and `lineage` are UUIDs. `incarnation` is a UUID, or `-` when the controller has no
  incarnation to name (a lineage never activated, or whose history is gone). With `-`, the program
  must cut off **every** binding to the lineage.
- It runs with an **empty environment**, so no credential the controller holds is handed on. Its
  output is discarded.
- **Exit status 0 means fenced.** Any other exit, a failure to start, or running longer than 10
  seconds means not fenced, and the lifecycle call answers `fence_unavailable`.
- It must be **idempotent**: a retry after a fence that succeeded but timed out repeats it.
- Without `--fence-command`, every revoke and recovery refuses, because nothing could be fenced.

What a fence must do is the part the controller cannot do for you: make the old incarnation unable to
reach the engine database, and end the sessions and admitted actions it holds.

## Startup errors

These print to standard error as `cleat-coverage-controller: <text>` and exit with status 1.

| text | fix |
|---|---|
| `--listen is required`, `--registry is required`, `--ledger-dir is required` | Pass the flag. |
| `CLEAT_COVERAGE_CONTROLLER_TOKEN is required` | Set the variable. |
| `CLEAT_COVERAGE_OPERATOR_TOKEN must differ from CLEAT_COVERAGE_CONTROLLER_TOKEN: the worker credential must not open the lifecycle routes` | Give the operator its own token, or leave it unset to serve no lifecycle route. |
| `registry file is not readable` | Check the path and permissions. |
| `registry is not valid: ...` | An unknown field, malformed JSON, or data after the object. |
| `deployment_id is not a UUID`, `engine_targets[N]: lineage_id is not a UUID`, `... destination_id is not a UUID` | Fix the value. The nil UUID is not accepted for `deployment_id`. |
| `engine_targets[N]: dialect must be "postgres" or "sqlserver"` | Fix the `dialect`. |
| `engine_targets[N]: mark_writer_dsn_env is empty`, `... aliases is empty`, `... empty alias` | Fill the field. |
| `engine_targets[N]: lineage_id <id> appears twice`, `alias "<a>" is in the registry twice` | Make each lineage and alias unique. |
| `engine_targets[N]: ancestor_lineage_ids ...` | Fix the list: a UUID, not the lineage itself, registered, no cycle. |
| `plugin_targets[N]: ...`, `plugin alias "<a>" is in the registry twice` | Fix the plugin entry. |
| `registry has no engine_targets` | Add at least one. |
| `lineage <id>: the environment variable named by <field> (<NAME>) is empty` | Export that variable. `<field>` is `mark_writer_dsn_env`, `publisher_dsn_env`, `reader_dsn_env` or `admission_token_env`. |
| `lineage <id>: the ... connection string is not usable` | The connection string does not parse for the dialect. |
| `lineage <id>: the admission token (<NAME>) must differ from the worker and operator tokens` | Give the lineage its own credential. |
| `two lineages share one admission token: a credential must identify exactly one lineage` | One credential per lineage. |
| `ledger: ...` | The ledger directory cannot be opened. |
| `could not listen on --listen` | The address is taken or invalid. |

The controller does not connect to an engine database at start (`sql.Open` does not connect). An
unreachable database fails that target's mark when it is attempted, and the enrollment stays
incomplete, while enrollments for other aliases are unaffected.

## Server limits

Header read 10 s, request read 30 s, response write 60 s. On SIGINT or SIGTERM the server stops
accepting and waits up to 10 s for requests in flight.

## See also

- [`--coverage-controller-url`](worker-config.md#--coverage-controller-url) and the other worker
  flags.
- [The design: D-I fleet-wide schedule coverage](../design/schedule-coverage-guard.md).
- [Troubleshooting: the worker's schedule coverage startup errors](../troubleshooting.md#symptom-worker-exits-at-startup----schedule-coverage-configuration-refused).

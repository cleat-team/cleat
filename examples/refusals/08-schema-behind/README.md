# 08: a worker will not start on a database that is behind it

**Entry.** A worker does not migrate the database on start. Pointed at a database whose schema is older than the
binary, or never created, it refuses to start and says how to fix it, instead of running against a schema it does
not match.

## What it shows

There is no source: the input is an unmigrated database. The runner creates an empty database in its scratch
PostgreSQL container and starts a worker on it without running `--migrate-only` first.

## The command

```sh
./run.sh 08
```

```sh
CLEAT_DATABASE_URL="$DSN" "$WORKER" --api-addr 127.0.0.1:0 --require-auth=false
```

`$WORKER` is the built `cleat-worker`; `$DSN` is the scratch database URL. The URL goes in the environment so the
password is not in the process list, and the runner never prints it.

## Measured (2026-12-28, `./run.sh 08`)

The worker logs JSON; the runner shows the line holding the refusal. The `msg` field reads:

```
refusing to start: the database schema is behind this worker: the database has no schema_migrations table: it has never been migrated, and all 33 migration(s) this binary ships are pending.
A worker does not migrate the database on start. Run the migrations as a deploy step:

    cleat-worker --migrate-only --db <dsn> [--migrate-db <owner dsn>]

and then start the workers. (If a --migrate-only run is already in progress, wait for it. For a single-node install or development, --migrate-on-start restores the old behaviour.)
```

The worker exits 1. The `33` is the count of migrations this checkout ships, so it moves with the tree.

## Notes

- Message source: `migration/runner.go:382-400` (READ). The same refusal is asserted for every dialect in
  `cmd/cleat-worker/a_migration_is_a_deploy_step_test.go` (READ); this entry shows it for PostgreSQL only.
- The fix is the same command the message gives: `cleat-worker --migrate-only`. Entries 01, 06, 07, 09 and 10 run
  it as their first setup step.

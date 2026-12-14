cleat#4937: versions, schedule, rollback and plugin against an HTTP target; build states its database read

**Scope, first line: the author-facing `cleat` commands work on a tier with no SQL DSN; the rest are documented.**

## The owner's rule (2026-12-13, recorded on the issue)

Deploy, versions, schedule, rollback and plugin are author-facing and must work on every tier; `build` must not require a database and must say when it reads one; `lock` is judged by the same test when its slice lands.

## For this task

1. **versions**: use `GET /api/versions` when a worker target is configured (`--api-addr`/`CLEAT_API`), keeping the `--db` path. The worker's route exists (`engine/version_handler.go`); verify its response covers what `cleat versions` prints and report any delta.
2. **schedule**: the worker serves `/api/schedules`; whether it covers add/list/delete/enable/disable is UNMEASURED — measure it first, then route every subcommand the worker actually covers over HTTP and name the ones it does not as follow-ups.
3. **rollback** and **plugin** (install/list/update/uninstall): route over HTTP where the worker serves an equivalent; where it does not, stop and file one follow-up issue per missing route, naming one filer. Do not invent an admin API.
4. **build**: it must work with no target; when it resolves children through the database (`resolveBuildChildVersions`, `cmd/cleat/main.go`), print that fact and prefer the configured target if one exists. A test pins the no-database build.
5. Update `docs/reference/cli.md` for every command whose target behaviour changed, and one line for `lock` if you judge it operator-only under the rule (say which and why).

## Not for this task

- `deploy` (that is #4878's scope).
- New admin routes the worker does not already have; file them instead.

## Acceptance

- `Refs #4937` on its own line; a changelog.d fragment (user-visible CLI behaviour) per `changelog.d/README.md`.
- The body carries: the route-coverage measurement (which subcommands the worker serves), what is routed, what is deferred with its issue number, the build no-database test, Deviations (or "none"), Not done.
- Every changed command has a test that runs with no `CLEAT_*` DSN set.

CONTRACT.md is binding and wins where this file and it disagree.

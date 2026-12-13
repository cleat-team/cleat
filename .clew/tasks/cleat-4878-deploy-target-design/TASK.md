cleat#4878: design the deploy-target interface — `--db` direct, an HTTP target, and the MySQL/SQL Server path

**Scope, first line: one design note. The deploy surface only; no code.**

## Why this task exists

Every database-touching `cleat` subcommand (`deploy`, `versions`, `rollback`, `schedule`, `lock`, `plugin …`) goes through `openPostgresDB` and refuses MySQL or SQL Server. The worker already serves `GET`/`POST /api/definitions`, and `cmd/deploy-workflow --driver` covers multi-dialect deploy only. #4877's document now describes the API. The issue proposes: a target interface (`--db` as now), an HTTP target, a MySQL/MSSQL path, and leaving `versions`/`rollback`/`lock`/`plugin` database-direct for now, documented as such.

## For this task

1. **Establish the gap first (the issue's step 1):** compare what `cleat deploy` writes (version, `abi_version`, `min_version`, `plugin_deps`, `max_history_length`, entry-point schemas, tenant) against `POST /api/definitions`' request body — the declared type #4877's document names. List every field the route lacks or names differently; that list is the design's first table.
2. **The design:** the target interface's shape in `cmd/cleat`; the HTTP target's auth and failure modes (an unreachable worker, an auth refusal, a version conflict — each a named error); the MySQL/SQL Server path via `deploy-workflow`'s existing code or via the HTTP target (say which and why); what stays database-direct (`versions`, `rollback`, `lock`, `plugin`) and the one-line reason each; the CLI's user-visible behaviour for each target in `docs/reference/cli.md`'s voice.
3. State the slices with dependencies and rough sizes: if a field must be added to `POST /api/definitions` for parity, that is its own slice and names the wire-type change (interacts with #4935).
4. Do not implement.

## Acceptance

- The gap table is measured (the request type's fields read from the tree, cited by `file:line`).
- Each target's failure modes are named errors, not "handle errors".
- The slice table has no slice that is "and then finish".
- Docs only: `no-changelog: docs only`. `Refs #4878`, `Refs #4930`, `Refs #4935`, `Refs #4877`.

CONTRACT.md is binding and wins where this file and it disagree.

cleat#4879: design the plugin database handle — the engine option shape, and the answer to the `*sql.DB` question

**Scope, first line: one design note. No code, no tests, no behaviour. Design only, because #4878 builds on this.**

## Why this task exists

A plugin call receives `CallContext.DB`, the engine's own pool, so plugin data lives in the engine's database with no separate sizing, backup or retention. #4879 proposes an engine option (default unchanged) that supplies the pool handed to plugins and used for plugin migrations — and leaves one question open: `plugin/plugin.go` says the plugin database type "intentionally does not mirror `*sql.DB`", while `CallContext.DB` is a raw `*sql.DB`. Which is intended?

## For this task

1. READ `engine/plugin_call_context.go` (`cc.DB = s.engine.db`), `engine/plugindb_tenant.go`, `plugin/plugin.go`'s database type and comment, the built-in plugins' `CallContext.DB` uses, and the plugin migration path.
2. Write `docs/design/plugin-database-handle.md` deciding, with the evidence:
   - **The type question.** Raw `*sql.DB` versus the wrapper type: which is the contract, what the other comment should say, and what a plugin author may rely on (transaction scope, tenant switching, statement interception).
   - **The option's shape.** How an operator supplies a second database (config key + env var + DSN per dialect), what the default is, and how it composes with sharding if at all (say "not" plainly if so).
   - **Migrations.** Which database a plugin's migrations run in when the option is set, and what happens to a plugin that migrated into the engine database before the option existed (a migration path, or a declared one-way).
   - **Tenant isolation.** How tenant scoping works on the second pool, and the test that proves it (the existing `plugindb_tenant.go` mechanism, reused or re-derived).
   - **What breaks.** The API surface this changes (if any), and whether it is operator-visible only.
3. State the slices: the option + wiring, migrations, tests, docs — roughly sized, each with its dependency. Do not implement.

## Acceptance

- The design note answers the open question with a decision and the evidence for it, not a survey.
- Each slice is one sentence of scope plus its dependencies; no slice is "and then finish".
- Docs only: `no-changelog: docs only`. `Refs #4879`, `Refs #4878`, `Refs #4930`.

CONTRACT.md is binding and wins where this file and it disagree.

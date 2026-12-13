cleat#4879 S1: remove `CallContext.DB` — the raw engine pool — and point plugins at `Environment.DB`

**Scope, first line: the plugin contract's raw database field. One field, its assignment, and the comments that point readers at it.**

## Why this task exists

`docs/design/plugin-database-handle.md` (merged, `docs/design/plugin-database-handle.md` §2) decides: `Environment.DB` (a `PluginDB`) is the sole intended carrier; the raw `*sql.DB` field (`plugin/host_helpers.go:59`) gets the engine pool at `engine/plugin_call_context.go:76`, and the in-tree audit (`cmd/cleat-worker/setup.go:4843-4852`) found no built-in plugin reading it. The field is an accidental export of the engine's own pool — exactly what the 0.8.0 spine removes.

## For this task

1. Remove the field from `CallContext` (the design's S1 row: `plugin/host_helpers.go`), its assignment in `engine/plugin_call_context.go`, and any `CallContext{... DB: ...}` initializers in test literals (`notifications`, `webhookingest`).
2. Extend the `CallContext` comment: database access is the scoped handle `Environment.DB`, selected by the worker according to `DatabaseAccess`; a nil handle means no database.
3. Describe `engine.Engine.db` (`engine/engine.go:48`) as the engine's own database for engine statements, flushes and lifecycle work.
4. Prove no in-tree reader was missed: the build and the full plugin/engine test paths; state the search you ran (`rg -n '\.DB\b' -- plugins/` or the equivalent) and its result.

## Acceptance

- `go build ./...`, the plugin and engine suites green; no in-tree plugin reads `CallContext.DB` (the search shown).
- The three comments say the same thing as §2's table, in their own words.
- `Refs #4879`, `Refs #4930`. One changelog fragment: a plugin API field was removed (breaking; the only consumer is in-tree — state that).
- **This is a public-surface break.** The repo's rule is that breaking SDK changes are acceptable; say so in the PR body and name what an out-of-tree plugin author must do (use `Environment.DB`).

CONTRACT.md is binding and wins where this file and it disagree.

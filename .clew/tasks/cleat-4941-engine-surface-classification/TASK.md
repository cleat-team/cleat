cleat#4941: publish a classification of the engine package's exported surface — contract-neutral, database-tier only, or internal

**Scope, first line: one reference page (and the pointers to it). A classification, not a narrowing — no exported symbol changes.**

## Why this task exists

After #4882's statement (engine carries no stability guarantee for embedders), the surface it declines to narrow still contains database handles: seven exported types with an exported `*sql.DB` field (`LibraryShard`, `PluginNameRegistry`, `SQLDBAdapter`, `ReadOnlyDB`, `ServiceGrantStore`, `TenantEgressStore`, `WorkerRegistry`), one exported function taking a `*sql.Tx` (`CheckWorkflowDefReplacementPostgres`), 26 exported functions taking or returning `*sql.DB`, and `(*Engine).DB()`. An embedder cannot tell which of these a second implementation could ever serve. The issue asks for the classification only.

## For this task

1. Generate the exported surface (`go doc -all ./engine`), then classify **every exported type and function** into three buckets with a one-line reason each:
   - **contract-neutral** — the same on any implementation (an ABI-level or replay-level type the contract itself names);
   - **database-tier only** — meaningful only to an implementation on a SQL database (pool-typed types, `*sql.DB` plumbing, the two `plugin.PluginDB` implementations);
   - **internal-by-intent** — exported only because Go has no package-private across the module boundary in this layout; not offered to embedders.
2. Publish it as `docs/reference/engine-surface.md`, with the method (the `go doc` command and any grep) and the date/commit it was read at. Link it from #4882's statement's home (the `engine` package comment or the contributing page where that statement lives, whichever #4882 touched).
3. The counting must be reproducible: the page states the totals (types, `*sql.DB` fields, `*sql.DB` functions) so a reader can re-run the grep.
4. Do not rename, remove, or unexport anything; do not change behaviour.

## Acceptance

- Every exported identifier from `go doc -all ./engine` has a class; the page's totals match a re-run of its commands.
- `Closes #4941`, `Refs #4930`, `Refs #4882`. `no-changelog: docs only` with the policy line.
- State plainly where the classification disagrees with #4882's "no narrowing" (it should not; if a class looks like it needs narrowing, list it under Not done, not action it).

CONTRACT.md is binding and wins where this file and it disagree.

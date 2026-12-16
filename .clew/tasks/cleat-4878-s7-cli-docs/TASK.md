cleat#4878 S7: CLI and how-to docs for direct dialects and the worker target

## Why this task exists

Slice S7 of `docs/design/deploy-targets.md` §10. S4 and S5 are merged; the user-facing docs still describe a PostgreSQL-only `cleat deploy`. S7 updates the CLI reference and the deployment how-to to match what shipped.

## For this task (design §10 S7, §9)

- Update `docs/reference/cli.md` and the MySQL/SQL Server deployment block in `docs/how-to/deploy-workflows.md:61-89` (line numbers as written; re-read current tree): say which options each target carries and which commands still require a direct database. Keep the CLI reference text consistent with design §9 and the actual implementation (re-read `cmd/cleat` flags/messages); do not claim support the manifest does not grant.
- Docs only; no code/test changes. If the docs disagree with the implementation, report the discrepancy in the PR body rather than changing code.

Files: `docs/reference/cli.md`, `docs/how-to/deploy-workflows.md`, `no-changelog: docs only`. Not: code, other docs, `docs/design/**`.

## Acceptance

- `Refs #4878`, `Refs #4930`; READY PR; docs build/lint checks and tree-scanning guards green; PR body with Deviations (or none), Not done; `Closes nothing.` or appropriate `Refs` lines.
- CONTRACT.md is binding.

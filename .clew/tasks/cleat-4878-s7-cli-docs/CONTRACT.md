# Contract: cleat#4878 S7 — CLI and deployment how-to docs

The base is current `develop` (includes S4 and S5). The PR targets `develop`. Slice S7 of `docs/design/deploy-targets.md` §10/§9.

## Requirement

- Update `docs/reference/cli.md` and the MySQL/SQL Server deployment block of `docs/how-to/deploy-workflows.md` (around lines 61-89 as written; re-read current tree): which options each target carries (`--db` on PostgreSQL/MySQL/SQL Server, `--worker-url`/`CLEAT_API` worker target, credentials, overrides) and which commands still require a direct database.
- Match actual code/flags/messages; no false support claims (CLAUDE.md rule 4; `tiers.yaml` is the manifest authority). Docs only.

## Files

- `docs/reference/cli.md`, `docs/how-to/deploy-workflows.md`; `no-changelog: docs only` (or a fragment if the design requires).
- **Not:** code/tests, `docs/design/deploy-targets.md`, other docs.

## Tests and review

- Run doc/lint/tree-scanning guards and `git diff --check`. Reviewers check every option/command list against the shipped flags and messages and that no unsupported claim is made.

## Other

- `Refs #4878`, `Refs #4930` on their own lines; READY PR; body with Deviations (or none), Not done. Commits end with trailers contiguous and last; merge is by the agent.

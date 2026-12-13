cleat#4939: reference docs stop stating the database schema as the semantics — label the tier-specific, split the change-feed reference

**Scope, first line: reference and explanation docs. Labels and one page split; no code, no tests.**

## Why this task exists

Beyond the write statements #4880 handled, several docs present the database tier's mechanics as the contract (`docs/reference/entity-lifecycle.md:17-24`'s "The contract" is a table of SQL-typed columns; `workflow-lifecycle.md:23,367,516-518`; `multi-tenancy.md:18`; `audit-log.md:323`; `change-feed.md`'s per-dialect mechanisms; `postgresql-schema.md:3`; `worker-architecture.md`'s claim/finalize statements). The change-feed's mechanism is a deliberate database-tier choice — the defect is only that the *reference* page offers it as the contract.

## For this task

1. **Label** each site the issue names: a developer page stating a schema detail gets a one-line tier label or is reworded to API terms; an operator page keeps the detail and gains the label that says it describes the database tier (the default implementation).
2. **Split the change-feed reference:** a contract part (the opaque cursor, the 410 conditions, restore semantics stated as API behaviour) and a database-tier part (the reset-epoch function, per-dialect mechanisms). The consumer contract stands alone; the tier part links to it.
3. Do not change `docs/design/change-feed.md`'s decision; this is presentation in `docs/reference/`.
4. Say for each file whether the label or a reword was chosen and why, in one line.

## Acceptance

- Every site in the issue's list is addressed; the change-feed reference's split leaves a contract-only page that never names a table, function or dialect.
- `scripts/check-doc-consistency.sh` and the repo's doc guards green; no claim the docs previously made about behaviour becomes false.
- `Closes #4939`, `Refs #4930`. `no-changelog: docs only` with the policy line.

CONTRACT.md is binding and wins where this file and it disagree.

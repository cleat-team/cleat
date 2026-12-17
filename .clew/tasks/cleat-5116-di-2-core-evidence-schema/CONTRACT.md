# Contract: cleat#5116 D-I slice 2 — core evidence schema and grants

The base is current `develop` (includes the merged D-I design `docs/design/schedule-coverage-guard.md`, #5122). The PR targets `develop`. Read cleat#5116, the design in full (reads, r2, r4, candidate comparison, Implementation and deploy order), `docs/design/tenant-provisioning-api.md` Q5's schedule-guard rule, and the repo's migration and capability-record patterns before planning.

## Scope

- Migrations on both dialects (PostgreSQL and SQL Server; MySQL only if the repo's migration-parity guards require a matching migration) creating: revocable positive coverage state keyed to deployment, stable engine database lineage, destination incarnation and active generation/permit (authority-published only); append-only historical marks/vetoes with auditable topology evidence (destination IDs, sharded/split, affected lineages), insertion-only for the narrow writer/procedure. Follow the design's names and columns; assumptions where slice 1's platform identity/role contract leaves a choice are recorded or raised in plan review, never invented platform integration.
- Grants: `cleat_app` (PostgreSQL) and `cleat_app_role` (SQL Server) read the coverage predicate state; runtime roles cannot edit or remove either kind of evidence; the authority and mark writer have only the writes the design names; no migration privileges in the coverage read.
- Tests: both migration chains install the schema; restricted-role positive read and write-denial cases pass on PostgreSQL and SQL Server; authority publishes/revokes positive state and commits an idempotent mark; marks are permanent for runtime roles. Dialect-gated tests run per dialect with only that DSN; skips read and skip-ledger fragments added; red-before and mutation evidence recorded.
- **Not:** D-I slices 1, 3, 4, 5; #3552 S5c/S5d/S5e/S5; worker routes, startup checks, header wiring, the design doc.

## Files

New SQL migrations `migrations/postgres/034_*.sql`, `migrations/mssql/049_*.sql` (and `migrations/mysql/031_*.sql` only if parity requires; next free numbers at the base — if another migration took one, take the next free and say so), their tests (beside the existing capability-record/pool-history tests or a new test file the design implies), `changelog.d/5116-di-2-*.md`; skip-ledger fragments for any skipping test (named in the PR body). Nothing else without a recorded deviation.

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments for every skipping test. Run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency, migration guards) before the first push. Record each new assertion's red-before and any mutation evidence; report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL/SQL Server containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: the schema against r2/r4, the grant matrix per role on both dialects, insertion-only/permanence for runtime roles, and that no later-slice code was slipped in.

## Other

- `Refs #5116` and `Refs #3552` on their own lines; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.

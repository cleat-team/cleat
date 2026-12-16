cleat#4878 S6: verification of cleat deploy across all three dialects and the worker target

## Why this task exists

Slice S6 of `docs/design/deploy-targets.md` §10. S1, S2, S3, S4 and S5 are merged; S6 verifies the CLI end to end: direct deployment on PostgreSQL, MySQL and SQL Server, and through a worker with a tenant key, plus the encoder/OpenAPI schema coverage check.

## For this task (design §10 S6)

Implement and run the S6 verification campaign as tests (or a checked script + test) per design §10 S6: deploy through the CLI to fresh databases on all three dialects and through a worker with a tenant key; verify field persistence, custom queues, two-tenant isolation, and conflict preservation; compare properties emitted by the HTTP CLI's encoder with `components.schemas.CreateDefRequest.properties` from generated `/api/openapi.json`; use the actual encoder with all supported fields set in the CLI fixture and generate the schema with the worker harness; assert the emitted set is covered, since the schema also declares legacy `entry_points`.

Files: tests/fixtures under `cmd/cleat/` / `tests/` and any CI/scripts the design names; no production code changes (report defects as findings/PR body or follow-up issues, do not silently fix production). Not: production code, S7 docs, `docs/design/**`.

## Acceptance

- `Refs #4878`, `Refs #4930`; READY PR; tests run per dialect with only that DSN and read skips (skip-ledger fragments for any skips); the schema coverage check and all verifications pass; each new assertion has its red-before; PR body with the verification matrix, CI job reach, Deviations (or none), Not done; `no-changelog: tests only` or fragment if needed.
- CONTRACT.md is binding.

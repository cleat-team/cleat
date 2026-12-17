cleat#5075 4647 S1a follow-ups: openapi wording, existing-tenant backfill regression test, Deviations entry

Issue cleat#5075 (read in full), from the three SHOULD_FIX findings accepted at merge of PR #5074:
1. docs/reference/openapi.md:184 says declaring a set requires a PostgreSQL database with migration 031 recorded; clarify that a stated [] is also gated (the record check runs before the len(keys)==0 exit; both [] and ["rank"] are refused without the record; HTTP expects 400 for a stated [] on MySQL/SQL Server).
2. migrations/postgres/031_a_declared_state_key_is_projected.sql:135-148: the DO loop backfilling SELECT on workflow_state_sort and schema_migrations for already-existing tenant roles has no committed regression test (the role-boundary test creates roles after the migration). Add an automated test or mark that arm UNMEASURED in the family matrix; prefer the test. Do not edit the committed migration's SQL (migration identity); have the test read/re-apply the migration's DO block.
3. Record in the PR body's Deviations the out-of-contract files the original PR added: auth/tenant_store.go, scripts/entity-contract.tsv, scripts/migration-citation-baseline.txt.

## Acceptance
- `Refs #5075` on its own line; READY PR; body with summary, verification (red-before for the new test), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.

cleat#3552 S2b: create the tenant role from the create route through a privileged connection (role isolation)

## Why this task exists

Slice S2b of `docs/design/tenant-provisioning-api.md` §2 Q1, §9 and §10. S2 made `POST /api/admin/tenants` refuse with 501 under `--tenant-isolation=role` because the route creates the tenant row but not the PostgreSQL tenant login role `admin.create_tenant_role` creates; the role pool refuses a tenant with no role, so an API-created tenant cannot use plugin host functions. S2b provisions the role through a privileged connection. Done when an API-created tenant runs a plugin host call under role mode.

## For this task (design §2 Q1, §10 S2b)

Implement the design's S2b row exactly: under `--tenant-isolation=role`, the create route provisions the tenant's PostgreSQL login role/schema (the same `admin.create_tenant_role(tenant_id, password)` path `--create-tenant` uses, with the derived tenant role password) through a privileged connection (superuser/CREATEROLE), not the RLS-subject runtime connection; the tenant row exists first (FK). Configure the privileged connection explicitly (study the worker's existing privileged/migrate DSN patterns; add config if needed), keep it out of normal request paths and logs, and fail closed with a named reason if it is missing/refuses. Keep S2's refusal for anything S2b does not cover; replay/confirm/idempotency must not create a second role or leak the password. Done when an API-created tenant under role mode runs a plugin host call (real PostgreSQL role-mode test), plus failure/idempotency/refusal cases, each with red-before and its named mutation.

Files: `cmd/cleat-worker/api_admin_provision.go`, worker config/main for the privileged connection, `auth/tenant_provision.go` / `tenant_isolation.go` helpers as needed, tests (PostgreSQL role-mode DB test; skips with ledger fragments), `scripts/skip-ledger.d/` fragments, `docs/` where the design names the operator config, `changelog.d/3552-s2b-*.md`. Not: S4b, S5k, SQL Server/MySQL role mode, design doc.

## Acceptance

- `Refs #3552` on its own line; READY PR; per-dialect/postgres tests with only that DSN and skips read; skip-ledger fragments; each new assertion red-before; unrun mutations UNMEASURED with reason; PR body with case/mutation matrix, Deviations (or none), Not done; changelog fragment; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.

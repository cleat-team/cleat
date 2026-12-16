# Contract: cleat#3552 S2b — create the tenant role from the create route

The base is current `develop` (includes S1, S2, S3, S4, S4a, S5a, S5b, S5p, S5s, S7). The PR targets `develop`. Slice S2b of `docs/design/tenant-provisioning-api.md` §2 Q1 (the `--tenant-isolation=role` gap), §9 and §10 is the specification; re-read the current tree.

## Scope

Deliver S2b only: under `--tenant-isolation=role`, `POST /api/admin/tenants` creates the tenant's PostgreSQL login role/schema so an API-created tenant can use plugin host functions, instead of S2's 501.

- Use the existing `admin.create_tenant_role($1::uuid, $2)` path and `plugin.TenantRolePassword` derivation that `--create-tenant` uses (`cmd/cleat-worker/main.go` around 878-925). The tenant row exists first (admin.tenant_roles FK).
- Role creation needs CREATEROLE/superuser; the serving connection is RLS-subject, so do it through an explicit privileged connection, not the runtime connection. Study the worker's existing privileged DSN patterns (`--migrate-database-url`/config; the privileged pool lifecycle) and choose the narrowest mechanism: a privileged connection held only for provisioning (no normal request path uses it), configured explicitly, never logged or echoed, closed appropriately. If it is not configured or the connection lacks CREATEROLE, fail closed with a named error (not a silent tenant without a role). Document the operator config where the design/ops docs put worker flags.
- Keep tenant create/confirm idempotency: replay of create/confirm must not create a second role, overwrite a derived password inconsistently, or leak the password; confirm's semantics stay as today. A failed role creation after the tenant row must leave a defined state (document and test: e.g. create returns an error and retry/confirm can finish provisioning if the design permits, or the refusal names the state — follow the design's tenant state rules).
- Keep S2's 501 for configurations S2b does not cover (e.g. no privileged connection), with its named reason.
- Only PostgreSQL role mode is in scope (`--tenant-isolation=role` is refused on other drivers today); do not add role mode to another dialect.

Done when a real PostgreSQL role-mode test creates a tenant through the HTTP route and runs a plugin host call as that tenant (with its role/schema provisioned), plus tests for: no privileged connection → named refusal; insufficient privilege → named refusal; idempotent create/confirm; password/role not leaked in replies or logs; existing RLS-mode behaviour unchanged; S2 refusal kept where applicable. Each new assertion has its red-before and the named mutation that turns it red.

## Files

- `cmd/cleat-worker/api_admin_provision.go`, worker `main.go`/config/flags for the privileged connection, `auth/tenant_provision.go`/`tenant_isolation.go` helpers as needed, new/updated tests (`cmd/cleat-worker` + `auth`), `scripts/skip-ledger.d/` fragments for any skipped dialect-gated tests, operator docs the design/runbook names, `changelog.d/3552-s2b-*.md`.
- **Not:** S4b (recovery-key adoption), S5k (drop-checked/incarnation), SQL Server/MySQL role mode, `docs/design/tenant-provisioning-api.md`.

## Tests and safety

- Run PostgreSQL-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments for every skipping test. Record red-before and mutations per CLAUDE.md rule 6; report unrun mutations UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: privileged connection mechanism and scope, role/password derivation and non-leak, idempotency/failure state, refusal paths, and that only PostgreSQL role mode changes.

## Other

- `Refs #3552` on its own line; READY PR; body with case/mutation matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.

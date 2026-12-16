cleat#3552 S5k: tenant incarnation and the drop-checked route with audit-expectation locks

## Why this task exists

Slice S5k of `docs/design/tenant-provisioning-api.md` §6 Q5, §9 D-E and §10. S5a gave backendkit SuspendTenant/DropPlan/DropTenant and the plain DELETE; S5b added `unsettled_internal_runs`. S5k adds the tenant incarnation and `POST /api/admin/tenants/{id}/drop-checked` (plus the plain DELETE's `X-Audit-Loss: accepted` requirement), the audit-head locks/count checks with the refusal rules, cleatctl `audit expect`, backendkit `ExpectAudit`/`.ForPlan`, and the shared `tenantdrop.RunBound` seams S5t will use.

## For this task (design §6 Q5, §10 S5k row)

Implement the design's S5k row exactly: tenant incarnation sequence/column/tombstone column and `drop-plan`'s field seeded at 1; `drop-checked` in `provisionMayReach`, requiring `X-Tenant-Incarnation` and exactly one of `X-Audit-Expect` and `X-Audit-Loss: accepted`; under the tenant-row lock compare the incarnation, serialise the registry, lock the writer's head locks in every registered audit schema (ensure, then lock), count the tenant's audit rows under them with each read bound to the relation it compared (PostgreSQL `pg_locks` after each statement with one ensure and one lock-and-read per schema covering both streams; SQL Server a one-row pin held to commit), refuse with nothing deleted unless they equal the expectation, refuse `409 audit_unchained` over any row with no `seq` unless the expectation accepts their loss, and after deleting roll back unless every audit relation locked for deletion is one it compared and every compared `audit_events` was locked for deletion (PostgreSQL `pg_locks`) and the relation set is unchanged; `404 tenant_not_found`; the plain DELETE requires `X-Audit-Loss: accepted`, refuses `X-Tenant-Incarnation`, stays bound to the id; `cleatctl audit expect`; backendkit `ExpectAudit` and `.ForPlan` on `drop-checked`; reply fields `audit_chains`, `audit_expectation`, `incarnation`; `tenantdrop.RunBound` shared with S5t; the five seams; the drift guard. Done when (k1)-(k15) are green on PostgreSQL and SQL Server under the runtime role with the design's dialect qualifiers, all listed mutants turn their named case red and the restored tree passes, every existing sender of the plain DELETE gains `X-Audit-Loss: accepted` in the same PR and stays green (find them with the design's grep, not a hand list), and §2.10's Quiescence wording is updated as the row says.

If planning shows this slice cannot fit one session, decompose along the design's seams (e.g. schema/migration + incarnation, then the route/audit locks/backendkit/cleatctl) while keeping the migration and route ownership in one child; do not weaken the acceptance list.

Files: per design §10 S5k — migrations (all dialects as the row lists), `auth/` drop/audit lock code, `cmd/cleat-worker/api_admin_drop.go` + provision routes, `tenantdrop` package, `cleat/backendkit`, `cmd/cleatctl` audit/expect, tests (PostgreSQL and SQL Server), `scripts/skip-ledger.d/` fragments, docs the design names, `changelog.d/3552-s5k-*.md`. Not: S5t tombstone route/compare-deleted, S5c/S5d/S5e guarded drain (gated on D-I), design doc.

## Acceptance

- `Refs #3552` on its own line; READY PR; per-dialect tests with only that DSN and skips read; skip-ledger fragments; each new assertion red-before; all listed mutants; unrun mutations UNMEASURED with reason; PR body with case/mutation matrix, Deviations (or none), Not done; changelog fragment; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.

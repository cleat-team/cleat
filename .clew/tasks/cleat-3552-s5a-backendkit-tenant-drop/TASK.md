cleat#3552 S5a: backendkit tenant drop, suspend and drop-plan helpers

## Why this task exists

Slice S5a of `docs/design/tenant-provisioning-api.md` §Q5 and §10. Apps using backendkit need helpers for the existing operator tenant lifecycle routes; S5a adds them without any new worker route.

## For this task (design §10 S5a, §Q5)

1. Add to `cleat/backendkit`:
   - `SuspendTenant` and `DropPlan` methods calling the existing routes;
   - `DropTenant(ctx, id, d AuditDisposition)`: sends the plain `DELETE` with `X-Confirm` equal to the tenant id and `X-Audit-Loss: accepted` from `AcceptAuditLoss()`; the zero-value disposition is refused with `ErrNoAuditDisposition` before any request; `AcceptAuditLoss()` sends `X-Audit-Loss: accepted` (a header a worker without S5k ignores); never retries a `409`; returns the reply's `audit_chain` and `audit_domain_chain` to the caller unchanged.
   - `DropTenant`'s doc comment names the co-location precondition (plugin databases and other shards; past workers and past shards/files included; missing history means not established) and that the operator's audit export comes first and that the helper can check neither.
2. Tests against a fake worker assert each rule: the route and method, `X-Confirm` value, never retrying 409, the zero disposition sending nothing and returning `ErrNoAuditDisposition`, `AcceptAuditLoss()` sending the header, unchanged `audit_chain`/`audit_domain_chain`, and the two doc-comment sentences present. No force parameter or force header.

Files: `cleat/backendkit/` new/edited helpers and tests, `changelog.d/3552-s5a-*.md`. Not: `cmd/cleat-worker/**` routes, `cleat/backendkit` key-store/rotation methods (other slices), `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; targeted suites and guards green; red-before for each assertion; PR body with the method/header table, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding.

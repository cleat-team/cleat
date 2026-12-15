# Contract: cleat#3552 S5a — backendkit SuspendTenant, DropPlan and DropTenant

The base is current `develop`. The PR targets `develop`. Slice S5a of `docs/design/tenant-provisioning-api.md` §10; Q5 is the behavioural specification.

## Methods and behaviour

- `SuspendTenant` and `DropPlan` call the existing tenant lifecycle routes with the operator credential the design states.
- `DropTenant(ctx, id, d AuditDisposition)` sends the plain tenant `DELETE` with `X-Confirm: <id>` (equal to the id) and, only through `AcceptAuditLoss()`, `X-Audit-Loss: accepted`.
  - The zero-value `AuditDisposition` is refused with `ErrNoAuditDisposition` before any HTTP request. Its only S5a constructor that allows a drop is `AcceptAuditLoss()`.
  - A `409` is never retried.
  - Returns the reply's `audit_chain` and `audit_domain_chain` unchanged to the caller.
  - Its doc comment carries the co-location precondition in short form (plugin databases and other shards; past workers and past shards/files included; missing history means not established), says the operator's audit export comes first, and says the helper can check neither.
- No force parameter or force header.

## Files

- `cleat/backendkit/` helper files and tests, `changelog.d/3552-s5a-*.md`.
- **Not:** worker routes, key rotation/adoption slices, `docs/design/**`.

## Tests

- Fake worker tests assert every route, method and header above; the zero disposition sends nothing and returns `ErrNoAuditDisposition`; `AcceptAuditLoss()` sends `X-Audit-Loss: accepted`; a 409 is sent once; the reply chains return unchanged; the two doc-comment sentences are present.
- Run affected suites, tree-scanning guards, `git diff --check`. No new skips unless with skip-ledger fragment and named.

## Other

- `Refs #3552` on its own line; READY PR; body with method/header table, tests, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.

# Contract: cleat#3552 S2 — create route refuses 501 under --tenant-isolation=role

The base is current `develop`. The PR targets `develop`. Slice S2 of `docs/design/tenant-provisioning-api.md` §10; the recommendation is in §2 Q1 and named errors in §8.

## Requirement

- With tenant isolation mode `role`, `POST /api/admin/tenants` refuses with HTTP 501 and the design's named reason before any database write, tenant row, key or audit row. Fail closed.
- With other isolation modes the route behaves exactly as today.
- The refusal names the limitation and carries the design's stable error code/reason; do not invent a new one if the design names it. Do not leak credentials or internal connection strings.

## Files

- `cmd/cleat-worker/` tenant create handler/route wiring and focused tests; `changelog.d/3552-s2-*.md`.
- **Not:** role provisioning (S2b), `cmd/cleatctl/**`, `cleat/backendkit/**`, `docs/design/**`.

## Tests

- Worker HTTP harness in role mode: response 501 with the named reason, and no tenant, key or audit row created (assert across the relevant tables).
- Non-role mode: existing create behaviour unchanged.
- No new skips; if any test skips, add its skip-ledger fragment and name it. Run affected suites, tree-scanning guards, `git diff --check`.

## Other

- `Refs #3552` on its own line; READY PR; body: response/error, test evidence, Deviations (or none), Not done. Changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.

# Contract: cleat#3552 S5b — drop-plan reports unsettled_internal_runs

The base is current `develop`. The PR targets `develop`. Slice S5b of `docs/design/tenant-provisioning-api.md` §10 (and Q5's plan reply).

## Requirement

- `drop-plan` reports `unsettled_internal_runs` beside `unsettled_runs`: the same settled set as `internal/tenantdrop/plan.go:54-58` restricted to internal definitions, on PostgreSQL and SQL Server.
- Reply/wire field is optional so older workers omit it (the design's `-1` sentinel on the client side is S5's/backendkit's concern; expose the raw count in this API).
- Done when a tenant with one internal and one ordinary unsettled run reports `unsettled_internal_runs: 2` and `unsettled_runs: 1`.

## Files

- `internal/tenantdrop/` plan counting, `cmd/cleat-worker/` drop-plan route/reply wire and tests (and a backendkit reply field only if the design puts it there), `changelog.d/3552-s5b-*.md`.
- **Not:** backendkit drop methods (S5a), guarded drain (S5), other slices, `docs/design/**`.

## Tests

- One internal and one ordinary unsettled run -> 2 and 1, on PostgreSQL and SQL Server; an ordinary-only case and an internal-only case; settled runs excluded; no count change for the stall timer. Per-dialect tests run with only that DSN, skips read, skip-ledger fragments added where a test skips.
- Run affected suites, tree-scanning guards, `git diff --check`.

## Other

- `Refs #3552` on its own line; READY PR; body with response field, tests, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.

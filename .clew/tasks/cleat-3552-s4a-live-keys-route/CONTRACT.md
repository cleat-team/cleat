# Contract: cleat#3552 S4a — GET /api/keys?live=true

The base is current `develop`. The PR targets `develop`. Slice S4a of `docs/design/tenant-provisioning-api.md` §10 and §Q3.

## Requirement

- `GET /api/keys` accepts `live=true` and then returns only live keys (at most the live-key cap, never truncated), adding `"live_only": true` to `KeyListWire`.
- Without the parameter, the response is unchanged (no `live_only` field or existing shape exactly as today).
- Live-key selection uses the existing tenant-key route's liveness notion per the design; no new route and no worker-only credential leak.

## Files

- `cmd/cleat-worker/` key listing route and wire type (`wire_core.go`/tests), any required generated OpenAPI/wire fixtures, `changelog.d/3552-s4a-*.md`.
- **Not:** `cleat/backendkit/**` (S3/S4), other worker routes, `docs/design/**`.

## Tests

- A tenant with 200+ history rows and a live key older than all of them: `?live=true` lists that key and `live_only: true`.
- Wire test `cmd/cleat-worker/wire_core_test.go` carries the field; a request without `live=true` is unchanged.
- Both dialects if a DB is needed: run per dialect with only that DSN, read skips, add skip-ledger fragments if any. Run affected suites, tree-scanning guards, `git diff --check`.

## Other

- `Refs #3552` on its own line; READY PR; body with response shape, tests, Deviations (or none), Not done; changelog fragment. Commits end with trailers contiguous and last; merge is by the agent.

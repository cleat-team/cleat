cleat#3552 S4a: GET /api/keys?live=true returns only live keys

## Why this task exists

Slice S4a of `docs/design/tenant-provisioning-api.md` §Q3 and §10 — the worker-side filter that lets an app list live tenant keys without paging through history. S4 (backendkit ListKeys/RotateKey) depends on it.

## For this task (design §10 S4a)

- `GET /api/keys?live=true` on the existing tenant-keys listing route returns only live keys and adds `"live_only": true` to `KeyListWire`; a request without the parameter is byte-for-byte unchanged. A worker that predates S4a ignores the unknown parameter and returns the old response; the reply's `live_only` marks the new behaviour.
- Live-key semantics follow the design (`tenant_keys.go` route and its live filter; at most 25 live keys, so never truncated).
- Done when a tenant with 200+ history rows and a live key older than all of them lists that key with `?live=true`, the wire test (`cmd/cleat-worker/wire_core_test.go:388`) carries the `live_only` field, and a request without the parameter is unchanged.

Files: `cmd/cleat-worker/` key listing route, `KeyListWire` wire type and tests, OpenAPI/check fixtures if the design requires, `changelog.d/3552-s4a-*.md`. Not: backendkit KeyStore or EnsureAndConfirm (S3), S4's client methods, other routes, `docs/design/**`.

## Acceptance

- `Refs #3552` on its own line; READY PR; targeted suites and guards green; red-before for the live filter and the wire field; PR body with Deviations (or none) and Not done; changelog fragment.
- CONTRACT.md is binding.

# Contract: cleat#3552 S6 — admin quota routes, backendkit methods, provision reach

The base is current `develop`. The PR targets `develop`. Slice S6 of `docs/design/tenant-provisioning-api.md` §5 Q4 ("Quotas: the gap"), §9 D-C and §10 is the specification; owner D-C is **allow** (a provision-scoped key may set and read quotas on tenants its principal created, same creator rule as D54). Read the design, `cmd/cleatctl/quota.go`, `auth/operator_scope.go`, `cmd/cleat-worker/api_admin_suspend.go`, `auth/a_scoped_operator_key_reaches_only_its_routes_test.go` and `cleat/backendkit` before planning.

## Scope

- `GET /api/admin/tenants/{tenant}/quotas/{resource}`: `200` with `limit_count`, `window_seconds`, `enforce` and an `ETag` from `updated_at`; `404` when no row exists.
- `PUT /api/admin/tenants/{tenant}/quotas/{resource}`: full row; `If-None-Match: *` create (`412` if row exists) or `If-Match: <etag>` update (`412` if moved), else `428`; atomic precondition under concurrent writers (see the MySQL timestamp caveat in `cmd/cleatctl/quota.go`); `200` with the row and new ETag; `400` on malformed row; `404` for unknown tenant per the worker's existing admin-route shape.
- Provision scope: add GET+PUT quota routes to `provisionMayReach` with canonical id/resource gating, and a matrix row per method; handler applies the creator rule as suspend does (`api_admin_suspend.go:44-52`); another principal's tenant gets `404 not found`; admin reaches all. Include the negative scope rows the existing matrix uses.
- `cleat/backendkit`: typed read/set methods with the ETag preconditions and documented precondition/conflict errors, matching existing backendkit method conventions.
- `docs/operations/admin-api.md`: quota routes, preconditions/errors, scope matrix.

## Files

`auth/operator_scope.go` and `auth/a_scoped_operator_key_reaches_only_its_routes_test.go`; new `cmd/cleat-worker/api_admin_quota.go` (or similar) + route registration and store helpers; `auth`/store quota code as needed; `cleat/backendkit/*.go` + tests; `docs/operations/admin-api.md`; tests across PostgreSQL, MySQL and SQL Server; `scripts/skip-ledger.d/*.tsv`; `changelog.d/3552-s6-*.md`.
- **Not:** S5k/S5t, `docs/design/tenant-provisioning-api.md`, `plugins/tenantquota` metering changes, `cmd/cleatctl/quota.go` behaviour changes (sharing a helper is fine).

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add a skip-ledger fragment for every skipping test. Record each new assertion's red-before. No `$RANDOM` or wall-clock-dependent fixtures; deterministic data. Report any mutants run or UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback PostgreSQL/MySQL/SQL Server containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: route contract and preconditions (412/428/404/400), atomic conditional write per dialect, provision reach + creator rule + negative rows, backendkit methods, docs, and that S5k/S5t are absent.

## Other

- `Refs #3552` on its own line; READY PR; body with case matrix, Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.

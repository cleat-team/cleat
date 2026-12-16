cleat#3552 S6: admin quota GET/PUT routes with ETag preconditions, backendkit methods, provision reach (D-C allow)

## Why this task exists

Slice S6 of `docs/design/tenant-provisioning-api.md` §5 Q4 ("Quotas: the gap"), §9 D-C and §10 S6. Quota rows are settable today only by `cleatctl quota` writing the database directly (`cmd/cleatctl/quota.go`). S6 adds the HTTP admin routes and backendkit methods. Owner decision D-C (2026-12-16): **allow** — a provision-scoped key may set and read quotas on tenants its principal created, with the same creator rule as D54 (suspend).

## For this task (design §5 Q4 "Quotas: the gap", §10 S6 row)

Implement S6 as the design states:
- `GET /api/admin/tenants/{tenant}/quotas/{resource}`: returns the quota row (`limit_count`, `window_seconds`, `enforce`) and an `ETag` derived from `updated_at` (HTTP `ETag` response header), or `404` when no row exists.
- `PUT /api/admin/tenants/{tenant}/quotas/{resource}`: carries the full row; must carry `If-None-Match: *` for a first create (`412` if a row exists) or `If-Match: <etag>` for an update (`412` if it moved), else `428`. The precondition must be enforced atomically against a concurrent writer (read `cmd/cleatctl/quota.go:260-295` and its MySQL microsecond caution; a write must not accept a stale ETag because a dialect's `now()` truncates). Success returns `200` with the row and its new ETag. Validate the row (integer `limit_count`, positive `window_seconds`, boolean `enforce`); malformed input is `400`.
- Provision scope (D-C allow): add both methods to `provisionMayReach`'s switch in `auth/operator_scope.go` (tail `quotas/<resource>`, canonical lower-case hyphenated id only, same exactness as the other routes), and add a scope-matrix row per method in `auth/a_scoped_operator_key_reaches_only_its_routes_test.go` (positive for creator tenant, and the negative rows the existing table uses: wrong method, uppercase/encoded/empty/name-not-id, trailing slash, wrong tail). The handler applies the creator rule as suspend does (`cmd/cleat-worker/api_admin_suspend.go:44-52`): a provision key reaches only tenants its principal created; another principal's tenant gets the `404 not found` shape suspend gives a tenant it cannot find (`api_admin_suspend.go:59-71`); admin scope reaches all.
- `cleat/backendkit`: typed methods to read and set a tenant quota over these routes with the ETag preconditions (create with `If-None-Match: *`, update with `If-Match: <etag>`) and clear precondition/conflict errors, following the key-method conventions from S3/S4.
- Docs: `docs/operations/admin-api.md` quota routes and the auth/scope matrix; error codes per §8.

Done when the design's S6 done-condition holds: the matrix shows provision scope reaching a created tenant's quota and refused (`404 not found`, the shape `cmd/cleat-worker/api_admin_suspend.go:59-71` gives a tenant it cannot find) on another principal's.

Overlap: S5k (in flight) also edits `auth/operator_scope.go` and `auth/a_scoped_operator_key_reaches_only_its_routes_test.go` to add `drop-checked`. If S6 lands after S5k, merge develop and keep both changes; record any merge resolution under Deviations. Not: S5k/S5t, design doc, `plugins/tenantquota` metering, CLI quota flags.

## Acceptance

- `Refs #3552` on its own line; READY PR; per-dialect tests run with only that DSN and skips read; skip-ledger fragments for every skipping test; each new assertion red-before; PR body with case matrix (all three dialects), Deviations (or none), Not done, unrun mutants UNMEASURED with reason; changelog fragment `changelog.d/3552-s6-*.md`; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.

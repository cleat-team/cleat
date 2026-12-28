cleat#3552 S5e: key incarnation, guarded schedule routes, cancel-guarded's incarnation, listing header

serial-after: cleat-3552-s5c-1-guarded-cancel

Real serial hold: this task edits `auth/tenant_store.go`, `auth/middleware.go`, `cmd/cleat-worker/server.go`, `routes_core.go` and `routes_workflows.go`, which S5c-2a (`cleat-3552-s5c-2a-incarnation-read-side`) and S5c-1 (`cleat-3552-s5c-1-guarded-cancel`) touch or the open PRs on them may edit; dispatch only after both have merged, with no open PR or in-flight task overlapping the files below. Re-run preflight at dispatch.

## Scope

- The key's incarnation (`IncarnationResolver`, `resolveAPIKeyStmt` join, `Ia` on the context, `X-Cleat-Tenant-Incarnation` on `GET /api/keys` and guarded routes); `admin.lock_tenant_incarnation()` in new PG/MS migrations (PG 036 / MS 051 at drafting; re-list at dispatch).
- The two `set-enabled-guarded` routes (core and plugin), three-way compare, `403 incarnation_unauthenticated`, `400`, `404`, `409 incarnation_moved`, `501 incarnation_lock_unavailable`, MySQL `501`, co-location by database identity.
- `cancel-guarded`'s required `incarnation` and lock-function swap.
- The `X-Cleat-Schedules-Guarded: true` listing header on a `200` when wiring, complete enumeration and D-I's gate all hold (the gate's first production caller); never on MySQL/legacy/unverified/partial.
- Cases (o6)–(o9), the never-marks legs and the named mutations, each skippable test with its skip-ledger fragment; docs, OpenAPI, wire tests; the statement's cost stated (UNMEASURED).
- State MEASURED vs UNMEASURED per claim.

**Not:** S5c-2a, S5c-1, S5c-2b, S5 (helpers and back-out legs), S5p, S8.

## Files

`auth/tenant_store.go`, `auth/middleware.go`, `auth/context.go` (or the file holding the context keys, name it), `migrations/postgres/036_a_lock_tenant_incarnation.sql`, `migrations/mssql/051_a_lock_tenant_incarnation.sql`, `cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/routes_workflows.go`, `cmd/cleat-worker/server.go`, `cmd/cleat-worker/api_keys.go`, `cmd/cleat-worker/schedule_coverage_admission.go`, `cmd/cleat-worker/schedule_coverage_startup.go`, `cmd/cleat-worker/main.go`, `cmd/cleat-worker/auth_chain.go` (test hook only), `cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/wire_workflows.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, `docs/reference/openapi.md`, `docs/operations/admin-api.md`, `plugins/scheduler/routes.go`, `plugins/scheduler/plugin.go`, the new auth, cleat-worker and scheduler tests, `changelog.d/5143-s5e-incarnation-guarded-routes.md`. Anything else it needs (the plugin env or host-call surface for the lock function, a skip-ledger fragment), name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (`CLEAT_TEST_POSTGRES`, `CLEAT_TEST_MSSQL`, `CLEAT_TEST_MYSQL`; one ephemeral container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path) as the worker's runtime role; read the skips; add the skip-ledger fragments before the first push; the targeted `auth`, `cmd/cleat-worker` and `plugins/scheduler` tests, the migration chain tests, the OpenAPI/route-inventory tests, the repo's tree-scanning guards, `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-3552-s5e-guarded-schedule-routes-header`; merge is by the agent; never merge on red.

cleat#5297: drain and retention/sweep operator-only; admin health own detail only

serial-after: cleat-3552-s5e-guarded-schedule-routes-header

Real serial hold: this task edits `cmd/cleat-worker/server.go` and `docs/operations/admin-api.md`, which the in-flight S5c-1 (`cleat-3552-s5c-1-guarded-cancel`) and queued S5c-2b (`cleat-3552-s5c-2b-drained-suspend-drop-resume`) edit; dispatch only after both have merged, with no open PR or in-flight task overlapping the files below. Re-run preflight at dispatch.

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- `POST /api/admin/drain` and `POST /api/admin/retention/sweep` require an operator credential even with `--enable-admin-api` (tenant keys refused, nothing written); admin health/capabilities return only the caller's own detail for a tenant key; comment on `adminAPIOnly` updated; docs/operations/admin-api.md; tests and the route-inventory/OpenAPI/wire tests.
- State MEASURED vs UNMEASURED per claim.

**Not:** provision/suspend/drop/quota operator rules, drain semantics, the mount rule, E2/E3/E4.

## Files

`cmd/cleat-worker/app.go`, `cmd/cleat-worker/server.go`, `cmd/cleat-worker/api_admin.go`, `cmd/cleat-worker/api_admin_provision.go`, `cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/route_inventory_test.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `docs/reference/openapi.md`, `docs/operations/admin-api.md`, `auth/operator_middleware.go`, `auth/operator_scope.go`, the new and existing worker/auth tests, `changelog.d/5297-drain-operator-only.md`. Anything else it needs (a script inside this repo that drains with a tenant key), name it in the PR body.

## Tests and safety

The targeted `cmd/cleat-worker` and `auth` tests, the route-inventory/OpenAPI tests, the repo's tree-scanning guards, `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Closes #5297` on its own line; `Refs #2267`; body Summary, Verification (each command with its result line), Deviations (or none), Not done; every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-5297-drain-operator-only`; merge is by the agent; never merge on red.

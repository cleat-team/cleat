cleat#3552 S5c-2b (+ S5d's route compares): drained tenant routes, resume-drained, recovery-key incarnation

serial-after: cleat-3552-s5c-2a-incarnation-read-side

Real serial hold: this task edits `auth/tenant_drop.go`, `auth/tenant_suspend.go`, `auth/operator_scope.go`, `auth/tenant_recovery_key.go`, `cmd/cleat-worker/api_admin_drop.go`, `api_admin_suspend.go`, `routes_core.go` and `wire_core.go`, which S5c-2a and S5c-1 touch or the open PRs on them may edit; dispatch only after both `cleat-3552-s5c-2a-incarnation-read-side` and `cleat-3552-s5c-1-guarded-cancel` have merged, with no open PR or in-flight task overlapping the files below. Re-run preflight at dispatch.

## Scope

- The three drained routes (`suspend-drained`, `drop-drained`, `resume-drained`) in the tenant tail, `checkDrained(locked, req, now, requireFence bool)` and its check order (steps 3–7), every reply `guarded: true`, strict decode, MySQL `501`, `provisionMayReach` edits and the gate matrix rows.
- S5d's route compares and no-row tombstone fence compare, folded here (its columns and bump are S5c-2a's).
- `recovery-key`'s optional `incarnation`, `cleatctl resume-drained`, `docs/operations/admin-api.md`, OpenAPI and wire tests.
- Tests (g), (g2), (h), (i), (i2), (j), (k), (k2), (m), (n), (o2)–(o5), S5d (b), (d), (f), (g), (h), (i), (j), the verb leg and the named mutants, on PostgreSQL and SQL Server with restricted roles, MySQL 501.
- State MEASURED vs UNMEASURED per claim.

**Not:** S5c-2a schema/bump/drop-plan fields, S5c-1 cancel-guarded, S5e, S5, plain `/resume` body, `/suspend`, `/cancel`.

## Files

`cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/api_admin_suspend.go`, `cmd/cleat-worker/api_admin_drop.go`, `cmd/cleat-worker/api_admin_recovery_key.go`, `cmd/cleat-worker/api_admin.go`, `cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/wire_core_test.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, `docs/reference/openapi.md`, `docs/operations/admin-api.md`, `auth/tenant_drop.go`, `auth/tenant_suspend.go`, `auth/tenant_store.go`, `auth/tenant_recovery_key.go`, `auth/operator_scope.go`, `auth/a_scoped_operator_key_reaches_only_its_routes_test.go`, `cmd/cleatctl/tenant_resume_drained.go`, `cmd/cleatctl/tenant_provision.go` (command registration only if shared, name it), `changelog.d/5143-s5c-2b-drained-routes.md`, and the new HTTP/route tests (`cmd/cleat-worker/a_drained_tenant_route_*_test.go`, `auth/a_drained_*_test.go`). Anything else it needs (a skip-ledger fragment if a new skip is unavoidable, a cleatctl args file), name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (`CLEAT_TEST_POSTGRES`, `CLEAT_TEST_MSSQL`, `CLEAT_TEST_MYSQL`; one ephemeral container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path) as the worker's runtime role; read the skips; add a skip-ledger fragment before the first push only if a new skip is unavoidable; the targeted `auth`, `cmd/cleat-worker` and `cmd/cleatctl` tests, the OpenAPI/route-inventory tests, the repo's tree-scanning guards, `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-3552-s5c-2b-drained-suspend-drop-resume`; merge is by the agent; never merge on red.

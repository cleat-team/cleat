cleat#3552 S5c-2a: drain fence column, bump rule and drop-plan's now/fence

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- The rest of S5c-2a after S5k (incarnation is merged at PG 032 / MS 047): the drain_fence sequence and columns (PG 035 / MS 050, re-list at dispatch), S5d's bump rule on every write of `suspended = false` (PG CASE/nextval and MS DECLARE @f + OUTPUT form; never NEXT VALUE FOR inside CASE), drop-plan's `now` (database clock) and `fence`, and no route.
- Tests on PostgreSQL and SQL Server with restricted roles: (l), S5d (a), (c), (c2), (e), and the upgrade test; mutants the design names.
- State MEASURED vs UNMEASURED per claim.

**Not:** S5c-1, S5c-2b, S5d's compares in routes, S5e, S5, MySQL columns/statements, rebuilding S5k's incarnation.

## Files

`migrations/postgres/035_a_tenant_has_a_drain_fence.sql`, `migrations/mssql/050_a_tenant_has_a_drain_fence.sql`, `auth/tenant_store.go`, `auth/tenant_suspend.go`, `auth/tenant_drop_plan.go`, `internal/tenantdrop/plan.go`, `cmd/cleat-worker/api_admin_drop_plan.go`, `cmd/cleat-worker/api_admin_provision.go`, `cmd/cleat-worker/main.go`, `cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/wire_core_test.go`, `cmd/cleatctl/suspendtenant.go`, `docs/operations/admin-api.md`, the new upgrade test `auth/a_tenant_drain_fence_survives_upgrade_test.go`, the auth and cleat-worker drop-plan tests, `changelog.d/5143-s5c-2a-drain-fence.md`. Anything else it needs (the plugin env interface if the signature changes, a skip-ledger fragment if a new skip is unavoidable), name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (`CLEAT_TEST_POSTGRES`, `CLEAT_TEST_MSSQL`; one ephemeral container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path) as the worker's runtime role; read the skips; add a skip-ledger fragment before the first push only if a new skip is unavoidable; the migration chain tests; the targeted `auth`, `internal/tenantdrop` and `cmd/cleat-worker` tests; the repo's tree-scanning guards; `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-3552-s5c-2a-incarnation-read-side`; merge is by the agent; never merge on red.

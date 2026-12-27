cleat#3552 S5c-1: the guarded cancel route POST /api/workflows/{id}/cancel-guarded

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Scope

- The route `POST /api/workflows/{id}/cancel-guarded`: predicate on both cancel forms on all three stores (and sharded forwarding), tenant-key auth, body `CancelRequest`, `guarded: true` on every reply, `409 defer_phase_in_progress` / `409 state_conflict` / `409 tenant_suspended` / 200 / 404, continued-run forwarding with the guard on the target; tenant row lock then run predicate in one transaction; `/cancel` untouched; route inventory, OpenAPI, wire test.
- Cases (a)–(f) on PostgreSQL and SQL Server with restricted roles, plus the mixed-worker and wildcard-segment tests; mutants as named.
- State MEASURED vs UNMEASURED per claim.

**Not:** S5c-2a, S5c-2b, S5e (`incarnation`, lock function, schedule routes, listing header), S5, `/cancel` changes.

## Files

`cmd/cleat-worker/routes_workflows.go`, `cmd/cleat-worker/server.go`, `cmd/cleat-worker/wire_workflows.go`, `cmd/cleat-worker/wire_workflows_test.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, `docs/reference/openapi.md`, `engine/errors.go`, `engine/store_interface.go`, `engine/db.go`, `engine/store_signals.go`, `engine/mysql_ops.go`, `engine/mysql_store.go`, `engine/mssql_operations.go`, `engine/mssql_lifecycle.go`, `engine/sharded_store.go`, `engine/tenant_list.go`, the engine cancel tests, `changelog.d/5143-s5c-1-guarded-cancel.md`. Anything else it needs (a new engine file, a skip-ledger fragment if a new skip is unavoidable), name it in the PR body.

## Tests and safety

Run per dialect with only that dialect's DSN (`CLEAT_TEST_POSTGRES`, `CLEAT_TEST_MSSQL`, `CLEAT_TEST_MYSQL`; one ephemeral container at a time, `-p 127.0.0.1::…`, removed with `docker rm -f -v` on every exit path) as the worker's runtime role; read the skips; add a skip-ledger fragment before the first push only if a new skip is unavoidable; the targeted `engine` and `cmd/cleat-worker` tests, the OpenAPI/route-inventory tests, the repo's tree-scanning guards, `gofmt -l` on touched files, `go vet ./...`, `go build ./...`. Mutants where practical, red before and restored. State the containers created and that each is gone. Shared machine rules: never `go clean -cache`/`-modcache` or prune; kill only a PID you started; never delete files this task did not create; never print or copy a credential; check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

## PR

READY; `Refs #3552` and `Refs #5143` on their own lines; `Closes nothing.`; body Summary, Verification (each command with its result line), Deviations (or none), Not done, containers created (or none); every `file:line` cite must exist at the pushed head; commits end with trailers contiguous and last; branch `feature/cleat-3552-s5c-1-guarded-cancel`; merge is by the agent; never merge on red.

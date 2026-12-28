# CONTRACT: cleat#3552 S5e-3: `cancel-guarded` carries `incarnation`, and its first lock is the lock function

**Parent:** cleat-3552-s5e-guarded-schedule-routes-header

Branch `feature/cleat-3552-s5e3-cancel-guarded-incarnation`. Changelog fragment `changelog.d/5143-s5e3-cancel-guarded-incarnation.md`.

Read first: `docs/design/tenant-provisioning-api.md` step 0's *guarded-write route contract* (around 856-880) and §8's `cancel-guarded` sentence (around 3124-3126). Read `cmd/cleat-worker/server.go:2145-2205` (`handleCancelGuarded`, S5c-1) and `engine/store_interface.go:1015-1036` (`GuardedSettleStore`).

**Consumes:**
- From `cleat-3552-s5e1-key-incarnation`: the context accessor, `setTenantIncarnationHeader`, `admin.lock_tenant_incarnation()` and the hold harness.
- From `cleat-3552-s5e2-guarded-schedule-routes`:
  - `engine.ErrIncarnationMoved` and `engine.ErrIncarnationLockUnavailable`
  - `pgLockTenantIncarnation` and `mssqlLockTenantIncarnation` (`engine/tenant_incarnation_lock.go`)
  - `guardIncarnation`
  - the core co-location verdict field on `apiServer`
  - the counting store decorators in its tests

## What this child delivers

1. **The request body.** A new `CancelGuardedRequest{Reason string; Preemptive bool; Incarnation *int64}` in `cmd/cleat-worker/wire_workflows.go`. It is strictly decoded, so an unknown field or an absent `incarnation` is `400` and nothing is written. `CancelRequest` (`wire_workflows.go:264`) and `/cancel` are unchanged.
2. **Order in `handleCancelGuarded`.** Every reply still goes through `guardedReplyWriter`, so every reply carries `guarded: true` and, when an incarnation is present, the header.
   1. MySQL → `501` guarded, before the prelude (D41: "MySQL answers 501 before all of it").
   2. Core verdict false (sharded) → `501 {"detail":"incarnation_lock_unavailable"}`, before any lock call. This is a **behaviour change for sharded workers**, which S5c-1 serves today: the run's shard can hold its own `admin.tenants` (`engine/sharded_store.go:136-141`), so the lock cannot be proven authoritative (design, step 1, *"Where the authoritative row may be in another database"*). The PR lists it under **Deviations**, because TASK.md §4 names only `400`/`403`/`409`/MySQL `501`.
   3. Today's prelude (`callerOwnsTarget`, `refuseIfInternalRun`), unchanged, so a foreign run and an internal run still answer the same `404`.
   4. Strict decode.
   5. `guardIncarnation` → `403`/`409` with no store call.
   6. The store call with the incarnation.
   - New error arms: `ErrIncarnationMoved` → `409 incarnation_moved`; `ErrIncarnationLockUnavailable` → `501 incarnation_lock_unavailable`. The existing arms (`tenant_suspended`, `defer_phase_in_progress`, `404`, `handleAdminOpError`) are unchanged.
3. **The engine interface.** Both `GuardedSettleStore` methods gain `incarnation int64`, an explicit parameter and not a context value. All four implementations and every test double are updated. In the PostgreSQL guarded paths (`engine/db.go:2192`, `engine/store_signals.go:49`) and the SQL Server ones (`engine/mssql_lifecycle.go:1577`, `engine/mssql_operations.go:537`), the first statement becomes the S5e-2 lock helper:
   - no row, or `Il ≠ incarnation` → `ErrIncarnationMoved`, before any run row is touched;
   - otherwise, today's suspended read and tombstone read run under the lock now held, with the same answers. `pgLockTenantSuspended` and `mssqlLockTenantSuspended` (`engine/tenant_list.go:197`, `:218`) are reduced to those reads, or deleted if nothing else calls them; READ at `f89cb422a`, the four guarded sites are their only callers.
   - Lock order stays tenant row, then run rows. Update the interface's doc comment (`store_interface.go:1015-1025`) in the same PR, in the past tense where it explains the change.
   - `ShardedStore` forwards the value. `MySQLStore` is never reached through the route and returns `ErrAdminOpNotImplemented` if called with a guard.
4. **Docs:** `docs/operations/admin-api.md`'s `cancel-guarded` section (the body, the new refusals, the header, the sharded `501`), the OpenAPI request schema, and the wire tests.

## Tests (PostgreSQL and SQL Server, restricted roles; MySQL leg for the `501`)

| case | assertion |
|---|---|
| (o6) held | the harness holds `I1`'s key with body `{reason, preemptive, incarnation: I1}` (preemptive true and false). T is dropped, its tombstone cleared, the id recreated as `I2` with a `running` run of the same id. On release: `409 incarnation_moved` with `guarded`. `I2`'s run status and `generation` are read from the database before the reply, and are unchanged |
| (o6) no reuse | the same release → `200` |
| strict | no `incarnation`, or an unknown field → `400`, the run unchanged |
| earlier key | `I1`'s key with body `I2` after the reuse → `409`, zero store calls (counting decorator) |
| no `Ia` | a resolver double, and each real engine store as `GrantResolver` → `403 incarnation_unauthenticated`, zero store calls |
| MySQL, sharded | `501` guarded (MySQL without `detail`; sharded with `incarnation_lock_unavailable`), zero store calls |
| S5c-1 regressions | the existing `cancel-guarded` tests now send `incarnation` and stay green: `tenant_suspended`, `defer_phase_in_progress`, the indistinguishable `404`s, and `guarded` on every reply |
| S5c-1 MySQL and sharded tests | the S5c-1 tests that expected MySQL or sharded `cancel-guarded` to be served (`refuseIfSuspendedElsewhere` legs included) are rewritten to the new `501`s. Each one is listed in the PR, and none is deleted silently |

Mutations:
- Remove the early `Ia ≠ body` check → *earlier key* red, store called.
- Keep the old `pgLockTenantSuspended` lock with no compare → *held* red with `200`.
- Compare only the body with the locked row → *earlier key* red.
- Take the lock after the run-row lock → state whether any test reddens; a finding if none does.

## Files

`cmd/cleat-worker/server.go` (`handleCancelGuarded` only), `cmd/cleat-worker/routes_workflows.go` (the op's request schema), `cmd/cleat-worker/wire_workflows.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, the `cancel-guarded` tests in `cmd/cleat-worker`, `engine/store_interface.go`, `engine/db.go`, `engine/store_signals.go`, `engine/mssql_lifecycle.go`, `engine/mssql_operations.go`, `engine/sharded_store.go`, `engine/mysql_ops.go` (its guarded methods, around `:2321`), `engine/tenant_list.go`, the engine guarded-cancel tests and doubles, `docs/operations/admin-api.md` (the `cancel-guarded` section only), new `scripts/skip-ledger.d/*.tsv`, and the fragment.

## Coupling

- `cleat-3552-s5e2-guarded-schedule-routes`: TIGHT, consumed (edge).
- `cleat-3552-s5e1-key-incarnation`: TIGHT, consumed (edge).
- `cleat-3552-s5e4-schedules-guarded-header`: MEDIUM. Both edit `cmd/cleat-worker/server.go` and `docs/operations/admin-api.md`, but in disjoint places: this child `handleCancelGuarded` and the `cancel-guarded` section; S5e-4 `handleScheduleList` and the listing sections. Neither edits the other's function or section, so they run side by side, and whichever merges second rebases. `engine/db.go` is edited here at the guarded cancel (around `:2192`) and not by S5e-4.

## Not in this child

The schedule routes (S5e-2), the listing header (S5e-4), the helper's `CancelGuardedOptions.Incarnation` (S5), and gate admission of the cancel (see S5e-2's *Not in this child*).

## Rules every child of this DAG follows

- **Base and preflight.** Branch from `origin/develop`. Before building, re-list `migrations/postgres` and `migrations/mssql` (MEASURED 2026-12-28 at `f89cb422a`: last are PG `035_a_tenant_has_a_drain_fence.sql`, MS `050_a_tenant_has_a_drain_fence.sql`) and the open PRs (MEASURED 2026-12-28, `gh pr list --state open`: none touches this DAG's files). Every `file:line` below was READ at `f89cb422a`; re-locate before citing, and every cite in the PR must exist at the pushed head. The design's own cites have drifted (it says `main.go:1822` for the `auth.TenantStore` wiring; it is `main.go:1915` at `f89cb422a`).
- **Tests per dialect, as the runtime role.** One ephemeral container at a time (`-p 127.0.0.1::<port>`, read the port back, name suffixed `$CLEW_SESSION`, removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` and free disk first). Run each dialect with only that dialect's `CLEAT_TEST_*` DSN set. Connect as `cleat_app` on PostgreSQL and on SQL Server as a login whose user is in `cleat_app_role` and nothing else. Hand-SQL setup may use the owner if it says so. Read the skip NAMES with `go test -json` (CLAUDE.md, *Is this result real?*). Count package-level fails as well as test fails. Use `-p 1` across database-backed packages.
- **Skip-ledger.** Every test that can skip in a CI job gets its own `scripts/skip-ledger.d/<test-name>.tsv`, naming only its dialect, in the same commit and before the first push.
- **Mutations.** For every guard: break the code, see the named test go red FOR THE STATED REASON (not a compile error), restore, check the restore by content (`git diff` against the commit), run it green again. The PR gives each mutation, the test that went red and why. A mutation that no test turns red is reported as a finding.
- **Gates.** `gofmt -l` on touched files. Build and vet every module (CLAUDE.md, the `git ls-files '*go.mod'` loop). Run the targeted packages' tests, the migration chain tests, the OpenAPI/route-inventory/wire tests, and the repo's tree-scanning guards that Lint runs (`scripts/check-doc-consistency.sh`, the dead-exports guard, `scripts/check-skip-budget.sh`, `scripts/check-changelog-fragments.py`). Run `make wasmtime-archive` once per worktree. Build with CGO on.
- **Fail closed.** Each child's PR, merged alone on top of its parents, leaves every route either answering as before or refusing (`403`/`409`/`501`, nothing written). No drain becomes possible earlier than the design allows. None of the four touches the drained routes (S5c-2b). Reverting the four in reverse order restores the pre-S5e tree, which is the design's "revertable apart from the drained routes" property (`docs/design/tenant-provisioning-api.md` §10 S5e entry).
- **Labels.** Mark each claim MEASURED (with the date and the command), READ (`file:line`) or UNMEASURED (with what would measure it).
- **PR.** READY. `Refs #3552` and `Refs #5143` each on its own line. `Closes nothing.` The body has Summary, Verification (each command with its result line, per-dialect DSN runs, skips read), Deviations (or none), Not done, and Containers created (or none, and that each is gone). Add the `changelog.d/` fragment named below. Commits end with `Signed-off-by:` and the attribution trailer, contiguous and last. This agent clone has no hooks, so sign off by hand. The agent merges the PR, never on red. Shared machine: never `go clean -cache`/`-modcache` or prune; kill only PIDs you started; never print a credential.

# CONTRACT: cleat#3552 S5e-2: the two `set-enabled-guarded` schedule routes, co-location by database identity

**Parent:** cleat-3552-s5e-guarded-schedule-routes-header

Branch `feature/cleat-3552-s5e2-guarded-schedule-routes`. Changelog fragment `changelog.d/5143-s5e2-guarded-schedule-routes.md`.

Read first: `docs/design/tenant-provisioning-api.md` step 0's *guarded-write route contract* (around 856-880), step 1's *"The guarded schedule route (S5e)"* through *"Core: an optional GuardedScheduleStore"* (around 908-975), §8's `set-enabled-guarded` row (around 3117-3126), and §10's (o6) and (o9) (around 3430-3487).

**Consumes from `cleat-3552-s5e1-key-incarnation`:**
- `auth.TenantIncarnationFromContext`
- `setTenantIncarnationHeader` (`cmd/cleat-worker/guarded_incarnation.go`)
- `admin.lock_tenant_incarnation()` (PG function, MS `OUTPUT` procedure)
- the held-after-authentication harness (`cmd/cleat-worker/guarded_hold_harness_test.go`)

## What this child delivers (and S5e-3 / S5e-4 consume)

1. **Engine, new file `engine/tenant_incarnation_lock.go`:**
   - Exported sentinels `ErrIncarnationMoved` and `ErrIncarnationLockUnavailable`.
   - Unexported `pgLockTenantIncarnation(ctx, tx *sql.Tx) (inc int64, ok bool, err error)` and `mssqlLockTenantIncarnation(ctx, tx)`. They call the function or procedure inside `tx`. A NULL result is `ok=false`. PG `42883`/`42P01` and MS 2812/208 map to `ErrIncarnationLockUnavailable`, matched by SQLSTATE or error number and never by driver text. Any other error is wrapped.
   - S5e-3 calls these two helpers. They must take no tenant argument: the transaction's RLS context names the tenant.
2. **Engine `GuardedScheduleStore`**, an optional interface beside `GuardedSettleStore` (`engine/store_interface.go:1026`): `SetScheduleEnabledGuarded(ctx, name string, enabled bool, incarnation int64) error`.
   - **Only `PostgresStore` and `MSSQLStore` implement it.** `ShardedStore` and `MySQLStore` do not.
   - One transaction (PG `beginTxWithRLS`, as `SetScheduleEnabled` at `engine/db.go:1094`; MS as `engine/mssql_schedules.go:163`), in this order:
     1. the lock helper;
     2. no row, or `Il ≠ incarnation` → `ErrIncarnationMoved`, rolled back;
     3. existence read in the same transaction (the existence read `SetScheduleEnabled` already makes before its `ErrScheduleNotFound`, `engine/db.go:1094-1111`) → `ErrScheduleNotFound`;
     4. `SetScheduleEnabled`'s own `UPDATE` (statement unchanged);
     5. commit.
   - The unguarded `SetScheduleEnabled` is unchanged.
3. **Worker prelude** in `cmd/cleat-worker/guarded_incarnation.go`: `(s *apiServer) guardIncarnation(w, r, requested int64) (int64, bool)`.
   - No incarnation on the context → `403 GuardedErrorWire{Detail:"incarnation_unauthenticated"}` (`wire_workflows.go:190`).
   - `Ia ≠ requested` → `409 {"detail":"incarnation_moved"}`.
   - Both refusals come before any store call or transaction.
   - S5e-3 reuses it.
4. **Co-location verdicts, decided once at startup in `main.go`, by database identity, never by handle equality or by the function's presence:**
   - **core:** the store is not a `*engine.ShardedStore`, it implements `GuardedScheduleStore`, and the dialect is not MySQL. The core store and `auth.TenantStore` share `db` (`main.go:1915`). Held as an `apiServer` field (for example `guardedLockColocated bool`). S5e-3 and S5e-4 read it.
   - **plugin:** the identity of the plugin runtime pool equals the identity of `db`.
     - PostgreSQL: reuse `probeDatabaseIdentity` (`cmd/cleat-worker/plugin_db.go:114`): cluster `system_identifier` plus database OID.
     - SQL Server: a new probe of the server name plus `DB_ID()`.
     - A probe error → false, logged, fail closed.
     - With no `--plugin-db` the pool is a separate `*sql.DB` on the engine DSN (`main.go:1429`, `cmp.Or(configuredPluginDSN, dbDSN)`), so identity matches and the route is served. With `--plugin-db`, `comparePluginDatabaseIdentity` (`plugin_db.go:144-155`) already requires a distinct database, so the route answers `501`.
     - **UNMEASURED: whether `cleat_app` may call `pg_control_system()`.** It is measured as the runtime role. If it is denied, the verdict is false on every default PostgreSQL deployment and (o9)(iv) goes red, so the PR says how the identity was read.
   - The plugin learns its verdict from a new **`plugin.Environment` field** (for example `GuardedWriteLockColocated bool`). Its zero value is false, which means answer `501`, so any host that does not set it (an embedding) fails closed. Add it to the `type Environment struct` block in `docs/contributor/plugins/plugin-developer-guide.md` (`plugin/environment_doc_drift_test.go`). Set it in `pluginEnv` (`main.go:1946`).
5. **The core route** `POST /api/schedules/{name}/set-enabled-guarded`: one more op in `schedulesSubtreeRoute` (`cmd/cleat-worker/routes_core.go:288-330`), handler `handleSetScheduleEnabledGuarded`. Every reply goes through `guardedReplyWriter` (`server.go:2211`), so every reply carries `"guarded": true`, and `setTenantIncarnationHeader` runs when an incarnation is present. Order:
   1. MySQL → `501` guarded (no `detail`; D41). The MySQL test is the worker's dialect or `engine.NoTenantSuspensionMarker`; name it in the PR.
   2. Core verdict false (sharded) → `501 {"detail":"incarnation_lock_unavailable"}`, before any decode, lock, read or write.
   3. Strict decode of `{"enabled": bool, "incarnation": int64}`. Both are required; a pointer field absent or an unknown field → `400`, nothing written.
   4. `guardIncarnation`.
   5. `SetScheduleEnabledGuarded`. `ErrIncarnationMoved` → `409 incarnation_moved`. `ErrIncarnationLockUnavailable` → `501 incarnation_lock_unavailable`. `ErrScheduleNotFound` → `404`. Success → `200`.
   - It **never falls back** to the unguarded write.
6. **The plugin route** `POST /schedules/{id}/set-enabled-guarded`, a `HandleFunc` beside `/trigger` (`plugins/scheduler/routes.go:25`). The same order with the plugin's own verdict and `p.dialect` (`plugin.go:61`). It writes `guarded: true` and the header itself, because the plugin cannot use the worker's writer. Then:
   1. Open a transaction with `p.db.Begin` (tenant set by `setTenantOnTx`, `engine/plugindb_tenant.go:224-235`).
   2. Lock: PG `SELECT admin.lock_tenant_incarnation()`; MS a batch that declares the output variable, `EXEC`s the procedure and `SELECT`s it. `42883`/2812 → `501`.
   3. Compare → `409`.
   4. Existence read (`routes.go:244-250` shape) → `404`.
   5. The `enabled` and `next_run_at` arms of `handleUpdate` (`routes.go:262-275`, `:305-317`) → commit → `200`.
7. **Docs:** a `docs/operations/admin-api.md` section for both routes with the full reply table, including the older worker's unguarded `404`. Add the OpenAPI ops through the route table, the wire schemas, and the route-inventory rows. The plugin route goes wherever the scheduler's routes are documented.

## Tests (PostgreSQL and SQL Server, restricted roles; plus a MySQL leg for the `501`)

| case | assertion |
|---|---|
| (o6) held | the harness holds `I1`'s key with body `I1` on core and plugin, `enabled` true and false. T is dropped, its tombstone cleared, the id recreated as `I2` with a same-name core schedule and a same-id plugin schedule. On release: `409 incarnation_moved` with `guarded`. `I2`'s schedules are read from the database **before** the reply is read, and are unchanged |
| (o6) no reuse | the same release → `200`, the write landed |
| (o6) strict | an unknown field or a missing `incarnation`/`enabled` → `400`, nothing written |
| (o6) older worker | a router without the op, and the plugin mux without the path → the unguarded `404`, zero store calls (counting decorator) |
| (o6) held drop | a session holding the drop's lock (`auth/tenant_drop.go:166`/`:174`), then deleting and recreating, makes the guarded request wait. After commit → `409` |
| (o6) known-positive | today's `POST …/enable`, held the same way, answers `200` and `I2`'s schedule is enabled |
| (o6) earlier key | `I1`'s key with body `I2`, released after the reuse → `409` with **zero transactions** (counting `GuardedScheduleStore` decorator; counting `PluginDB.Begin`), `I2` unchanged |
| (o6) no `Ia` | a resolver double, and each real engine store as `GrantResolver` → `403 incarnation_unauthenticated`, zero store calls |
| (o9)(i) | plugin pool on another database that holds the function and a matching `admin.tenants` row → `501 incarnation_lock_unavailable`, `guarded`, zero writes |
| (o9)(ii) | core behind a two-shard `ShardedStore`, each shard holding the function and a matching row → `501`, zero writes on every shard |
| co-located, no row | function present, no tenant row → `409 incarnation_moved` |
| (o9)(iii) | co-located with the function absent, by a fake injecting `42883`/2812 or a scratch database without it → `501`, zero writes |
| (o9)(iv) | the default configuration (separate `*sql.DB` on the engine DSN) → `200`, write landed |
| MySQL | both routes → `501` guarded, zero store calls |

Mutations:
- Decide co-location from the function's presence → (i) and (ii) red.
- Map the absent function to `409` → (iii) red. This is asserted at the route; the helper's `ErrIncarnationConflict` leg is S5's.
- Fall back to the unguarded write on `42883` → (iii) shows a row written, red.
- Compare handle equality → (iv) red with `501`.
- Remove the early `Ia ≠ body` check → *earlier key* red, transaction count non-zero.
- Compare only `Ia` with the body (no locked compare) → *held* red.
- Compare only the body with the locked row → *earlier key* red with `200`.

## Files

New `engine/tenant_incarnation_lock.go`, `engine/store_interface.go`, `engine/db.go`, `engine/mssql_schedules.go`, new engine tests, `cmd/cleat-worker/guarded_incarnation.go`, `cmd/cleat-worker/routes_core.go`, `cmd/cleat-worker/server.go` (the new handler and the verdict field only), `cmd/cleat-worker/main.go` (the verdicts and `pluginEnv`), `cmd/cleat-worker/plugin_db.go` (the MS identity probe), `cmd/cleat-worker/wire_core.go`, `cmd/cleat-worker/openapi.go`, `cmd/cleat-worker/openapi_components.go`, `cmd/cleat-worker/route_inventory_test.go`, new `cmd/cleat-worker` tests, `plugin/plugin.go` (the Environment field), `docs/contributor/plugins/plugin-developer-guide.md`, `plugins/scheduler/routes.go`, new scheduler tests, `docs/operations/admin-api.md` (the new section), `docs/reference/openapi.md` (only if it enumerates routes), new `scripts/skip-ledger.d/*.tsv`, and the fragment.

## Coupling

- `cleat-3552-s5e1-key-incarnation`: TIGHT, consumed (edge).
- `cleat-3552-s5e3-cancel-guarded-incarnation`: TIGHT. It consumes this child's engine sentinels, lock helpers, prelude, core verdict and the counting decorators (edge).
- `cleat-3552-s5e4-schedules-guarded-header`: TIGHT. It consumes both verdicts and the Environment pattern (edge).

## Not in this child

`cancel-guarded` (S5e-3), the listing header (S5e-4), the helper and its back-out legs (S5), and generation-bound admission of guarded writes through D-I's gate. The routes are served on the co-location verdict alone, as TASK.md §3 states. `docs/design/schedule-coverage-guard.md:52` asks for that admission, and the parent DAG flags it to the coordinator.

## Rules every child of this DAG follows

- **Base and preflight.** Branch from `origin/develop`. Before building, re-list `migrations/postgres` and `migrations/mssql` (MEASURED 2026-12-28 at `f89cb422a`: last are PG `035_a_tenant_has_a_drain_fence.sql`, MS `050_a_tenant_has_a_drain_fence.sql`) and the open PRs (MEASURED 2026-12-28, `gh pr list --state open`: none touches this DAG's files). Every `file:line` below was READ at `f89cb422a`; re-locate before citing, and every cite in the PR must exist at the pushed head. The design's own cites have drifted (it says `main.go:1822` for the `auth.TenantStore` wiring; it is `main.go:1915` at `f89cb422a`).
- **Tests per dialect, as the runtime role.** One ephemeral container at a time (`-p 127.0.0.1::<port>`, read the port back, name suffixed `$CLEW_SESSION`, removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` and free disk first). Run each dialect with only that dialect's `CLEAT_TEST_*` DSN set. Connect as `cleat_app` on PostgreSQL and on SQL Server as a login whose user is in `cleat_app_role` and nothing else. Hand-SQL setup may use the owner if it says so. Read the skip NAMES with `go test -json` (CLAUDE.md, *Is this result real?*). Count package-level fails as well as test fails. Use `-p 1` across database-backed packages.
- **Skip-ledger.** Every test that can skip in a CI job gets its own `scripts/skip-ledger.d/<test-name>.tsv`, naming only its dialect, in the same commit and before the first push.
- **Mutations.** For every guard: break the code, see the named test go red FOR THE STATED REASON (not a compile error), restore, check the restore by content (`git diff` against the commit), run it green again. The PR gives each mutation, the test that went red and why. A mutation that no test turns red is reported as a finding.
- **Gates.** `gofmt -l` on touched files. Build and vet every module (CLAUDE.md, the `git ls-files '*go.mod'` loop). Run the targeted packages' tests, the migration chain tests, the OpenAPI/route-inventory/wire tests, and the repo's tree-scanning guards that Lint runs (`scripts/check-doc-consistency.sh`, the dead-exports guard, `scripts/check-skip-budget.sh`, `scripts/check-changelog-fragments.py`). Run `make wasmtime-archive` once per worktree. Build with CGO on.
- **Fail closed.** Each child's PR, merged alone on top of its parents, leaves every route either answering as before or refusing (`403`/`409`/`501`, nothing written). No drain becomes possible earlier than the design allows. None of the four touches the drained routes (S5c-2b). Reverting the four in reverse order restores the pre-S5e tree, which is the design's "revertable apart from the drained routes" property (`docs/design/tenant-provisioning-api.md` §10 S5e entry).
- **Labels.** Mark each claim MEASURED (with the date and the command), READ (`file:line`) or UNMEASURED (with what would measure it).
- **PR.** READY. `Refs #3552` and `Refs #5143` each on its own line. `Closes nothing.` The body has Summary, Verification (each command with its result line, per-dialect DSN runs, skips read), Deviations (or none), Not done, and Containers created (or none, and that each is gone). Add the `changelog.d/` fragment named below. Commits end with `Signed-off-by:` and the attribution trailer, contiguous and last. This agent clone has no hooks, so sign off by hand. The agent merges the PR, never on red. Shared machine: never `go clean -cache`/`-modcache` or prune; kill only PIDs you started; never print a credential.

# CONTRACT: cleat#3552 S5e-1: the key names its incarnation, and the argument-free lock function

**Parent:** cleat-3552-s5e-guarded-schedule-routes-header

Branch `feature/cleat-3552-s5e1-key-incarnation`. Changelog fragment `changelog.d/5143-s5e1-key-incarnation.md`.

Read first: `docs/design/tenant-provisioning-api.md` Q5 step −1, and step 0's *"Which key a drain writes with"* and *guarded-write route contract* (around lines 833-880). Read step 1's *"The guarded schedule route (S5e)"* through *"What argument-free guarantees"* (around 908-930). Read §10's S5e entry, (o7) and (o8) (around 3415-3462).

## What this child delivers

1. **`auth.ResolvedKey` and `auth.IncarnationResolver`** in `auth/middleware.go`, beside `GrantResolver` (`auth/middleware.go:128-132`). `ResolvedKey` carries the tenant id, key id, the four grant columns, `Incarnation int64` and `HasIncarnation bool`. It is a struct so the 7-value tuple of `ResolveAPIKeyGrant` does not widen. The interface embeds `GrantResolver` and adds `ResolveAPIKeyIncarnation(ctx, keyHash []byte) (ResolvedKey, error)`. **Only `*auth.TenantStore` implements it**, checked by a compile assertion in `auth`. The four engine stores (`PostgresStore`, `MSSQLStore`, `MySQLStore`, `ShardedStore`) are untouched and stay legacy: no incarnation.
2. **`resolveAPIKeyStmt`** (`auth/tenant_store.go:339-350`) returns the incarnation **in the same statement** as the key row:
   - PostgreSQL: `LEFT JOIN admin.tenants` on `tenant_id`, selecting `incarnation`.
   - SQL Server: the same join, with `WITH (REPEATABLEREAD)` on `admin.tenant_api_keys`.
   - MySQL: unchanged, and it reports `HasIncarnation=false` (D41).
   **Invariant: it is a LEFT JOIN**, so the set of keys that authenticate is exactly today's (same `WHERE`). A NULL incarnation means no incarnation. `ResolveAPIKeyGrant` keeps its signature and its callers, and is served from the same statement.
3. **`resolveKey`** (`auth/middleware.go:164-181`) prefers `IncarnationResolver`, then `GrantResolver`, then `KeyResolver`, as today. The middleware records the value with `auth.WithTenantIncarnation(ctx, n)` **only when `HasIncarnation`**, beside the tenant UUID. The accessor is `auth.TenantIncarnationFromContext(ctx) (int64, bool)`. The context key is unexported, beside `onBehalfGrantContextKey` (`:135`), with the same rule as `WithOnBehalfGrant` (`:137-141`): only this package's middleware sets it in production. An operator credential reaches the inner handler past the tenant layer (`cmd/cleat-worker/auth_chain.go:52`), so it carries no incarnation.
4. **`admin.lock_tenant_incarnation()`** in `migrations/postgres/036_a_lock_tenant_incarnation.sql` and `migrations/mssql/051_a_lock_tenant_incarnation.sql`. Take the next free numbers at dispatch.
   - **PostgreSQL:** a function with **no parameters** (`pg_proc.pronargs = 0`), `RETURNS bigint`, `SECURITY DEFINER`, `SET search_path = pg_catalog, admin`. It locks the row `WHERE tenant_id = cleat.assert_tenant_set()` (`migrations/postgres/001_schema.sql:2333`, which raises when the setting is unset) with `FOR UPDATE`, the drop's lock clause (`auth/tenant_drop.go:166`). It returns that row's `incarnation`, or NULL when there is no row. Then `REVOKE ALL … FROM PUBLIC` and `GRANT EXECUTE … TO cleat_app`.
   - **SQL Server:** a procedure with exactly **one parameter**, `@incarnation BIGINT OUTPUT`. The tenant is `CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER)`, and the procedure `THROW`s when it is NULL. It locks `WITH (UPDLOCK, ROWLOCK)` (`auth/tenant_drop.go:174`) and sets the output to the row's incarnation, or NULL when there is no row. `GRANT EXECUTE` to `cleat_app_role`.
   - The function's comment says that **callers open a transaction first**: the row lock lasts to the end of the caller's transaction. The design's definer rationale goes in the migration comment.
   - It has **no Go caller in this child**. S5e-2 and S5e-3 call it, and (o8) exercises it here.
   - Follow the existing migrations' batch conventions for a SQL Server procedure, and check how earlier migrations define routines.
5. **`X-Cleat-Tenant-Incarnation: <decimal>`** on `GET /api/keys` (`handleListKeys`, `cmd/cleat-worker/api_keys.go:122`) when the context carries an incarnation, and absent otherwise. It is written by a new helper `setTenantIncarnationHeader(w, r)` in a new `cmd/cleat-worker/guarded_incarnation.go`, which S5e-2 and S5e-3 reuse for every guarded reply. **The value comes from the context only, never from a read of `admin.tenants`.** Declare the response header on the `GET /api/keys` operation in the route table, so OpenAPI carries it.
6. **The held-after-authentication harness** in a new `cmd/cleat-worker/guarded_hold_harness_test.go`. It passes `composeAuthChain` (`cmd/cleat-worker/auth_chain.go:47-54`) an `inner` that signals "resolved", blocks on a channel, then calls the real router (which serves the plugin mux too). It adds no hook in the serving path. S5e-2 and S5e-3 reuse it, so it must work on both dialects.
7. **Docs.**
   - `docs/operations/admin-api.md`: the header on `GET /api/keys` (absent on MySQL, on an older worker, and under an engine store as resolver), and the lock function with its grants. With `--plugin-db`, the plugin role is not granted it, and the guarded plugin route answers `501` there (S5e-2).
   - The OpenAPI document. `docs/reference/openapi.md` only if it lists headers.
   - The PR states **the statement's cost, UNMEASURED**: one more primary-key join per authenticated request, and on SQL Server the key row's shared lock held to the statement's end, so a concurrent key `UPDATE` (`auth/tenant_keys.go:162`, `:172`) waits for it.

## Tests (PostgreSQL and SQL Server unless stated; restricted roles)

| case | assertion |
|---|---|
| (o7) plain | `GET /api/keys` with `I1`'s key returns header `I1`; `I2`'s key returns `I2` |
| (o7) held | the harness holds `I1`'s request after resolution. Meanwhile T is suspended and dropped, its tombstone cleared, the id recreated and suspended as `I2`, and a live `I2` key provisioned. On release the reply is still `I1`. On SQL Server, also assert the executed statement carries `REPEATABLEREAD` |
| (o8) catalog | PG: `pronargs = 0`, and `PUBLIC` has no `EXECUTE` (`has_function_privilege('public', …, 'EXECUTE')` false). MS: `sys.parameters` has exactly one row, `is_output = 1` |
| (o8) which row | session 1, in tenant A's context, calls the function in an open transaction. Session 2 runs the drop's lock statement without waiting (PG `NOWAIT`, MS `SET LOCK_TIMEOUT 0`): for B it gets the row, for A the lock error (PG `55P03`, MS 1222) |
| (o8) no context | the call errors, and session 2 gets both rows |
| no incarnation | behind the auth middleware, each real engine store as the resolver (`PostgresStore`, `MSSQLStore`, `ShardedStore` on its dialect's leg; `MySQLStore` on a MySQL leg): `GET /api/keys` carries no header, and a type assertion shows none satisfies `auth.IncarnationResolver`. Real stores, not fakes, so the test goes red if one starts reporting an incarnation |
| MySQL | `auth.TenantStore` on MySQL: authenticates as today, no header |
| unchanged auth | the existing `auth` and `cmd/cleat-worker` auth tests stay green on all three dialects |

Mutations (each red for the stated reason):
- Read the header from `admin.tenants` in the handler: (o7) held replies `I2`, red.
- Give the function a tenant parameter: (o8) catalog red.
- Drop the `REVOKE … FROM PUBLIC`: (o8) PUBLIC assertion red.
- An INNER JOIN in place of the LEFT JOIN: record whether any test reddens. If none does, state it as a finding, since the FK (`migrations/postgres/001_schema.sql:1632-1635`) makes a key without a tenant row unreachable.

## Files

`auth/tenant_store.go`, `auth/middleware.go`, new `auth/*_test.go`, `migrations/postgres/036_a_lock_tenant_incarnation.sql`, `migrations/mssql/051_a_lock_tenant_incarnation.sql`, the migration chain/catalog tests that enumerate routines (name them in the PR), `cmd/cleat-worker/api_keys.go`, new `cmd/cleat-worker/guarded_incarnation.go`, `cmd/cleat-worker/routes_core.go` (only the `GET /api/keys` operation's header), `cmd/cleat-worker/openapi.go` / `openapi_components.go` (a header helper if needed), `cmd/cleat-worker/route_inventory_test.go`, new `cmd/cleat-worker/guarded_hold_harness_test.go` and the keys tests, `docs/operations/admin-api.md` (the keys section and a new lock-function note), `docs/reference/openapi.md` (only if it lists headers), `scripts/skip-ledger.d/*.tsv` (new files only), and the changelog fragment.

## Coupling

- `cleat-3552-s5e2-guarded-schedule-routes`: TIGHT. It consumes this child's accessor, header helper, harness and migration. It is serialised by the edge.
- `cleat-3552-s5e3-cancel-guarded-incarnation`: TIGHT, the same things, through S5e-2. It is serialised by the edge chain.
- `cleat-3552-s5e4-schedules-guarded-header`: LOOSE. It is serialised through S5e-2.

## Risks to measure, not assume

- **RLS on `admin.tenants`.** Key resolution runs with no tenant context. If `admin.tenants` carries a policy that hides rows from `cleat_app` there, the join yields NULL for every key. Every route would then be legacy, and the tests would look like the "no incarnation" leg. (o7) run as `cleat_app` is the check. The PR says what was MEASURED.
- **The SECURITY DEFINER owner** is the migration role. The PR states which role owns it on each dialect, as MEASURED from the catalog.

## Not in this child

Any guarded route or its compare (S5e-2, S5e-3), and the listing header (S5e-4).

## Rules every child of this DAG follows

- **Base and preflight.** Branch from `origin/develop`. Before building, re-list `migrations/postgres` and `migrations/mssql` (MEASURED 2026-12-28 at `f89cb422a`: last are PG `035_a_tenant_has_a_drain_fence.sql`, MS `050_a_tenant_has_a_drain_fence.sql`) and the open PRs (MEASURED 2026-12-28, `gh pr list --state open`: none touches this DAG's files). Every `file:line` below was READ at `f89cb422a`; re-locate before citing, and every cite in the PR must exist at the pushed head. The design's own cites have drifted (it says `main.go:1822` for the `auth.TenantStore` wiring; it is `main.go:1915` at `f89cb422a`).
- **Tests per dialect, as the runtime role.** One ephemeral container at a time (`-p 127.0.0.1::<port>`, read the port back, name suffixed `$CLEW_SESSION`, removed with `docker rm -f -v` on every exit path; check `/Users/Shared/localssd/rcownie/DISK-LOW` and free disk first). Run each dialect with only that dialect's `CLEAT_TEST_*` DSN set. Connect as `cleat_app` on PostgreSQL and on SQL Server as a login whose user is in `cleat_app_role` and nothing else. Hand-SQL setup may use the owner if it says so. Read the skip NAMES with `go test -json` (CLAUDE.md, *Is this result real?*). Count package-level fails as well as test fails. Use `-p 1` across database-backed packages.
- **Skip-ledger.** Every test that can skip in a CI job gets its own `scripts/skip-ledger.d/<test-name>.tsv`, naming only its dialect, in the same commit and before the first push.
- **Mutations.** For every guard: break the code, see the named test go red FOR THE STATED REASON (not a compile error), restore, check the restore by content (`git diff` against the commit), run it green again. The PR gives each mutation, the test that went red and why. A mutation that no test turns red is reported as a finding.
- **Gates.** `gofmt -l` on touched files. Build and vet every module (CLAUDE.md, the `git ls-files '*go.mod'` loop). Run the targeted packages' tests, the migration chain tests, the OpenAPI/route-inventory/wire tests, and the repo's tree-scanning guards that Lint runs (`scripts/check-doc-consistency.sh`, the dead-exports guard, `scripts/check-skip-budget.sh`, `scripts/check-changelog-fragments.py`). Run `make wasmtime-archive` once per worktree. Build with CGO on.
- **Fail closed.** Each child's PR, merged alone on top of its parents, leaves every route either answering as before or refusing (`403`/`409`/`501`, nothing written). No drain becomes possible earlier than the design allows. None of the four touches the drained routes (S5c-2b). Reverting the four in reverse order restores the pre-S5e tree, which is the design's "revertable apart from the drained routes" property (`docs/design/tenant-provisioning-api.md` §10 S5e entry).
- **Labels.** Mark each claim MEASURED (with the date and the command), READ (`file:line`) or UNMEASURED (with what would measure it).
- **PR.** READY. `Refs #3552` and `Refs #5143` each on its own line. `Closes nothing.` The body has Summary, Verification (each command with its result line, per-dialect DSN runs, skips read), Deviations (or none), Not done, and Containers created (or none, and that each is gone). Add the `changelog.d/` fragment named below. Commits end with `Signed-off-by:` and the attribution trailer, contiguous and last. This agent clone has no hooks, so sign off by hand. The agent merges the PR, never on red. Shared machine: never `go clean -cache`/`-modcache` or prune; kill only PIDs you started; never print a credential.

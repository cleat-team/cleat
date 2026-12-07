cleat#4823: make the tenant-name guards canonical — the drop plan uses the parsed id and refuses Nil, the six engine sinks refuse a non-canonical spelling, and CodeQL #20 is not dismissed until both land

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/mysql_store.go` (the three tenant-database functions and their comments), `engine/mssql_store.go` (the tenant-pool functions and the session-context comment), `cmd/cleat-worker/api_admin_drop_plan.go`, and — only where the caller audit proves it necessary — the boundary that accepts a raw tenant string (`cmd/cleat-worker/api_admin.go` / `server.go`, canonicalising as cleat#3012 did), the tests beside each, `docs/reference/` only where the tenant-name rule is documented, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes `engine/mysql_store.go`, `engine/mssql_store.go` or the drop-plan handler. No migration.**

## Why this task exists

cleat#4823 is the diagnosis of CodeQL alert #20: **a false positive for exploitable injection, with real defects beside it.** Measured 2026-12-07 (google/uuid v1.6.0): `uuid.Parse` of a 38-byte input drops byte 0 and ignores byte 37, so `{U}`, `` `U` ``, `x U ?`, `'U'`, upper-case and `urn:uuid:U` all parse; and `{Z}`, `` `Z` `` and 32 zeros parse to `uuid.Nil` while the raw string compare against the default-tenant id is false. So the comments at `engine/mysql_store.go:1110-1125` and `engine/mssql_store.go:62-65` claim the guard prevents injection when it only says "it parses". The MySQL routers make the sink unreachable remotely, but the drop-plan handler passes the **raw** tenant, an admin can get a drop plan for the default tenant via `{000..0}`, and SQL Server's drop-plan path reaches a concatenated `sp_set_session_context` (`mssql_store.go:68`).

**Read at your head, and quote what you find:** cleat#4823 (this repository); the verdict is `/Users/Shared/localssd/rcownie/clew-cleat-agent/work/cleat/task_state/cleat-4816-codeql-diagnosis/artifacts/verdict.md` (§3 measured forms, §4 reachability, §6 recommendations). In the repo: `MySQLTenantDatabaseName` and `CreateTenantDatabase` / `OpenIsolatedStore` / `DropTenantDatabase` in `engine/mysql_store.go` (:1126, :1290–1299, :1186); `applyTenantSessionContext`, `getOrCreateTenantPool`, `OpenIsolatedStore`, `Connect` in `engine/mssql_store.go` (:68 region); `handleTenantDropPlan` (`cmd/cleat-worker/api_admin_drop_plan.go:40,45,78`); the `storeForTenant` callers (`cmd/cleat-worker/setup.go:4128,4158,5117,7426,10068` and the rotating/exposure-metrics paths); how stored tenant ids are written (all writers use `uuid.String()`? prove it); cleat#3012's change (the `uuid.Parse` → `tid.String()` boundary pattern) and `api_admin.go:~339-343` (SQL Server once returned upper-case ids).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4823` on a line of its own, whose body says "Closes nothing."** (The issue stays open until the alert is dismissed after merge.)

**What to build:**
1. **`handleTenantDropPlan`:** after parsing at :40, use `tid.String()` everywhere it currently uses the raw `tenant` (:78 and any log), and **refuse `tid == uuid.Nil`** in place of the raw string compare at :45. The all-zero tenant therefore cannot reach a drop plan. Test: `{Z}`, `` `Z` ``, 32 zeros and a wrapped form are refused; a canonical uuid behaves exactly as today.
2. **The six engine guards mean "canonical":** a small unexported helper that returns `u, err` only when `u.String() == tenantID`, and every sink builds from `u.String()` — MySQL `CreateTenantDatabase`, `OpenIsolatedStore`, `DropTenantDatabase` (which currently has **no guard**); SQL Server `getOrCreateTenantPool`, `OpenIsolatedStore`, `Connect`. A rejection is a clear error naming the tenant, not a silent rename. Update the two comments to state the canonical-equality rule (and why CodeQL cannot see it).
3. **Caller audit first, written into the plan and the PR:** every caller passes a canonical string — the HTTP boundary canonicalises with `tid.String()` (as #3012 did), stored ids from the database are canonical (show the writers), and the `defaultTenantID`/`cleatctl` paths. **The boundary rule is stated, not assumed:** a caller that can accept a raw string canonicalises at that boundary with `tid.String()` (as cleat#3012 did); a non-canonical value that reaches a sink anyway is **refused with a named error and a documented repair** — never a silent rename (building from `u.String()` without the comparison would silently rename a MySQL database) and never a weakened guard. State this rule in the plan before writing the guard, and say what happens to an existing database that holds a non-canonical stored id (the SQL Server upper-case history at `api_admin.go:~339-343`).
4. **DB-free tests per sink** (table-driven over the measured forms, `{Z}`/zeros included), each with a mutant: remove the canonical check → red; build without the comparison → the rename test goes red. Any test over `registeredBackends` or one dialect runs once with **only** that dialect's DSN, and its 4-line `scripts/skip-ledger.d/` fragment is in the same commit.
5. **One `changelog.d/` fragment** (`fixed:`) saying the tenant-name guards require the canonical form and the drop plan refuses the default tenant.
6. **Do not dismiss CodeQL #20** (our token lacks the scope). Put in the PR body the dismissal text from cleat#4823 §5 and state that the coordinator/owner dismisses after the alert is re-evaluated on the merged head.

**Not for this task:** dismissing alerts, changing the drop-plan feature, the default-tenant seeding, any migration, other CodeQL alerts, or a redesign of the tenant-database naming (which this guard deliberately keeps as-is).

## Acceptance

- The drop plan refuses the all-zero tenant in every spelling and cannot reach `DropPlanHeader` with `uuid.Nil`.
- Each of the six sinks refuses the 38-byte wrapped form, shown by a test with a red mutant; canonical inputs behave identically to today (state how you showed that).
- The caller audit is in the PR: every caller's canonical status, with the file/line evidence; any boundary change named.
- Per-dialect runs and skip-ledger fragments are present; `gofmt`, `go vet`, the touched packages' tests, and the tree guards (`scripts/check-skips.sh`, the changelog guard) are green.

CONTRACT.md is binding and wins where this file and it disagree.

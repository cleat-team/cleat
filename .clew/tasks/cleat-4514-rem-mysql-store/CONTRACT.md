# Contract: cleat-4514-rem-mysql-store: the `caller` column on MySQL, written at admission and read by the pollers (the MySQL half of items 4 and 5)

**Parent:** cleat-4514-caller-remaining

Base is current `develop`. Read `docs/design/attested-actor.md` section 1 (rows 2 and 3) and "The caller's representation" in `CONTRACT-cleat-4514-rem-pg-store.md` (binding). **Ready-made input: this child replaces the stranded task `cleat-4514-caller-mysql-store`. READ `/Users/Shared/localssd/rcownie/clew-cleat-agent/work/cleat/task_state/cleat-4514-caller-mysql-store/artifacts/plan.md` and `review-plan-round1-*.md` there (three SHOULD_FIX findings, folded in below); re-read every place at YOUR head.** **This child cannot run its database locally: no MySQL container on this machine. Every MySQL test and mutant is UNMEASURED LOCALLY and measured by the PR's CI jobs; do not report done until `multi-db/mysql` AND the required `Tier 1 Gate` job's MySQL arm have run on your head and you have read their result.** Estimate: about 90 minutes plus CI rounds (planner's judgement, UNMEASURED).

## Consumes (already on `develop`, merged as #4763/#4764 — do not recreate or rename)

`engine.Caller`, `engine.CallerRecordingStore` (both methods, `caller string`), `UpdateRequestInfo.Caller string`, `SignalDelivery.Caller string`, `SignalReceipt.SignalID`, and the test helper `assertCallerRoundTrip`.

## What this child delivers

1. **Migration** `migrations/mysql/<next>_requests_record_their_caller.sql` — `<next>` at YOUR head (016 at `2a5693f1`; re-derive, renumber if taken). Adds a nullable `caller longtext NULL` (a text type, as the representation requires; READ the payload column's type in `001_schema.sql` and say whether it matches) to `workflow_update_requests` and `workflow_signals`, no backfill. MySQL has no `ADD COLUMN IF NOT EXISTS` in every supported version: READ how `014_query_state_carries_a_version.sql` guards re-application and copy that. **Why idempotency is load-bearing, stated correctly (review finding): the migration runner applies only PENDING versions recorded in `schema_migrations` (`migration/runner.go`), so a second `Setup` call is a no-op — the real hazard is `--migrate-only` re-applying the newest migration when its tracking row is missing (READ `migrations/mysql/004_operator_key_scopes.sql`'s header), which an interrupted deploy reproduces. The PR body carries the correct reason, not the wrong one.** It cannot be applied locally: read it against 014 and the static guards, and say so.
2. **The MySQL store implements `CallerRecordingStore`** in `engine/mysql_ops.go` (`CreateUpdateRequest` :182, `GetPendingUpdateRequests`) and `engine/mysql_store.go` (`DeliverSignalReceipt` :595, `deliverForwardedTx` about :662, `PollSignal`). Plain methods share the code path with a `""` caller: the same SQL effect and a NULL column; `""` is SQL NULL, never `''`. `CreateUpdateRequestWithCaller` returns the request id the store made. `SignalID` is the inserted row's id via `res.LastInsertId()` (READ how the insert is issued), 0 on a replay. The caller is written on the row actually inserted, so a forwarded signal carries it to the successor. **MySQL binds `?` by APPEARANCE: the column list and the placeholder order must agree** (CLAUDE.md). No sealing: payload encryption is PostgreSQL only (READ `docs/explanation/security-model.md` :252); say so in the PR. No `var _ CallerRecordingStore` line and no static conversion anywhere (see tests).
3. **Readers** `GetPendingUpdateRequests` and `PollSignal` select the column and set `.Caller` (`""` for NULL; the string as stored, never decoded or re-marshalled).

## Tests (each falsified, the falsification measured by CI; new file `engine/caller_mysql_test.go`, prefix `MySQLCaller`/`mysqlCaller`; never cut)

- **Round trip through the interface**, calling `assertCallerRoundTrip` on a real MySQL store (DSN-gated, ledgered). Mutant: the implementation drops the caller (writes NULL) → red. Obtain the interface by a **run-time** assertion (`var st any = store; rt, ok := st.(callerRoundTripStore)` with `t.Fatalf` naming the type), never a static conversion and never a `var _` line — the poll-sites child's rename mutant must stay a test failure, not a compile error. **This mutant cannot run locally:** push it on a throwaway commit to the PR branch, read the CI job's red and its reason, then push the restore and read the green; link both runs in the PR body. If CI cannot be made to run it, state it UNMEASURED as a finding.
- **The plain path writes NULL**, with the denominators the review found missing (the "measured nothing" finding): seed 2 update rows (plain + `WithCaller("")`) and 3 signal rows (`DeliverSignal` + unkeyed + keyed `WithCaller("")`) for the SAME workflow, each `caller IS NULL` asserted by SQL, and assert the row count, not only `COUNT(*) WHERE caller IS NOT NULL = 0`. Mutant: write `''` instead of NULL → red on the IS NULL assertion.
- **A NULL row reads as `""`**, with the row demonstrably present (review finding): the raw signal insert must set `tenant_id` (no default; `PollSignal` filters on it) and the raw update insert must supply `request_id` (NOT NULL, no default), then assert the request is found by name and `PollSignal` returns `ok == true`, not merely "no error". Mutant: select `''` for the caller → red where the read-back compares.

**Review findings folded in (from the stranded task's plan review):**
- **`engine/mysql_ops_test.go` is in scope** (a Deviation from this task's TASK.md file list — declare it): `TestMySQLStore_GetPendingUpdateRequests_WithRows` (:271-296) feeds a 9-value mock row against the widened 10-column SELECT and goes red with "sql: expected 9 destination arguments in Scan, not 10". Add the caller value to that fixture; the no-DSN whole-package run would otherwise surface it late.
- The `Tier 1 Gate`'s `tier1-engine` job sets `CLEAT_TEST_MYSQL` and runs `./engine/...`, so the new MySQL arm RUNS there against a zero skip budget and needs no ledger line for it — but its result must be read before the PR is reported done, not only `multi-db/mysql`.
- Skip-ledger fragment filename follows the README's convention (`test-mysql-caller-...` camel boundary), and `check-skip-budget.sh` is fed a WHOLE-package, unfiltered `-run` report (see the mssql child's identical finding), or the local budget check is stated UNMEASURED (CI measures it).

## Files

`engine/mysql_ops.go`, `engine/mysql_ops_test.go` (the one fixture, declared Deviation), `engine/mysql_store.go`, `migrations/mysql/<next>_*.sql`, new `engine/caller_mysql_test.go`, skip-ledger fragments named for this child. NOT `engine/store_promises.go`/`store_signals.go` (the pg child), NOT `engine/mssql_signals_promises.go` (the mssql child), NOT `engine/updater.go`/`engine/signaller.go` (the poll-sites child), NOT any doc (the pg child owns the sealed-set docs; the handlers child owns `audit-log.md` and the changelog — name them in "Not done" so a reviewer sees the parent items were not dropped).

## Coupling

- `cleat-4514-rem-pg-store`, `cleat-4514-rem-mssql-store`: MEDIUM. Same interface in disjoint store files and migration directories; they run side by side (no shared file, per-dialect migration numbers, per-child test prefixes).
- `cleat-4514-rem-poll-sites`: TIGHT, edge (its companion guard asserts this store implements the interface, and its row→event tests read this store's readers).
- `cleat-4514-rem-handlers`: LOOSE. Disjoint files; ordered after this child through `cleat-4514-rem-poll-sites`; its HTTP tests run on PostgreSQL.

## Cut order

Nothing is cuttable. If CI cannot run a mutant, see the tests section.

## Rules this child inherits

Same binding rules as `CONTRACT-cleat-4514-rem-pg-store.md`'s "Rules this child inherits" section, with: branch `feature/cleat-4514-rem-mysql-store`; `no-changelog: part of #4514; the user-visible change and its fragment land with the handlers child` on its own line; at most ONE PostgreSQL container and NO MySQL or SQL Server container (a PostgreSQL container is needed only if a mixed-dialect test needs a DSN to not skip — otherwise run no container and say so); migration guards (`check_migration_numbers.py`, `check-migration-versions.sh`) apply; the migration applies as a non-superuser (read against the precedents and CI, UNMEASURED locally); hard limit 180 minutes.
